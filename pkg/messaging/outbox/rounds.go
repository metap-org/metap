package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// visitLimit is for one visit of Rounds. A server that is cut off may not even end the connection.
const visitLimit = time.Minute

// Server names the Postgres server, or the pooler in front of it, that a connection goes to.
func Server(c *pgx.ConnConfig) string { return fmt.Sprintf("%s:%d", c.Host, c.Port) }

// Rounds calls visit for each database that pools lists, every poll, until ctx ends. visit reports whether there
// is more to do, and then it is called again as soon as the others of this server had their turn.
//
// The databases of one server are visited one after the other, and the servers side by side: one that does
// not answer keeps nobody waiting but its own. So visit has to bear calls at the same time, for different databases.
func Rounds(
	ctx context.Context,
	pools func(context.Context) ([]*pgxpool.Pool, error),
	poll time.Duration,
	visit func(context.Context, *pgxpool.Pool) (more bool),
) {
	type ended struct {
		server string
		more   []*pgxpool.Pool
	}
	var (
		// waiting has the servers under way too, with what came up meanwhile.
		waiting = map[string][]*pgxpool.Pool{}
		busy    = map[string]bool{}
		ends    = make(chan ended)
		running sync.WaitGroup
	)
	defer running.Wait()
	add := func(server string, pool *pgxpool.Pool) {
		if !slices.Contains(waiting[server], pool) {
			waiting[server] = append(waiting[server], pool)
		}
	}
	start := func(server string) {
		due := waiting[server]
		if busy[server] || len(due) == 0 {
			return
		}
		delete(waiting, server)
		busy[server] = true
		running.Go(func() {
			end := ended{server: server}
			for _, pool := range due {
				if ctx.Err() != nil {
					return
				}
				limited, cancel := context.WithTimeout(ctx, visitLimit)
				if visit(limited, pool) {
					end.more = append(end.more, pool)
				}
				cancel()
			}
			select {
			case ends <- end:
			case <-ctx.Done():
			}
		})
	}
	for ctx.Err() == nil {
		list, err := pools(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "listing the databases with an outbox", standard.LogError, err)
		}
		for _, pool := range list {
			server := Server(pool.Config().ConnConfig)
			add(server, pool)
		}
		for server := range waiting {
			start(server)
		}
		next := time.After(poll)
		for wait := true; wait; {
			select {
			case <-ctx.Done():
				return
			case <-next:
				wait = false
			case end := <-ends:
				delete(busy, end.server)
				for _, pool := range end.more {
					add(end.server, pool)
				}
				start(end.server)
			}
		}
	}
}
