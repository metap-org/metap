package tenancy

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"
)

const (
	// poolIdleTTL: a tenant's pool that nobody asked for in this long is closed rather than held open
	// forever, since most tenants are not active at any given moment and each pool holds real Postgres
	// connections.
	poolIdleTTL = 10 * time.Minute
	// poolCloseGrace: how long a pool stays usable after it left the cache, for a caller that got it
	// just before.
	poolCloseGrace = time.Minute
)

// poolCache holds the open pools of tenants by key, each until it is not used for ttl.
type poolCache struct {
	ttl, grace time.Duration

	mu       sync.Mutex
	pools    map[string]*cachedPool
	sweeping bool // a sweep is scheduled; false while the cache is empty
	// opening de-dupes concurrent opens for the same key.
	opening singleflight.Group
}

type cachedPool struct {
	pool *pgxpool.Pool
	used time.Time
}

func newPoolCache(ttl, grace time.Duration) *poolCache {
	return &poolCache{
		ttl:   ttl,
		grace: grace,
		pools: map[string]*cachedPool{},
	}
}

// lookup returns the open pool of key and counts as a use of it.
func (c *poolCache) lookup(key string) (*pgxpool.Pool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[key]
	if !ok {
		return nil, false
	}
	p.used = time.Now()
	return p.pool, true
}

// get returns the pool of key, opened with open when there is none.
func (c *poolCache) get(
	ctx context.Context,
	key string,
	open func(context.Context) (*pgxpool.Pool, error),
) (*pgxpool.Pool, error) {
	if pool, ok := c.lookup(key); ok {
		return pool, nil
	}
	v, err, _ := c.opening.Do(key, func() (any, error) {
		// Another goroutine may have opened it while this one waited.
		if pool, ok := c.lookup(key); ok {
			return pool, nil
		}
		pool, err := open(ctx)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.pools[key] = &cachedPool{
			pool: pool,
			used: time.Now(),
		}
		if !c.sweeping {
			c.sweeping = true
			time.AfterFunc(c.ttl, c.closeIdle)
		}
		return pool, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*pgxpool.Pool), nil
}

// open lists the pools that are open now. It does not count as a use.
func (c *poolCache) open() []*pgxpool.Pool {
	c.mu.Lock()
	defer c.mu.Unlock()
	pools := make([]*pgxpool.Pool, 0, len(c.pools))
	for _, p := range c.pools {
		pools = append(pools, p.pool)
	}
	return pools
}

func (c *poolCache) has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.pools[key]
	return ok
}

// closeIdle closes the pools that were not used for ttl and have no connection in use, and runs again
// while pools are left.
func (c *poolCache) closeIdle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, p := range c.pools {
		if time.Since(p.used) >= c.ttl && p.pool.Stat().AcquiredConns() == 0 {
			delete(c.pools, key)
			time.AfterFunc(c.grace, p.pool.Close)
		}
	}
	c.sweeping = len(c.pools) > 0
	if c.sweeping {
		time.AfterFunc(max(c.ttl/10, time.Millisecond), c.closeIdle)
	}
}
