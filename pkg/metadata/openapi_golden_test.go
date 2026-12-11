package metadata

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The generic entity API and the metadata API are the contract a client is generated from (platform-ui
// builds its types from this document). v1 promises them: a change here is a change of the contract, so
// it must be deliberate. Adding an optional parameter or property is compatible; removing or renaming
// one, or making an optional one required, is not (docs/compatibility.md in metap-docs). Regenerate
// with UPDATE_GOLDEN=1 once the change is judged compatible, and record it in CHANGELOG.md.
func TestTheGenericAPIDocumentIsPinned(t *testing.T) {
	raw, err := json.Marshal(GenerateOpenAPIDocument())
	require.NoError(t, err)
	var pretty bytes.Buffer
	require.NoError(t, json.Indent(&pretty, raw, "", "  "))
	got := append(pretty.Bytes(), '\n')

	path := filepath.Join("testdata", "openapi.golden.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, got, 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing golden file; run with UPDATE_GOLDEN=1")
	require.Equal(
		t,
		string(want),
		string(got),
		"the generic API document changed: if it is compatible, run with UPDATE_GOLDEN=1 and note it in CHANGELOG.md",
	)
}
