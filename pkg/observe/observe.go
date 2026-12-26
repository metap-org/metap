// Package observe gives a program that pkg/app does not run, such as a small one without a database, what a service on
// pkg/app has: the same measures, request ids and lines in the log, and the same way to stop.
package observe

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/kit/shutdown"
	"github.com/metap-org/metap/pkg/observe/spans"
	"github.com/metap-org/metap/pkg/web/middleware"
)

// every is the pause between two questions whether what the program needs answers.
const every = 15 * time.Second

// Counts shows one counter, with a value of label for each of what counts has. The program only adds to the numbers.
func Counts(
	on *middleware.MetricsRegistry,
	name, help, label string,
	counts map[string]*atomic.Int64,
) {
	for value, count := range counts {
		on.Registry.MustRegister(prometheus.NewCounterFunc(
			prometheus.CounterOpts{
				Name:        name,
				Help:        help,
				ConstLabels: prometheus.Labels{label: value},
			},
			func() float64 { return float64(count.Load()) },
		))
	}
}

// Around adds GET /metrics to mux, measures each of its routes, writes a line for each request (httpx.Trace) and gives it
// an id, which is also in the answer. The line has the route and not the path, as a path may have a secret in it. A panic becomes an error of that request. More than atOnce requests at a time get
// a 503 at once (httpx.AtOnce, 0 = no limit).
func Around(mux *http.ServeMux, on *middleware.MetricsRegistry, atOnce int) http.Handler {
	mux.Handle("GET /metrics", on.Handler())
	routes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		if pattern == "" {
			pattern = middleware.UnmatchedRoute
		}
		logs.With(r.Context(), slog.String("path", pattern))
		mux.ServeHTTP(w, r)
	})
	handler := httpx.AtOnce(atOnce)(httpx.Recover(routes))
	return httpx.GenerateRequestIDs(httpx.Trace(on.Middleware(httpx.RequestContext(handler))))
}

// Program is what Serve runs.
type Program struct {
	// Name is what its spans say, unless OTEL_SERVICE_NAME does. See package spans.
	Name    string
	Addr    string
	Handler http.Handler
	Metrics *middleware.MetricsRegistry
	// Checks ask what the program needs whether it answers, by name: metap_dependency_up on GET /metrics.
	Checks map[string]func(context.Context) error
	// Stopping, if set, becomes true when the program was told to stop, for its GET /ready. It still answers for
	// SHUTDOWN_DELAY_SECONDS (default 0) after that, so that whoever spreads the requests can send them to others.
	Stopping *atomic.Bool
}

// Init sets up the log. Call it first, so that also the errors of the start have the form of the others.
func Init() { logs.Init() }

// Serve runs p until ctx ends, or the process is told to stop. With INTERNAL_PORT, /metrics, /health and /ready are only on
// that port (httpx.ServeApart).
func Serve(ctx context.Context, p Program) error {
	flush, err := spans.Init(ctx, p.Name)
	if err != nil {
		return err
	}
	defer flush()
	delay := env.Seconds("SHUTDOWN_DELAY_SECONDS", 0)
	told, stop := shutdown.Context(ctx)
	defer stop()
	serving, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	context.AfterFunc(told, func() {
		if p.Stopping != nil {
			p.Stopping.Store(true)
		}
		time.AfterFunc(delay, end)
	})
	p.Metrics.Watch(serving, every, p.Checks)
	return httpx.ServeApart(
		serving,
		httpx.NewServer(p.Addr, p.Handler),
		env.Int("INTERNAL_PORT", 0),
		httpx.DefaultShutdownTimeout,
	)
}
