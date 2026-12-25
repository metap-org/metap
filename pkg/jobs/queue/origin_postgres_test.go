//go:build integration

package queue_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/testkit"
)

// linesOf are the lines that work writes, by message.
func linesOf(t *testing.T, work func()) map[string][]map[string]any {
	t.Helper()
	t.Setenv("LOG_FORMAT", "json")
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(logs.New(&out))
	defer slog.SetDefault(before)
	work()
	found := map[string][]map[string]any{}
	for line := range strings.Lines(out.String()) {
		var one map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &one))
		message, _ := one["msg"].(string)
		found[message] = append(found[message], one)
	}
	return found
}

func TestAJobKeepsTheIDsOfTheRequestThatAsked(t *testing.T) {
	db, tenant := testkit.NewPostgres(t), uuid.New()
	trace := httpx.TraceContextFromHeaders(http.Header{})
	about := uuid.New()
	for _, id := range []string{"request-1", "request-2", "request-3"} {
		ctx := httpx.WithRequestIDs(t.Context(), httpx.RequestIDs{RequestID: id})
		ctx = httpx.WithTraceContext(ctx, trace)
		kind := "many"
		if id == "request-1" {
			kind = "one"
		}
		event, err := queue.Event(tenant, kind, about, picture{Name: id})
		require.NoError(t, err)
		require.NoError(t, events.Emit(ctx, db, event))
	}
	_, err := queue.Move(t.Context(), db, db, 10)
	require.NoError(t, err)

	w := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{
		"one": {Run: func(ctx context.Context, _ queue.Job) error {
			ids, _ := httpx.CurrentRequestIDs(ctx)
			require.Equal(t, "request-1", ids.RequestID)
			hop, ok := httpx.CurrentTrace(ctx)
			require.True(t, ok)
			require.Equal(t, trace.TraceID, hop.TraceID)
			require.Equal(t, trace.SpanID, hop.ParentSpanID)
			slog.InfoContext(ctx, "at work")
			return nil
		}},
		"many": {
			Run:     func(context.Context, queue.Job) error { return nil },
			RunMany: func(context.Context, []queue.Job) error { return nil },
		},
	}}
	lines := linesOf(t, func() {
		runOne(t, w, true)
		runOne(t, w, true)
		runOne(t, w, false)
	})

	require.Len(t, lines["at work"], 1)
	at := lines["at work"][0]
	require.Equal(t, "request-1", at["request_id"])
	require.Equal(t, trace.TraceID, at["trace_id"])
	require.Equal(t, tenant.String(), at["tenant_id"])
	require.Equal(t, "one", at["kind"])
	require.Equal(t, about.String(), at["about"])
	require.NotEmpty(t, at["job"])
	asked := []any{}
	for _, line := range lines["job done"] {
		asked = append(asked, line["request_id"])
	}
	require.ElementsMatch(t, []any{"request-1", "request-2", "request-3"}, asked,
		"also jobs that run together have a line each")
}

func TestAJobWithoutARequestIsItsOwn(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	w := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{
		"render": {Run: func(ctx context.Context, job queue.Job) error {
			ids, _ := httpx.CurrentRequestIDs(ctx)
			require.Equal(t, job.ID.String(), ids.RequestID)
			return nil
		}},
	}}
	runOne(t, w, true)
}
