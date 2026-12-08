package eventbus

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
)

// captureLogs routes slog to a buffer for the test and restores the default after.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestAFailedRetryOrGiveUpIsLoggedNotDropped(t *testing.T) {
	logs := captureLogs(t)
	// A delivery that was never attached to a channel: acking or nacking it fails, as it does when
	// the channel has gone away. With no delays left in the policy the event is given up (nacked).
	event := &ConsumedEvent{RoutingKey: "waf.zones.record.created", queue: "waf.cron"}

	event.RetryOrGiveUpLogged(context.Background(), &RetryPolicy{})

	out := logs.String()
	assert.Contains(t, out, "event retry or give-up failed")
	assert.Contains(t, out, "waf.zones.record.created")
	assert.Contains(t, out, "waf.cron")
}
