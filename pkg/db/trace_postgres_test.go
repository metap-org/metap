//go:build integration

package db_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/db"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/testkit"
)

func TestASlowQueryIsLoggedWithItsRequest(t *testing.T) {
	t.Setenv("LOG_SLOW_QUERIES_MS", "50")
	var lines bytes.Buffer
	before := slog.Default()
	slog.SetDefault(logs.New(&lines))
	t.Cleanup(func() { slog.SetDefault(before) })

	cfg := testkit.NewPostgres(t).Config().Copy()
	db.StatementSeconds.Reset()
	db.Trace(cfg, "tenant")
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	defer pool.Close()
	ctx := httpx.WithRequestIDs(t.Context(), httpx.RequestIDs{RequestID: "the-request"})

	_, err = pool.Exec(ctx, "SELECT 1")
	require.NoError(t, err)
	require.NotContains(t, lines.String(), "slow query")

	_, err = pool.Exec(ctx, "SELECT pg_sleep(0.1),\n\t$1::text", "a secret")
	require.NoError(t, err)
	require.Contains(t, lines.String(), `sql="SELECT pg_sleep(0.1), $1::text"`)
	require.Contains(t, lines.String(), "request_id=the-request")
	require.NotContains(t, lines.String(), "a secret")

	lines.Reset()
	batch := &pgx.Batch{}
	batch.Queue("SELECT 2")
	batch.Queue("SELECT pg_sleep(0.1)")
	require.NoError(t, pool.SendBatch(ctx, batch).Close())
	require.Contains(t, lines.String(), `sql="SELECT 2; SELECT pg_sleep(0.1)"`)
	require.Equal(t, 1, strings.Count(lines.String(), "request_id="))

	require.Equal(t, 2, measured(t), "select and batch")
	_, err = pool.Exec(ctx, " /* a comment first */ SELECT 1")
	require.NoError(t, err)
	require.Equal(t, 3, measured(t), "and other")
}

// measured is how many kinds of statements have a measure.
func measured(t *testing.T) int {
	t.Helper()
	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(db.StatementSeconds))
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	return len(families[0].GetMetric())
}
