package owner

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/tenancy"
)

// PgOwnerRepository keeps ownership on the shared database.
type PgOwnerRepository struct {
	dbs          kernel.Databases
	lifecycleSvc tenancy.WorkspaceLifecycle
}

// PgOwnerRepository is checked against the interface at compile time.
var _ OwnerRepository = (*PgOwnerRepository)(nil)

// NewPgOwnerRepository is the store over the shared database; lifecycle is the tenancy service's side of
// the workspace (nil: none, see tenancy.NoLifecycle).
func NewPgOwnerRepository(
	dbs kernel.Databases,
	lifecycle tenancy.WorkspaceLifecycle,
) *PgOwnerRepository {
	return &PgOwnerRepository{
		dbs:          dbs,
		lifecycleSvc: lifecycle,
	}
}

func (s *PgOwnerRepository) db() kernel.IdentityDB { return s.dbs.DB() }

func (s *PgOwnerRepository) OwnerID(ctx context.Context, t uuid.UUID) (uuid.UUID, error) {
	return identity.OwnerID(ctx, s.db(), t)
}
func (s *PgOwnerRepository) SetOwner(ctx context.Context, t, m uuid.UUID) error {
	return identity.SetOwner(ctx, s.db(), t, m)
}

func (s *PgOwnerRepository) ActiveAdmins(
	ctx context.Context,
	tenant uuid.UUID,
) ([]identity.Member, error) {
	var ids []uuid.UUID
	if err := s.dbs.WithTenantTx(ctx, tenant, func(db rolestore.DBTX) error {
		var err error
		ids, err = rolestore.UsersWithRole(ctx, db, tenant, permission.RoleAdmin)
		return err
	}); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	ms, _, err := identity.ListMembers(ctx, s.db(), tenant, identity.ListQuery{
		IDs:    ids,
		Status: identity.StatusActive,
		Limit:  200,
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(
		ms,
		func(m identity.Member) bool { return m.AuthProvider == identity.ServiceAccountProvider },
	), nil
}

func (s *PgOwnerRepository) Member(ctx context.Context, t, id uuid.UUID) (*identity.Member, error) {
	return identity.GetMember(ctx, s.db(), t, id)
}

func (s *PgOwnerRepository) TenantName(ctx context.Context, tenant uuid.UUID) string {
	return s.lifecycle().Name(ctx, tenant)
}

func (s *PgOwnerRepository) PendingRecovery(
	ctx context.Context,
	t uuid.UUID,
) (*identity.OwnerRecovery, error) {
	return identity.PendingOwnerRecovery(ctx, s.db(), t)
}

func (s *PgOwnerRepository) CancelRecovery(
	ctx context.Context,
	t, by uuid.UUID,
	now time.Time,
) (*identity.OwnerRecovery, error) {
	return identity.CancelOwnerRecovery(ctx, s.db(), t, by, now)
}
func (s *PgOwnerRepository) lifecycle() tenancy.WorkspaceLifecycle {
	return tenancy.LifecycleOrNone(s.lifecycleSvc)
}

func (s *PgOwnerRepository) ScheduleDeletion(
	ctx context.Context,
	t uuid.UUID,
	now time.Time,
	retention time.Duration,
) error {
	return s.lifecycle().RequestDeletion(ctx, t, now, retention)
}
func (s *PgOwnerRepository) CancelDeletion(ctx context.Context, t uuid.UUID, now time.Time) error {
	return s.lifecycle().CancelDeletion(ctx, t, now)
}

func (s *PgOwnerRepository) CancelToken(
	ctx context.Context,
	t uuid.UUID,
	expiresAt time.Time,
) (string, error) {
	return identity.CreateDeletionCancelToken(ctx, s.db(), t, expiresAt)
}

func (s *PgOwnerRepository) AccountOf(ctx context.Context, t, m uuid.UUID) (uuid.UUID, error) {
	return identity.AccountOf(ctx, s.dbs.Shared, t, m)
}

func (s *PgOwnerRepository) SessionOpened(
	ctx context.Context,
	id string,
) (string, time.Time, error) {
	return identity.SessionOpened(ctx, s.dbs.Shared, id)
}

func (s *PgOwnerRepository) VerifyPassword(
	ctx context.Context,
	id uuid.UUID,
	pw string,
	now time.Time,
) error {
	return identity.VerifyCurrentPassword(ctx, s.dbs.Shared, id, pw, now)
}
func (s *PgOwnerRepository) MFAEnabled(ctx context.Context, id uuid.UUID) (bool, error) {
	return identity.MFAEnabled(ctx, s.dbs.Shared, id)
}

// VerifyMFA runs in its own transaction so that a wrong code is still counted (it is committed
// despite the failure) while any other failure rolls back.
func (s *PgOwnerRepository) VerifyMFA(
	ctx context.Context,
	id uuid.UUID,
	code string,
	now time.Time,
) error {
	tx, err := s.dbs.Shared.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := identity.VerifyMFA(ctx, tx, id, code, now); err != nil {
		if identity.MFAAttemptCounts(err) {
			_ = tx.Commit(ctx) // keep the wrong-code count
		}
		return err
	}
	return tx.Commit(ctx)
}
