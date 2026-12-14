package sessions

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
)

// PgStore keeps sessions in the shared identity database.
type PgStore struct{ db identity.DBTX }

// PgStore is checked against the interface at compile time.
var _ SessionRepository = (*PgStore)(nil)

func NewPgStore(db identity.DBTX) *PgStore { return &PgStore{db: db} }

func (s *PgStore) AccountOf(ctx context.Context, tenant, member uuid.UUID) (uuid.UUID, error) {
	return identity.AccountOf(ctx, s.db, tenant, member)
}

func (s *PgStore) List(
	ctx context.Context,
	accountID uuid.UUID,
	now time.Time,
) ([]identity.Session, error) {
	return identity.ListSessions(ctx, s.db, accountID, now)
}

func (s *PgStore) Revoke(ctx context.Context, accountID, sessionID uuid.UUID, now time.Time) error {
	return identity.RevokeSession(ctx, s.db, accountID, sessionID, now)
}

func (s *PgStore) RevokeOthers(
	ctx context.Context,
	accountID, keep uuid.UUID,
	now time.Time,
) (int, error) {
	return identity.RevokeOtherSessions(ctx, s.db, accountID, keep, now)
}
