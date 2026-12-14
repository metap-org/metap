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
)

func storeKey(
	t *testing.T,
	ctx context.Context,
	db identity.DBTX,
	account uuid.UUID,
	passwordless bool,
) identity.WebAuthnKey {
	t.Helper()
	k, err := identity.AddWebAuthnKey(ctx, db, account, identity.WebAuthnKey{
		Name:         "k",
		CredentialID: []byte(uuid.NewString()),
		PublicKey:    []byte{0},
		Passwordless: passwordless,
	}, time.Now())
	require.NoError(t, err)
	return k
}

func TestOnlyAPasswordlessKeyOfTheNamedAccountIsAPasskey(t *testing.T) {
	pool, account := account(t)
	ctx := context.Background()
	passkey := storeKey(t, ctx, pool, account, true)
	secondFactor := storeKey(t, ctx, pool, account, false)
	otherMember, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: uuid.New(),
		Email:    "other@example.com",
		Password: "right-password-1",
	})
	require.NoError(t, err)
	other := otherMember.AccountID

	got, keys, err := identity.PasskeyOwner(ctx, pool, passkey.CredentialID, account[:])
	require.NoError(t, err)
	assert.Equal(t, account, got)
	assert.Len(t, keys, 2, "the owner's keys come with it, for the counter check")

	for name, args := range map[string][2][]byte{
		"a key that is only a second factor": {secondFactor.CredentialID, account[:]},
		"another account's handle":           {passkey.CredentialID, other[:]},
		"an unknown credential":              {[]byte("nope"), account[:]},
		"a handle that is not an account id": {passkey.CredentialID, []byte("short")},
	} {
		_, _, err := identity.PasskeyOwner(ctx, pool, args[0], args[1])
		assert.ErrorIs(t, err, identity.ErrNotFound, name)
	}
}

func TestAnAnonymousCeremonyIsUsedOnceAndOnlyOfItsKind(t *testing.T) {
	pool, _ := account(t)
	ctx := context.Background()
	now := time.Now()
	session := []byte(`{"challenge":"x"}`)

	id, err := identity.SaveAnonymousCeremony(
		ctx, pool, identity.CeremonyLogin, session, now.Add(time.Minute), now,
	)
	require.NoError(t, err)

	_, err = identity.TakeAnonymousCeremony(ctx, pool, id, identity.CeremonyRegister, now)
	assert.ErrorIs(t, err, identity.ErrWebAuthnCeremony, "another kind")
	got, err := identity.TakeAnonymousCeremony(ctx, pool, id, identity.CeremonyLogin, now)
	require.NoError(t, err)
	assert.JSONEq(t, string(session), string(got))
	_, err = identity.TakeAnonymousCeremony(ctx, pool, id, identity.CeremonyLogin, now)
	assert.ErrorIs(t, err, identity.ErrWebAuthnCeremony, "used once")

	expired, err := identity.SaveAnonymousCeremony(
		ctx, pool, identity.CeremonyLogin, session, now.Add(-time.Second), now.Add(-time.Minute),
	)
	require.NoError(t, err)
	_, err = identity.TakeAnonymousCeremony(ctx, pool, expired, identity.CeremonyLogin, now)
	assert.ErrorIs(t, err, identity.ErrWebAuthnCeremony, "expired")
}

func TestAnonymousCeremoniesAreCappedAndTheExpiredAreSwept(t *testing.T) {
	pool, account := account(t)
	ctx := context.Background()
	now := time.Now()
	_, err := pool.Exec(
		ctx,
		`INSERT INTO meta_webauthn_ceremonies (user_id, kind, session_data, expires_at)
		SELECT NULL, 'login', '{}', $1 FROM generate_series(1, $2)`,
		now.Add(time.Minute),
		identity.MaxAnonymousCeremonies,
	)
	require.NoError(t, err)

	_, err = identity.SaveAnonymousCeremony(
		ctx, pool, identity.CeremonyLogin, []byte(`{}`), now.Add(time.Minute), now,
	)
	assert.ErrorIs(t, err, identity.ErrWebAuthnBusy)

	// A person's own ceremony is not counted against the anonymous ones.
	require.NoError(t, identity.SaveCeremony(
		ctx, pool, account, identity.CeremonyStepUp, []byte(`{}`), now.Add(time.Minute), now,
	))

	// Once they expire, the next begin sweeps them and goes through.
	_, err = pool.Exec(
		ctx,
		`UPDATE meta_webauthn_ceremonies SET expires_at = $1 WHERE user_id IS NULL`,
		now.Add(-time.Second),
	)
	require.NoError(t, err)
	_, err = identity.SaveAnonymousCeremony(
		ctx, pool, identity.CeremonyLogin, []byte(`{}`), now.Add(time.Minute), now,
	)
	require.NoError(t, err)
	var left int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM meta_webauthn_ceremonies WHERE user_id IS NULL`).Scan(&left))
	assert.Equal(t, 1, left)
}
