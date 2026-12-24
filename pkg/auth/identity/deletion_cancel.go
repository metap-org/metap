package identity

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ErrCancelInvalid: unknown, expired or already used cancel link. One error for all three, so the
// page cannot be used to probe which.
var ErrCancelInvalid = errors.New("this link is invalid or has expired")

// CreateDeletionCancelToken issues the link token that cancels a tenant's deletion until expiresAt.
// The token is returned once and never stored, only its hash. It starts with the tenant's id, which the hash
// covers: whoever opens the link later has no session, and must not be able to name another tenant.
func CreateDeletionCancelToken(
	ctx context.Context,
	db DBTX,
	tenant uuid.UUID,
	expiresAt time.Time,
) (string, error) {
	secret, _, err := newToken()
	if err != nil {
		return "", err
	}
	token := tenant.String() + "." + secret
	if _, err := db.Exec(
		ctx,
		`INSERT INTO meta_deletion_cancel_tokens (token_hash, expires_at) VALUES ($1, $2)`,
		hashToken(token),
		expiresAt,
	); err != nil {
		return "", err
	}
	return token, nil
}

// TenantOfCancelToken is the tenant a cancel token says it is for, uuid.Nil for one that names none (links from
// before tokens did). It proves nothing: ConsumeDeletionCancelToken does.
func TenantOfCancelToken(token string) uuid.UUID {
	name, _, found := strings.Cut(token, ".")
	if !found {
		return uuid.Nil
	}
	tenant, err := uuid.Parse(name)
	if err != nil {
		return uuid.Nil
	}
	return tenant
}

// ConsumeDeletionCancelToken uses a cancel token and returns the tenant it belongs to, uuid.Nil when it names
// none. A token works once.
func ConsumeDeletionCancelToken(
	ctx context.Context,
	db DBTX,
	token string,
	now time.Time,
) (uuid.UUID, error) {
	tag, err := db.Exec(ctx, `UPDATE meta_deletion_cancel_tokens SET used_at = $2
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > $2`,
		hashToken(token), now)
	if err != nil {
		return uuid.Nil, err
	}
	if tag.RowsAffected() == 0 {
		return uuid.Nil, ErrCancelInvalid
	}
	return TenantOfCancelToken(token), nil
}
