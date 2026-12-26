// GET /metrics — Prometheus text exposition.
// Public (no auth), same convention as /health.
package middleware

import (
	"cmp"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/observe/spans"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// MetricsRegistry bundles a Prometheus registry with the HTTP request metrics Middleware records
// into it.
type MetricsRegistry struct {
	Registry      *prometheus.Registry
	requestsTotal *prometheus.CounterVec
	duration      *prometheus.HistogramVec
	inFlight      prometheus.Gauge
	reachable     *prometheus.GaugeVec
	calls         *prometheus.HistogramVec
	// slow is from when on a measure of a request names its trace.
	slow time.Duration
}

// defaultSlow is what TRACE_SLOW_MS is without a setting. The store of traces should keep the ones that took this long:
// a measure names only traces that a person then finds.
const defaultSlow = 500 * time.Millisecond

// UnmatchedRoute is the route label of a request that matched no route (404, 405).
const UnmatchedRoute = "unmatched"

// NewMetricsRegistry builds a registry with the process/Go runtime collectors plus this
// package's own per-route HTTP metrics already registered.
func NewMetricsRegistry() *MetricsRegistry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	reg.MustRegister(collectors.NewGoCollector())

	m := &MetricsRegistry{
		Registry: reg,
		slow:     env.Millis("TRACE_SLOW_MS", defaultSlow),
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total HTTP requests handled.",
		}, []string{"method", "route", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "http_request_duration_seconds",
			Help: "HTTP request latency in seconds.",
		}, []string{"method", "route", "status"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "http_requests_in_flight",
			Help: "HTTP requests currently being handled.",
		}),
		reachable: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "metap_dependency_up",
			Help: "1 while something that this process needs answers it, such as its database.",
		}, []string{"name"}),
		calls: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "metap_call_duration_seconds",
			Help: "Calls to other services until their answer began, by its status. \"none\" is no answer.",
		}, []string{"to", "status"}),
	}
	reg.MustRegister(m.requestsTotal, m.duration, m.inFlight, m.reachable, m.calls, buildInfo())
	return m
}

// Middleware records request count/duration per (method, matched route pattern, status) plus a
// single in-flight gauge. Must sit inside the router (router.Router.Use) — reads
// router.Pattern(r) back off the request once next.ServeHTTP returns, the pattern the router stored
// in a holder shared by every copy of the request. A service with a plain http.ServeMux puts it right around that
// one, whose pattern counts then. Falls back to UnmatchedRoute (never empty,
// never the raw path) when nothing matched.
func (m *MetricsRegistry) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r, span, found := traced(r)
		sw := &statusCapturingWriter{
			ResponseWriter: w,
			status:         http.StatusOK,
		}

		if span != nil {
			sw.end = ending(r, span, found)
		}

		m.inFlight.Inc()
		defer m.inFlight.Dec()

		next.ServeHTTP(sw, r)

		// A request no route matched is labelled with one fixed value: the raw path is attacker
		// chosen, and /metrics is public, so a path label would let anyone mint series without bound.
		route := routeOf(r)
		status := strconv.Itoa(sw.status)
		m.requestsTotal.WithLabelValues(r.Method, route, status).Inc()
		took := time.Since(start)
		observed := m.duration.WithLabelValues(r.Method, route, status)
		if span == nil {
			observed.Observe(took.Seconds())
			return
		}
		id := spans.Recorded(r.Context())
		sw.end(sw.status)
		if id != "" && (took >= m.slow || sw.status >= http.StatusInternalServerError) {
			observed.(prometheus.ExemplarObserver).
				ObserveWithExemplar(took.Seconds(), prometheus.Labels{standard.LogTraceID: id})
			return
		}
		observed.Observe(took.Seconds())
	})
}

// Handler is the GET /metrics exposition endpoint. While spans are sent, whoever asks for OpenMetrics gets that format,
// as only it has the ids of traces (exemplars).
func (m *MetricsRegistry) Handler() http.Handler {
	plain := promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
	open := promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{EnableOpenMetrics: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if spans.On() {
			open.ServeHTTP(w, r)
			return
		}
		plain.ServeHTTP(w, r)
	})
}

// traced begins the span of a request. The questions of a cluster have none, as they come all the time and tell nothing.
func traced(r *http.Request) (*http.Request, *spans.Span, func() []slog.Attr) {
	switch r.URL.Path {
	case "/health", "/ready", "/metrics":
		return r, nil, nil
	}
	ctx, span := spans.Enter(
		r.Context(),
		spans.Server,
		r.Method,
		slog.String("http.request.method", r.Method),
	)
	if span == nil {
		return r, nil, nil
	}
	// Such as the tenant, which only the sign-in knows.
	ctx, found := logs.Collect(ctx)
	return r.WithContext(ctx), span, found
}

// ending says once what became of a request.
func ending(r *http.Request, span *spans.Span, found func() []slog.Attr) func(status int) {
	ended := false
	return func(status int) {
		if ended {
			return
		}
		ended = true
		problem := ""
		if status >= http.StatusInternalServerError {
			problem = http.StatusText(status)
		}
		span.Name(nameOf(r.Method, routeOf(r)))
		span.Set(append(slices.Clone(found()), slog.Int("http.response.status_code", status))...)
		span.End(problem)
	}
}

func routeOf(r *http.Request) string {
	if pattern := router.Pattern(r); pattern != "" {
		return pattern
	}
	return cmp.Or(r.Pattern, UnmatchedRoute)
}

// nameOf is the name of a span. The pattern of a plain ServeMux can have the method already.
func nameOf(method, route string) string {
	if strings.HasPrefix(route, method+" ") {
		return route
	}
	return method + " " + route
}

// statusCapturingWriter records the status code written so the metrics middleware can label the
// request after the handler returns.
type statusCapturingWriter struct {
	http.ResponseWriter
	status int
	// end, if set, ends the span of the request.
	end func(status int)
}

func (w *statusCapturingWriter) WriteHeader(status int) {
	w.status = status
	// A page may listen for hours, and that is not slow.
	if w.end != nil &&
		strings.HasPrefix(w.Header().Get(standard.HeaderContentType), "text/event-stream") {
		w.end(status)
	}
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap is for http.ResponseController, and lets httpx find the request behind the writer.
func (w *statusCapturingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
