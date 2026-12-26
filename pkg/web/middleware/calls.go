package middleware

import (
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/observe/spans"
)

// Calls measures the requests that a client with it sends to service, in metap_call_duration_seconds. next is nil for
// http.DefaultTransport.
func (m *MetricsRegistry) Calls(service string, next http.RoundTripper) http.RoundTripper {
	return calls{
		on:      m,
		service: service,
		next:    spans.Calls(service, next),
	}
}

type calls struct {
	on      *MetricsRegistry
	service string
	next    http.RoundTripper
}

func (c calls) RoundTrip(r *http.Request) (*http.Response, error) {
	started := time.Now()
	answer, err := c.next.RoundTrip(r)
	status := "none"
	if err == nil {
		status = strconv.Itoa(answer.StatusCode)
	}
	c.on.Called(c.service, status, time.Since(started))
	return answer, err
}

// Called is Calls for a call over another protocol, such as gRPC. status must be one of few.
func (m *MetricsRegistry) Called(service, status string, took time.Duration) {
	m.calls.WithLabelValues(service, status).Observe(took.Seconds())
}

// buildInfo is metap_build_info: which version runs. SERVICE_VERSION names it, else the version control does if it was there
// at the build.
func buildInfo() prometheus.Collector {
	version, metap, language := env.String("SERVICE_VERSION", ""), "", ""
	if info, ok := debug.ReadBuildInfo(); ok {
		language = info.GoVersion
		for _, module := range info.Deps {
			if module.Path == "github.com/metap-org/metap" {
				metap = module.Version
			}
		}
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && version == "" {
				version = setting.Value
			}
		}
	}
	return prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "metap_build_info",
		Help:        "1, with the versions of this process.",
		ConstLabels: prometheus.Labels{"version": version, "metap": metap, "go": language},
	}, func() float64 { return 1 })
}
