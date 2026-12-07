package metadata

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMetadataAndGenericEntityPathsAreGenerated(t *testing.T) {
	doc := GenerateOpenAPIDocument()
	paths := doc["paths"].(map[string]any)
	_, ok := paths["/metadata/entities"]
	require.True(t, ok, "expected /metadata/entities")
	_, ok = paths["/metadata/entities/{entity}"]
	require.True(t, ok, "expected /metadata/entities/{entity}")
	_, ok = paths["/metadata/actions"]
	require.True(t, ok, "expected /metadata/actions")
	for _, p := range []string{
		"/api/{entity}", "/api/{entity}/{id}", "/api/{entity}/aggregate", "/api/{entity}/{id}/transitions/{action}",
		"/api/{entity}/{id}/actions/{action}", "/api/{entity}/actions/{action}",
	} {
		_, ok = paths[p]
		require.True(t, ok, "expected %s", p)
	}
	require.Len(t, paths, 9, "3 metadata paths + 6 generic entity routes; never a per-entity path")

	var names []string
	for _, raw := range paths["/api/{entity}"].(map[string]any)["get"].(map[string]any)["parameters"].([]any) {
		names = append(names, raw.(map[string]any)["name"].(string))
	}
	require.Subset(
		t,
		names,
		[]string{
			"limit",
			"sort",
			"cursor",
			"offset",
			"search",
			"listView",
			"jql",
			"ids",
			"fields",
			"expand",
		},
	)
}

// A generated client (openapi-typescript for platform-ui) cannot resolve a $ref to a schema the document
// does not define, so every reference must point at a component that is there.
func TestEveryReferenceInTheDocumentResolvesToAComponent(t *testing.T) {
	doc := GenerateOpenAPIDocument()
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if ref, ok := child.(string); ok && k == "$ref" {
					name := ref[len("#/components/schemas/"):]
					require.Contains(t, schemas, name, "%s is referenced but not defined", ref)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(doc["paths"])
	for _, name := range []string{"EntitySummary", "Record", "Page", "Error"} {
		require.Contains(t, schemas, name)
	}
}

func TestWidgetSchemaCarriesADescription(t *testing.T) {
	props := entitySummaryJSONSchema()["properties"].(map[string]any)
	// Walk to the field schema's "widget" property wherever it nests.
	var find func(v any) map[string]any
	find = func(v any) map[string]any {
		switch m := v.(type) {
		case map[string]any:
			if w, ok := m["widget"].(map[string]any); ok {
				return w
			}
			for _, c := range m {
				if r := find(c); r != nil {
					return r
				}
			}
		}
		return nil
	}
	w := find(props)
	require.NotNil(t, w, "widget schema not found")
	d, _ := w["description"].(string)
	require.NotEmpty(t, d, "widget schema has no description")
}
