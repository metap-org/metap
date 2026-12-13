//go:build integration

package web_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/tenancy"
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
