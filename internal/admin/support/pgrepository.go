package support

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// PgSupportRepository keeps grants in the shared identity database and roles in each tenant's own.
type PgSupportRepository struct{ dbs kernel.Databases }

// PgSupportRepository is checked against the interface at compile time.
var _ SupportRepository = (*PgSupportRepository)(nil)

func NewPgSupportRepository(dbs kernel.Databases) *PgSupportRepository {
	return &PgSupportRepository{dbs: dbs}
}

func (s *PgSupportRepository) db() kernel.IdentityDB { return s.dbs.DB() }

func (s *PgSupportRepository) CreateGrant(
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

func (s *PgSupportRepository) ListGrants(
	ctx context.Context,
	tenant uuid.UUID,
) ([]identity.SupportGrant, error) {
	return identity.ListSupportGrants(ctx, s.db(), tenant)
}

func (s *PgSupportRepository) GetGrant(
	ctx context.Context,
	tenant, id uuid.UUID,
) (*identity.SupportGrant, error) {
	return identity.GetSupportGrant(ctx, s.db(), tenant, id)
}

func (s *PgSupportRepository) RevokeGrant(
	ctx context.Context,
	tenant, id uuid.UUID,
	now time.Time,
) ([]uuid.UUID, error) {
	return identity.RevokeSupportGrant(ctx, s.db(), tenant, id, now)
}

func (s *PgSupportRepository) ExpireSessions(
	ctx context.Context,
	tenant uuid.UUID,
	now time.Time,
) ([]uuid.UUID, error) {
	return identity.ExpireSupportSessions(ctx, s.db(), tenant, now)
}

func (s *PgSupportRepository) KnownRoles(ctx context.Context, tenant uuid.UUID) ([]string, error) {
	return s.dbs.KnownRoles(ctx, tenant)
}

func (s *PgSupportRepository) ClearRoles(
	ctx context.Context,
	tenant uuid.UUID,
	members []uuid.UUID,
) error {
	return s.dbs.WithTenantTx(ctx, tenant, func(db rolestore.DBTX) error {
		for _, m := range members {
			if err := rolestore.RevokeAllRoles(ctx, db, tenant, m); err != nil {
				return err
			}
		}
		return nil
	})
}
