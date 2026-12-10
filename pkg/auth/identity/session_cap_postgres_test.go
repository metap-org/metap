//go:build integration

package identity_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/testkit"
)

func newSessionFor(
	t *testing.T,
	db identity.DBTX,
	m *identity.Member,
	max int,
	at time.Time,
) uuid.UUID {
	t.Helper()
	id, err := identity.CreateSession(context.Background(), db, identity.NewSession{
		AccountID: m.AccountID,
		MemberID:  m.ID,
		TenantID:  m.TenantID,
		TTL:       time.Hour,
		MaxActive: max,
	}, at)
	require.NoError(t, err)
	return id
}

func revoked(t *testing.T, db identity.DBTX, id uuid.UUID) bool {
	t.Helper()
	var at *time.Time
	require.NoError(
		t,
		db.QueryRow(context.Background(), `SELECT revoked_at FROM meta_sessions WHERE id = $1`, id).
			Scan(&at),
	)
	return at != nil
}

// With a cap of two, a third sign-in revokes the oldest session and keeps the two newest.
func TestSessionCapRevokesTheOldest(t *testing.T) {
	pool := testkit.NewPostgres(t)
	m, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: uuid.New(),
		Email:    "cap@example.com",
		Password: "right-password-1",
	})
	require.NoError(t, err)
	now := time.Now()

	first := newSessionFor(t, pool, m, 2, now)
	second := newSessionFor(t, pool, m, 2, now.Add(time.Second))
	assert.False(t, revoked(t, pool, first))
	assert.False(t, revoked(t, pool, second))

	third := newSessionFor(t, pool, m, 2, now.Add(2*time.Second))
	assert.True(t, revoked(t, pool, first), "the oldest is revoked")
	assert.False(t, revoked(t, pool, second))
	assert.False(t, revoked(t, pool, third), "the new session is never the one revoked")
	require.ErrorIs(
		t,
		identity.CheckSessionID(context.Background(), pool, m.TenantID, m.ID, first, now),
		identity.ErrSessionRevoked,
	)
}

// No cap (0) leaves every session alone, and a cap of one keeps only the newest.
func TestSessionCapZeroIsNoCapAndOneKeepsTheNewest(t *testing.T) {
	pool := testkit.NewPostgres(t)
	m, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: uuid.New(),
		Email:    "cap1@example.com",
		Password: "right-password-1",
	})
	require.NoError(t, err)
	now := time.Now()

	a := newSessionFor(t, pool, m, 0, now)
	b := newSessionFor(t, pool, m, 0, now.Add(time.Second))
	assert.False(t, revoked(t, pool, a))
	assert.False(t, revoked(t, pool, b))

	c := newSessionFor(t, pool, m, 1, now.Add(2*time.Second))
	assert.True(t, revoked(t, pool, a))
	assert.True(t, revoked(t, pool, b))
	assert.False(t, revoked(t, pool, c))
}
