package tenancy

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// DefaultDeletionRetention is how long a deletion request can be cancelled.
const DefaultDeletionRetention = 30 * 24 * time.Hour

// ErrNoLifecycle: this deployment has no workspace lifecycle (a single-database product, or one whose
// tenancy service is not wired in), so the operation is not available.
var ErrNoLifecycle = errors.New("this deployment does not manage workspaces")

// ErrWrongState: the workspace is not in a state the operation applies to (a deletion is already
// scheduled, or none is, or the retention has run out). An implementation returns it, or an error
// wrapping it, for exactly that case; any other error means the lifecycle could not be asked (down,
// misconfigured) and is the caller's internal failure, never reported as a state conflict.
var ErrWrongState = errors.New("the workspace is not in a state this applies to")

// WorkspaceLifecycle is what a service asks of whatever owns its tenants (a tenancy service such as
// tenant-manager) about the workspace it runs in. metap keeps no tenant registry of its own: the
// registry, the deletion schedule and the hostname map live with that service, and a product plugs
// an implementation in through app.Options.Lifecycle. nil means none: see NoLifecycle.
type WorkspaceLifecycle interface {
	// RequestDeletion suspends the workspace now and deletes it once retention has run out.
	RequestDeletion(
		ctx context.Context,
		tenant uuid.UUID,
		now time.Time,
		retention time.Duration,
	) error
	// CancelDeletion undoes RequestDeletion while the retention has not run out.
	CancelDeletion(ctx context.Context, tenant uuid.UUID, now time.Time) error
	// Name is the workspace's display name, "" when unknown.
	Name(ctx context.Context, tenant uuid.UUID) string
	// TenantForHostname is the workspace answering on host (already normalised, NormalizeHostname),
	// false when none does. A caller renders "none" as the defaults, never as a 404.
	TenantForHostname(ctx context.Context, host string) (uuid.UUID, bool, error)
}

// LifecycleOrNone is l, or NoLifecycle when l is nil.
func LifecycleOrNone(l WorkspaceLifecycle) WorkspaceLifecycle {
	if l == nil {
		return NoLifecycle{}
	}
	return l
}

// NoLifecycle is the WorkspaceLifecycle of a deployment with no tenancy service: it refuses to schedule
// or cancel a deletion, knows no names and no hostnames.
type NoLifecycle struct{}

func (NoLifecycle) RequestDeletion(context.Context, uuid.UUID, time.Time, time.Duration) error {
	return ErrNoLifecycle
}

func (NoLifecycle) CancelDeletion(
	context.Context,
	uuid.UUID,
	time.Time,
) error {
	return ErrNoLifecycle
}
func (NoLifecycle) Name(context.Context, uuid.UUID) string { return "" }
func (NoLifecycle) TenantForHostname(context.Context, string) (uuid.UUID, bool, error) {
	return uuid.Nil, false, nil
}
