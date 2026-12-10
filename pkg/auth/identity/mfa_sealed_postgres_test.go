//go:build integration

package identity_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/secrets/backend"
	"github.com/metap-org/metap/pkg/testkit"
)

func storedSecret(t *testing.T, db identity.DBTX, id uuid.UUID) string {
	t.Helper()
	var s string
	require.NoError(
		t,
		db.QueryRow(context.Background(), `SELECT secret FROM meta_mfa_factors WHERE user_id = $1`, id).
			Scan(&s),
	)
	return s
}

func sealedHarness(t *testing.T) (identity.DBTX, uuid.UUID) {
	t.Helper()
	pool := testkit.NewPostgres(t)
	key, err := backend.GenerateKey()
	require.NoError(t, err)
	ring, err := backend.ParseKeyring("k1:" + key)
	require.NoError(t, err)
	identity.UseMFASecretSealer(ring)
	t.Cleanup(func() { identity.UseMFASecretSealer(nil) })
	m, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: uuid.New(),
		Email:    "seal@example.com",
		Password: "right-password-1",
	})
	require.NoError(t, err)
	return pool, m.AccountID
}

// With a key configured the secret is stored sealed, and enrolling and signing in still work.
func TestMFASecretIsStoredSealed(t *testing.T) {
	db, id := sealedHarness(t)
	ctx := context.Background()
	now := time.Now()

	secret, _, err := identity.BeginMFAEnrollment(ctx, db, id, "seal@example.com", now)
	require.NoError(t, err)
	stored := storedSecret(t, db, id)
	assert.True(t, strings.HasPrefix(stored, "v1:"))
	assert.NotContains(t, stored, secret)

	code, err := identity.TOTPAt(secret, now)
	require.NoError(t, err)
	_, err = identity.ConfirmMFAEnrollment(ctx, db, id, code, now)
	require.NoError(t, err)

	later := now.Add(time.Minute)
	code, err = identity.TOTPAt(secret, later)
	require.NoError(t, err)
	require.NoError(t, identity.VerifyMFA(ctx, db, id, code, later))
}

// A secret stored as plain text before the key was set is sealed the next time a code is verified.
func TestPlainMFASecretIsSealedOnTheNextSignIn(t *testing.T) {
	db, id := sealedHarness(t)
	ctx := context.Background()
	now := time.Now()

	identity.UseMFASecretSealer(nil)
	secret, _, err := identity.BeginMFAEnrollment(ctx, db, id, "seal@example.com", now)
	require.NoError(t, err)
	assert.Equal(t, secret, storedSecret(t, db, id), "no key: stored as plain text")
	code, err := identity.TOTPAt(secret, now)
	require.NoError(t, err)
	_, err = identity.ConfirmMFAEnrollment(ctx, db, id, code, now)
	require.NoError(t, err)

	key, err := backend.GenerateKey()
	require.NoError(t, err)
	ring, err := backend.ParseKeyring("k1:" + key)
	require.NoError(t, err)
	identity.UseMFASecretSealer(ring)

	later := now.Add(time.Minute)
	code, err = identity.TOTPAt(secret, later)
	require.NoError(t, err)
	require.NoError(t, identity.VerifyMFA(ctx, db, id, code, later))
	assert.True(t, strings.HasPrefix(storedSecret(t, db, id), "v1:"), "sealed after the sign-in")

	again := later.Add(time.Minute)
	code, err = identity.TOTPAt(secret, again)
	require.NoError(t, err)
	require.NoError(t, identity.VerifyMFA(ctx, db, id, code, again), "still verifies once sealed")
}
