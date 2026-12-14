package webauthn_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/auth/webauthn/webauthntest"
)

// passkey registers key as a passkey for u and returns the credential and the user as the finder
// knows them.
func passkey(
	t *testing.T,
	rp *webauthn.Ceremonies,
	u webauthn.User,
	key *webauthntest.Authenticator,
) (webauthn.Credential, webauthn.UserFinder) {
	t.Helper()
	opts, session, err := rp.BeginPasskeyRegistration(u)
	require.NoError(t, err)
	answer, err := key.Register(opts)
	require.NoError(t, err)
	cred, err := rp.FinishRegistration(u, session, answer)
	require.NoError(t, err)
	u.Credentials = []webauthn.Credential{cred}
	return cred, func(id, handle []byte) (webauthn.User, error) {
		if string(handle) != string(u.ID) {
			return webauthn.User{}, webauthn.ErrUnknownCredential
		}
		return u, nil
	}
}

func TestPasskeyRegistrationAsksForAResidentKeyAndUserVerification(t *testing.T) {
	rp := relyingParty(t)
	opts, _, err := rp.BeginPasskeyRegistration(person())
	require.NoError(t, err)
	var got struct {
		PublicKey struct {
			AuthenticatorSelection struct {
				ResidentKey        string `json:"residentKey"`
				RequireResidentKey bool   `json:"requireResidentKey"`
				UserVerification   string `json:"userVerification"`
			} `json:"authenticatorSelection"`
		} `json:"publicKey"`
	}
	require.NoError(t, json.Unmarshal(opts, &got))
	sel := got.PublicKey.AuthenticatorSelection
	assert.Equal(t, "required", sel.ResidentKey)
	assert.True(t, sel.RequireResidentKey)
	assert.Equal(t, "required", sel.UserVerification)
}

func TestAPasskeySignsInWithoutKnowingWhoItIs(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	key := webauthntest.New(rpID, origin)
	key.UserVerified = true
	key.UserHandle = u.ID
	cred, find := passkey(t, rp, u, key)
	assert.True(t, cred.UserVerified)

	opts, session, err := rp.BeginPasskeyLogin()
	require.NoError(t, err)
	var got struct {
		PublicKey struct {
			AllowCredentials []any  `json:"allowCredentials"`
			UserVerification string `json:"userVerification"`
		} `json:"publicKey"`
	}
	require.NoError(t, json.Unmarshal(opts, &got))
	assert.Empty(t, got.PublicKey.AllowCredentials, "no credentials are named")
	assert.Equal(t, "required", got.PublicKey.UserVerification)

	answer, err := key.Assert(opts)
	require.NoError(t, err)
	who, used, err := rp.FinishPasskeyLogin(find, session, answer)
	require.NoError(t, err)
	assert.Equal(t, u.ID, who.ID)
	assert.Equal(t, cred.ID, used.ID)
	assert.EqualValues(t, 1, used.SignCount)
}

func TestAPasskeySignInRefusesWhatDoesNotVerify(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	newKey := func() *webauthntest.Authenticator {
		k := webauthntest.New(rpID, origin)
		k.UserVerified = true
		k.UserHandle = u.ID
		return k
	}
	cases := map[string]func(k *webauthntest.Authenticator){
		"a bad signature":       func(k *webauthntest.Authenticator) { k.CorruptSignature = true },
		"another challenge":     func(k *webauthntest.Authenticator) { k.ChallengeOverride = "AAAA" },
		"another origin":        func(k *webauthntest.Authenticator) { k.Origin = "https://evil.example" },
		"person not verified":   func(k *webauthntest.Authenticator) { k.UserVerified = false },
		"another relying party": func(k *webauthntest.Authenticator) { k.RPID = "evil.example" },
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			key := newKey()
			_, find := passkey(t, rp, u, key)
			opts, session, err := rp.BeginPasskeyLogin()
			require.NoError(t, err)
			tamper(key)
			answer, err := key.Assert(opts)
			require.NoError(t, err)
			_, _, err = rp.FinishPasskeyLogin(find, session, answer)
			require.Error(t, err)
			assert.True(t, errors.Is(err, webauthn.ErrVerification), "%v", err)
		})
	}
}

func TestAPasskeySignInRefusesAHandleThatIsNotTheOwners(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	key := webauthntest.New(rpID, origin)
	key.UserVerified = true
	key.UserHandle = u.ID
	_, find := passkey(t, rp, u, key)

	opts, session, err := rp.BeginPasskeyLogin()
	require.NoError(t, err)
	key.UserHandle = person().ID // claims to be someone else
	answer, err := key.Assert(opts)
	require.NoError(t, err)
	_, _, err = rp.FinishPasskeyLogin(find, session, answer)
	assert.ErrorIs(t, err, webauthn.ErrUnknownCredential)
}

func TestAPasskeySignInRefusesAnAssertionWithNoUserHandle(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	key := webauthntest.New(rpID, origin)
	key.UserVerified = true
	_, find := passkey(t, rp, u, key)
	opts, session, err := rp.BeginPasskeyLogin()
	require.NoError(t, err)
	answer, err := key.Assert(opts)
	require.NoError(t, err)
	_, _, err = rp.FinishPasskeyLogin(find, session, answer)
	require.Error(t, err, "a discoverable sign-in must say who it is")
}
