//go:build integration

package identity_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/testkit"
)

// A connection's subject finds the one member it is tied to; a member may be tied to several
// connections, a subject to one member only.
func TestALinkedSubjectFindsItsMember(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	tenant := uuid.New()
	var okta, entra uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO meta_sso_connections (name, protocol)
		VALUES ('Okta', 'oidc') RETURNING id`).Scan(&okta))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO meta_sso_connections (name, protocol)
		VALUES ('Entra', 'oidc') RETURNING id`).Scan(&entra))
	bob, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: tenant,
		Email:    "bob@acme.io",
	})
	require.NoError(t, err)
	ann, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: tenant,
		Email:    "ann@acme.io",
	})
	require.NoError(t, err)

	none, err := identity.FindLinkedMember(ctx, pool, tenant, okta, "sub-1")
	require.NoError(t, err)
	assert.Nil(t, none)

	require.NoError(t, identity.LinkIdentity(ctx, pool, bob.ID, okta, "sub-1"))
	require.NoError(t, identity.LinkIdentity(ctx, pool, bob.ID, okta, "sub-1"), "again is a no-op")
	require.NoError(t, identity.LinkIdentity(ctx, pool, bob.ID, entra, "sub-9"))
	require.NoError(t, identity.LinkIdentity(ctx, pool, ann.ID, entra, "sub-1"),
		"the same subject at another connection is another person")
	assert.ErrorIs(
		t,
		identity.LinkIdentity(ctx, pool, ann.ID, okta, "sub-1"),
		identity.ErrAlreadyMember,
	)

	got, err := identity.FindLinkedMember(ctx, pool, tenant, okta, "sub-1")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, bob.ID, got.ID)
	assert.Equal(t, tenant, got.TenantID)
	got, err = identity.FindLinkedMember(ctx, pool, tenant, entra, "sub-1")
	require.NoError(t, err)
	assert.Equal(t, ann.ID, got.ID)
}
