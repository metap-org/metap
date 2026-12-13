//go:build integration

package identity_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/testkit"
)

func account(t *testing.T) (*pgxpool.Pool, uuid.UUID) {
	t.Helper()
	pool := testkit.NewPostgres(t)
	m, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: uuid.New(),
		Email:    "sf@example.com",
		Password: "right-password-1",
	})
	require.NoError(t, err)
	return pool, m.AccountID
}

// addKey registers a security key row the way the WebAuthn registration will (that code is a later PR).
func addKey(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, name string) {
	t.Helper()
	credentialID := []byte(uuid.NewString())
	_, err := pool.Exec(context.Background(), `INSERT INTO meta_webauthn_credentials
		(user_id, credential_id, public_key, name) VALUES ($1, $2, $3, $4)`,
		id, credentialID, []byte{0}, name)
	require.NoError(t, err)
}

func enrollTOTP(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) []string {
	t.Helper()
	ctx := context.Background()
	secret, _, err := identity.BeginMFAEnrollment(ctx, pool, id, "sf@example.com", time.Now())
	require.NoError(t, err)
	code, err := identity.TOTPAt(secret, time.Now())
	require.NoError(t, err)
	codes, err := identity.ConfirmMFAEnrollment(ctx, pool, id, code, time.Now())
	require.NoError(t, err)
	return codes
}

func TestAKeyAloneIsASecondFactor(t *testing.T) {
	pool, id := account(t)
	ctx := context.Background()
	f, err := identity.SecondFactorsOf(ctx, pool, id)
	require.NoError(t, err)
	assert.False(t, f.Any())

	addKey(t, pool, id, "yubikey")
	f, err = identity.SecondFactorsOf(ctx, pool, id)
	require.NoError(t, err)
	assert.True(t, f.Any())
	assert.False(t, f.TOTP)
	assert.Equal(t, 1, f.WebAuthn)
	on, err := identity.MFAEnabled(ctx, pool, id)
	require.NoError(t, err)
	assert.True(
		t,
		on,
		"every caller of MFAEnabled now sees an account with only a key as protected",
	)
}

// HTTP Basic and the other password-only paths must refuse an account with only a key, as with a TOTP.
func TestAPasswordOnlyPathRefusesAnAccountWithOnlyAKey(t *testing.T) {
	pool, id := account(t)
	ctx := context.Background()
	user, err := identity.VerifyCredentials(ctx, pool, "sf@example.com", "right-password-1", nil)
	require.NoError(t, err)
	require.NotNil(t, user, "no second factor yet: the password is enough")
	addKey(t, pool, id, "yubikey")
	user, err = identity.VerifyCredentials(ctx, pool, "sf@example.com", "right-password-1", nil)
	require.NoError(t, err)
	assert.Nil(t, user)
}

func TestTOTPCanBeAddedNextToAKeyAndKeepsTheRecoveryCodes(t *testing.T) {
	pool, id := account(t)
	ctx := context.Background()
	addKey(t, pool, id, "yubikey")
	first, err := identity.EnsureRecoveryCodes(ctx, pool, id)
	require.NoError(t, err)
	require.Len(t, first, 10, "the first factor of any kind brings the codes")
	again, err := identity.EnsureRecoveryCodes(ctx, pool, id)
	require.NoError(t, err)
	assert.Nil(t, again, "a second factor does not replace them")

	codes := enrollTOTP(t, pool, id)
	assert.Nil(t, codes, "the codes were already given")
	left, err := identity.RecoveryCodesLeft(ctx, pool, id)
	require.NoError(t, err)
	assert.Equal(t, 10, left)
}

// An account with only a key signs in with a recovery code, and wrong ones lock it like a wrong TOTP does.
func TestRecoveryCodesWorkWithoutTOTPAndWrongOnesLock(t *testing.T) {
	pool, id := account(t)
	ctx := context.Background()
	addKey(t, pool, id, "yubikey")
	codes, err := identity.EnsureRecoveryCodes(ctx, pool, id)
	require.NoError(t, err)
	now := time.Now()

	require.NoError(t, identity.VerifyMFA(ctx, pool, id, codes[0], now))
	assert.ErrorIs(
		t,
		identity.VerifyMFA(ctx, pool, id, codes[0], now),
		identity.ErrMFAInvalidCode,
		"once",
	)
	for range identity.MaxMFAFailures - 1 {
		assert.ErrorIs(
			t,
			identity.VerifyMFA(ctx, pool, id, "nope-nope", now),
			identity.ErrMFAInvalidCode,
		)
	}
	assert.ErrorIs(t, identity.VerifyMFA(ctx, pool, id, codes[1], now), identity.ErrMFALocked,
		"locked: even a right code is refused")
	assert.NoError(
		t,
		identity.VerifyMFA(ctx, pool, id, codes[1], now.Add(identity.MFALockout+time.Minute)),
	)
}

func TestVerifyMFAWithNoSecondFactorIsNotEnrolled(t *testing.T) {
	pool, id := account(t)
	assert.ErrorIs(t,
		identity.VerifyMFA(context.Background(), pool, id, "123456", time.Now()),
		identity.ErrMFANotEnrolled)
}

func TestRemovingTheLastFactorDropsTheRecoveryCodes(t *testing.T) {
	pool, id := account(t)
	ctx := context.Background()
	addKey(t, pool, id, "one")
	addKey(t, pool, id, "two")
	_, err := identity.EnsureRecoveryCodes(ctx, pool, id)
	require.NoError(t, err)

	_, err = pool.Exec(
		ctx,
		`DELETE FROM meta_webauthn_credentials WHERE name = 'one' AND user_id = $1`,
		id,
	)
	require.NoError(t, err)
	require.NoError(t, identity.PruneRecoveryCodes(ctx, pool, id))
	left, _ := identity.RecoveryCodesLeft(ctx, pool, id)
	assert.Equal(t, 10, left, "a key is left: the codes stay")

	_, err = pool.Exec(ctx, `DELETE FROM meta_webauthn_credentials WHERE user_id = $1`, id)
	require.NoError(t, err)
	require.NoError(t, identity.PruneRecoveryCodes(ctx, pool, id))
	left, _ = identity.RecoveryCodesLeft(ctx, pool, id)
	assert.Zero(t, left)
}

func TestDisablingMFAClearsEveryFactor(t *testing.T) {
	pool, id := account(t)
	ctx := context.Background()
	enrollTOTP(t, pool, id)
	addKey(t, pool, id, "yubikey")
	_ = identity.VerifyMFA(ctx, pool, id, "wrong!", time.Now()) // leaves a wrong-code count behind

	require.NoError(t, identity.DisableMFA(ctx, pool, id))
	f, err := identity.SecondFactorsOf(ctx, pool, id)
	require.NoError(t, err)
	assert.False(t, f.Any())
	left, _ := identity.RecoveryCodesLeft(ctx, pool, id)
	assert.Zero(t, left)
	var guards int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_mfa_guard WHERE user_id = $1`, id).
			Scan(&guards),
	)
	assert.Zero(t, guards)
}
