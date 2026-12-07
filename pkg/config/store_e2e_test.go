//go:build integration

package config

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/metap-org/metap/pkg/testkit"
	"github.com/stretchr/testify/require"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testkit.NewPostgres(t)
	return pool
}

func TestTheOperatorKeysAreReadFromTheEnvironmentWhenTheStoreLoads(t *testing.T) {
	pool := testPool(t)
	t.Setenv("RATE_LIMIT_BURST", "33")
	store, err := Load(context.Background(), pool)
	require.NoError(t, err)
	require.EqualValues(t, 33, store.Current().GetU64(HTTPRateLimitBurst))
	require.EqualValues(
		t,
		200,
		store.Current().GetU64(HTTPRateLimitPerMs),
		"a variable that is not set leaves the declared default",
	)
}

func TestAnInvalidEnvironmentValueStopsTheLoadAndNamesTheVariable(t *testing.T) {
	pool := testPool(t)
	for _, bad := range []string{"0", "abc", "-5", `"7"`} {
		t.Setenv("RATE_LIMIT_BURST", bad)
		_, err := Load(context.Background(), pool)
		require.Error(t, err, bad)
		require.Contains(t, err.Error(), "RATE_LIMIT_BURST", bad)
	}
}

func TestNothingIsStoredForTheProcessTier(t *testing.T) {
	pool := testPool(t)
	var n int
	require.NoError(
		t,
		pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_tables WHERE tablename = 'meta_platform_configs'`).
			Scan(&n),
	)
	require.Zero(
		t,
		n,
		"a database holds one tenant: the fleet-wide values are the operator's environment, not a table",
	)
}

func TestTenantTierRoundTripsThroughLoadTenantAndEffective(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	store, err := Load(ctx, pool)
	require.NoError(t, err)
	tenant := uuid.New()

	require.NoError(t, store.SetTenant(ctx, pool, tenant, ThemeDisplayName, str("Acme")))
	tenantSnap, err := store.LoadTenant(ctx, pool, tenant)
	require.NoError(t, err)
	effective := store.Effective(tenantSnap)
	var name string
	_ = json.Unmarshal(effective.Get(ThemeDisplayName), &name)
	require.Equal(t, "Acme", name, "got %q, want Acme", name)

	// CachedTenant must now serve the same snapshot without a DB round trip.
	cached, ok := store.CachedTenant(tenant)
	require.True(t, ok, "expected LoadTenant to have cached the snapshot")
	require.Same(t, tenantSnap, cached, "expected LoadTenant to have cached the snapshot")

	require.NoError(t, store.ResetTenant(ctx, pool, tenant, ThemeDisplayName))
	tenantSnap2, _ := store.LoadTenant(ctx, pool, tenant)
	effective2 := store.Effective(tenantSnap2)
	var name2 string
	_ = json.Unmarshal(effective2.Get(ThemeDisplayName), &name2)
	require.Equal(t, "", name2, "got %q, want the declared default (empty) after reset", name2)
}

func TestSetTenantRejectsAnOperatorKeyAndAnUnknownOne(t *testing.T) {
	pool := testPool(t)
	store, err := Load(context.Background(), pool)
	require.NoError(t, err)
	err = store.SetTenant(context.Background(), pool, uuid.New(), HTTPRateLimitBurst, num(5))
	var cfgErr *Error
	ok := asConfigError(err, &cfgErr)
	require.True(t, ok, "got %v, want NotWritable (a tenant admin reaching an operator key)", err)
	require.Equal(
		t,
		ErrNotWritable,
		cfgErr.Kind,
		"got %v, want NotWritable (a tenant admin reaching an operator key)",
		err,
	)
	err = store.SetTenant(
		context.Background(),
		pool,
		uuid.New(),
		CORSOrigins,
		json.RawMessage(`["https://example.com"]`),
	)
	require.True(t, asConfigError(err, &cfgErr))
	require.Equal(t, ErrNotWritable, cfgErr.Kind)
	err = store.SetTenant(context.Background(), pool, uuid.New(), "not.a.real.key", num(1))
	require.True(t, asConfigError(err, &cfgErr))
	require.Equal(t, ErrUnknownKey, cfgErr.Kind)
}

func TestSetTenantRejectsASecretKeyDirectly(t *testing.T) {
	pool := testPool(t)
	store, err := Load(context.Background(), pool)
	require.NoError(t, err)
	err = store.SetTenant(
		context.Background(),
		pool,
		uuid.New(),
		CronWebhookAuthorization,
		str("Bearer abc"),
	)
	var cfgErr *Error
	ok := asConfigError(err, &cfgErr)
	require.True(
		t,
		ok,
		"got %v, want NotWritable (a secret key must go through the secret path)",
		err,
	)
	require.Equal(
		t,
		ErrNotWritable,
		cfgErr.Kind,
		"got %v, want NotWritable (a secret key must go through the secret path)",
		err,
	)
}

func TestSecretMarkerFlowStoresOnlyTheReferenceNeverThePlaintext(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	store, err := Load(ctx, pool)
	require.NoError(t, err)
	tenant := uuid.New()

	def, err := store.ValidateTenantSecret(CronWebhookAuthorization, str("Bearer sk_live_abc123"))
	require.NoError(t, err)
	require.True(t, def.Secret, "expected a secret key definition back")

	fakeRef := "vault:webhook-cred:" + tenant.String()
	require.NoError(
		t,
		store.SetTenantSecretMarker(ctx, pool, tenant, CronWebhookAuthorization, fakeRef),
	)

	tenantSnap, err := store.LoadTenant(ctx, pool, tenant)
	require.NoError(t, err)
	effective := store.Effective(tenantSnap)
	ref, ok := effective.SecretRef(CronWebhookAuthorization)
	require.True(t, ok, "got (%q, %v), want (%q, true)", ref, ok, fakeRef)
	require.Equal(t, fakeRef, ref, "got (%q, %v), want (%q, true)", ref, ok, fakeRef)

	// The plaintext must never appear anywhere in the stored row.
	var raw json.RawMessage
	require.NoError(t, pool.QueryRow(ctx, "SELECT value FROM meta_tenant_configs WHERE key = $1",
		CronWebhookAuthorization).Scan(&raw))
	require.NotContains(
		t,
		string(raw),
		"sk_live_abc123",
		"plaintext credential must never be stored",
	)
}

// asConfigError is errors.As without importing errors in every test file that needs it twice.
func asConfigError(err error, target **Error) bool {
	var ce *Error
	ok := errors.As(err, &ce)
	if !ok {
		return false
	}
	*target = ce
	return true
}
