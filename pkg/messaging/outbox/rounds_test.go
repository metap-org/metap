package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// nowhere is a pool that nobody connects with.
func nowhere(t *testing.T, server, database string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://u@"+server+":1/"+database)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestAServerThatHangsKeepsNobodyElseWaiting(t *testing.T) {
	stuck, behind := nowhere(t, "bad", "one"), nowhere(t, "bad", "two")
	fine := nowhere(t, "good", "three")
	ctx, stop := context.WithCancel(t.Context())
	answers := make(chan struct{})
	visits := make(chan string)
	listed := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		Rounds(ctx, func(context.Context) ([]*pgxpool.Pool, error) {
			listed++
			if listed == 3 {
				// Nobody lists it again, but it was due once, while its server hung.
				return []*pgxpool.Pool{fine, behind}, nil
			}
			if listed > 3 {
				return []*pgxpool.Pool{fine}, nil
			}
			return []*pgxpool.Pool{stuck, fine}, nil
		}, time.Millisecond, func(ctx context.Context, pool *pgxpool.Pool) bool {
			if pool == stuck {
				select {
				case <-answers:
				case <-ctx.Done():
					return false
				}
			}
			select {
			case visits <- pool.Config().ConnConfig.Database:
			case <-ctx.Done():
			}
			return false
		})
	}()
	for range 20 {
		require.Equal(t, "three", <-visits)
	}
	close(answers)
	seen := map[string]bool{}
	for !seen["one"] || !seen["two"] {
		seen[<-visits] = true
	}
	stop()
	<-done
}

func TestWhoHasMoreComesAfterTheOthers(t *testing.T) {
	busy, other := nowhere(t, "db", "busy"), nowhere(t, "db", "other")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var (
		order []string
		under int
	)
	Rounds(ctx, func(context.Context) ([]*pgxpool.Pool, error) {
		return []*pgxpool.Pool{busy, other}, nil
	}, time.Hour, func(_ context.Context, pool *pgxpool.Pool) bool {
		under++ // The race detector would tell of two at once.
		order = append(order, pool.Config().ConnConfig.Database)
		if len(order) == 4 {
			stop()
		}
		under--
		return pool == busy
	})
	require.Equal(t, []string{"busy", "other", "busy", "busy"}, order)
	require.Zero(t, under)
}
