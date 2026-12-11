//go:build integration

package web_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/reconciler"
)

func expandCustomer() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.customers",
		Label:     "Customer",
		TableName: "test_customers",
		Fields:    []metadata.EntityField{metadata.NewField("name", "Name", metadata.KindString)},
		ListViews: []metadata.EntityListView{{
			Name:     "default",
			Label:    "Default",
			Fields:   []string{"name"},
			MaxLimit: 50,
		}},
	}
}

func expandInvoice() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.invoices",
		Label:     "Invoice",
		TableName: "test_invoices",
		Fields: []metadata.EntityField{
			metadata.NewField("number", "Number", metadata.KindString),
			metadata.RefField("customerId", "Customer", "test.customers", "name"),
		},
		ListViews: []metadata.EntityListView{{
			Name:     "default",
			Label:    "Default",
			Fields:   []string{"number"},
			MaxLimit: 50,
		}},
	}
}

func createdID(t *testing.T, base, token, entity string, data map[string]any) string {
	t.Helper()
	res := doRequest(t, "POST", base+"/api/"+entity, token, map[string]any{"data": data})
	require.Equal(t, 201, res.StatusCode)
	return decodeJSON(t, res)["data"].(map[string]any)["id"].(string)
}

func reconcileExpandEntities(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, e := range []metadata.EntityDefinition{expandCustomer(), expandInvoice()} {
		_, err := reconciler.ReconcileWithScope(
			context.Background(),
			pool,
			uuid.Nil,
			e,
			nil,
			reconciler.ScopeAllTenants,
		)
		require.NoError(t, err)
	}
}

// ?expand= resolves reference fields in one batch per field, with the caller's own rights: a record
// they may not read, or one that is gone, expands to null; a field that is not a reference is a 400.
func TestExpandResolvesReferencesWithTheCallersRights(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	reconcileExpandEntities(t, pool)
	tenantID, adminID, clerkID := uuid.New(), uuid.New(), uuid.New()
	for user, role := range map[uuid.UUID]string{
		adminID: "admin",
		clerkID: "clerk",
	} {
		_, err := pool.Exec(
			ctx,
			"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, $2)",
			user,
			role,
		)
		require.NoError(t, err)
	}
	state, privPEM := newTestState(t, pool, expandInvoice(), expandCustomer())
	base := startTestServer(t, state, nil)
	admin, err := jwks.MintRSAJWT(privPEM, tenantID, adminID, 3600)
	require.NoError(t, err)
	clerk, err := jwks.MintRSAJWT(privPEM, tenantID, clerkID, 3600)
	require.NoError(t, err)

	acme := createdID(t, base, admin, "test.customers", map[string]any{"name": "Acme"})
	gone := createdID(t, base, admin, "test.customers", map[string]any{"name": "Gone"})
	createdID(t, base, admin, "test.invoices", map[string]any{
		"number":     "INV-1",
		"customerId": acme,
	})
	createdID(t, base, admin, "test.invoices", map[string]any{
		"number":     "INV-2",
		"customerId": acme,
	})
	inv3 := createdID(t, base, admin, "test.invoices", map[string]any{
		"number":     "INV-3",
		"customerId": gone,
	})
	createdID(t, base, admin, "test.invoices", map[string]any{"number": "INV-4"})
	// A referenced record cannot be deleted through the API (409); mark it gone underneath, as
	// another process would.
	_, err = pool.Exec(ctx, "UPDATE test_customers SET deleted = true WHERE id = $1", gone)
	require.NoError(t, err)

	expanded := func(token, query string) map[string]any {
		t.Helper()
		res := doRequest(t, "GET", base+"/api/test.invoices"+query, token, nil)
		require.Equal(t, 200, res.StatusCode)
		out := map[string]any{}
		for _, r := range decodeJSON(t, res)["data"].([]any) {
			rec := r.(map[string]any)
			number := rec["data"].(map[string]any)["number"].(string)
			out[number] = rec["expanded"].(map[string]any)["customerId"]
		}
		return out
	}

	got := expanded(admin, "?expand=customerId")
	require.Len(t, got, 4)
	for _, n := range []string{"INV-1", "INV-2"} {
		rec := got[n].(map[string]any)
		assert.Equal(t, acme, rec["id"])
		assert.Equal(t, "Acme", rec["data"].(map[string]any)["name"])
	}
	assert.Nil(t, got["INV-3"], "a deleted record expands to null")
	assert.Nil(t, got["INV-4"], "no reference, nothing to expand")

	// The same on one record, and together with fields: expand reads the id before fields trims it.
	res := doRequest(t, "GET", base+"/api/test.invoices/"+inv3+"?expand=customerId", admin, nil)
	require.Equal(t, 200, res.StatusCode)
	one := decodeJSON(t, res)["data"].(map[string]any)
	assert.Contains(t, one, "expanded")
	assert.Nil(t, one["expanded"].(map[string]any)["customerId"])
	got = expanded(admin, "?expand=customerId&fields=number")
	assert.Equal(t, acme, got["INV-1"].(map[string]any)["id"])

	// The clerk may read invoices but not customers: the reference stays, its record does not.
	subject := permission.SubjectContext
	_, err = state.Permissions.CreatePolicy(ctx, tenantID, permission.NewPolicy{
		Entity:   "test.invoices",
		Action:   permission.PolicyActionRead,
		Roles:    []string{"clerk"},
		HasRoles: true,
		Subject:  &subject,
		Effect:   permission.EffectAllow,
	})
	require.NoError(t, err)
	got = expanded(clerk, "?expand=customerId")
	require.Len(t, got, 4)
	for _, v := range got {
		assert.Nil(t, v, "not readable by the clerk: null, not an error")
	}

	for _, bad := range []string{"number", "nope", "a,b,c,d,e,f"} {
		res := doRequest(t, "GET", base+"/api/test.invoices?expand="+bad, admin, nil)
		assert.Equal(t, 400, res.StatusCode, bad)
	}
	res = doRequest(t, "GET", base+"/api/test.invoices", admin, nil)
	require.Equal(t, 200, res.StatusCode)
	for _, r := range decodeJSON(t, res)["data"].([]any) {
		assert.NotContains(t, r.(map[string]any), "expanded", "absent unless asked")
	}
}
