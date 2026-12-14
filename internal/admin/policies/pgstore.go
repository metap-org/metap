package policies

import (
	"context"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/permission"
)

// PgStore is the policy store behind permission.PermissionService.
type PgStore struct{ perms *permission.PermissionService }

// PgStore is checked against the interface at compile time.
var _ PolicyRepository = (*PgStore)(nil)

func NewPgStore(perms *permission.PermissionService) *PgStore { return &PgStore{perms: perms} }

func (s *PgStore) List(
	ctx context.Context,
	tenant uuid.UUID,
	entity string,
	hasEntity bool,
) ([]permission.PolicyRow, error) {
	return s.perms.ListPolicies(ctx, tenant, entity, hasEntity)
}

func (s *PgStore) Create(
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

func (s *PgStore) Sync(
	ctx context.Context,
	tenant uuid.UUID,
	entity string,
	grants []permission.RoleActionGrant,
	by *uuid.UUID,
) ([]permission.PolicyRow, error) {
	return s.perms.SyncBasicPolicies(ctx, tenant, entity, grants, by)
}

func (s *PgStore) Delete(ctx context.Context, tenant, id uuid.UUID) error {
	return s.perms.DeletePolicy(ctx, tenant, id)
}

func (s *PgStore) Explain(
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
