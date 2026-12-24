//go:build integration

package tenancy_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

type databases struct {
	secrets.EnvStore
	dsn map[string]string
}

func (d databases) DbCredentials(_ context.Context, ref string) (*secrets.DbCreds, error) {
	return &secrets.DbCreds{DSN: d.dsn[ref]}, nil
}

func TestOnlyWhatMayComeBackIsNotReachable(t *testing.T) {
	registry := tenancy.NewMemoryRegistry()
	router := tenancy.NewRouterForRegistry(testkit.NewPostgres(t), registry, databases{
		dsn: map[string]string{
			"fine": testkit.NewDatabaseURL(t),
			"gone": "postgres://u@127.0.0.1:1/x",
		},
	})
	for name, c := range map[string]struct {
		status   tenancy.TenantStatus
		strategy tenancy.TenantStrategy
		ok       bool
	}{
		"served":            {tenancy.StatusActive, tenancy.DedicatedDbStrategy("fine"), true},
		"no server":         {tenancy.StatusActive, tenancy.DedicatedDbStrategy("gone"), false},
		"moves":             {tenancy.StatusMigrating, tenancy.DedicatedDbStrategy("fine"), false},
		"suspended":         {tenancy.StatusSuspended, tenancy.DedicatedDbStrategy("gone"), true},
		"deleted":           {tenancy.StatusDeleted, tenancy.DedicatedDbStrategy("gone"), true},
		"a shared database": {tenancy.StatusActive, tenancy.SchemaStrategy("public"), true},
	} {
		id := uuid.New()
		registry.Set(id, tenancy.TenantRouting{
			Status:   c.status,
			Strategy: c.strategy,
		})
		err := router.Reachable(t.Context(), id)
		require.Equal(t, c.ok, err == nil, "%s: %v", name, err)
	}
	require.NoError(t, router.Reachable(t.Context(), uuid.New()), "one that nobody knows")
}

func TestALimitOfTheRegistryCountsBeforeTheOneOfTheService(t *testing.T) {
	registry := tenancy.NewMemoryRegistry()
	router := tenancy.NewRouterForRegistry(nil, registry, databases{})
	id := uuid.New()
	registry.Set(id, tenancy.TenantRouting{
		Status: tenancy.StatusActive,
		Limits: map[string]int64{"stores": 3, "none": 0},
	})
	require.EqualValues(t, 3, router.Limit(t.Context(), id, "stores", 50))
	require.EqualValues(t, 0, router.Limit(t.Context(), id, "none", 50))
	require.EqualValues(t, 50, router.Limit(t.Context(), id, "other", 50))
	require.EqualValues(t, 50, router.Limit(t.Context(), uuid.New(), "stores", 50))
}
