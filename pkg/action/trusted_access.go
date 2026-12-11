package action

import (
	"context"

	"github.com/metap-org/metap/pkg/permission"
)

// trustedAccess allows every entity-level question: see CrudService.Trusted.
type trustedAccess struct{}

func allow() (permission.PermissionDecision, error) { return permission.Allowed(), nil }

func (trustedAccess) CanReadEntity(
	context.Context,
	*permission.RequestContext,
	string,
) (permission.PermissionDecision, error) {
	return allow()
}

func (trustedAccess) CanCreateEntity(
	context.Context,
	*permission.RequestContext,
	string,
) (permission.PermissionDecision, error) {
	return allow()
}

func (trustedAccess) CanUpdateEntity(
	context.Context,
	*permission.RequestContext,
	string,
) (permission.PermissionDecision, error) {
	return allow()
}

func (trustedAccess) CanDeleteEntity(
	context.Context,
	*permission.RequestContext,
	string,
) (permission.PermissionDecision, error) {
	return allow()
}

func (trustedAccess) CanTransitionAction(
	context.Context,
	*permission.RequestContext,
	string,
	string,
) (permission.PermissionDecision, error) {
	return allow()
}
