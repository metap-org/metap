// Package spanstest shows a test the spans that a store would get.
package spanstest

import (
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	otlp "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/metap-org/metap/pkg/observe/spans"
)

// Span is one that arrived.
type Span struct {
	Name, Trace, ID, Parent string
	Service                 string
	Failed                  bool
	Kind                    otlp.Span_SpanKind
	// Links are the ids of the spans that it points to.
	Links  []string
	Fields map[string]any
}

// Record sends the spans of this process to the test. sent stops that, and returns those that arrived, by the time they
// ended. Those of quick work arrive too, unless the test sets TRACE_PARTS_MS.
func Record(t testing.TB, service string) (sent func() []Span) {
	t.Helper()
	var (
		mu  sync.Mutex
		all []Span
	)
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var got collector.ExportTraceServiceRequest
		if err == nil {
			err = proto.Unmarshal(body, &got)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, of := range got.GetResourceSpans() {
			name := ""
			for _, about := range of.GetResource().GetAttributes() {
				if about.GetKey() == "service.name" {
					name = about.GetValue().GetStringValue()
				}
			}
			for _, some := range of.GetScopeSpans() {
				for _, one := range some.GetSpans() {
					all = append(all, read(one, name))
				}
			}
		}
	}))
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", store.URL)
	if _, set := os.LookupEnv("TRACE_PARTS_MS"); !set {
		t.Setenv("TRACE_PARTS_MS", "0")
	}
	flush, err := spans.Init(t.Context(), service)
	if err != nil {
		t.Fatal(err)
	}
	end := sync.OnceFunc(func() {
		flush()
		store.Close()
	})
	t.Cleanup(end)
	return func() []Span {
		end()
		mu.Lock()
		defer mu.Unlock()
		return all
	}
}

func read(one *otlp.Span, service string) Span {
	out := Span{
		Name: one.GetName(), Service: service, Kind: one.GetKind(),
		Trace: hex.EncodeToString(one.GetTraceId()), ID: hex.EncodeToString(one.GetSpanId()),
		Parent: hex.EncodeToString(one.GetParentSpanId()),
		Failed: one.GetStatus().GetCode() == otlp.Status_STATUS_CODE_ERROR,
		Fields: map[string]any{},
	}
	for _, link := range one.GetLinks() {
		out.Links = append(out.Links, hex.EncodeToString(link.GetSpanId()))
	}
	for _, field := range one.GetAttributes() {
		if number, ok := field.GetValue().GetValue().(*common.AnyValue_IntValue); ok {
			out.Fields[field.GetKey()] = number.IntValue
			continue
		}
		out.Fields[field.GetKey()] = field.GetValue().GetStringValue()
	}
	return out
}
