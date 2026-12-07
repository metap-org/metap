//go:build integration

package action

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/stretchr/testify/require"
)

// A record policy may look one hop through a reference ("parentId.name"): the related record is
// read for the decision, and the record handed back still holds the id.
func TestARecordPolicyCanReadThroughAReference(t *testing.T) {
	pool := testPool(t)
	tenantID := uuid.New()
	defer cleanupTenant(t, pool, tenantID)
	ctx := context.Background()
	admin := adminContext(tenantID)
	svc := newCrudService(pool, parentEntity(), childEntity())

	child := func(parentName string) Record {
		parent, err := svc.Create(ctx, "test.parents", Object{"name": raw(parentName)}, admin, nil)
		require.NoError(t, err)
		created, err := svc.Create(
			ctx,
			"test.children",
			Object{"parentId": raw(parent.ID.String())},
			admin,
			nil,
		)
		require.NoError(t, err)
		return created
	}
	ours, theirs := child("Acme"), child("Other")

	perms := testPermissions(pool)
	subject := permission.SubjectRecord
	condition := permission.AttributeCondition(
		"parentId.name",
		permission.OpEq,
		permission.LiteralValue(raw("Acme")),
	)
	for _, p := range []struct {
		condition *permission.PolicyCondition
		subject   *permission.PolicySubject
	}{{}, {&condition, &subject}} {
		_, err := perms.CreatePolicy(
			ctx,
			tenantID,
			permission.NewPolicy{
				Entity:    "test.children",
				Action:    "read",
				Roles:     []string{"member"},
				HasRoles:  true,
				Condition: p.condition,
				Subject:   p.subject,
				Effect:    permission.EffectAllow,
			},
		)
		require.NoError(t, err)
	}
	member := &permission.RequestContext{
		TenantID: tenantID.String(),
		UserID:   uuid.NewString(),
		Roles:    []string{"member"},
		HasRoles: true,
	}

	got, err := svc.Get(ctx, "test.children", ours.ID, member)
	require.NoError(t, err)
	require.JSONEq(t, string(ours.Data["parentId"]), string(got.Record.Data["parentId"]))

	_, err = svc.Get(ctx, "test.children", theirs.ID, member)
	require.Error(t, err)
}
