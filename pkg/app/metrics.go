package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/outbox"
	"github.com/metap-org/metap/pkg/tenancy"
)

// outboxSampleMax bounds the rows one look at an outbox counts. A larger backlog shows as this number.
const outboxSampleMax = 10_000

// serviceMetrics adds the connection pools, the job queue and the outboxes to GET /metrics. No label
// names a tenant: /metrics is public, and there can be thousands.
//
// The pools cost no query. The queue and the outboxes do, so they are read in the background every
// METRICS_DATABASE_SECONDS (default 0 = not at all) and a request for /metrics only gets the last answer.
// Every process of a service sees the same queue, and outboxes that others see too: take the maximum over
// the processes and not the sum.
type serviceMetrics struct {
	service *pgxpool.Pool
	tenants func() []*pgxpool.Pool
	// sendsEvents says that events in an outbox go to a broker, so one that waits is worth knowing.
	sendsEvents bool

	jobsDone     *prometheus.CounterVec
	jobsDuration *prometheus.HistogramVec
	jobsAge      *prometheus.HistogramVec

	mu sync.Mutex
	// totals outlive the pools they came from, as a counter must not go down when a pool closes.
	totals map[string]*poolTotals
	seen   map[*pgxpool.Pool]poolTotals
	jobs   []jobSample
	boxes  map[string]outboxSample
}

type poolTotals struct {
	acquires, waits, canceled, opened int64
	waited                            time.Duration
}

type jobSample struct {
	Kind, Status string
	Count        int64
	Oldest       float64
}

type outboxSample struct {
	count  int64
	oldest float64
}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("metap_"+name, help, labels, nil)
}

// The label pool is "service" for the service's own database and "tenant" for all databases of tenants
// that are in use.
var (
	poolsOpen = desc(
		"db_pools_open", "Connection pools that are open.", "pool")
	poolConnections = desc(
		"db_connections", "Connections by state: used, idle or opening.", "pool", "state")
	poolMax = desc(
		"db_connections_max", "Connections the open pools may have at most.", "pool")
	poolOpened = desc(
		"db_connections_opened_total", "Connections that were opened.", "pool")
	poolAcquires = desc(
		"db_acquires_total", "Times that a connection was taken from a pool.", "pool")
	poolWaits = desc(
		"db_acquire_waits_total",
		"Times that no connection was free, so the caller waited.",
		"pool",
	)
	poolWaited = desc(
		"db_acquire_wait_seconds_total", "Time spent waiting for a free connection.", "pool")
	poolCanceled = desc(
		"db_acquires_canceled_total",
		"Times that a caller gave up before it had a connection.",
		"pool",
	)
	jobsOpen = desc(
		"jobs_open", "Jobs in the queue by status: queued or running.", "kind", "status")
	jobsOldest = desc(
		"jobs_oldest_wait_seconds", "How long the oldest job that could run has waited.", "kind")
	outboxWaiting = desc(
		"outbox_waiting",
		"Rows in the outboxes of open databases: audit, job or event. At most 10000 for each database.",
		"kind",
	)
	outboxOldest = desc(
		"outbox_oldest_seconds", "Age of the oldest row that waits in an outbox.", "kind")
)

func newServiceMetrics(service *pgxpool.Pool, router *tenancy.Router) *serviceMetrics {
	return &serviceMetrics{
		service: service,
		tenants: router.OpenDedicatedPools,
		jobsDone: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "metap_jobs_total",
			Help: "Attempts at a job by outcome: done, retry, failed, or lost to another worker.",
		}, []string{"kind", "outcome"}),
		jobsDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "metap_job_duration_seconds",
			Help:    "How long an attempt at a job took.",
			Buckets: []float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300},
		}, []string{"kind"}),
		jobsAge: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "metap_job_age_seconds",
			Help:    "How long after it was asked for a job was done, with its waiting and all attempts.",
			Buckets: []float64{.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 900, 3600},
		}, []string{"kind"}),
		totals: map[string]*poolTotals{"service": {}, "tenant": {}},
		seen:   map[*pgxpool.Pool]poolTotals{},
	}
}

// expectJobs shows 0 for what did not happen yet. Otherwise the first failure would be no rise to an alarm.
func (m *serviceMetrics) expectJobs(kinds []string) {
	for _, kind := range kinds {
		for _, outcome := range []string{queue.OutcomeDone, queue.OutcomeRetry, queue.OutcomeFailed, queue.OutcomeLost} {
			m.jobsDone.WithLabelValues(kind, outcome)
		}
		m.jobsAge.WithLabelValues(kind)
	}
}

func (m *serviceMetrics) jobEnded(job queue.Job, outcome string, took time.Duration) {
	m.jobsDone.WithLabelValues(job.Kind, outcome).Inc()
	m.jobsDuration.WithLabelValues(job.Kind).Observe(took.Seconds())
	if outcome == queue.OutcomeDone {
		m.jobsAge.WithLabelValues(job.Kind).Observe(job.Age().Seconds())
	}
}

// Describe sends nothing on purpose: which of the metrics there are depends on what was read.
func (m *serviceMetrics) Describe(chan<- *prometheus.Desc) {}

