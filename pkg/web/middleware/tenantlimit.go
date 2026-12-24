package middleware

import (
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"
)

// tenantBurst is for how many seconds a tenant that was quiet may save up its requests: one page of an
// application sends several at once.
const tenantBurst = 5

// TenantLimiter counts requests by tenant, in this process. The zero value is ready.
type TenantLimiter struct {
	mu        sync.Mutex
	tenants   map[uuid.UUID]*tenantRequests
	lastSweep time.Time
	now       func() time.Time
}

type tenantRequests struct {
	callerLimiter
	perSecond int64
}

// Take counts one request of tenant, which may send perSecond of them, any number if that is not above 0. It
// returns 0 when the request may go on, and otherwise in how long one may. A changed limit applies at once.
func (t *TenantLimiter) Take(tenant uuid.UUID, perSecond int64) time.Duration {
	if perSecond <= 0 {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.now != nil {
		now = t.now()
	}
	t.forget(now)
	known := t.tenants[tenant]
	if known == nil || known.perSecond != perSecond {
		known = &tenantRequests{perSecond: perSecond}
		known.limiter = rate.NewLimiter(rate.Limit(perSecond), int(perSecond)*tenantBurst)
		if t.tenants == nil {
			t.tenants = map[uuid.UUID]*tenantRequests{}
		}
		t.tenants[tenant] = known
	}
	known.lastSeen = now
	if known.limiter.AllowN(now, 1) {
		return 0
	}
	missing := max(0, 1-known.limiter.TokensAt(now))
	return max(time.Millisecond, time.Duration(missing/float64(perSecond)*float64(time.Second)))
}

// forget drops tenants that were silent for so long that they have all their requests again.
func (t *TenantLimiter) forget(now time.Time) {
	if now.Sub(t.lastSweep) < sweepEvery {
		return
	}
	for tenant, known := range t.tenants {
		if now.Sub(known.lastSeen) >= minIdleBeforeEvict {
			delete(t.tenants, tenant)
		}
	}
	t.lastSweep = now
}
