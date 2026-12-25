package virtual

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

// ScopeResolver is the part of permission.PermissionService the access options need.
type ScopeResolver interface {
	CanReadEntity(
		ctx context.Context,
		rc *permission.RequestContext,
		entity string,
	) (permission.PermissionDecision, error)
	CanCreateEntity(
		ctx context.Context,
		rc *permission.RequestContext,
		entity string,
	) (permission.PermissionDecision, error)
	CanUpdateEntity(
		ctx context.Context,
		rc *permission.RequestContext,
		entity string,
	) (permission.PermissionDecision, error)
	CanDeleteEntity(
		ctx context.Context,
		rc *permission.RequestContext,
		entity string,
	) (permission.PermissionDecision, error)
	LoadSnapshot(
		ctx context.Context,
		tenantID uuid.UUID,
		entity string,
	) (*permission.PermissionSnapshot, error)
	ScopeFor(
		ctx context.Context,
		rc *permission.RequestContext,
		resource, verb string,
	) (scope.Scope, permission.PermissionDecision, error)
	ScopedTenant(rc *permission.RequestContext) (uuid.UUID, error)
}

// Access decides who may read an entity and which scope they read it through. There is no
// default: an entity without one does not declare.
type Access interface {
	authorize(
		ctx context.Context,
		p ScopeResolver,
		def *metadata.EntityDefinition,
		rc *permission.RequestContext,
		verb permission.EntityAction,
	) (scope.Scope, error)
	// writable reports whether the option can gate a write; AccessByResource only reads.
	writable() bool
}

type accessFunc struct {
	fn    func(ctx context.Context, p ScopeResolver, def *metadata.EntityDefinition, rc *permission.RequestContext, verb permission.EntityAction) (scope.Scope, error)
	write bool
}

func (f accessFunc) authorize(
	ctx context.Context,
	p ScopeResolver,
	def *metadata.EntityDefinition,
	rc *permission.RequestContext,
	verb permission.EntityAction,
) (scope.Scope, error) {
	return f.fn(ctx, p, def, rc, verb)
}

func (f accessFunc) writable() bool { return f.write }

func forbidden() error { return action.NewError(http.StatusForbidden, errcode.Forbidden, "") }

// AccessByRoles lets a caller in when they hold one of roles tenant-wide (an admin always may).
// The scope is the caller's tenant: roles scoped to a resource set do not count here.
func AccessByRoles(roles ...string) Access {
	return accessFunc{
		write: true,
		fn: func(_ context.Context, p ScopeResolver, _ *metadata.EntityDefinition, rc *permission.RequestContext, _ permission.EntityAction) (scope.Scope, error) {
			if _, err := p.ScopedTenant(rc); err != nil {
				return scope.Scope{}, err
			}
			if rc.IsAdmin() {
				return scope.All(), nil
			}
			for _, have := range rc.Roles {
				for _, want := range roles {
					if have == want {
						return scope.All(), nil
					}
				}
			}
			return scope.Scope{}, forbidden()
		},
	}
}

// AccessByResource gates on a declared permission resource (permission.DeclareResource): the
// caller reads what the policies for resource:<name> grant them, tenant-wide or only on the
// scopes a scoped role covers. The returned scope is what the Repository must honour.
func AccessByResource(name, verb string) Access {
	return accessFunc{
		fn: func(ctx context.Context, p ScopeResolver, _ *metadata.EntityDefinition, rc *permission.RequestContext, _ permission.EntityAction) (scope.Scope, error) {
			s, decision, err := p.ScopeFor(ctx, rc, name, verb)
			if err != nil {
				return scope.Scope{}, err
			}
			if !decision.Allowed {
				return scope.Scope{}, forbidden()
			}
			return s, nil
		},
	}
}

