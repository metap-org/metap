// Package allowance counts the messages to people that a service sends, against limits that hold for all its copies, and
// remembers which were sent. Packages sms and outmail use it, each with a table of its own in the service's database.
package allowance

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Which limit is reached. All are ErrLimit too.
var (
	ErrLimit    = errors.New("too many messages")
	ErrReceiver = fmt.Errorf("%w for this receiver in an hour", ErrLimit)
	ErrTenant   = fmt.Errorf("%w of this tenant in a day", ErrLimit)
	ErrDay      = fmt.Errorf("%w of this service in a day", ErrLimit)
)

// Limits are how many one receiver gets in an hour, and how many one tenant and the whole service send in 24 hours.
type Limits struct{ PerReceiver, PerTenant, PerDay int }

// Book is a table such as meta_sms (migration 0111). Its rows go after 24 hours, with the next message.
type Book struct {
	Pool *pgxpool.Pool
	// Table goes into the SQL as it is, so it must be a constant of the program.
	Table  string
	Limits Limits
}

// Claim counts a message to receiver, or says that the same key of the tenant was sent within 24 hours. Every try counts,
// also one that fails later, unless Undo takes it back. An empty key is never the same.
func (b Book) Claim(
	ctx context.Context,
	tenant uuid.UUID,
	receiver, name string,
) (id uuid.UUID, sent bool, err error) {
	var key *string
	if name != "" {
		key = &name
	}
	err = pgx.BeginFunc(ctx, b.Pool, func(tx pgx.Tx) error {
		// One lock for all, as two at a time would both see the last free place.
		if _, err := tx.Exec(
			ctx,
			`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
			b.Table,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			ctx,
			`DELETE FROM `+b.Table+` WHERE asked_at < now() - interval '1 day'`,
		); err != nil {
			return err
		}
		var ofReceiver, ofTenant, all int
		if err := tx.QueryRow(
			ctx,
			`SELECT coalesce(sum(attempts) FILTER (WHERE sent_to = $2 AND asked_at > now() - interval '1 hour'), 0),
				coalesce(sum(attempts) FILTER (WHERE tenant_id = $1), 0), coalesce(sum(attempts), 0),
				coalesce(bool_or(sent) FILTER (WHERE tenant_id = $1 AND key = $3), false)
			FROM `+b.Table,
			tenant,
			receiver,
			key,
		).Scan(&ofReceiver, &ofTenant, &all, &sent); err != nil || sent {
			return err
		}
		switch {
		case ofReceiver >= b.Limits.PerReceiver:
			return ErrReceiver
		case ofTenant >= b.Limits.PerTenant:
			return ErrTenant
		case all >= b.Limits.PerDay:
			return ErrDay
		}
		return tx.QueryRow(
			ctx,
			`INSERT INTO `+b.Table+` AS t (tenant_id, sent_to, key) VALUES ($1, $2, $3)
			ON CONFLICT (tenant_id, key) DO UPDATE
				SET attempts = t.attempts + 1, sent_to = excluded.sent_to, asked_at = now()
			RETURNING id`,
			tenant, receiver, key,
		).Scan(&id)
	})
	return id, sent, err
}

// Sent notes that the message of a claim is out. Whoever waited for it may be gone, so the end of ctx does not matter.
func (b Book) Sent(ctx context.Context, id uuid.UUID) error {
	_, err := b.Pool.Exec(
		context.WithoutCancel(ctx),
		`UPDATE `+b.Table+` SET sent = true WHERE id = $1`,
		id,
	)
	return err
}

// Undo takes back the count of a claim whose message never left. A job that waits for a server that is away would else use
// up the limits. Whoever waited for it may be gone, so the end of ctx does not matter.
func (b Book) Undo(ctx context.Context, id uuid.UUID) error {
	_, err := b.Pool.Exec(
		context.WithoutCancel(ctx),
		`UPDATE `+b.Table+` SET attempts = attempts - 1 WHERE id = $1`,
		id,
	)
	return err
}

// Away says that no connection to the server was made, so the message never left. It is a net.Error, by which
// queue.WaitIfAway knows it. It has the text of what happened and not the error, as a time limit in there would look like
// one of the job.
type Away struct{ why string }

// AwayFrom is the Away in err, or false when the server may have got something.
func AwayFrom(err error) (Away, bool) {
	dial, ok := errors.AsType[*net.OpError](err)
	if !ok || dial.Op != "dial" {
		return Away{}, false
	}
	return Away{dial.Error()}, true
}

func (e Away) Error() string { return e.why }

// Timeout is for net.Error.
func (Away) Timeout() bool { return false }

// Temporary is for net.Error.
func (Away) Temporary() bool { return true }
