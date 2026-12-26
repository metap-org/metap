package db

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/observe/spans"
)

// longestLogged is how much of a statement a log line has.
const longestLogged = 600

// StatementSeconds is metap_db_statement_seconds, for GET /metrics. pool is "service" for the service's own database and
// "tenant" for those of tenants, as in metap_db_connections.
var StatementSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "metap_db_statement_seconds",
	Help:    "How long statements took, with the way to the database, by what they do. A batch counts once.",
	Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
}, []string{"pool", "does"})

// Trace measures the statements of cfg in StatementSeconds, and logs those that take LOG_SLOW_QUERIES_MS or longer (default
// 0 = none), with the id of the request or job that asked. It logs the statement and never its parameters, which are data of
// a person. A tracer that cfg already has stays instead.
func Trace(cfg *pgxpool.Config, pool string) {
	if cfg.ConnConfig.Tracer == nil {
		cfg.ConnConfig.Tracer = tracer{
			slow:     env.Millis("LOG_SLOW_QUERIES_MS", 0),
			took:     StatementSeconds.MustCurryWith(prometheus.Labels{"pool": pool}),
			database: cfg.ConnConfig.Database,
		}
	}
}

// LogSlow is Trace for a pool of the service.
func LogSlow(cfg *pgxpool.Config) { Trace(cfg, "service") }

type tracer struct {
	slow time.Duration
	took prometheus.ObserverVec
	// database is for the spans.
	database string
}

// noticed is from when on the wait for a connection has a span.
const noticed = time.Millisecond

type askedKey struct{}

// TraceAcquireStart and TraceAcquireEnd show who waited for a connection of the pool.
func (t tracer) TraceAcquireStart(
	ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData,
) context.Context {
	if !spans.Inside(ctx) {
		return ctx
	}
	return context.WithValue(ctx, askedKey{}, time.Now())
}

func (t tracer) TraceAcquireEnd(
	ctx context.Context,
	_ *pgxpool.Pool,
	_ pgxpool.TraceAcquireEndData,
) {
	if asked, ok := ctx.Value(askedKey{}).(time.Time); ok && time.Since(asked) >= noticed {
		spans.Past(
			ctx,
			spans.Client,
			"wait for a connection",
			asked,
			slog.String("db.namespace", t.database),
		)
	}
}

// does is the first word of a statement, when it is one of few, so that a metric has few values.
func does(sql string) string {
	sql = strings.TrimLeft(sql, " \t\r\n(")
	end := 0
	for end < len(sql) && end < 8 && (sql[end]|0x20) >= 'a' && (sql[end]|0x20) <= 'z' {
		end++
	}
	switch word := strings.ToLower(sql[:end]); word {
	case "select", "insert", "update", "delete", "with", "begin", "commit", "rollback":
		return word
	}
	return "other"
}

type (
	startedKey struct{}
	started    struct {
		at   time.Time
		sql  string
		does string
	}
)

func begin(ctx context.Context, sql, does string) context.Context {
	return context.WithValue(ctx, startedKey{}, started{at: time.Now(), sql: sql, does: does})
}

func (t tracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	d pgx.TraceQueryStartData,
) context.Context {
	return begin(ctx, d.SQL, does(d.SQL))
}

func (t tracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, d pgx.TraceQueryEndData) {
	t.end(ctx, conn, d.Err)
}

func (t tracer) TraceBatchStart(
	ctx context.Context,
	_ *pgx.Conn,
	d pgx.TraceBatchStartData,
) context.Context {
	sql := ""
	if t.slow > 0 || spans.Inside(ctx) {
		all := make([]string, 0, d.Batch.Len())
		for _, one := range d.Batch.QueuedQueries {
			all = append(all, one.SQL)
		}
		sql = strings.Join(all, "; ")
	}
	return begin(ctx, sql, "batch")
}

func (t tracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t tracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, d pgx.TraceBatchEndData) {
	t.end(ctx, conn, d.Err)
}

// span writes the statement into the trace of ctx, if there is one. A failed one does not make the trace a failed one: a
// request may well expect that a row is there already.
func (t tracer) span(ctx context.Context, from started, err error) {
	if !spans.Inside(ctx) {
		return
	}
	problem := ""
	if err != nil {
		// Not the text, which can have a value in it.
		problem = "failed"
		if refused, ok := errors.AsType[*pgconn.PgError](err); ok {
			problem = refused.Code
		}
	}
	spans.Past(ctx, spans.Client, from.does, from.at,
		slog.String("db.system.name", "postgresql"),
		slog.String("db.namespace", t.database),
		slog.String("db.query.text", from.sql[:min(len(from.sql), longestLogged)]),
		slog.String(standard.LogError, problem),
	)
}

func (t tracer) end(ctx context.Context, conn *pgx.Conn, err error) {
	from, ok := ctx.Value(startedKey{}).(started)
	if !ok {
		return
	}
	took := time.Since(from.at)
	t.took.WithLabelValues(from.does).Observe(took.Seconds())
	t.span(ctx, from, err)
	if t.slow <= 0 || took < t.slow {
		return
	}
	sql := strings.Join(strings.Fields(from.sql), " ")
	if len(sql) > longestLogged {
		sql = strings.TrimRightFunc(
			sql[:longestLogged],
			func(r rune) bool { return r == utf8.RuneError },
		) + "..."
	}
	line := []any{
		standard.LogLatencyMs,
		took.Milliseconds(),
		"database",
		conn.Config().Database,
		"sql",
		sql,
	}
	if ids, ok := httpx.CurrentRequestIDs(ctx); ok {
		line = append(line, standard.LogRequestID, ids.RequestID)
	}
	if trace, ok := httpx.CurrentTrace(ctx); ok {
		line = append(line, standard.LogTraceID, trace.TraceID)
	}
	if err != nil {
		line = append(line, standard.LogError, err)
	}
	slog.WarnContext(ctx, "slow query", line...)
}
