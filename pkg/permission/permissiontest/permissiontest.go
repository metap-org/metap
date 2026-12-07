// Package permissiontest is a policy store in memory, so a unit test runs metap's real permission
// rules without a database. An admin passes every check without a policy, as in production.
package permissiontest

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/permission"
)

// Store implements permission.PolicyStore. Err, when set, is returned by every read, to see what a
// handler does when permissions cannot be loaded.
type Store struct {
	mu   sync.Mutex
	rows []permission.PolicyRow
	Err  error
}

var _ permission.PolicyStore = (*Store)(nil)

// Allow lets role do actions ("read", "create", "update", "delete", an action's name) on entity.
func (s *Store) Allow(role, entity string, actions ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range actions {
		s.rows = append(s.rows, permission.PolicyRow{
			ID:       uuid.New(),
			Entity:   entity,
			Action:   a,
			Subject:  "context",
			Roles:    []string{role},
			HasRoles: true,
			Effect:   permission.EffectAllow,
		})
	}
}

func (s *Store) match(keep func(permission.PolicyRow) bool) ([]permission.PolicyRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return nil, s.Err
	}
	var out []permission.PolicyRow
	for _, r := range s.rows {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) FindContextPolicies(
	_ context.Context,
	_ uuid.UUID,
	entity, action string,
) ([]permission.PolicyRow, error) {
	return s.match(
		func(r permission.PolicyRow) bool { return r.Entity == entity && r.Action == action && r.Field == "" },
	)
}

func (s *Store) LoadAllPolicies(
	_ context.Context,
	_ uuid.UUID,
	entity string,
) ([]permission.PolicyRow, error) {
	return s.match(func(r permission.PolicyRow) bool { return r.Entity == entity })
}

func (s *Store) FindExplainPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity, action string,
	_ permission.ExplainOptions,
) ([]permission.PolicyRow, error) {
	return s.FindContextPolicies(ctx, tenantID, entity, action)
}

func (s *Store) ListPolicies(
	_ context.Context,
	_ uuid.UUID,
	entity string,
	hasEntity bool,
) ([]permission.PolicyRow, error) {
	return s.match(func(r permission.PolicyRow) bool { return !hasEntity || r.Entity == entity })
}

func (s *Store) CreatePolicy(
	_ context.Context,
	tenantID uuid.UUID,
	entity, action string,
	roles []string,
	hasRoles bool,
	condition *permission.PolicyCondition,
	createdBy *uuid.UUID,
	field string,
	_ *permission.PolicySubject,
	effect permission.PolicyEffect,
) (permission.PolicyRow, error) {
	row := permission.PolicyRow{
		ID:        uuid.New(),
		TenantID:  tenantID,
		Entity:    entity,
		Action:    action,
		Field:     field,
		Subject:   "context",
		Roles:     slices.Clone(roles),
		HasRoles:  hasRoles,
		Condition: condition,
		CreatedBy: createdBy,
		Effect:    effect,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, row)
	return row, nil
}

func (s *Store) DeletePolicy(_ context.Context, _, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = slices.DeleteFunc(s.rows, func(r permission.PolicyRow) bool { return r.ID == id })
	return nil
}

func (s *Store) SyncBasicPolicies(
	context.Context,
	uuid.UUID,
	string,
	[]permission.RoleActionGrant,
	*uuid.UUID,
) ([]permission.PolicyRow, error) {
	return nil, errors.New("permissiontest: SyncBasicPolicies is not supported; use Allow")
}
