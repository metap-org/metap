//go:build integration

package identity_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/testkit"
)

func addTenant(t *testing.T, pool *pgxpool.Pool, status, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := pool.Exec(context.Background(), `INSERT INTO control.tenants (id, tier, strategy, status, name)
		VALUES ($1, 'trial', 'schema', $2, $3)`, id, status, name)
	require.NoError(t, err)
	return id
}

// The same address in two tenants is two accounts, each with its own password (roadmap 128 P2).
func TestSameAddressInTwoTenantsIsTwoAccounts(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	acme := addTenant(t, pool, "active", "Acme")
	beta := addTenant(t, pool, "active", "Beta")
	gone := addTenant(t, pool, "suspended", "Gone")

	first, created, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: acme, Email: "Ann@Example.com", Password: "first-password"})
	require.NoError(t, err)
	assert.True(t, created)
	second, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: beta, Email: "ann@example.com", Password: "other-password"})
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID)
	assert.Equal(t, first.ID, first.IdentityID, "the account is its own identity")
	_, _, err = identity.AddMember(ctx, pool, identity.NewMember{TenantID: gone, Email: "ann@example.com", Password: "third-password"})
	require.NoError(t, err)

	_, _, err = identity.AddMember(ctx, pool, identity.NewMember{TenantID: acme, Email: "ANN@example.com"})
	assert.ErrorIs(t, err, identity.ErrAlreadyMember)

	// With a tenant, only that tenant's account and password count.
	_, err = identity.Authenticate(ctx, pool, "ann@example.com", "other-password", &acme, time.Now())
	assert.ErrorIs(t, err, identity.ErrInvalidCredentials)
	ident, err := identity.Authenticate(ctx, pool, "ANN@example.com", "other-password", &beta, time.Now())
	require.NoError(t, err)
	assert.Equal(t, second.ID, ident.ID)
	ident, err = identity.Authenticate(ctx, pool, "ann@example.com", "first-password", &acme, time.Now())
	require.NoError(t, err)
	assert.Equal(t, first.ID, ident.ID)

	// Without one, the account whose password fits is the one.
	ident, err = identity.Authenticate(ctx, pool, "ann@example.com", "other-password", nil, time.Now())
	require.NoError(t, err)
	assert.Equal(t, second.ID, ident.ID)

	ms, err := identity.Memberships(ctx, pool, ident.ID)
	require.NoError(t, err)
	require.Len(t, ms, 1)
	assert.Equal(t, "Beta", ms[0].TenantName)
	m, ok := identity.PickMembership(ms, nil, nil)
	require.True(t, ok)
	assert.Equal(t, second.ID, m.MemberID)

	// A password change in one tenant leaves the other alone.
	require.NoError(t, identity.SetPassword(ctx, pool, first.ID, "changed-password", time.Now()))
	_, err = identity.Authenticate(ctx, pool, "ann@example.com", "other-password", &beta, time.Now())
	require.NoError(t, err)
}

func TestLockoutAfterRepeatedWrongPasswords(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	tenant := addTenant(t, pool, "active", "Acme")
	_, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: tenant, Email: "bob@example.com", Password: "right-password"})
	require.NoError(t, err)

	now := time.Now()
	for i := 0; i < identity.MaxFailedLogins; i++ {
		_, err := identity.Authenticate(ctx, pool, "bob@example.com", "wrong", nil, now)
		assert.ErrorIs(t, err, identity.ErrInvalidCredentials)
	}
	// Locked: the right password is refused like a wrong one.
	_, err = identity.Authenticate(ctx, pool, "bob@example.com", "right-password", nil, now)
	assert.ErrorIs(t, err, identity.ErrInvalidCredentials)
	_, err = identity.Authenticate(ctx, pool, "bob@example.com", "wrong", nil, now)
	assert.ErrorIs(t, err, identity.ErrInvalidCredentials)

	_, err = identity.Authenticate(ctx, pool, "bob@example.com", "right-password", nil, now.Add(identity.LockoutDuration+time.Second))
	assert.NoError(t, err, "the lock expires")
}

