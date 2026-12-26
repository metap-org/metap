//go:build integration

package queue_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/db"
	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/observe/spans/spanstest"
	"github.com/metap-org/metap/pkg/testkit"
)

func TestTheTraceOfARequestHasItsJob(t *testing.T) {
	sent := spanstest.Record(t, "worker")
	cfg := testkit.NewPostgres(t).Config().Copy()
	db.Trace(cfg, "tenant")
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	defer pool.Close()
	asked := map[string]httpx.TraceContext{}
	for _, kind := range []string{"one", "bad", "many", "many"} {
		trace := httpx.TraceContextFromHeaders(http.Header{})
		event, err := queue.Event(uuid.UUID{1}, kind, uuid.New(), picture{Name: kind})
		require.NoError(t, err)
		require.NoError(t, events.Emit(httpx.WithTraceContext(t.Context(), trace), pool, event))
		asked[trace.TraceID] = trace
	}
	_, err = queue.Move(t.Context(), pool, pool, 10)
	require.NoError(t, err)

	work := func(ctx context.Context) error {
		_, err := pool.Exec(ctx, "SELECT $1::text", "a value")
		return err
	}
	w := &queue.Worker{Pool: pool, Handlers: map[string]queue.Handler{
		"one": {Run: func(ctx context.Context, _ queue.Job) error { return work(ctx) }},
		"bad": {
			Run: func(context.Context, queue.Job) error { return queue.Permanent(errors.New("no")) },
		},
		"many": {
			Run:     func(ctx context.Context, _ queue.Job) error { return work(ctx) },
			RunMany: func(ctx context.Context, _ []queue.Job) error { return work(ctx) },
		},
	}}
	for range 3 {
		runOne(t, w, true)
	}

	jobs := map[string][]spanstest.Span{}
	values := map[string]spanstest.Span{}
	for _, span := range sent() {
		jobs[span.Name] = append(jobs[span.Name], span)
		if span.Fields["db.query.text"] == "SELECT $1::text" {
			values[span.Parent] = span
		}
		for _, field := range span.Fields {
			require.NotEqual(t, "a value", field)
		}
	}
	require.Len(t, jobs["job one"], 1)
	one := jobs["job one"][0]
	require.Equal(t, asked[one.Trace].SpanID, one.Parent, "under the request that asked")
	require.Equal(t, int64(1), one.Fields["attempt"])
	require.Contains(t, values, one.ID, "its statement is under it")
	require.False(t, one.Failed)
	require.Len(t, jobs["job bad"], 1)
	require.True(t, jobs["job bad"][0].Failed)

	require.Len(t, jobs["job many"], 3, "the work, and the same in the trace of each request")
	var together string
	of := map[string]bool{}
	for _, span := range jobs["job many"] {
		if _, ok := asked[span.Trace]; !ok {
			together = span.ID
			continue
		}
		of[span.Trace] = true
		require.Equal(t, asked[span.Trace].SpanID, span.Parent)
	}
	require.Len(t, of, 2)
	require.Contains(t, values, together)
	for _, span := range jobs["job many"] {
		if span.ID != together {
			require.Equal(t, []string{together}, span.Links)
		}
	}
}
