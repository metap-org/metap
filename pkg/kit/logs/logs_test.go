package logs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/logs"
)

func lines(t *testing.T, write func(*slog.Logger)) []map[string]any {
	t.Helper()
	t.Setenv("LOG_FORMAT", "json")
	var out bytes.Buffer
	write(logs.New(&out))
	var all []map[string]any
	for line := range strings.Lines(out.String()) {
		require.Equal(t, 1, strings.Count(line, `"tenant"`)+strings.Count(line, "no tenant"), line)
		var one map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &one))
		all = append(all, one)
	}
	return all
}

func TestALineHasTheFieldsOfItsContextOnce(t *testing.T) {
	ctx := logs.With(t.Context(), slog.String("request", "r1"), slog.String("tenant", "old"))
	ctx = logs.With(ctx, slog.String("tenant", "t1"))
	got := lines(t, func(log *slog.Logger) {
		log.InfoContext(ctx, "from the context")
		log.InfoContext(ctx, "its own wins", "tenant", "t2")
		log.With("tenant", "t3").InfoContext(ctx, "also from With")
		log.InfoContext(logs.With(ctx, slog.String("tenant", "")), "no tenant")
		log.Info("no tenant without a context")
	})
	require.Equal(t, "t1", got[0]["tenant"])
	require.Equal(t, "r1", got[0]["request"])
	require.Equal(t, "t2", got[1]["tenant"])
	require.Equal(t, "t3", got[2]["tenant"])
	require.Equal(t, "r1", got[3]["request"])
	require.NotContains(t, got[4], "request")
}

func TestCollectHearsWhatIsFoundLater(t *testing.T) {
	ctx, found := logs.Collect(logs.With(t.Context(), slog.String("request", "r1")))
	var both sync.WaitGroup
	for _, key := range []string{"tenant", "user"} {
		both.Go(func() { logs.With(ctx, slog.String(key, "x")) })
	}
	both.Wait()
	keys := []string{}
	for _, f := range found() {
		keys = append(keys, f.Key)
	}
	require.ElementsMatch(t, []string{"request", "tenant", "user"}, keys)
	require.Len(t, logs.Fields(ctx), 1, "the context itself does not change")
	require.Empty(t, logs.Fields(context.Background()))
}

func TestWhoeverCollectsFurtherUpHearsItToo(t *testing.T) {
	ctx, above := logs.Collect(t.Context())
	ctx, below := logs.Collect(ctx)
	logs.With(ctx, slog.String("tenant_id", "one"))
	require.Equal(t, above(), below())
	require.Len(t, above(), 1)
}
