package sessions

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
)

// PgSessionRepository keeps sessions in the shared identity database.
type PgSessionRepository struct{ db identity.DBTX }

// PgSessionRepository is checked against the interface at compile time.
var _ SessionRepository = (*PgSessionRepository)(nil)

func NewPgSessionRepository(db identity.DBTX) *PgSessionRepository {
	return &PgSessionRepository{db: db}
}

func (s *PgSessionRepository) AccountOf(
	ctx context.Context,
	tenant, member uuid.UUID,
) (uuid.UUID, error) {
	return identity.AccountOf(ctx, s.db, tenant, member)
}

func (s *PgSessionRepository) List(
	ctx context.Context,
	accountID uuid.UUID,
	now time.Time,
) ([]identity.Session, error) {
	return identity.ListSessions(ctx, s.db, accountID, now)
}

func (s *PgSessionRepository) Revoke(
	ctx context.Context,
	accountID, sessionID uuid.UUID,
	now time.Time,
) error {
	return identity.RevokeSession(ctx, s.db, accountID, sessionID, now)
}

func (s *PgSessionRepository) RevokeOthers(
	ctx context.Context,
	accountID, keep uuid.UUID,
	now time.Time,
) (int, error) {
	return identity.RevokeOtherSessions(ctx, s.db, accountID, keep, now)
}
