package sso

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SSOStateTTL is how long a started sign-in can be completed.
const SSOStateTTL = 10 * time.Minute

var ErrSSOState = errors.New("the sign-in link is unknown, used or expired")

// SSOState is what /auth/sso/start remembers for /auth/sso/callback.
type SSOState struct {
	Tenant uuid.UUID
	// Connection is the connection the sign-in started at (uuid.Nil for one started before connections).
	Connection   uuid.UUID
	Nonce        string
	PKCEVerifier string
}

// CreateSSOState stores one sign-in in flight and returns its state token.
func CreateSSOState(
	ctx context.Context,
	db DBTX,
	connection uuid.UUID,
	state, nonce, verifier string,
	now time.Time,
) error {
	_, _ = db.Exec(ctx, `DELETE FROM meta_sso_states WHERE expires_at < $1`, now)
	_, err := db.Exec(
		ctx,
		`INSERT INTO meta_sso_states
		(state, nonce, pkce_verifier, expires_at, created_at, connection_id)
		VALUES ($1,$2,$3,$4,$5,$6)`,
		state,
		nonce,
		verifier,
		now.Add(SSOStateTTL),
		now,
		nullUUID(connection),
	)
	return err
}

func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// ConsumeSSOState returns and deletes the sign-in's state; a second use, or one past its
// lifetime, is ErrSSOState.
func ConsumeSSOState(ctx context.Context, db DBTX, state string, now time.Time) (*SSOState, error) {
	var s SSOState
	var connection *uuid.UUID
	err := db.QueryRow(ctx, `DELETE FROM meta_sso_states WHERE state = $1 AND expires_at > $2
		RETURNING nonce, pkce_verifier, connection_id`, state, now).
		Scan(&s.Nonce, &s.PKCEVerifier, &connection)
	if connection != nil {
		s.Connection = *connection
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSSOState
	}
	return &s, err
}

// EmailAllowed reports whether address is in the config's domain list (everything is allowed
// when the list is empty).
func (c *OidcConfig) EmailAllowed(address string) bool {
	return emailInDomains(c.EmailDomains, address)
}

func emailInDomains(domains []string, address string) bool {
	if len(domains) == 0 {
		return true
	}
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return false
	}
	domain := strings.ToLower(address[at+1:])
	for _, d := range domains {
		if d == domain {
			return true
		}
	}
	return false
}