// AccessByEntity gates on the entity's own RBAC matrix, the one an admin edits in the role editor
// (read on this entity). A caller with tenant-wide read reads the whole tenant; one who holds the
// read only through roles scoped to a resource set reads those sets, provided the entity declares
// Scopes for them. Record- and field-level policies do not apply to a virtual entity.
func AccessByEntity() Access {
	return accessFunc{
		write: true,
		fn: func(ctx context.Context, p ScopeResolver, def *metadata.EntityDefinition, rc *permission.RequestContext, verb permission.EntityAction) (scope.Scope, error) {
			tenant, err := p.ScopedTenant(rc)
			if err != nil {
				return scope.Scope{}, err
			}
			if len(rc.ScopedRoles) == 0 {
				d, err := canDo(ctx, p, rc, def.Name, verb)
				if err != nil {
					return scope.Scope{}, err
				}
				if !d.Allowed {
					return scope.Scope{}, forbidden()
				}
				return scope.All(), nil
			}
			snap, err := permission.SnapshotFor(ctx, p, rc, tenant, def.Name)
			if err != nil {
				return scope.Scope{}, err
			}
			plan, _ := snap.PlanAccess(rc, def.Name, verb)
			s, err := ScopeFromPlan(plan, def.Scopes)
			if err != nil {
				slog.WarnContext(
					ctx,
					"virtual entity access refused",
					"entity",
					def.Name,
					"reason",
					err,
				)
				return scope.Scope{}, forbidden()
			}
			return s, nil
		},
	}
}

// ScopeFromPlan turns an access plan into the Scope a Repository reads through. A tenant-wide
// grant is the whole tenant. Otherwise it is the union of the scopes of the groups that may read,
// per scope type, counting only types the entity declares. A scope cannot say "zone Z or account
// A", so groups spread over more than one type are refused rather than guessed at, and so is a
// plan that reaches nothing.
func ScopeFromPlan(
	plan permission.AccessPlan,
	bindings []permission.ScopeBinding,
) (scope.Scope, error) {
	if plan.Wide {
		return scope.All(), nil
	}
	declared := map[string]bool{}
	for _, b := range bindings {
		declared[b.Type] = true
	}
	byType := map[string][]string{}
	for _, g := range plan.Groups {
		for _, ref := range g.Group.Scopes {
			if declared[ref.Type] {
				byType[ref.Type] = append(byType[ref.Type], ref.ID)
			}
		}
	}
	switch len(byType) {
	case 0:
		return scope.Scope{}, fmt.Errorf("no role of the caller reaches this entity")
	case 1:
		out := scope.All()
		for typ, ids := range byType {
			out = out.Limit(typ, ids...)
		}
		return out, nil
	}
	return scope.Scope{}, fmt.Errorf(
		"the caller's roles are scoped over several scope types, which one scope cannot express",
	)
}

func canDo(
	ctx context.Context,
	p ScopeResolver,
	rc *permission.RequestContext,
	entity string,
	verb permission.EntityAction,
) (permission.PermissionDecision, error) {
	switch verb {
	case permission.ActionCreate:
		return p.CanCreateEntity(ctx, rc, entity)
	case permission.ActionUpdate:
		return p.CanUpdateEntity(ctx, rc, entity)
	case permission.ActionDelete:
		return p.CanDeleteEntity(ctx, rc, entity)
	}
	return p.CanReadEntity(ctx, rc, entity)
}

// AccessAny lets a caller in when any of the options does, using the first that lets them in. It
// is for an entity read two ways, e.g. the whole entity by its RBAC grant, or only some zones by a
// resource grant. A refusal other than "forbidden" (a failure to ask) is returned at once.
func AccessAny(options ...Access) Access {
	write := len(options) > 0
	for _, o := range options {
		write = write && o.writable()
	}
	return accessFunc{
		write: write,
		fn: func(ctx context.Context, p ScopeResolver, def *metadata.EntityDefinition, rc *permission.RequestContext, verb permission.EntityAction) (scope.Scope, error) {
			var last error = forbidden()
			for _, o := range options {
				s, err := o.authorize(ctx, p, def, rc, verb)
				if err == nil {
					return s, nil
				}
				if se, ok := action.AsError(err); !ok || se.Status != http.StatusForbidden {
					return scope.Scope{}, err
				}
				last = err
			}
			return scope.Scope{}, last
		},
	}
}
