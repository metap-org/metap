package permission

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/kit/standard"
	mcache "github.com/metap-org/metap/pkg/permission/cache"
)

type PermissionService struct {
	store PolicyStore
	cache mcache.Cache // nil by default — every call site queries PolicyStore fresh
}

func NewPermissionService(store PolicyStore) *PermissionService {
	return &PermissionService{store: store}
}

func NewPermissionServiceWithCache(store PolicyStore, cache mcache.Cache) *PermissionService {
	return &PermissionService{
		store: store,
		cache: cache,
	}
}

func policiesCacheKey(entity string) string { return "policies:" + entity }

// ScopedTenant: RequestContext.TenantID is required and always derived from a verified JWT by
// the auth hook before this is ever called.
func (s *PermissionService) ScopedTenant(ctx *RequestContext) (uuid.UUID, error) {
	if ctx.TenantID == "" {
		return uuid.UUID{}, fmt.Errorf(
			"RequestContext.TenantID is required but was missing or empty",
		)
	}
	return uuid.Parse(ctx.TenantID)
}

func (s *PermissionService) checkAction(
	goCtx context.Context,
	ctx *RequestContext,
	entityName string,
	action EntityAction,
) (PermissionDecision, error) {
	userID := ctx.UserID
	if userID == "" {
		userID = "unknown"
	}

	// Before the admin bypass on purpose: an OAuth2 scope narrows even an admin user's own
	// access.
	if !ctx.ScopePermits(entityName, action) {
		slog.Warn(
			"denied: OAuth2 scope does not cover this entity/action",
			"entity",
			entityName,
			"action",
			action.String(),
			"user_id",
			userID,
		)
		return Forbidden(), nil
	}

	if ctx.IsAdmin() {
		slog.Debug(
			"allowed: admin role",
			"entity",
			entityName,
			"action",
			action.String(),
			"user_id",
			userID,
		)
		return Allowed(), nil
	}

	tenantID, err := s.ScopedTenant(ctx)
	if err != nil {
		return PermissionDecision{}, err
	}
	rows, err := s.store.FindContextPolicies(goCtx, tenantID, entityName, action.String())
	if err != nil {
		return PermissionDecision{}, err
	}

	// The tenant-wide group first (exactly the behaviour before scoped roles existed), then every
	// scoped group: the entity level is open when some group allows it. Which RECORDS that
	// reaches is decided later, per record, by the snapshot (roadmap 115 M1).
	groups := ctx.RoleGroups()
	switch EvaluatePolicies(rows, ctx, nil, false) {
	case VerdictAllow:
		slog.Debug(
			"allowed: policy matched",
			"entity",
			entityName,
			"action",
			action.String(),
			"user_id",
			userID,
		)
		return Allowed(), nil
	case VerdictDeny:
		if len(groups) == 1 {
			slog.Warn(
				"denied: an explicit deny policy matched",
				"entity",
				entityName,
				"action",
				action.String(),
				"user_id",
				userID,
			)
			return Forbidden(), nil
		}
	}
	for _, g := range groups[1:] {
		gctx := ctx.WithRoles(g.Roles)
		if gctx.IsAdmin() || EvaluatePolicies(rows, gctx, nil, false) == VerdictAllow {
			slog.Debug(
				"allowed: policy matched in a scoped role group",
				"entity",
				entityName,
				"action",
				action.String(),
				"user_id",
				userID,
			)
			return Allowed(), nil
		}
	}
	slog.Warn(
		"denied: no policy matched (default-deny for non-admin)",
		"entity",
		entityName,
		"action",
		action.String(),
		"user_id",
		userID,
		"policy_count",
		len(rows),
	)
	return Forbidden(), nil
}

func (s *PermissionService) CanReadEntity(
	ctx context.Context,
	rc *RequestContext,
	entity string,
) (PermissionDecision, error) {
	return s.checkAction(ctx, rc, entity, ActionRead)
}

func (s *PermissionService) CanCreateEntity(
	ctx context.Context,
	rc *RequestContext,
	entity string,
) (PermissionDecision, error) {
	return s.checkAction(ctx, rc, entity, ActionCreate)
}

func (s *PermissionService) CanUpdateEntity(
	ctx context.Context,
	rc *RequestContext,
	entity string,
) (PermissionDecision, error) {
	return s.checkAction(ctx, rc, entity, ActionUpdate)
}

func (s *PermissionService) CanDeleteEntity(
	ctx context.Context,
	rc *RequestContext,
	entity string,
) (PermissionDecision, error) {
	return s.checkAction(ctx, rc, entity, ActionDelete)
}

