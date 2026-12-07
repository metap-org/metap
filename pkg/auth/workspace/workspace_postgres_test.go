//go:build integration

package workspace_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/workspace"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/testkit"
)

func TestCreateFirstAdminMakesAnOwnerWithTheAdminRole(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	tenant := uuid.New()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	m, err := workspace.CreateFirstAdmin(ctx, tx, tenant, identity.NewMember{
		Email:    "boss@example.com",
		Password: "long-enough-pw",
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	roles, err := rolestore.GetRolesForUser(ctx, pool, tenant, m.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"admin"}, roles)
	owner, err := identity.OwnerID(ctx, pool, tenant)
	require.NoError(t, err)
	assert.Equal(t, m.ID, owner)
	_, err = identity.Authenticate(
		ctx,
		pool,
		"boss@example.com",
		"long-enough-pw",
		&tenant,
		time.Now(),
	)
	assert.NoError(t, err)
}
