package authctx

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// relayChannel is the Postgres notification channel that carries rolestore.Change between processes.
const relayChannel = "metap_permission_changes"

const (
	// tellAgainAfter: rolestore tells of a change when it is written, which can be before its
	// transaction commits. A cache that read again in that gap holds the old value, so every change is
	// told a second time.
	tellAgainAfter = time.Second
	// relayWaits is how many changes may wait to be sent.
	relayWaits = 1024
	// relayPing is how often the listener asks whether its connection still lives, and how long the
	// teller holds one that it does not use.
	relayPing = 30 * time.Second
)

// Relay carries changes of roles and policies between processes, so that a right that was taken away
// in one ends in all of them within about a second, not after the time to live of their caches. The
// processes share only a database to LISTEN and NOTIFY in, which can be any that all of them reach
// directly: a PgBouncer in transaction mode does not pass LISTEN on.
//
// It only makes caches shorter-lived. A change that does not arrive applies after the time to live,
// as without a relay, and everything held is dropped after each (re)connect, as changes were missed.
type Relay struct {
	URL      string
	Roles    *RolesCache
	Policies permission.PolicyStore

	again, ping time.Duration // for tests
}

// Run tells and listens until ctx ends.
func (r *Relay) Run(ctx context.Context) {
	if r.again == 0 {
		r.again = tellAgainAfter
	}
	if r.ping == 0 {
		r.ping = relayPing
	}
	tell := make(chan rolestore.Change, relayWaits)
	add := func(c rolestore.Change) {
		select {
		case tell <- c:
		default:
			slog.Warn(
				"too many permission changes wait to be told to other processes; one applies there after the TTL",
				"tenant",
				c.Tenant,
			)
		}
	}
	defer rolestore.Subscribe(func(c rolestore.Change) {
		add(c)
		time.AfterFunc(r.again, func() { add(c) })
	})()

	go r.tell(ctx, tell)
	r.keep(
		ctx,
		"listening to permission changes",
		func(conn *pgx.Conn) error { return r.listen(ctx, conn) },
	)
}

// keep runs work with a connection until it ends without an error, and with a new one a second after it
// failed.
func (r *Relay) keep(ctx context.Context, what string, work func(*pgx.Conn) error) {
	for ctx.Err() == nil {
		conn, err := pgx.Connect(ctx, r.URL)
		if err == nil {
			err = work(conn)
			closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_ = conn.Close(closing)
			cancel()
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		slog.Warn(what+" failed, trying again", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// tell sends each change. Most processes never change a role, so it holds a connection only for a while
// after one.
func (r *Relay) tell(ctx context.Context, changes <-chan rolestore.Change) {
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-changes:
			r.keep(ctx, "telling permission changes", func(conn *pgx.Conn) error {
				for {
					if err := notifyOthers(ctx, conn, c); err != nil {
						return err // and tells c again with the next connection
					}
					select {
					case <-ctx.Done():
						return nil
					case <-time.After(r.ping):
						return nil
					case c = <-changes:
					}
				}
			})
		}
	}
}

func notifyOthers(ctx context.Context, conn *pgx.Conn, c rolestore.Change) error {
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = conn.Exec(soon, "SELECT pg_notify($1, $2)", relayChannel, string(body))
	return err
}

func (r *Relay) listen(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, "LISTEN "+relayChannel); err != nil {
		return err
	}
	forgetAll(r.Roles, r.Policies)
	for {
		wait, cancel := context.WithTimeout(ctx, r.ping)
		n, err := conn.WaitForNotification(wait)
		cancel()
		switch {
		case err == nil:
			var c rolestore.Change
			if err := json.Unmarshal([]byte(n.Payload), &c); err != nil {
				slog.Warn(
					"a permission change of another process cannot be read; dropping all that is held",
					"error",
					err,
				)
				forgetAll(r.Roles, r.Policies)
				continue
			}
			forget(r.Roles, r.Policies, c)
		case ctx.Err() != nil:
			return ctx.Err()
		case wait.Err() != nil && !conn.IsClosed():
			if err := ping(ctx, conn); err != nil {
				return err
			}
		default:
			return err
		}
	}
}

func ping(ctx context.Context, conn *pgx.Conn) error {
	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Ping(soon)
}
