package middleware

import (
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/metap-org/metap/pkg/kit/httpx"

	"golang.org/x/time/rate"
)

// RateLimit builds a per-peer-IP token-bucket rate limiter. burstSize tokens replenish one every
// perMillisecond.
func RateLimit(perMillisecond time.Duration, burstSize int) func(http.Handler) http.Handler {
	return RateLimitBehind(perMillisecond, burstSize, nil)
}

const (
	// minIdleBeforeEvict is how long a caller must be silent before its limiter is dropped, at least.
	minIdleBeforeEvict = time.Minute
	// sweepEvery is how often the table is scanned for silent callers. The scan runs inside a
	// request, under the lock, so there is no goroutine to start or stop.
	sweepEvery = time.Minute
	// maxCallers bounds the table. Past it, a caller not yet in the table shares one bucket with the
	// other newcomers: degraded for them, but memory stays bounded however many addresses an
	// attacker (an IPv6 /64 holds 2^64) tries from.
	maxCallers = 100_000
)

// RetryAfterSeconds is wait as the header Retry-After has it: whole seconds, at least one.
func RetryAfterSeconds(wait time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))
}

type callerLimiter struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// limiterTable holds one token bucket per caller and forgets callers that went silent. A bucket
// idle for as long as it takes to refill is the same as a new one, so dropping it changes no
// answer.
type limiterTable struct {
	mu        sync.Mutex
	callers   map[string]*callerLimiter
	overflow  *rate.Limiter
	perToken  time.Duration
	burst     int
	idleAfter time.Duration
	lastSweep time.Time
	now       func() time.Time
}

func newLimiterTable(perToken time.Duration, burst int, now func() time.Time) *limiterTable {
	idle := time.Duration(burst) * perToken
	if idle < minIdleBeforeEvict {
		idle = minIdleBeforeEvict
	}
	return &limiterTable{
		callers:   map[string]*callerLimiter{},
		overflow:  rate.NewLimiter(rate.Every(perToken), burst),
		perToken:  perToken,
		burst:     burst,
		idleAfter: idle,
		lastSweep: now(),
		now:       now,
	}
}

func (t *limiterTable) forCaller(key string) *rate.Limiter {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if now.Sub(t.lastSweep) >= sweepEvery {
		for k, c := range t.callers {
			if now.Sub(c.lastSeen) >= t.idleAfter {
				delete(t.callers, k)
			}
		}
		t.lastSweep = now
	}
	c, ok := t.callers[key]
	if !ok {
		if len(t.callers) >= maxCallers {
			return t.overflow
		}
		c = &callerLimiter{limiter: rate.NewLimiter(rate.Every(t.perToken), t.burst)}
		t.callers[key] = c
	}
	c.lastSeen = now
	return c.limiter
}

// RateLimitBehind is RateLimit for a service that sits behind proxies: requests are counted per
// httpx.ClientIP, so everyone arriving through the same gateway or load balancer does not share
// one bucket. trusted lists those proxies; with none it is exactly RateLimit. A caller silent for
// a minute (or as long as its bucket takes to refill) is forgotten, and at most maxCallers are
// tracked at once.
func RateLimitBehind(
	perMillisecond time.Duration,
	burstSize int,
	trusted []netip.Prefix,
) func(http.Handler) http.Handler {
	return rateLimitBehind(perMillisecond, burstSize, trusted, time.Now)
}

func rateLimitBehind(
	perMillisecond time.Duration,
	burstSize int,
	trusted []netip.Prefix,
	now func() time.Time,
) func(http.Handler) http.Handler {
	table := newLimiterTable(perMillisecond, burstSize, now)
	limiterFor := table.forCaller

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := httpx.ClientIP(r, trusted)
			// Allow takes a token only when it lets the request through. Reserve and then Cancel would not
			// give all tokens back when requests are refused at the same time, and the caller would stay
			// locked out for much longer than the limit says.
			limiter := limiterFor(host)
			if !limiter.Allow() {
				missing := max(0, 1-limiter.Tokens())
				delay := time.Duration(missing * float64(perMillisecond))
				w.Header().Set("Retry-After", RetryAfterSeconds(delay))
				httpx.ServiceErrorResponse(w, http.StatusTooManyRequests, "too_many_requests",
					"Too many requests. Retry later.", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
