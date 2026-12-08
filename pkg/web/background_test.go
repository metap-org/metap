package web

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestABackgroundPanicIsContainedAndFreesItsSlot(t *testing.T) {
	done := make(chan struct{})
	require.True(t, goBackground("test", func() {
		defer close(done)
		panic("boom")
	}))
	<-done
	require.Eventually(t, func() bool { return len(backgroundSlots) == 0 },
		time.Second, time.Millisecond, "the slot is released after a panic")
}

func TestBackgroundTasksAreBoundedAndTheOverflowIsDropped(t *testing.T) {
	release := make(chan struct{})
	started := 0
	for i := 0; i < maxBackground; i++ {
		if goBackground("test", func() { <-release }) {
			started++
		}
	}
	assert.Equal(t, maxBackground, started)
	overflow := goBackground("test", func() { assert.Fail(t, "must not run") })
	assert.False(t, overflow, "full: dropped")

	close(release)
	require.Eventually(t, func() bool { return len(backgroundSlots) == 0 },
		time.Second, time.Millisecond)
	assert.True(t, goBackground("test", func() {}), "slots are free again")
	require.Eventually(t, func() bool { return len(backgroundSlots) == 0 },
		time.Second, time.Millisecond)
}
