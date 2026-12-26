//go:build integration

package app

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
	"github.com/metap-org/metap/pkg/web/middleware"
)

func TestTheMetricsShowPoolsJobsAndOutboxes(t *testing.T) {
	ctx := context.Background()
	service, tenantDB := testkit.NewPostgres(t), testkit.NewPostgres(t)
	m := newServiceMetrics(service, tenancy.NewSingleDatabaseRouter(service, nil))
	tenants := []*pgxpool.Pool{tenantDB}
	m.tenants = func() []*pgxpool.Pool { return tenants }
	registry := middleware.NewMetricsRegistry()
	require.NoError(t, registry.Registry.Register(m))
	page := func() string {
		w := httptest.NewRecorder()
		registry.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		return w.Body.String()
	}
	require.NotContains(t, page(), "metap_outbox_waiting", "nothing was read yet")

	ask := func(kind string) {
		event, err := queue.Event(uuid.New(), kind, uuid.New(), nil)
		require.NoError(t, err)
		tx, err := tenantDB.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, events.Emit(ctx, tx, event))
		require.NoError(t, tx.Commit(ctx))
	}
	ask("render")
	_, err := queue.Move(ctx, tenantDB, service, 10)
	require.NoError(t, err)
	ask("render")
	_, err = service.Exec(
		ctx,
		`UPDATE meta_queue_jobs SET available_at = now() - interval '1 hour'`,
	)
	require.NoError(t, err)
	m.sample(ctx)
	m.jobEnded(queue.Job{Kind: "render"}, queue.OutcomeDone, time.Second)

	got := page()
	for _, line := range []string{
		`metap_db_pools_open{pool="tenant"} 1`,
		`metap_db_connections{pool="tenant",state="used"} 0`,
		`metap_jobs_open{kind="render",status="queued"} 1`,
		`metap_jobs_open{kind="render",status="running"} 0`,
		`metap_jobs_oldest_wait_seconds{kind="render"} 360`,
		`metap_jobs_total{kind="render",outcome="done"} 1`,
		`metap_job_age_seconds_count{kind="render"} 1`,
		`metap_outbox_waiting{kind="job"} 1`,
		`metap_outbox_waiting{kind="audit"} 0`,
		`metap_outbox_waiting{kind="event"} 0`,
	} {
		require.Contains(t, got, line)
	}

	// A counter keeps what a pool did that is closed by now.
	acquired := m.totals["tenant"].acquires
	require.Positive(t, acquired)
	tenants = nil
	require.Contains(t, page(), `metap_db_pools_open{pool="tenant"} 0`)
	require.Equal(t, acquired, m.totals["tenant"].acquires)
	require.Len(t, m.seen, 1)

	t.Setenv("OUTBOX_EVENTS_UNUSED", "true")
	m.sample(ctx)
	require.NotContains(t, page(), `metap_outbox_waiting{kind="event"}`)
}