func TestSessionsAreRevokedByDisableRemoveAndPasswordChange(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	tenant := addTenant(t, pool, "active", "Acme")
	m, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: tenant, Email: "cy@example.com", Password: "pw-123456"})
	require.NoError(t, err)

	issued := time.Now().Add(-time.Minute)
	require.NoError(t, identity.CheckSession(ctx, pool, tenant, m.ID, &issued))
	require.NoError(t, identity.CheckSession(ctx, pool, tenant, uuid.New(), nil), "a non-person subject passes")

	require.NoError(t, identity.SetMemberStatus(ctx, pool, tenant, m.ID, identity.StatusDisabled, time.Now()))
	assert.ErrorIs(t, identity.CheckSession(ctx, pool, tenant, m.ID, &issued), identity.ErrDisabled)
	_, err = identity.Authenticate(ctx, pool, "cy@example.com", "pw-123456", nil, time.Now())
	assert.ErrorIs(t, err, identity.ErrDisabled)
	ms, err := identity.Memberships(ctx, pool, m.IdentityID)
	require.NoError(t, err)
	assert.Empty(t, ms, "but the disabled membership is not offered")

	require.NoError(t, identity.SetMemberStatus(ctx, pool, tenant, m.ID, identity.StatusActive, time.Now()))
	assert.ErrorIs(t, identity.CheckSession(ctx, pool, tenant, m.ID, &issued), identity.ErrSessionRevoked,
		"re-enabling does not bring back the sessions disabling revoked")
	fresh := time.Now()
	require.NoError(t, identity.CheckSession(ctx, pool, tenant, m.ID, &fresh))

	changedAt := time.Now()
	require.NoError(t, identity.SetPassword(ctx, pool, m.IdentityID, "new-password", changedAt))
	before := changedAt.Add(-2 * time.Second)
	assert.ErrorIs(t, identity.CheckSession(ctx, pool, tenant, m.ID, &before), identity.ErrSessionRevoked)
	sameSecond := changedAt.Truncate(time.Second)
	assert.NoError(t, identity.CheckSession(ctx, pool, tenant, m.ID, &sameSecond),
		"the session handed back by the change, minted in the same second, survives")
	assert.ErrorIs(t, identity.CheckSession(ctx, pool, tenant, m.ID, nil), identity.ErrSessionRevoked,
		"a token without iat cannot prove it is newer")
	ok, err := identity.CheckPassword(ctx, pool, m.IdentityID, "new-password")
	require.NoError(t, err)
	assert.True(t, ok)

	require.NoError(t, identity.RemoveMember(ctx, pool, tenant, m.ID, time.Now()))
	assert.ErrorIs(t, identity.CheckSession(ctx, pool, tenant, m.ID, &fresh), identity.ErrDisabled)
	_, err = identity.GetMember(ctx, pool, tenant, m.ID)
	assert.ErrorIs(t, err, identity.ErrNotFound)
	// Removed people can be added back (a new membership).
	back, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: tenant, Email: "cy@example.com"})
	require.NoError(t, err)
	assert.NotEqual(t, m.ID, back.ID)
}

func TestListMembersSearchesFiltersPagesAndHidesServicePrincipals(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	tenant := addTenant(t, pool, "active", "Acme")
	other := addTenant(t, pool, "active", "Other")
	var ids []uuid.UUID
	for _, e := range []string{"dora@example.com", "eve@example.com", "fay@corp.io"} {
		m, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: tenant, Email: e, DisplayName: "Name " + e})
		require.NoError(t, err)
		ids = append(ids, m.ID)
	}
	_, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: other, Email: "zed@example.com"})
	require.NoError(t, err)
	_, _, err = identity.AddMember(ctx, pool, identity.NewMember{TenantID: tenant, Email: "client@service.internal",
		AuthProvider: identity.ServicePrincipalProvider, ExternalSubject: "client-1"})
	require.NoError(t, err)
	require.NoError(t, identity.SetMemberStatus(ctx, pool, tenant, ids[1], identity.StatusDisabled, time.Now()))

	all, total, err := identity.ListMembers(ctx, pool, tenant, identity.ListQuery{})
	require.NoError(t, err)
	assert.Equal(t, 3, total, "other tenants and service principals are not listed")
	assert.Equal(t, "dora@example.com", all[0].Email)
	assert.Equal(t, "Name dora@example.com", all[0].DisplayName)

	found, total, err := identity.ListMembers(ctx, pool, tenant, identity.ListQuery{Search: "EXAMPLE"})
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Len(t, found, 2)

	disabled, _, err := identity.ListMembers(ctx, pool, tenant, identity.ListQuery{Status: identity.StatusDisabled})
	require.NoError(t, err)
	require.Len(t, disabled, 1)
	assert.Equal(t, "eve@example.com", disabled[0].Email)

	page, total, err := identity.ListMembers(ctx, pool, tenant, identity.ListQuery{Offset: 1, Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	require.Len(t, page, 1)
	assert.Equal(t, "eve@example.com", page[0].Email)

	some, total, err := identity.ListMembers(ctx, pool, tenant, identity.ListQuery{IDs: []uuid.UUID{ids[2]}})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, "fay@corp.io", some[0].Email)

	none, total, err := identity.ListMembers(ctx, pool, tenant, identity.ListQuery{IDs: []uuid.UUID{}})
	require.NoError(t, err)
	assert.Zero(t, total, "an empty id filter (a role nobody has) matches nobody")
	assert.Empty(t, none)

	_, _, err = identity.ListMembers(ctx, pool, tenant, identity.ListQuery{Search: `100%_\`})
	require.NoError(t, err, "LIKE metacharacters are escaped")
}
