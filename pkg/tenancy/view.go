package tenancy

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrUnitSpoiled is returned by Commit when a part of the unit that ran under WithoutSavepoints was given up.
var ErrUnitSpoiled = errors.New("tenancy: a part of the unit of work failed, so none of it is kept")

type withoutSavepointsKey struct{}

// WithoutSavepoints lets what is called with ctx run directly on the transaction of a unit of work, and not each
// part behind a savepoint. That saves two statements for each record read or written.
//
// The price: a part that fails cannot be undone alone. Whoever goes on after a refused write gets ErrUnitSpoiled from
// Commit, and nothing is kept. So it is for units that return the first error. Without a unit it changes nothing.
func WithoutSavepoints(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutSavepointsKey{}, true)
}

func withoutSavepoints(ctx context.Context) bool {
	on, _ := ctx.Value(withoutSavepointsKey{}).(bool)
	return on
}

// View is Begin for somebody who only reads, and has to end with Commit or Rollback too. A tenant with a database of
// its own gets a connection without a transaction, which saves two statements. Each statement then sees what is
// committed when it starts, as it does in a transaction of Begin.
func (r *Router) View(ctx context.Context, tenantID uuid.UUID) (pgx.Tx, error) {
	if u := unitFrom(ctx); u != nil && u.tenant == tenantID {
		if withoutSavepoints(ctx) {
			return &joined{Tx: u.tx}, nil
		}
		return u.tx.Begin(ctx)
	}
	strategy, err := r.resolve(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	// The schema of a tenant is set for one transaction.
	if strategy.Kind == StrategySchema {
		return r.beginAs(ctx, strategy)
	}
	pool, err := r.dedicatedPool(ctx, strategy.DsnSecretRef)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &view{conn: conn}, nil
}

// joined is a part of a unit of work without a savepoint.
type joined struct {
	pgx.Tx
	// spoils is told when the part is given up. A part that only reads has none.
	spoils *Unit
	closed bool
}

func (j *joined) Commit(context.Context) error {
	if j.closed {
		return pgx.ErrTxClosed
	}
	j.closed = true
	return nil
}

func (j *joined) Rollback(context.Context) error {
	if j.closed {
		return pgx.ErrTxClosed
	}
	j.closed = true
	if j.spoils != nil {
		j.spoils.spoil()
	}
	return nil
}

// view is a connection that looks like a transaction.
type view struct {
	conn   *pgxpool.Conn
	closed bool
}

var _ pgx.Tx = (*view)(nil)

func (v *view) end() error {
	if v.closed {
		return pgx.ErrTxClosed
	}
	v.closed = true
	v.conn.Release()
	return nil
}

func (v *view) Commit(context.Context) error   { return v.end() }
func (v *view) Rollback(context.Context) error { return v.end() }

func (v *view) Begin(ctx context.Context) (pgx.Tx, error) {
	if v.closed {
		return nil, pgx.ErrTxClosed
	}
	return v.conn.Begin(ctx)
}

func (v *view) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if v.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return v.conn.Exec(ctx, sql, args...)
}

func (v *view) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if v.closed {
		return nil, pgx.ErrTxClosed
	}
	return v.conn.Query(ctx, sql, args...)
}

func (v *view) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if v.closed {
		return failedRow{pgx.ErrTxClosed}
	}
	return v.conn.QueryRow(ctx, sql, args...)
}

func (v *view) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return v.conn.SendBatch(ctx, batch)
}

func (v *view) CopyFrom(
	ctx context.Context, table pgx.Identifier, columns []string, from pgx.CopyFromSource,
) (int64, error) {
	if v.closed {
		return 0, pgx.ErrTxClosed
	}
	return v.conn.CopyFrom(ctx, table, columns, from)
}

func (v *view) Prepare(
	ctx context.Context,
	name, sql string,
) (*pgconn.StatementDescription, error) {
	if v.closed {
		return nil, pgx.ErrTxClosed
	}
	return v.conn.Conn().Prepare(ctx, name, sql)
}

// LargeObjects only work in a transaction, so each call on them fails here.
func (v *view) LargeObjects() pgx.LargeObjects { return pgx.LargeObjects{} }

func (v *view) Conn() *pgx.Conn {
	if v.closed {
		return nil
	}
	return v.conn.Conn()
}
