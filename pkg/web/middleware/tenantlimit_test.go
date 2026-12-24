package middleware

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestATenantIsHeldToItsOwnRequests(t *testing.T) {
	now := time.Now()
	limits := &TenantLimiter{now: func() time.Time { return now }}
	loud, quiet := uuid.New(), uuid.New()
	for range 2 * tenantBurst {
		assert.Zero(t, limits.Take(loud, 2))
	}
	assert.InDelta(t, 0.5, limits.Take(loud, 2).Seconds(), 0.01)
	assert.Zero(t, limits.Take(quiet, 2), "another tenant has its own")

	now = now.Add(500 * time.Millisecond)
	assert.Zero(t, limits.Take(loud, 2))
	assert.NotZero(t, limits.Take(loud, 2))
	assert.Zero(t, limits.Take(loud, 100), "a new limit applies at once")
	assert.Zero(t, limits.Take(loud, 0), "0 is no limit")

	now = now.Add(2 * sweepEvery)
	assert.Zero(t, limits.Take(quiet, 2))
	assert.Len(t, limits.tenants, 1, "a silent tenant is forgotten")
}
