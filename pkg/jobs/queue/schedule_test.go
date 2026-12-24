package queue

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSchedulesThatCannotWork(t *testing.T) {
	good := Schedule{Kind: "k", Cron: "0 2 * * *", TimeZone: "Asia/Ho_Chi_Minh"}
	require.NoError(t, CheckSchedules([]Schedule{good}))
	for name, bad := range map[string][]Schedule{
		"no kind":       {{Cron: "0 2 * * *"}},
		"no expression": {{Kind: "k"}},
		"seconds":       {{Kind: "k", Cron: "0 0 2 * * *"}},
		"a descriptor":  {{Kind: "k", Cron: "@every 1h"}},
		"never":         {{Kind: "k", Cron: "0 0 30 2 *"}},
		"a zone":        {{Kind: "k", Cron: "0 2 * * *", TimeZone: "Mars"}},
		"twice":         {good, good},
	} {
		require.Error(t, CheckSchedules(bad), name)
	}
	times, err := good.times()
	require.NoError(t, err)
	next := times.Next(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)).UTC()
	require.Equal(t, "2030-01-01T19:00:00Z", next.Format(time.RFC3339), "02:00 in Vietnam")
}
