package eventbus

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// BackoffDelay: exponential, capped at 30s (1s, 2s, 4s, 8s, 16s, 30s, 30s, ...) — the reconnect
// schedule after a connection loss.
func BackoffDelay(attempt uint32) time.Duration {
	if attempt > maxBackoffExponent {
		attempt = maxBackoffExponent
	}
	d := time.Duration(1<<attempt) * time.Second
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

// SleepOrShutdown returns false if ctx is canceled first — the caller should stop retrying and
// exit rather than sleeping through a requested shutdown.
func SleepOrShutdown(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

// Handler is called for each delivered event; it is responsible for acking/nacking it itself.
type Handler func(ctx context.Context, event *ConsumedEvent)

// RunResilientConsumer runs handle for every event on (queue, routingKey) until ctx is
// canceled, reconnecting with backoff on any connection loss instead of requiring a full
// process restart. connect is called again for every (re)connection attempt.
func RunResilientConsumer(ctx context.Context, queue, routingKey string, retryPolicy *RetryPolicy,
	connect func() (EventBus, error), handle Handler) error {
	var attempt uint32
	for ctx.Err() == nil {
		bus, events, err := subscribe(ctx, queue, routingKey, retryPolicy, connect)
		if err != nil {
			slog.WarnContext(
				ctx,
				"event bus not ready, retrying",
				standard.LogError,
				err,
				standard.LogAttempt,
				attempt,
				standard.LogQueue,
				queue,
			)
			if !SleepOrShutdown(ctx, BackoffDelay(attempt)) {
				return nil
			}
			attempt++
			continue
		}
		if attempt > 0 {
			slog.InfoContext(
				ctx,
				"reconnected to event bus",
				standard.LogAttempt,
				attempt,
				standard.LogQueue,
				queue,
			)
		}
		attempt = 0
		consume(ctx, queue, events, handle)
		_ = bus.Close()
	}
	return nil
}

// subscribe connects and subscribes; a connection that cannot subscribe is closed again.
func subscribe(
	ctx context.Context,
	queue, routingKey string,
	retryPolicy *RetryPolicy,
	connect func() (EventBus, error),
) (EventBus, <-chan *ConsumedEvent, error) {
	bus, err := connect()
	if err != nil {
		return nil, nil, fmt.Errorf("connecting: %w", err)
	}
	events, err := bus.Subscribe(ctx, queue, routingKey, retryPolicy)
	if err != nil {
		_ = bus.Close()
		return nil, nil, fmt.Errorf("subscribing: %w", err)
	}
	return bus, events, nil
}

// consume hands every event to handle until ctx is canceled or the stream closes.
func consume(ctx context.Context, queue string, events <-chan *ConsumedEvent, handle Handler) {
	for {
		select {
		case <-ctx.Done():
			slog.InfoContext(ctx, "shutdown signal received, exiting", standard.LogQueue, queue)
			return
		case event, ok := <-events:
			if !ok {
				slog.WarnContext(
					ctx,
					"event stream closed unexpectedly (bus disconnected?), reconnecting",
					standard.LogQueue,
					queue,
				)
				return
			}
			handle(ctx, event)
		}
	}
}

// Reconnect backoff: 1s doubling per attempt, the exponent capped so the delay tops out at maxBackoff.
const (
	maxBackoffExponent = 4
	maxBackoff         = 30 * time.Second
)
