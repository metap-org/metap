//go:build integration

package authctx

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/policypg"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

// One process changes roles and policies, and another one, which holds the old ones for an hour, has the
// new ones with its next request.
func TestAChangeAppliesWithTheNextRequestOfAnyProcess(t *testing.T) {
	ctx, pool := context.Background(), testkit.NewPostgres(t)
	tenant, now := uuid.New(), time.Now()
	m, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: tenant, Email: "versions@example.com", Password: "right-password-1",
	})
	require.NoError(t, err)
	session, err := identity.CreateSession(ctx, pool, identity.NewSession{
		AccountID: m.AccountID, MemberID: m.ID, TenantID: tenant, TTL: time.Hour,
	}, now)
	require.NoError(t, err)

	router := tenancy.NewSingleDatabaseRouter(pool, nil)
	store := policypg.NewPostgresPolicyStore(router)
	policies := permission.NewMatrixStore(store, store.LoadContextPolicies, time.Hour)
	policies.(*permission.MatrixStore).CacheSnapshots()
	roles := NewRolesCache(time.Hour)
	from := Sources{Roles: roles, Versions: NewVersions(roles, policies)}
	sid := session.String()
	request := func() (held []string, checks, snapshot int) {
		t.Helper()
		rc, err := ResolveRequestContext(ctx, router, tenant, m.ID, "f", &now, &sid, from)
		require.NoError(t, err)
		found, err := policies.FindContextPolicies(ctx, tenant, "a.b", "read")
		require.NoError(t, err)
		all, err := policies.LoadAllPolicies(ctx, tenant, "a.b")
		require.NoError(t, err)
		return rc.Roles, len(found), len(all)
	}
	held, checks, snapshot := request()
	require.Empty(t, held)
	require.Zero(t, checks+snapshot)

	// Plain SQL, as this process must not hear of it in any other way.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(
		ctx,
		`INSERT INTO meta_roles (name, label) VALUES ('viewer', 'Viewer') ON CONFLICT DO NOTHING`,
	)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO meta_user_roles (user_id, role) VALUES ($1, 'viewer')`, m.ID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO meta_policies (entity, action, roles, subject, effect)
		VALUES ('a.b', 'read', '["viewer"]', 'context', 'allow')`)
	require.NoError(t, err)
	held, checks, snapshot = request()
	require.Empty(t, held, "not committed yet")
	require.Zero(t, checks+snapshot)
	require.NoError(t, tx.Commit(ctx))

	held, checks, snapshot = request()
	require.Equal(t, []string{"viewer"}, held)
	require.Equal(t, []int{1, 1}, []int{checks, snapshot})

	_, err = pool.Exec(ctx, `DELETE FROM meta_user_roles WHERE user_id = $1`, m.ID)
	require.NoError(t, err)
	held, _, _ = request()
	require.Empty(t, held, "a role that was taken away")

	loads := pool.Stat().AcquireCount()
	request()
	require.Equal(
		t,
		int64(1),
		pool.Stat().AcquireCount()-loads,
		"with nothing changed only the session is read",
	)

	// A restored database has a lower number.
	_, err = pool.Exec(ctx, `ALTER TABLE meta_user_roles DISABLE TRIGGER permission_changed;
		INSERT INTO meta_user_roles (user_id, role) SELECT id, 'viewer' FROM meta_users;
		UPDATE meta_permission_version SET version = 1`)
	require.NoError(t, err)
	held, _, _ = request()
	require.Equal(t, []string{"viewer"}, held)
}
