package tenancy

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// MemberDirectory is a WorkspaceLifecycle that also keeps who is a member of which workspace, so a person can be shown
// the workspaces they can open. It gets the whole list each time: a report that is lost or comes twice does no harm.
type MemberDirectory interface {
	// ReportMembers says that at time at these people were active or invited members of tenant, by address in lower case.
	// at is the clock of the tenant's database, and a report older than the one that is kept changes nothing.
	ReportMembers(
		ctx context.Context,
		tenant uuid.UUID,
		at time.Time,
		people map[string]string,
	) error
}
