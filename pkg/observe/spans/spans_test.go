package spans_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/observe/spans"
	"github.com/metap-org/metap/pkg/observe/spans/spanstest"
)

func TestWithoutAStoreThereAreNoSpans(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	flush, err := spans.Init(t.Context(), "shop")
	require.NoError(t, err)
	defer flush()

	ctx, span := spans.Enter(t.Context(), spans.Server, "GET /")
	require.Nil(t, span)
	require.Equal(t, t.Context(), ctx)
	require.False(t, spans.Inside(ctx))
	span.Name("other")
	span.Set(slog.String("a", "b"))
	span.For(ctx, "failed")
	span.End("failed")
	spans.Past(ctx, spans.Client, "select", time.Now())
	ctx, span = spans.Start(ctx, spans.Client, "call")
	require.Nil(t, span)
	require.Equal(t, t.Context(), ctx)
}

func TestSpansHaveTheIDsOfTheLog(t *testing.T) {
	sent := spanstest.Record(t, "shop")
	hop, ok := httpx.ParseTraceContext("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	require.True(t, ok)

	ctx, request := spans.Enter(httpx.WithTraceContext(t.Context(), hop), spans.Server, "GET /{id}")
	now, _ := httpx.CurrentTrace(ctx)
	require.Equal(t, hop, now, "the line of the request has its span")
	spans.Past(
		ctx,
		spans.Client,
		"select",
		time.Now().Add(-time.Second),
		slog.String("sql", "bad \xff text"),
	)
	inside, call := spans.Start(ctx, spans.Client, "call")
	outgoing, _ := httpx.CurrentTrace(inside)
	require.Equal(t, hop.TraceID, outgoing.TraceID)
	require.Equal(t, hop.SpanID, outgoing.ParentSpanID)
	require.Equal(t, hop.TraceID, spans.Recorded(inside))
	call.End("no answer")
	request.End("")

	all := sent()
	require.Len(t, all, 3)
	statement, sentCall, whole := all[0], all[1], all[2]
	require.Equal(t, "bad ? text", statement.Fields["sql"])
	require.Equal(t, hop.SpanID, statement.Parent)
	require.Equal(t, outgoing.SpanID, sentCall.ID)
	require.True(t, sentCall.Failed)
	require.Equal(t, "00f067aa0ba902b7", whole.Parent)
	require.Equal(t, hop.SpanID, whole.ID)
	require.Equal(t, "shop", whole.Service)
	require.False(t, whole.Failed)
}

func TestTheFirstHopKeepsTheTraceIDOfTheLog(t *testing.T) {
	sent := spanstest.Record(t, "shop")
	hop := httpx.TraceContextFromHeaders(http.Header{})
	_, first := spans.Enter(httpx.WithTraceContext(t.Context(), hop), spans.Server, "GET /")
	first.End("")
	ctx, job := spans.Enter(t.Context(), spans.Consumer, "job")
	own, ok := httpx.CurrentTrace(ctx)
	require.True(t, ok, "work without a trace gets one, for its log too")
	job.End("")

	all := sent()
	require.Equal(
		t,
		[]string{hop.TraceID, hop.SpanID, ""},
		[]string{all[0].Trace, all[0].ID, all[0].Parent},
	)
	require.Equal(t, own.TraceID, all[1].Trace)
}

func TestWhoeverSaysNoIsHeard(t *testing.T) {
	sent := spanstest.Record(t, "shop")
	hop, _ := httpx.ParseTraceContext("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00")
	ctx, request := spans.Enter(httpx.WithTraceContext(t.Context(), hop), spans.Server, "GET /")
	require.False(t, spans.Inside(ctx))
	require.Empty(t, spans.Recorded(ctx))
	ctx, call := spans.Start(ctx, spans.Client, "call")
	next, _ := httpx.CurrentTrace(ctx)
	require.False(t, next.Sampled, "the next program hears it too")
	require.Equal(t, hop.TraceID, next.TraceID)
	call.End("")
	request.End("failed")
	require.Empty(t, sent())
}

func TestWorkForSeveralIsInTheTraceOfEach(t *testing.T) {
	sent := spanstest.Record(t, "shop")
	_, together := spans.Enter(t.Context(), spans.Consumer, "job order")
	var asked []httpx.TraceContext
	for range 2 {
		hop := httpx.TraceContextFromHeaders(http.Header{})
		asked = append(asked, hop)
		together.For(httpx.WithTraceContext(t.Context(), hop), "", slog.Int("together", 2))
	}
	together.End("")

	all := sent()
	require.Len(t, all, 3)
	for i, hop := range asked {
		require.Equal(t, hop.TraceID, all[i].Trace)
		require.Equal(t, "job order", all[i].Name)
		require.Equal(t, []string{all[2].ID}, all[i].Links)
		require.Equal(t, int64(2), all[i].Fields["together"])
	}
}

func TestACallTellsTheOtherProgramItsSpan(t *testing.T) {
	sent := spanstest.Record(t, "shop")
	heard := ""
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		heard = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer other.Close()
	client := &http.Client{Transport: spans.Calls("other", nil)}
	call := func(ctx context.Context, ours bool) {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, other.URL, nil)
		require.NoError(t, err)
		if ours {
			httpx.AttachTraceContext(ctx, r)
		}
		answer, err := client.Do(r)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, answer.Body)
		require.NoError(t, answer.Body.Close())
	}

	call(t.Context(), true)
	require.Empty(t, heard, "no trace, no span")
	ctx, request := spans.Enter(t.Context(), spans.Server, "GET /")
	call(ctx, false)
	require.Empty(t, heard, "a stranger does not hear of it")
	call(ctx, true)
	request.End("")

	all := sent()
	require.Len(t, all, 3)
	require.Contains(t, heard, all[1].Trace+"-"+all[1].ID)
	require.True(t, all[1].Failed)
	require.Equal(t, "call other", all[1].Name)
	require.Equal(t, int64(502), all[1].Fields["http.response.status_code"])
}

