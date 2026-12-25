// GET /metrics — Prometheus text exposition.
// Public (no auth), same convention as /health.
package middleware

import (
	"net/http"
	"strconv"
	"time"

	"github.com/metap-org/metap/pkg/kit/httpx/router"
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
}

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
		}, []string{"service", "status"}),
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
		sw := &statusCapturingWriter{
			ResponseWriter: w,
			status:         http.StatusOK,
		}

		m.inFlight.Inc()
		defer m.inFlight.Dec()

		next.ServeHTTP(sw, r)

		// A request no route matched is labelled with one fixed value: the raw path is attacker
		// chosen, and /metrics is public, so a path label would let anyone mint series without bound.
		route := UnmatchedRoute
		if pattern := router.Pattern(r); pattern != "" {
			route = pattern
		} else if r.Pattern != "" {
			route = r.Pattern
		}
		status := strconv.Itoa(sw.status)
		m.requestsTotal.WithLabelValues(r.Method, route, status).Inc()
		m.duration.WithLabelValues(r.Method, route, status).Observe(time.Since(start).Seconds())
	})
}

// Handler is the GET /metrics exposition endpoint.
func (m *MetricsRegistry) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

// statusCapturingWriter records the status code written so the metrics middleware can label the
// request after the handler returns.
type statusCapturingWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCapturingWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap is for http.ResponseController, and lets httpx find the request behind the writer.
func (w *statusCapturingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
