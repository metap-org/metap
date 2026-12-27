package identity

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// FindLinkedMember is the member a single sign-on connection's subject signs in as (meta_user_identities),
// or (nil, nil). The subject, never the address, finds them: an address can change at the provider.
func FindLinkedMember(
	ctx context.Context,
	db DBTX,
	tenantID, connection uuid.UUID,
	subject string,
) (*Member, error) {
	m, err := scanMember(db.QueryRow(ctx, `SELECT `+memberColumns+`
		FROM meta_user_identities i JOIN meta_users u ON u.id = i.user_id
		WHERE i.connection_id = $1 AND i.subject = $2 AND u.deleted_at IS NULL`,
		connection, subject))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if m != nil {
		m.TenantID = tenantID
	}
	return m, err
}

// LinkIdentity ties a member to a connection's subject, so later sign-ins through it find them. A member
// may be tied to several connections; a subject already tied to someone else is ErrAlreadyMember.
func LinkIdentity(
	ctx context.Context,
	db DBTX,
	memberID, connection uuid.UUID,
	subject string,
) error {
	var owner uuid.UUID
	err := db.QueryRow(ctx, `INSERT INTO meta_user_identities (connection_id, subject, user_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (connection_id, subject) DO UPDATE SET subject = EXCLUDED.subject
		RETURNING user_id`, connection, subject, memberID).Scan(&owner)
	if err != nil {
		return err
	}
	if owner != memberID {
		return ErrAlreadyMember
	}
	return nil
}
