package account

import (
	"context"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// PgAccountRepository reads and writes the shared identity database.
type PgAccountRepository struct{ dbs kernel.Databases }

// PgAccountRepository is checked against the interface at compile time.
var _ AccountRepository = (*PgAccountRepository)(nil)

func NewPgAccountRepository(dbs kernel.Databases) *PgAccountRepository {
	return &PgAccountRepository{dbs: dbs}
}

func (s *PgAccountRepository) db() kernel.IdentityDB { return s.dbs.DB() }

func (s *PgAccountRepository) Member(
	ctx context.Context,
	t, id uuid.UUID,
) (*identity.Member, error) {
	return identity.GetMember(ctx, s.db(), t, id)
}
func (s *PgAccountRepository) Rename(ctx context.Context, t, id uuid.UUID, name string) error {
	return identity.UpdateMember(ctx, s.db(), t, id, name)
}

func (s *PgAccountRepository) AccountOf(
	ctx context.Context,
	t, member uuid.UUID,
) (uuid.UUID, error) {
	return identity.AccountOf(ctx, s.db(), t, member)
}

func (s *PgAccountRepository) Memberships(
	ctx context.Context,
	person uuid.UUID,
) ([]identity.Membership, error) {
	return identity.Memberships(ctx, s.db(), person)
}

func (s *PgAccountRepository) Members(
	ctx context.Context,
	t uuid.UUID,
	q identity.ListQuery,
) ([]identity.Member, int, error) {
	return identity.ListMembers(ctx, s.db(), t, q)
}

func (s *PgAccountRepository) OnScopes(
	ctx context.Context,
	t uuid.UUID,
	scopes []permission.ScopeRef,
) (ids []uuid.UUID, err error) {
	err = s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		ids, err = rolestore.UsersOnScopes(ctx, db, scopes)
		return err
	})
	return ids, err
}
