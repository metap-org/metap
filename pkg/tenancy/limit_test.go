package tenancy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
)

func TestALimitOfTheRegistryCountsBeforeTheOneOfTheService(t *testing.T) {
	registry := tenancy.NewMemoryRegistry()
	router := tenancy.NewRouterForRegistry(nil, registry, secrets.NewMemoryStore())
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

type limitsApart struct {
	*tenancy.MemoryRegistry
	limits map[string]int64
	err    error
}

func (l limitsApart) Limits(context.Context, uuid.UUID) (map[string]int64, error) {
	return l.limits, l.err
}

func TestARegistryMayHaveTheLimitsApart(t *testing.T) {
	registry, id := tenancy.NewMemoryRegistry(), uuid.New()
	registry.Set(id, tenancy.TenantRouting{Status: tenancy.StatusActive})
	limit := func(source limitsApart) int64 {
		router := tenancy.NewRouterForRegistry(nil, source, secrets.NewMemoryStore())
		return router.Limit(t.Context(), id, "stores", 50)
	}
	require.EqualValues(t, 3, limit(limitsApart{registry, map[string]int64{"stores": 3}, nil}))
	require.EqualValues(t, 50, limit(limitsApart{registry, nil, errors.New("no such column")}),
		"a tenant is served without them")

	registry.Set(id, tenancy.TenantRouting{Status: tenancy.StatusDeleted})
	require.EqualValues(t, 50, limit(limitsApart{registry, map[string]int64{"stores": 3}, nil}),
		"nobody asks for those of a tenant that is not served")
}
