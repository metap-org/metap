package identity

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// FindProviderMember is the member the subject of a provider of the deployment signs in as (meta_user_providers), or
// (nil, nil).
func FindProviderMember(
	ctx context.Context,
	db DBTX,
	tenantID uuid.UUID,
	provider, subject string,
) (*Member, error) {
	m, err := scanMember(db.QueryRow(ctx, `SELECT `+memberColumns+`
		FROM meta_user_providers p JOIN meta_users u ON u.id = p.user_id
		WHERE p.provider = $1 AND p.subject = $2 AND u.deleted_at IS NULL`,
		provider, subject))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if m != nil {
		m.TenantID = tenantID
	}
	return m, err
}

// LinkProvider ties a member to a provider's subject. ErrAlreadyMember: the subject is somebody else's. A removed
// member keeps nothing, so whoever comes back is tied to their new row.
func LinkProvider(
	ctx context.Context,
	db DBTX,
	memberID uuid.UUID,
	provider, subject string,
) error {
	tag, err := db.Exec(ctx, `INSERT INTO meta_user_providers AS p (provider, subject, user_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (provider, subject) DO UPDATE SET user_id = EXCLUDED.user_id
		WHERE p.user_id = EXCLUDED.user_id
			OR EXISTS (SELECT 1 FROM meta_users u WHERE u.id = p.user_id AND u.deleted_at IS NOT NULL)`,
		provider, subject, memberID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyMember
	}
	return nil
}

// ProvidersOf are the providers a member is tied to.
func ProvidersOf(ctx context.Context, db DBTX, memberID uuid.UUID) ([]string, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT provider FROM meta_user_providers WHERE user_id = $1 ORDER BY 1`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