func (m *serviceMetrics) Collect(out chan<- prometheus.Metric) {
	m.jobsDone.Collect(out)
	m.jobsDuration.Collect(out)
	m.jobsAge.Collect(out)
	gauge := func(d *prometheus.Desc, value float64, labels ...string) {
		out <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, value, labels...)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	open := map[*pgxpool.Pool]bool{}
	for label, pools := range map[string][]*pgxpool.Pool{"service": {m.service}, "tenant": m.tenants()} {
		var used, idle, opening, most int32
		for _, pool := range pools {
			open[pool] = true
			s := pool.Stat()
			used, idle = used+s.AcquiredConns(), idle+s.IdleConns()
			opening, most = opening+s.ConstructingConns(), most+s.MaxConns()
			m.count(label, pool, s)
		}
		gauge(poolsOpen, float64(len(pools)), label)
		gauge(poolConnections, float64(used), label, "used")
		gauge(poolConnections, float64(idle), label, "idle")
		gauge(poolConnections, float64(opening), label, "opening")
		gauge(poolMax, float64(most), label)

		total := m.totals[label]
		for d, value := range map[*prometheus.Desc]float64{
			poolOpened: float64(total.opened), poolAcquires: float64(total.acquires),
			poolWaits: float64(total.waits), poolWaited: total.waited.Seconds(),
			poolCanceled: float64(total.canceled),
		} {
			out <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, value, label)
		}
	}
	for pool := range m.seen {
		if !open[pool] {
			delete(m.seen, pool)
		}
	}
	for _, j := range m.jobs {
		gauge(jobsOpen, float64(j.Count), j.Kind, j.Status)
		if j.Status == "queued" {
			gauge(jobsOldest, j.Oldest, j.Kind)
		}
	}
	for kind, box := range m.boxes {
		gauge(outboxWaiting, float64(box.count), kind)
		gauge(outboxOldest, box.oldest, kind)
	}
}

// count adds what happened in pool since the last look to the totals.
func (m *serviceMetrics) count(label string, pool *pgxpool.Pool, s *pgxpool.Stat) {
	now, before, total := poolTotals{
		acquires: s.AcquireCount(),
		waits:    s.EmptyAcquireCount(),
		canceled: s.CanceledAcquireCount(),
		opened:   s.NewConnsCount(),
		waited:   s.EmptyAcquireWaitTime(),
	}, m.seen[pool], m.totals[label]
	total.acquires += now.acquires - before.acquires
	total.waits += now.waits - before.waits
	total.canceled += now.canceled - before.canceled
	total.opened += now.opened - before.opened
	total.waited += now.waited - before.waited
	m.seen[pool] = now
}

// run reads the queue and the outboxes every so often until ctx ends.
func (m *serviceMetrics) run(ctx context.Context, every time.Duration) {
	for {
		m.sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// sample replaces the last answers. What cannot be read is missing until it can.
func (m *serviceMetrics) sample(ctx context.Context) {
	jobs, err := sampleJobs(ctx, m.service)
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "reading the job queue for the metrics", standard.LogError, err)
	}
	// Zero and not missing, so that an alarm can tell an empty outbox from an unknown one.
	boxes := map[string]outboxSample{"audit": {}, "job": {}}
	events := m.sendsEvents || !env.Bool("OUTBOX_EVENTS_UNUSED")
	if events {
		boxes["event"] = outboxSample{}
	}
	silent := map[string]bool{}
	for _, pool := range append([]*pgxpool.Pool{m.service}, m.tenants()...) {
		server := outbox.Server(pool.Config().ConnConfig)
		if silent[server] {
			continue
		}
		if err := sampleOutbox(ctx, pool, events, boxes); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "reading an outbox for the metrics", standard.LogError, err)
			// The others of this server would take the whole limit each.
			silent[server] = errors.Is(err, context.DeadlineExceeded)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs, m.boxes = jobs, boxes
}

func sampleJobs(ctx context.Context, pool *pgxpool.Pool) ([]jobSample, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Every kind that is still in the table, so that one without open jobs shows 0.
	rows, err := pool.Query(ctx, `
		SELECT kinds.kind, states.status, count(jobs.id),
			coalesce(extract(epoch FROM now() - min(jobs.available_at)), 0)::float8
		FROM (SELECT DISTINCT kind FROM meta_queue_jobs) kinds
		CROSS JOIN (VALUES ('queued'), ('running')) states (status)
		LEFT JOIN meta_queue_jobs jobs ON jobs.kind = kinds.kind AND jobs.status = states.status
			AND jobs.status IN ('queued', 'running')
		GROUP BY 1, 2`)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[jobSample])
	for i := range found {
		// A job that waits for its next attempt is not late.
		found[i].Oldest = max(found[i].Oldest, 0)
	}
	return found, err
}

func sampleOutbox(
	ctx context.Context,
	pool *pgxpool.Pool,
	events bool,
	into map[string]outboxSample,
) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := pool.Query(ctx, `
		SELECT CASE topic WHEN $1 THEN 'audit' WHEN $2 THEN 'job' ELSE 'event' END, count(*),
			extract(epoch FROM now() - min(created_at))::float8
		FROM (
			SELECT topic, created_at FROM meta_outbox_events
			WHERE published_at IS NULL AND ($3 OR topic IN ($1, $2))
			ORDER BY created_at LIMIT $4
		) waiting
		GROUP BY 1`, outbox.AuditTopic, outbox.JobTopic, events, outboxSampleMax)
	if err != nil {
		return err
	}
	var (
		kind   string
		count  int64
		oldest float64
	)
	_, err = pgx.ForEachRow(rows, []any{&kind, &count, &oldest}, func() error {
		box := into[kind]
		into[kind] = outboxSample{
			count:  box.count + count,
			oldest: max(box.oldest, oldest),
		}
		return nil
	})
	return err
}
