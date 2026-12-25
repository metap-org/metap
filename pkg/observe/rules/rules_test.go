package rules_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/observe/rules"
)

var (
	measure = regexp.MustCompile(`\b(?:metap|http)_[a-z_]+\b`)
	// Some names are written without metap_, which is added to them.
	named = regexp.MustCompile(`"(?:metap_)?([a-z_]+)"`)
)

// A rule about a measure that nobody has is silent, and so nobody would see that it was renamed.
func TestMeasuresExist(t *testing.T) {
	has := map[string]bool{}
	require.NoError(
		t,
		filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") ||
				strings.HasSuffix(path, "_test.go") {
				return err
			}
			text, err := os.ReadFile(path) //nolint:gosec // files of this module
			for _, found := range named.FindAllStringSubmatch(string(text), -1) {
				has[found[1]] = true
			}
			return err
		}),
	)
	for _, name := range []string{"alerts.yml", "dashboard.json"} {
		text, err := rules.Files.ReadFile(name)
		require.NoError(t, err)
		used := measure.FindAllString(string(text), -1)
		require.NotEmpty(t, used)
		for _, one := range used {
			bare := strings.TrimSuffix(strings.TrimPrefix(one, "metap_"), "_bucket")
			require.True(t, has[bare], "%s: metap has no %s", name, one)
		}
	}
}

func TestDashboard(t *testing.T) {
	text, err := rules.Files.ReadFile("dashboard.json")
	require.NoError(t, err)
	var board struct {
		UID    string `json:"uid"`
		Panels []struct {
			ID      int    `json:"id"`
			Title   string `json:"title"`
			Type    string `json:"type"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	require.NoError(t, json.Unmarshal(text, &board))
	require.Equal(t, "metap", board.UID)
	seen := map[int]bool{}
	for _, panel := range board.Panels {
		require.False(t, seen[panel.ID], "two panels have the id of %q", panel.Title)
		seen[panel.ID] = true
		require.True(
			t,
			panel.Type == "row" || len(panel.Targets) > 0,
			"%q shows nothing",
			panel.Title,
		)
	}
}
