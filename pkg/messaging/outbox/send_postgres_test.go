//go:build integration

package outbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

// broker remembers what it got.
type broker struct {
	mu     sync.Mutex
	err    error
	calls  int
	topics []string
	during func()
}

var _ Sender = (*broker)(nil)

func (b *broker) Send(_ context.Context, messages []Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	if b.during != nil {
		b.during()
	}
	if b.err != nil {
		return b.err
	}
	for _, m := range messages {
		b.topics = append(b.topics, m.Topic)
	}
	return nil
}

func (b *broker) got() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string{}, b.topics...)
}

func (b *broker) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

func write(t *testing.T, pool *pgxpool.Pool, topics ...string) {
	t.Helper()
	for _, topic := range topics {
		require.NoError(t, Enqueue(t.Context(), pool, &Event{
			Topic:         topic,
			AggregateType: "shop",
			AggregateID:   uuid.New(),
			Payload:       []byte(`{"a": 1}`),
		}))
	}
}

func TestSendMarksWhatTheBrokerTook(t *testing.T) {
	ctx, pool := t.Context(), testkit.NewPostgres(t)
	write(t, pool, "a", AuditTopic, "b", JobTopic, "c")
	b := &broker{err: errors.New("no broker")}

	sent, err := Send(ctx, pool, b, 2)
	require.ErrorIs(t, err, b.err)
	require.Zero(t, sent)
	waiting, err := HasUnsent(ctx, pool)
	require.NoError(t, err)
	require.True(t, waiting)

	b.err = nil
	var others int
	b.during = func() { others, err = Send(ctx, pool, &broker{}, 2) }
	sent, sendErr := Send(ctx, pool, b, 2)
	require.NoError(t, sendErr)
	require.NoError(t, err)
	require.Equal(t, 2, sent)
	require.Zero(
		t,
		others,
		"one process sends at a time, or events of a record could overtake each other",
	)
	b.during = nil
	sent, err = Send(ctx, pool, b, 2)
	require.NoError(t, err)
	require.Equal(t, 1, sent)
	require.Equal(t, []string{"a", "b", "c"}, b.got())

	waiting, err = HasUnsent(ctx, pool)
	require.NoError(t, err)
	require.False(t, waiting, "audit entries and jobs are for the service itself")
	sent, err = Send(ctx, pool, b, 2)
	require.NoError(t, err)
	require.Zero(t, sent)
	require.Equal(t, 3, b.calls, "the broker hears nothing when there are no events")
}

func TestADatabaseThatFailsDoesNotStopTheOthers(t *testing.T) {
	one, closed, two := testkit.NewPostgres(t), testkit.NewPostgres(t), testkit.NewPostgres(t)
	write(t, one, "a", "b", "c")
	write(t, two, "d")
	closed.Close()
	b := &broker{}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunSend(ctx, func(context.Context) ([]*pgxpool.Pool, error) {
			return []*pgxpool.Pool{closed, one, two}, nil
		}, b, 10*time.Millisecond, 2)
	}()
	require.Eventually(
		t,
		func() bool { return len(b.got()) == 4 },
		10*time.Second,
		10*time.Millisecond,
	)
	stop()
	<-done
	require.Equal(
		t,
		[]string{"a", "b", "d", "c"},
		b.got(),
		"a full batch does not keep others waiting",
	)
}

// While the broker is away the events stay, also of a database that nobody has to look at any more.
func TestEventsWaitForTheBroker(t *testing.T) {
	pool := testkit.NewPostgres(t)
	b := &broker{err: errors.New("no broker")}
	write(t, pool, "a")
	first := true
	pools := func(context.Context) ([]*pgxpool.Pool, error) {
		if !first {
			return nil, nil
		}
		first = false
		return []*pgxpool.Pool{pool}, nil
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunSend(ctx, pools, b, time.Millisecond, 10)
	}()
	time.Sleep(200 * time.Millisecond)
	require.Empty(t, b.got())
	b.fail(nil)
	require.Eventually(
		t,
		func() bool { return len(b.got()) == 1 },
		10*time.Second,
		10*time.Millisecond,
	)
	stop()
	<-done
	require.LessOrEqual(t, b.calls, 3, "it does not ask a broker that is away all the time")
}
