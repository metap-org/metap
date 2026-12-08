package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// settled records how each delivery tag was resolved.
type settled struct {
	mu   sync.Mutex
	byID map[uint64]string
}

func (s *settled) set(tag uint64, how string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[tag] = how
	return nil
}

func (s *settled) Ack(tag uint64, _ bool) error { return s.set(tag, "ack") }
func (s *settled) Nack(tag uint64, _, requeue bool) error {
	if requeue {
		return s.set(tag, "requeue")
	}
	return s.set(tag, "drop")
}
func (s *settled) Reject(tag uint64, _ bool) error { return s.set(tag, "reject") }

func (s *settled) event(tag uint64, routingKey string) *ConsumedEvent {
	return &ConsumedEvent{
		RoutingKey: routingKey,
		delivery: amqp.Delivery{
			Acknowledger: s,
			DeliveryTag:  tag,
		},
	}
}

// scriptedBus delivers its events, then closes the stream unless keepOpen.
type scriptedBus struct {
	events       []*ConsumedEvent
	subscribeErr error
	keepOpen     bool
	drained      func()
	closed       atomic.Int32
}

func (b *scriptedBus) Publish(context.Context, string, json.RawMessage) error { return nil }

func (b *scriptedBus) Subscribe(
	context.Context,
	string,
	string,
	*RetryPolicy,
) (<-chan *ConsumedEvent, error) {
	if b.subscribeErr != nil {
		return nil, b.subscribeErr
	}
	out := make(chan *ConsumedEvent)
	go func() {
		for _, e := range b.events {
			out <- e
		}
		if !b.keepOpen {
			close(out)
		}
		if b.drained != nil {
			b.drained()
		}
	}()
	return out, nil
}

func (b *scriptedBus) Close() error {
	b.closed.Add(1)
	return nil
}

func TestTheConsumerReconnectsAfterEveryKindOfFailure(t *testing.T) {
	acks := &settled{byID: map[uint64]string{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refused := &scriptedBus{subscribeErr: errors.New("no queue")}
	dropped := &scriptedBus{events: []*ConsumedEvent{acks.event(1, "a")}}
	last := &scriptedBus{
		events:   []*ConsumedEvent{acks.event(2, "b")},
		keepOpen: true,
		drained:  cancel,
	}
	buses := []EventBus{nil, refused, dropped, last}
	var seen []string

	err := RunResilientConsumer(ctx, "q", "#", nil, func() (EventBus, error) {
		bus := buses[0]
		buses = buses[1:]
		if bus == nil {
			return nil, errors.New("broker down")
		}
		return bus, nil
	}, func(_ context.Context, e *ConsumedEvent) { seen = append(seen, e.RoutingKey) })

	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, seen)
	assert.EqualValues(t, 1, refused.closed.Load())
	assert.EqualValues(t, 1, dropped.closed.Load())
	assert.EqualValues(t, 1, last.closed.Load())
}

func TestACancelledConsumerNeverConnects(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := RunResilientConsumer(ctx, "q", "#", nil, func() (EventBus, error) {
		require.FailNow(t, "connected")
		return nil, nil
	}, nil)
	require.NoError(t, err)
}

func TestTheRegistryAcksOnlyWhenEveryMatchingHandlerSucceeds(t *testing.T) {
	acks := &settled{byID: map[uint64]string{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bus := &scriptedBus{
		events: []*ConsumedEvent{
			acks.event(1, "shop.ok"),
			acks.event(2, "shop.bad"),
			acks.event(3, "other.thing"),
			acks.event(4, "shop.ok"),
		},
		keepOpen: true,
		drained:  cancel,
	}
	var calls atomic.Int32
	registry := NewHandlerRegistry().
		On("shop.*", func(context.Context, *ConsumedEvent) error {
			calls.Add(1)
			return nil
		}).
		On("shop.bad", func(context.Context, *ConsumedEvent) error {
			calls.Add(1)
			return errors.New("no")
		})

	require.NoError(t, registry.Run(ctx, "q", nil, func() (EventBus, error) { return bus, nil }))

	assert.EqualValues(t, 4, calls.Load())
	// The last delivery may still be in flight when the context is cancelled.
	acks.mu.Lock()
	defer acks.mu.Unlock()
	assert.Equal(t, "ack", acks.byID[1])
	assert.Equal(t, "drop", acks.byID[2], "no retry policy: dead-lettered at once")
	assert.Equal(t, "ack", acks.byID[3], "nobody matches: acked")
}
