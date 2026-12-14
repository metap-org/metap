package support

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// PgStore keeps grants in the shared identity database and roles in each tenant's own.
type PgStore struct {
	deps kernel.Deps
}

// PgStore is checked against the interface at compile time.
var _ SupportRepository = (*PgStore)(nil)

func NewPgStore(deps kernel.Deps) *PgStore {
	return &PgStore{deps: deps}
}

func (s *PgStore) db() kernel.IdentityDB { return s.deps.DB() }

func (s *PgStore) CreateGrant(
	ctx context.Context,
	tenant, by uuid.UUID,
	reason, role string,
	hours int,
	now time.Time,
) (*identity.SupportGrant, error) {
	return identity.CreateSupportGrant(ctx, s.db(), identity.NewSupportGrant{
		TenantID:  tenant,
		GrantedBy: by,
		Reason:    reason,
		Role:      role,
		Hours:     hours,
	}, now)
}

func (s *PgStore) ListGrants(
	ctx context.Context,
	tenant uuid.UUID,
) ([]identity.SupportGrant, error) {
	return identity.ListSupportGrants(ctx, s.db(), tenant)
}

func (s *PgStore) GetGrant(
	ctx context.Context,
	tenant, id uuid.UUID,
) (*identity.SupportGrant, error) {
	return identity.GetSupportGrant(ctx, s.db(), tenant, id)
}

func (s *PgStore) RevokeGrant(
	ctx context.Context,
	tenant, id uuid.UUID,
	now time.Time,
) ([]uuid.UUID, error) {
	return identity.RevokeSupportGrant(ctx, s.db(), tenant, id, now)
}

func (s *PgStore) ExpireSessions(
	ctx context.Context,
	tenant uuid.UUID,
	now time.Time,
) ([]uuid.UUID, error) {
	return identity.ExpireSupportSessions(ctx, s.db(), tenant, now)
}

func (s *PgStore) KnownRoles(ctx context.Context, tenant uuid.UUID) ([]string, error) {
	return s.deps.KnownRoles(ctx, tenant)
}

func (s *PgStore) ClearRoles(ctx context.Context, tenant uuid.UUID, members []uuid.UUID) error {
	return s.deps.WithTenantTx(ctx, tenant, func(db rolestore.DBTX) error {
		for _, m := range members {
			if err := rolestore.RevokeAllRoles(ctx, db, tenant, m); err != nil {
				return err
			}
		}
		return nil
	})
}
