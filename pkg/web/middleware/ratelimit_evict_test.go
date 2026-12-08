package middleware

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestASilentCallerIsForgottenAndAnActiveOneIsKept(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	table := newLimiterTable(time.Second, 5, clock.now)

	table.forCaller("quiet")
	table.forCaller("active")
	require.Len(t, table.callers, 2)

	clock.t = clock.t.Add(40 * time.Second)
	table.forCaller("active") // seen again at +40s: not idle
	clock.t = clock.t.Add(25 * time.Second)
	table.forCaller("new") // +65s: the sweep runs; "quiet" was last seen at 0, "active" 25s ago

	assert.NotContains(t, table.callers, "quiet", "silent for idleAfter: dropped")
	assert.Contains(t, table.callers, "active")
	assert.Contains(t, table.callers, "new")
}

func TestTheIdleTimeCoversTheTimeABucketTakesToRefill(t *testing.T) {
	slow := newLimiterTable(10*time.Minute, 10, time.Now)
	assert.Equal(t, 100*time.Minute, slow.idleAfter,
		"burst x refill: a dropped bucket equals a fresh one")
	fast := newLimiterTable(time.Millisecond, 10, time.Now)
	assert.Equal(t, minIdleBeforeEvict, fast.idleAfter)
}

func TestTheTableIsBoundedAndNewcomersShareOneBucketPastTheCap(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	table := newLimiterTable(time.Second, 5, clock.now)
	for i := 0; i < maxCallers; i++ {
		table.forCaller(fmt.Sprintf("c%d", i))
	}
	require.Len(t, table.callers, maxCallers)

	a, b := table.forCaller("newcomer-a"), table.forCaller("newcomer-b")
	assert.Same(t, a, b, "past the cap the newcomers share the overflow bucket")
	assert.Len(t, table.callers, maxCallers, "memory stays bounded")
	assert.NotSame(t, a, table.forCaller("c0"), "a tracked caller keeps its own bucket")
}