// Statements of a request that was quick and went well are not worth sending.
func TestPartsAreOnlySentOfWorkThatFailedOrWasSlow(t *testing.T) {
	// Empty is the default.
	t.Setenv("TRACE_PARTS_MS", "")
	sent := spanstest.Record(t, "shop")
	long := time.Now().Add(-2 * time.Minute)
	for name, problem := range map[string]string{"quick": "", "failed": "500"} {
		ctx, span := spans.Enter(t.Context(), spans.Server, name)
		in, call := spans.Start(ctx, spans.Client, "call of "+name)
		spans.Past(in, spans.Client, "select of "+name, long)
		call.End("")
		span.End(problem)
		spans.Past(ctx, spans.Client, "late one of "+name, long)
	}
	ids, arrived := map[string]string{}, map[string]spanstest.Span{}
	for _, one := range sent() {
		ids[one.ID], arrived[one.Name] = one.Name, one
	}
	for _, name := range []string{"quick", "call of quick", "failed", "call of failed", "select of failed"} {
		if _, ok := arrived[name]; !ok {
			t.Errorf("%q did not arrive", name)
		}
	}
	if _, ok := arrived["select of quick"]; ok {
		t.Error("the statement of quick work arrived")
	}
	if parent := ids[arrived["select of failed"].Parent]; parent != "call of failed" {
		t.Errorf("the statement is part of %q", parent)
	}
}

func TestPartsOfLongWorkAreSentBeforeItEnds(t *testing.T) {
	t.Setenv("TRACE_PARTS_MS", "20")
	sent := spanstest.Record(t, "shop")
	ctx, _ := spans.Enter(t.Context(), spans.Server, "a job")
	spans.Past(ctx, spans.Client, "first", time.Now())
	time.Sleep(30 * time.Millisecond)
	spans.Past(ctx, spans.Client, "second", time.Now())
	if got := sent(); len(got) != 2 {
		t.Errorf("%d arrived, want both", len(got))
	}
}
