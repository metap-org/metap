package app

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/metap-org/metap/pkg/web"
)

func TestTheServerGoesOnForAWhileAfterItSaysThatItStops(t *testing.T) {
	t.Setenv("SHUTDOWN_DELAY_SECONDS", "5")
	synctest.Test(t, func(t *testing.T) {
		state := &web.State{}
		ctx, stop := context.WithCancel(t.Context())
		serving := untilNoRequests(ctx, state)
		synctest.Wait()
		assert.False(t, state.Stopping.Load())
		stop()
		time.Sleep(4 * time.Second)
		synctest.Wait()
		assert.True(t, state.Stopping.Load())
		assert.NoError(t, serving.Err())
		time.Sleep(2 * time.Second)
		synctest.Wait()
		assert.Error(t, serving.Err())
	})
}
