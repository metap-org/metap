package middleware

import (
	"context"
	"log/slog"
	"time"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// checkLimit is when something that does not answer counts as away.
const checkLimit = 5 * time.Second

// Watch asks what this process needs whether it answers, by name, every so often until ctx ends. The answers are
// metap_dependency_up on GET /metrics. A check must use what it asks as the service does: a server that hangs still
// takes connections. They run side by side, so one that hangs does not keep the others.
func (m *MetricsRegistry) Watch(
	ctx context.Context,
	every time.Duration,
	checks map[string]func(context.Context) error,
) {
	for name, check := range checks {
		go func() {
			up := m.reachable.WithLabelValues(name)
			before := true
			for {
				limited, cancel := context.WithTimeout(ctx, checkLimit)
				err := check(limited)
				cancel()
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					up.Set(1)
				} else {
					up.Set(0)
				}
				// Once for each time, and not for each question.
				if err != nil && before {
					slog.ErrorContext(
						ctx,
						"something that this service needs is away",
						"name",
						name,
						standard.LogError,
						err,
					)
				} else if err == nil && !before {
					slog.InfoContext(ctx, "something that was away is back", "name", name)
				}
				before = err == nil
				select {
				case <-ctx.Done():
					return
				case <-time.After(every):
				}
			}
		}()
	}
}
