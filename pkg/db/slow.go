package db

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// longestLogged is how much of a statement a log line has.
const longestLogged = 600

// LogSlow makes cfg log each statement that takes LOG_SLOW_QUERIES_MS or longer (default 0 = none), with the id of the
// request or job that asked. It logs the statement and never its parameters, which are data of a person.
func LogSlow(cfg *pgxpool.Config) {
	if limit := env.Millis("LOG_SLOW_QUERIES_MS", 0); limit > 0 && cfg.ConnConfig.Tracer == nil {
		cfg.ConnConfig.Tracer = slowTracer{limit}
	}
}

type slowTracer struct{ limit time.Duration }

type (
	startedKey struct{}
	started    struct {
		at  time.Time
		sql string
	}
)

func begin(ctx context.Context, sql string) context.Context {
	return context.WithValue(ctx, startedKey{}, started{time.Now(), sql})
}

func (t slowTracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	d pgx.TraceQueryStartData,
) context.Context {
	return begin(ctx, d.SQL)
}

func (t slowTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, d pgx.TraceQueryEndData) {
	t.end(ctx, conn, d.Err)
}

func (t slowTracer) TraceBatchStart(
	ctx context.Context,
	_ *pgx.Conn,
	d pgx.TraceBatchStartData,
) context.Context {
	all := make([]string, 0, d.Batch.Len())
	for _, one := range d.Batch.QueuedQueries {
		all = append(all, one.SQL)
	}
	return begin(ctx, strings.Join(all, "; "))
}

func (t slowTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t slowTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, d pgx.TraceBatchEndData) {
	t.end(ctx, conn, d.Err)
}

func (t slowTracer) end(ctx context.Context, conn *pgx.Conn, err error) {
	from, ok := ctx.Value(startedKey{}).(started)
	took := time.Since(from.at)
	if !ok || took < t.limit {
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
	slog.Warn("slow query", line...)
}