func (s *PermissionService) CanTransitionEntity(
	ctx context.Context,
	rc *RequestContext,
	entity string,
) (PermissionDecision, error) {
	return s.checkAction(ctx, rc, entity, ActionTransition)
}

// CanTransitionAction is the entity-level check for one workflow action: policies on the plain
// `transition` action grant (or deny) every action, as before; policies on
// TransitionActionPolicy(action), e.g. `transition:approve`, grant or deny only that one. Both
// sets are evaluated together, so an explicit deny on either wins, and a role holding only
// `transition:submit` can submit but not approve. Same OAuth2-scope-first, admin-bypass order
// as checkAction.
func (s *PermissionService) CanTransitionAction(
	goCtx context.Context,
	ctx *RequestContext,
	entityName, action string,
) (PermissionDecision, error) {
	if !ctx.ScopePermits(entityName, ActionTransition) {
		return Forbidden(), nil
	}
	if ctx.IsAdmin() {
		return Allowed(), nil
	}
	tenantID, err := s.ScopedTenant(ctx)
	if err != nil {
		return PermissionDecision{}, err
	}
	generic, err := s.store.FindContextPolicies(
		goCtx,
		tenantID,
		entityName,
		ActionTransition.String(),
	)
	if err != nil {
		return PermissionDecision{}, err
	}
	specific, err := s.store.FindContextPolicies(
		goCtx,
		tenantID,
		entityName,
		TransitionActionPolicy(action),
	)
	if err != nil {
		return PermissionDecision{}, err
	}
	return contextVerdictGroups(append(generic, specific...), ctx), nil
}

// CanRunAction decides whether the caller may run a declared entity action. The tenant's policies
// on ActionPolicy(action) decide when it has any (allow with no matching deny, as everywhere);
// otherwise the roles the action declares (defaultRoles) do. An action that declares no roles and
// has no policy is open to any signed-in caller. The admin role always may. Same entity-level
// question as the CanXEntity checks, from the same in-memory rows.
func (s *PermissionService) CanRunAction(
	goCtx context.Context,
	ctx *RequestContext,
	entityName, action string,
	defaultRoles []string,
) (PermissionDecision, error) {
	if ctx.IsAdmin() {
		return Allowed(), nil
	}
	tenantID, err := s.ScopedTenant(ctx)
	if err != nil {
		return PermissionDecision{}, err
	}
	rows, err := s.store.FindContextPolicies(goCtx, tenantID, entityName, ActionPolicy(action))
	if err != nil {
		return PermissionDecision{}, err
	}
	if len(rows) > 0 {
		return contextVerdictGroups(rows, ctx), nil
	}
	if len(defaultRoles) == 0 {
		return Allowed(), nil
	}
	for _, g := range ctx.RoleGroups() {
		for _, role := range g.Roles {
			for _, want := range defaultRoles {
				if role == want {
					return Allowed(), nil
				}
			}
		}
	}
	return Forbidden(), nil
}

// contextVerdictGroups is contextVerdict over every role group: allowed when any group is.
func contextVerdictGroups(rows []PolicyRow, ctx *RequestContext) PermissionDecision {
	if contextVerdict(rows, ctx).Allowed {
		return Allowed()
	}
	groups := ctx.RoleGroups()
	for _, g := range groups[1:] {
		gctx := ctx.WithRoles(g.Roles)
		if gctx.IsAdmin() || contextVerdict(rows, gctx).Allowed {
			return Allowed()
		}
	}
	return Forbidden()
}

// contextVerdict turns a set of context-subject policies into a decision: allow only on an
// explicit allow with no matching deny; anything else is the default deny.
func contextVerdict(rows []PolicyRow, ctx *RequestContext) PermissionDecision {
	if EvaluatePolicies(rows, ctx, nil, false) == VerdictAllow {
		return Allowed()
	}
	return Forbidden()
}

func (s *PermissionService) LoadSnapshot(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
) (*PermissionSnapshot, error) {
	if s.cache == nil {
		return LoadPermissionSnapshot(ctx, s.store, tenantID, entity)
	}

	key := policiesCacheKey(entity)
	if bytes, ok, err := s.cache.Get(ctx, tenantID, key); err == nil && ok {
		var rows []PolicyRow
		if jerr := json.Unmarshal(bytes, &rows); jerr == nil {
			return PermissionSnapshotFromRows(rows), nil
		}
		slog.Warn(
			"policy cache entry failed to deserialize, falling back to store",
			standard.LogTenantID,
			tenantID,
			"entity",
			entity,
		)
	} else if err != nil {
		slog.Warn(
			"policy cache read failed, falling back to store",
			standard.LogTenantID,
			tenantID,
			"entity",
			entity,
			standard.LogError,
			err,
		)
	}

	rows, err := s.store.LoadAllPolicies(ctx, tenantID, entity)
	if err != nil {
		return nil, err
	}
	if bytes, err := json.Marshal(rows); err == nil {
		if err := s.cache.Set(ctx, tenantID, key, bytes); err != nil {
			slog.Warn(
				"policy cache write failed (non-fatal)",
				standard.LogTenantID,
				tenantID,
				"entity",
				entity,
				standard.LogError,
				err,
			)
		}
	}
	return PermissionSnapshotFromRows(rows), nil
}

