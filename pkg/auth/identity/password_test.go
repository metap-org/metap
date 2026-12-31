package identity

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManyPasswordsAtOnceTakeLittleMemory(t *testing.T) {
	hash, err := HashPassword("correct horse battery")
	require.NoError(t, err)

	var all sync.WaitGroup
	for range 60 {
		all.Go(func() {
			ok, err := VerifyPassword("correct horse battery", hash)
			assert.NoError(t, err)
			assert.True(t, ok)
		})
	}
	finished, most := make(chan struct{}), uint64(0)
	go func() { all.Wait(); close(finished) }()
	for {
		var now runtime.MemStats
		runtime.ReadMemStats(&now)
		most = max(most, now.HeapAlloc)
		select {
		case <-finished:
			// Without a limit it is 60 times 19 MB. The rest is what the garbage collector has not freed yet.
			assert.Less(t, most>>20, uint64(3*19*cap(hashing)+50))
			return
		case <-time.After(2 * time.Millisecond):
		}
	}
}
