//go:build integration

package web_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

// The emailed link reopens a workspace whose deletion was requested, once, with no session.
func TestCancelWorkspaceDeletionByLink(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	lifecycle := tenancy.NewMemoryLifecycle()
	now := time.Now()
	require.NoError(
		t,
		lifecycle.RequestDeletion(ctx, tenant, now, tenancy.DefaultDeletionRetention),
	)
	token, err := identity.CreateDeletionCancelToken(
		ctx,
		pool,
		tenant,
		now.Add(tenancy.DefaultDeletionRetention),
	)
	require.NoError(t, err)

	state, _ := newTestState(t, pool, httpTestEntity())
	state.DefaultTenant = tenant
	state.Lifecycle = lifecycle
	base := startTestServer(t, state, nil)

	res := doRequest(
		t,
		"POST",
		base+"/auth/workspace-deletion/cancel",
		"",
		map[string]any{"token": "nope"},
	)
	assert.Equal(t, 400, res.StatusCode)
	res = doRequest(
		t,
		"POST",
		base+"/auth/workspace-deletion/cancel",
		"",
		map[string]any{"token": token},
	)
	require.Equal(t, 200, res.StatusCode)
	_, scheduled := lifecycle.DeletionAt(tenant)
	assert.False(t, scheduled, "the link reopened the workspace")
	res = doRequest(
		t,
		"POST",
		base+"/auth/workspace-deletion/cancel",
		"",
		map[string]any{"token": token},
	)
	assert.Equal(t, 400, res.StatusCode, "a link works once")
}

// failingLifecycle answers every cancel with err, as a tenancy service that refuses or is down would.
type failingLifecycle struct {
	tenancy.NoLifecycle
	err error
}

func (f failingLifecycle) CancelDeletion(
	context.Context,
	uuid.UUID,
	time.Time,
) error {
	return f.err
}

// A cancel link whose workspace is no longer in a state to reopen is an invalid link (400); a
// tenancy service that cannot be asked is a server error (500), never "invalid link".
func TestCancelByLinkSeparatesAWrongStateFromAnUnreachableLifecycle(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"wrong state", tenancy.ErrWrongState, 400},
		{"unreachable", errors.New("tenant-manager unreachable"), 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant := uuid.New()
			token, err := identity.CreateDeletionCancelToken(
				ctx,
				pool,
				tenant,
				time.Now().Add(time.Hour),
			)
			require.NoError(t, err)
			state, _ := newTestState(t, pool, httpTestEntity())
			state.DefaultTenant = tenant
			state.Lifecycle = failingLifecycle{err: tc.err}
			base := startTestServer(t, state, nil)
			res := doRequest(
				t,
				"POST",
				base+"/auth/workspace-deletion/cancel",
				"",
				map[string]any{"token": token},
			)
			assert.Equal(t, tc.status, res.StatusCode)
		})
	}
}

// A tenant with accounts in its own database is suspended while its deletion waits, so nothing serves that
// database. The link has to work all the same, on whatever host it is opened.
func TestCancelByLinkReachesTheDatabaseOfASuspendedTenant(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant, other := uuid.New(), uuid.New()
	registry := tenancy.NewMemoryRegistry()
	databases := map[uuid.UUID]*pgxpool.Pool{}
	set := func(id uuid.UUID, status tenancy.TenantStatus) {
		registry.Set(id, tenancy.TenantRouting{
			Status:   status,
			Strategy: tenancy.DedicatedDbStrategy(databaseSecret(id)),
		})
	}
	for _, id := range []uuid.UUID{tenant, other} {
		address := testkit.NewDatabaseURL(t)
		t.Setenv(databaseSecret(id), address)
		own, err := pgxpool.New(ctx, address)
		require.NoError(t, err)
		t.Cleanup(own.Close)
		databases[id] = own
		set(id, tenancy.StatusSuspended)
	}
	now := time.Now()
	issue := func(id uuid.UUID) string {
		token, err := identity.CreateDeletionCancelToken(ctx, databases[id], id, now.Add(time.Hour))
		require.NoError(t, err)
		return token
	}

	lifecycle := &awayLifecycle{MemoryLifecycle: tenancy.NewMemoryLifecycle()}
	require.NoError(t, lifecycle.RequestDeletion(ctx, tenant, now, time.Hour))
	require.NoError(t, lifecycle.RequestDeletion(ctx, other, now, time.Hour))
	state, _ := newTestState(t, pool, httpTestEntity())
	state.Router = tenancy.NewRouter(pool, tenancy.NewRegistryCache(registry), secrets.EnvStore{})
	state.Router.KeepIdentityWithTenant()
	state.Lifecycle = lifecycle
	base := startTestServer(t, state, nil)
	cancel := func(token string) int {
		return doRequest(t, "POST", base+"/auth/workspace-deletion/cancel", "",
			map[string]any{"token": token}).StatusCode
	}
	scheduled := func(id uuid.UUID) bool {
		_, waits := lifecycle.DeletionAt(id)
		return waits
	}

	token := issue(tenant)
	_, secret, _ := strings.Cut(token, ".")
	assert.Equal(
		t,
		400,
		cancel(other.String()+"."+secret),
		"a link for one tenant is none for another",
	)
	assert.Equal(t, 400, cancel(uuid.NewString()+"."+secret))
	assert.True(t, scheduled(other))

	lifecycle.away = errors.New("connection refused")
	assert.Equal(t, 500, cancel(token))
	lifecycle.away = nil
	assert.Equal(t, 200, cancel(token), "a failure of ours does not use the link up")
	assert.False(t, scheduled(tenant))
	assert.True(t, scheduled(other))
	assert.Equal(t, 400, cancel(token), "a link works once")

	late := uuid.New()
	databases[late] = databases[tenant]
	t.Setenv(databaseSecret(late), os.Getenv(databaseSecret(tenant)))
	set(late, tenancy.StatusDeleted)
	assert.Equal(t, 400, cancel(issue(late)), "deleted for good")
}

func databaseSecret(tenant uuid.UUID) string {
	return "METAP_TEST_DELETION_DSN_" + strings.ReplaceAll(tenant.String(), "-", "")
}

// awayLifecycle is a tenancy service that can go away.
type awayLifecycle struct {
	*tenancy.MemoryLifecycle
	away error
}

func (l *awayLifecycle) CancelDeletion(ctx context.Context, tenant uuid.UUID, now time.Time) error {
	if l.away != nil {
		return l.away
	}
	return l.MemoryLifecycle.CancelDeletion(ctx, tenant, now)
}
