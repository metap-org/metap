package action

import (
	"context"

	"github.com/google/uuid"
)

// Locker runs fn while holding a lock on key within a tenant: two callers with the same key run one
// after the other. *tenancy.Router is the production one.
type Locker interface {
	WithKeyLock(
		ctx context.Context,
		tenantID uuid.UUID,
		key string,
		fn func(ctx context.Context) error,
	) error
}
