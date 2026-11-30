package virtual

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/crud"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/permission"
)

// ScopeResolver is the part of permission.PermissionService that AccessByResource needs.
type ScopeResolver interface {
	ScopeFor(ctx context.Context, rc *permission.RequestContext, resource, action string) (scope.Scope, permission.PermissionDecision, error)
	ScopedTenant(rc *permission.RequestContext) (uuid.UUID, error)
}

// Access decides who may read an entity and which scope they read it through. There is no
// default: an entity without one does not declare.
type Access interface {
	authorize(ctx context.Context, p ScopeResolver, rc *permission.RequestContext) (scope.Scope, error)
}

type accessFunc func(ctx context.Context, p ScopeResolver, rc *permission.RequestContext) (scope.Scope, error)

func (f accessFunc) authorize(ctx context.Context, p ScopeResolver, rc *permission.RequestContext) (scope.Scope, error) {
	return f(ctx, p, rc)
}

func forbidden() error { return crud.NewServiceError(http.StatusForbidden, errcode.Forbidden) }

// AccessByRoles lets a caller in when they hold one of roles tenant-wide (an admin always may).
// The scope is the caller's tenant: roles scoped to a resource set do not count here.
func AccessByRoles(roles ...string) Access {
	return accessFunc(func(_ context.Context, p ScopeResolver, rc *permission.RequestContext) (scope.Scope, error) {
		tenant, err := p.ScopedTenant(rc)
		if err != nil {
			return scope.Scope{}, err
		}
		if rc.IsAdmin() {
			return scope.ForTenant(tenant.String()), nil
		}
		for _, have := range rc.Roles {
			for _, want := range roles {
				if have == want {
					return scope.ForTenant(tenant.String()), nil
				}
			}
		}
		return scope.Scope{}, forbidden()
	})
}

// AccessByResource gates on a declared permission resource (permission.DeclareResource): the
// caller reads what the policies for resource:<name> grant them, tenant-wide or only on the
// scopes a scoped role covers. The returned scope is what the Repository must honour.
func AccessByResource(name, action string) Access {
	return accessFunc(func(ctx context.Context, p ScopeResolver, rc *permission.RequestContext) (scope.Scope, error) {
		s, decision, err := p.ScopeFor(ctx, rc, name, action)
		if err != nil {
			return scope.Scope{}, err
		}
		if !decision.Allowed {
			return scope.Scope{}, forbidden()
		}
		return s, nil
	})
}
