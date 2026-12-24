package app

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
)

func TestAProcessDoesTheKindsThatItIsTold(t *testing.T) {
	all := map[string]queue.Handler{"order": {}, "render": {}, "clean": {}}
	for given, want := range map[string][]string{
		"":                {"clean", "order", "render"},
		" ":               {"clean", "order", "render"},
		"order":           {"order"},
		"order, render":   {"order", "render"},
		"-order":          {"clean", "render"},
		"-order, -render": {"clean"},
	} {
		got, err := chosenJobs(all, given)
		require.NoError(t, err, given)
		var kinds []string
		for kind := range got {
			kinds = append(kinds, kind)
		}
		slices.Sort(kinds)
		require.Equal(t, want, kinds, given)
	}
	for _, wrong := range []string{"orders", "-orders", "order,-render", "order,", ","} {
		_, err := chosenJobs(all, wrong)
		require.Error(t, err, wrong)
	}
	require.Len(t, all, 3, "the map of the service stays as it is")
}