func (s *PermissionService) ListPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
	hasEntity bool,
) ([]PolicyRow, error) {
	return s.store.ListPolicies(ctx, tenantID, entity, hasEntity)
}

// NewPolicy is a policy to create. HasRoles false means the policy applies whatever the roles;
// Field names the one field it is about; Subject says what the condition reads.
type NewPolicy struct {
	Entity    string
	Action    string
	Roles     []string
	HasRoles  bool
	Condition *PolicyCondition
	CreatedBy *uuid.UUID
	Field     string
	Subject   *PolicySubject
	Effect    PolicyEffect
}

func (s *PermissionService) CreatePolicy(
	ctx context.Context,
	tenantID uuid.UUID,
	p NewPolicy,
) (PolicyRow, error) {
	entity, action, roles, hasRoles, condition, createdBy, field, subject, effect := p.Entity, p.Action, p.Roles, p.HasRoles, p.Condition, p.CreatedBy, p.Field, p.Subject, p.Effect
	row, err := s.store.CreatePolicy(
		ctx,
		tenantID,
		NewPolicy{
			Entity:    entity,
			Action:    action,
			Roles:     roles,
			HasRoles:  hasRoles,
			Condition: condition,
			CreatedBy: createdBy,
			Field:     field,
			Subject:   subject,
			Effect:    effect,
		},
	)
	if err != nil {
		return PolicyRow{}, err
	}
	s.invalidatePoliciesCache(ctx, tenantID, entity)
	return row, nil
}

func (s *PermissionService) SyncBasicPolicies(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
	grants []RoleActionGrant,
	createdBy *uuid.UUID,
) ([]PolicyRow, error) {
	rows, err := s.store.SyncBasicPolicies(ctx, tenantID, entity, grants, createdBy)
	if err != nil {
		return nil, err
	}
	s.invalidatePoliciesCache(ctx, tenantID, entity)
	return rows, nil
}

func (s *PermissionService) DeletePolicy(ctx context.Context, tenantID, id uuid.UUID) error {
	if s.cache != nil {
		if rows, err := s.store.ListPolicies(ctx, tenantID, "", false); err == nil {
			for _, row := range rows {
				if row.ID == id {
					s.invalidatePoliciesCache(ctx, tenantID, row.Entity)
					break
				}
			}
		}
	}
	return s.store.DeletePolicy(ctx, tenantID, id)
}

func (s *PermissionService) invalidatePoliciesCache(
	ctx context.Context,
	tenantID uuid.UUID,
	entity string,
) {
	if s.cache == nil {
		return
	}
	if err := s.cache.Invalidate(ctx, tenantID, policiesCacheKey(entity)); err != nil {
		slog.Warn(
			"policy cache invalidate failed (non-fatal, entry will expire via TTL)",
			standard.LogTenantID,
			tenantID,
			"entity",
			entity,
			standard.LogError,
			err,
		)
	}
}

// ExplainTarget is the access being explained: an action on an entity, optionally on one field,
// and optionally against one record.
type ExplainTarget struct {
	Entity    string
	Action    string
	Field     string
	HasField  bool
	Record    JsonObject
	HasRecord bool
}

func (s *PermissionService) Explain(
	ctx context.Context,
	rc *RequestContext,
	target ExplainTarget,
) (PolicyExplanation, error) {
	entity, action, field, hasField, record, hasRecord := target.Entity, target.Action, target.Field, target.HasField, target.Record, target.HasRecord
	tenantID, err := s.ScopedTenant(rc)
	if err != nil {
		return PolicyExplanation{}, err
	}

	var opts ExplainOptions
	switch {
	case hasField:
		opts = ExplainOptions{Field: field}
	case hasRecord:
		subject := SubjectRecord
		opts = ExplainOptions{Subject: &subject}
	}

	rows, err := s.store.FindExplainPolicies(ctx, tenantID, entity, action, opts)
	if err != nil {
		return PolicyExplanation{}, err
	}
	return ExplainPolicies(rows, rc, record, hasRecord), nil
}
