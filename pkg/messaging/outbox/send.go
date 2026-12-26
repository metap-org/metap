package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/observe/spans"
)

// Message is an event of the outbox on its way to a broker.
type Message struct {
	// ID is the same each time the event is sent, so a reader can tell that it had it already.
	ID            uuid.UUID
	Topic         string
	AggregateType string
	AggregateID   uuid.UUID
	Payload       json.RawMessage
	CreatedAt     time.Time
}

// Sender gives events to a broker. It is much less than eventbus.EventBus, so that a broker with other ideas of
// delivery can be behind it, and only the product that has one needs its library.
type Sender interface {
	// Send returns nil when the broker keeps all messages, or when the sender wants none of them. After an error
	// all of them come again, so a reader can get a message twice.
	//
	// The messages are of one database, oldest first, and nobody else sends events of this database meanwhile. Two
	// transactions on the same record can still come in the wrong order, as an event has the time at which its
	// transaction began: the version in the payload tells.
	//
	// Calls come at the same time when the databases are on several servers.
	Send(ctx context.Context, messages []Message) error
}

const (
	sendTimeout = 15 * time.Second
	// sendPause and maxSendPause are how long nobody sends after the broker failed.
	sendPause    = time.Second
	maxSendPause = 30 * time.Second
	// sendLock is held by the one that sends the events of a database.
	sendLock = `SELECT pg_try_advisory_xact_lock(hashtext('metap.outbox.send'))`
)

var errBroker = errors.New("the broker did not take events")

// Send gives up to batch waiting events of pool's outbox to sender, marks them, and reports how many. 0 also means
// that another process sends the events of this database right now.
func Send(ctx context.Context, pool *pgxpool.Pool, sender Sender, batch int) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	sent := 0
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var mine bool
		if err := tx.QueryRow(ctx, sendLock).Scan(&mine); err != nil || !mine {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT id, topic, aggregate_type, aggregate_id, payload, created_at FROM meta_outbox_events
			WHERE published_at IS NULL AND topic <> ALL($2) ORDER BY created_at, id LIMIT $1`,
			batch, ownTopics())
		if err != nil {
			return err
		}
		waiting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Message])
		if err != nil || len(waiting) == 0 {
			return err
		}
		if err := give(ctx, sender, waiting); err != nil {
			return fmt.Errorf("%w: %w", errBroker, err)
		}
		ids := make([]uuid.UUID, len(waiting))
		for i, m := range waiting {
			ids[i] = m.ID
		}
		sent = len(ids)
		return MarkDone(ctx, tx, ids)
	})
	if err != nil {
		return 0, err
	}
	return sent, nil
}

// give sends events, in a trace of their own: they are of many requests.
func give(ctx context.Context, sender Sender, waiting []Message) error {
	ctx, span := spans.Enter(ctx, spans.Producer, "send events",
		slog.Int("events", len(waiting)),
		slog.Int64("waited_ms", time.Since(waiting[0].CreatedAt).Milliseconds()),
	)
	err := sender.Send(ctx, waiting)
	problem := ""
	if err != nil {
		problem = errBroker.Error()
	}
	span.End(problem)
	return err
}

// ownTopics are of rows that the service takes itself.
func ownTopics() []string { return []string{AuditTopic, JobTopic} }

// HasUnsent reports whether events wait in the outbox behind db.
func HasUnsent(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
},
) (bool, error) {
	var waiting bool
	err := db.QueryRow(
		ctx,
		`SELECT EXISTS (SELECT 1 FROM meta_outbox_events WHERE published_at IS NULL AND topic <> ALL($1))`,
		ownTopics(),
	).Scan(&waiting)
	return waiting, err
}

// RunSend sends the events of every database that pools returns, until ctx ends. A database whose batch was full
// is asked again soon. After the broker failed nobody is asked for a while, as it is the same for all.
func RunSend(
	ctx context.Context,
	pools func(context.Context) ([]*pgxpool.Pool, error),
	sender Sender,
	poll time.Duration,
	batch int,
) {
	var broker brokerPause
	Rounds(ctx, pools, poll, func(ctx context.Context, pool *pgxpool.Pool) bool {
		if !broker.wait(ctx) {
			return true
		}
		sent, err := Send(ctx, pool, sender, batch)
		if ctx.Err() != nil {
			return true
		}
		if errors.Is(err, errBroker) {
			slog.ErrorContext(ctx, "events wait in the outbox", standard.LogError, err)
			broker.failed()
			return true
		}
		if err != nil {
			slog.ErrorContext(
				ctx,
				"reading events",
				"database",
				pool.Config().ConnConfig.Database,
				standard.LogError,
				err,
			)
		}
		if sent > 0 {
			broker.worked()
		}
		Looked(pool, sent, err)
		return err == nil && sent >= batch
	})
}

// brokerPause keeps everybody from a broker that failed, longer each time.
type brokerPause struct {
	mu    sync.Mutex
	pause time.Duration
	until time.Time
}

// wait reports false when ctx ended first.
func (b *brokerPause) wait(ctx context.Context) bool {
	for {
		b.mu.Lock()
		left := time.Until(b.until)
		b.mu.Unlock()
		if left <= 0 {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(left):
		}
	}
}

func (b *brokerPause) failed() {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Not twice for those who asked at the same time.
	if time.Now().Before(b.until) {
		return
	}
	b.pause = min(max(2*b.pause, sendPause), maxSendPause)
	b.until = time.Now().Add(b.pause)
}

func (b *brokerPause) worked() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pause, b.until = 0, time.Time{}
}
