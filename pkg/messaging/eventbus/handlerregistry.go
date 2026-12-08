package eventbus

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// topicMatches reports whether routingKey matches pattern under AMQP topic-exchange rules:
// .-separated words, * matches exactly one word, # matches zero or more words.
func topicMatches(pattern, routingKey string) bool {
	return matchesSegments(strings.Split(pattern, "."), strings.Split(routingKey, "."))
}

func matchesSegments(pattern, key []string) bool {
	if len(pattern) == 0 {
		return len(key) == 0
	}
	head, rest := pattern[0], pattern[1:]
	switch head {
	case "#":
		if len(rest) == 0 {
			return true
		}
		for i := 0; i <= len(key); i++ {
			if matchesSegments(rest, key[i:]) {
				return true
			}
		}
		return false
	case "*":
		return len(key) > 0 && matchesSegments(rest, key[1:])
	default:
		return len(key) > 0 && key[0] == head && matchesSegments(rest, key[1:])
	}
}

type handlerFn func(ctx context.Context, event *ConsumedEvent) error

type registeredHandler struct {
	pattern string
	handler handlerFn
}

// HandlerRegistry lets one process register multiple pattern-matched handlers on a single
// subscription, instead of each needing its own queue/consumer.
type HandlerRegistry struct {
	handlers []registeredHandler
}

func NewHandlerRegistry() *HandlerRegistry {
	return &HandlerRegistry{}
}

// On registers handler to run for every event whose routing key matches pattern (AMQP wildcards */#
// allowed).
func (r *HandlerRegistry) On(pattern string, handler handlerFn) *HandlerRegistry {
	r.handlers = append(r.handlers, registeredHandler{
		pattern: pattern,
		handler: handler,
	})
	return r
}

// Run runs every registered handler against every event on queue until ctx is canceled. For
// each event, every handler whose pattern matches runs concurrently; the delivery acks only
// once all matching handlers return nil. Any handler returning an error fails the whole event —
// retryPolicy retries it with backoff, nil dead-letters it immediately.
func (r *HandlerRegistry) Run(
	ctx context.Context,
	queue string,
	retryPolicy *RetryPolicy,
	connect func() (EventBus, error),
) error {
	handlers := r.handlers
	return RunResilientConsumer(
		ctx,
		queue,
		"#",
		retryPolicy,
		connect,
		func(ctx context.Context, event *ConsumedEvent) {
			settleAll(
				ctx,
				event,
				retryPolicy,
				runAll(ctx, matching(handlers, event.RoutingKey), event),
			)
		},
	)
}

func matching(handlers []registeredHandler, routingKey string) []handlerFn {
	var out []handlerFn
	for _, h := range handlers {
		if topicMatches(h.pattern, routingKey) {
			out = append(out, h.handler)
		}
	}
	return out
}

// runAll runs the handlers concurrently and returns the errors of those that failed.
func runAll(ctx context.Context, handlers []handlerFn, event *ConsumedEvent) []error {
	var wg sync.WaitGroup
	errs := make([]error, len(handlers))
	for i, h := range handlers {
		wg.Add(1)
		go func(i int, h handlerFn) {
			defer wg.Done()
			errs[i] = h(ctx, event)
		}(i, h)
	}
	wg.Wait()
	return slices.DeleteFunc(errs, func(err error) bool { return err == nil })
}

// settleAll acks an event nothing failed on, and otherwise retries or dead-letters it.
func settleAll(
	ctx context.Context,
	event *ConsumedEvent,
	retryPolicy *RetryPolicy,
	failures []error,
) {
	if len(failures) == 0 {
		event.AckLogged()
		return
	}
	for _, err := range failures {
		slog.Warn(
			"event handler failed",
			standard.LogRoutingKey,
			event.RoutingKey,
			standard.LogError,
			err,
		)
	}
	if retryPolicy != nil {
		event.RetryOrGiveUpLogged(ctx, retryPolicy)
		return
	}
	event.NackLogged(false)
}
