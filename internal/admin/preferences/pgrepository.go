package preferences

import (
	"context"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
)

// PgPreferenceRepository keeps preferences in the shared identity database.
type PgPreferenceRepository struct{ db identity.DBTX }

// PgPreferenceRepository is checked against the interface at compile time.
var _ PreferenceRepository = (*PgPreferenceRepository)(nil)

func NewPgPreferenceRepository(db identity.DBTX) *PgPreferenceRepository {
	return &PgPreferenceRepository{db: db}
}

func (s *PgPreferenceRepository) Locale(
	ctx context.Context,
	tenant, user uuid.UUID,
) (string, error) {
	return identity.GetLocale(ctx, s.db, tenant, user)
}

func (s *PgPreferenceRepository) SetLocale(
	ctx context.Context,
	tenant, user uuid.UUID,
	locale string,
) error {
	return identity.SetLocale(ctx, s.db, tenant, user, locale)
}
