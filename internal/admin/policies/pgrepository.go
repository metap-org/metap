package policies

import (
	"context"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/permission"
)

// PgPolicyRepository is the policy store behind permission.PermissionService.
type PgPolicyRepository struct{ perms *permission.PermissionService }

// PgPolicyRepository is checked against the interface at compile time.
var _ PolicyRepository = (*PgPolicyRepository)(nil)

func NewPgPolicyRepository(perms *permission.PermissionService) *PgPolicyRepository {
	return &PgPolicyRepository{perms: perms}
}

func (s *PgPolicyRepository) List(
	ctx context.Context,
	tenant uuid.UUID,
	entity string,
	hasEntity bool,
) ([]permission.PolicyRow, error) {
	return s.perms.ListPolicies(ctx, tenant, entity, hasEntity)
}

func (s *PgPolicyRepository) Create(
	ctx context.Context,
	tenant uuid.UUID,
	in NewPolicy,
) (permission.PolicyRow, error) {
	return s.perms.CreatePolicy(
		ctx,
		tenant,
		permission.NewPolicy{
			Entity:    in.Entity,
			Action:    in.Action,
			Roles:     in.Roles,
			HasRoles:  in.HasRoles,
			Condition: in.Condition,
			CreatedBy: in.By,
			Field:     in.Field,
			Subject:   &in.Subject,
			Effect:    in.Effect,
		},
	)
}

func (s *PgPolicyRepository) Sync(
	ctx context.Context,
	tenant uuid.UUID,
	entity string,
	grants []permission.RoleActionGrant,
	by *uuid.UUID,
) ([]permission.PolicyRow, error) {
	return s.perms.SyncBasicPolicies(ctx, tenant, entity, grants, by)
}

func (s *PgPolicyRepository) Delete(ctx context.Context, tenant, id uuid.UUID) error {
	return s.perms.DeletePolicy(ctx, tenant, id)
}

func (s *PgPolicyRepository) Explain(
	ctx context.Context,
	rc *permission.RequestContext,
	target permission.ExplainTarget,
) (permission.PolicyExplanation, error) {
	entity, action, field, hasField, record, hasRecord := target.Entity, target.Action, target.Field, target.HasField, target.Record, target.HasRecord
	return s.perms.Explain(ctx, rc, permission.ExplainTarget{
		Entity:    entity,
		Action:    action,
		Field:     field,
		HasField:  hasField,
		Record:    record,
		HasRecord: hasRecord,
	})
}
