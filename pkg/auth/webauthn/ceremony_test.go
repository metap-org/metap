package webauthn_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/auth/webauthn/webauthntest"
)

const (
	rpID   = "acme.example"
	origin = "https://app.acme.example"
)

func relyingParty(t *testing.T) *webauthn.Ceremonies {
	t.Helper()
	c, err := webauthn.New(webauthn.Config{
		RPID:          rpID,
		RPDisplayName: "Acme",
		Origins:       []string{origin},
	})
	require.NoError(t, err)
	return c
}

func person() webauthn.User {
	id := uuid.New()
	return webauthn.User{
		ID:          id[:],
		Name:        "alice@acme.example",
		DisplayName: "Alice",
	}
}

// register runs a whole registration with key and returns the credential to store.
func register(
	t *testing.T,
	rp *webauthn.Ceremonies,
	u webauthn.User,
	key *webauthntest.Authenticator,
) webauthn.Credential {
	t.Helper()
	opts, session, err := rp.BeginRegistration(u)
	require.NoError(t, err)
	answer, err := key.Register(opts)
	require.NoError(t, err)
	cred, err := rp.FinishRegistration(u, session, answer)
	require.NoError(t, err)
	return cred
}

func TestAKeyRegistersAndThenSignsIn(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	key := webauthntest.New(rpID, origin)

	cred := register(t, rp, u, key)
	assert.Equal(t, key.CredentialID, cred.ID)
	assert.NotEmpty(t, cred.PublicKey)
	assert.Zero(t, cred.SignCount)
	u.Credentials = []webauthn.Credential{cred}

	opts, session, err := rp.BeginLogin(u)
	require.NoError(t, err)
	answer, err := key.Assert(opts)
	require.NoError(t, err)
	updated, err := rp.FinishLogin(u, session, answer)
	require.NoError(t, err)
	assert.Equal(t, key.CredentialID, updated.ID)
	assert.EqualValues(t, 1, updated.SignCount, "the counter moved forward and is to be stored")

	// The next sign-in works from the stored, updated credential.
	u.Credentials = []webauthn.Credential{updated}
	opts, session, err = rp.BeginLogin(u)
	require.NoError(t, err)
	answer, _ = key.Assert(opts)
	updated, err = rp.FinishLogin(u, session, answer)
	require.NoError(t, err)
	assert.EqualValues(t, 2, updated.SignCount)
}

func TestRegistrationOptionsExcludeTheKeysTheAccountHas(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	key := webauthntest.New(rpID, origin)
	u.Credentials = []webauthn.Credential{register(t, rp, u, key)}

	opts, _, err := rp.BeginRegistration(u)
	require.NoError(t, err)
	var doc struct {
		PublicKey struct {
			Exclude []struct {
				ID string `json:"id"`
			} `json:"excludeCredentials"`
			RP struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"rp"`
			Attestation string `json:"attestation"`
		} `json:"publicKey"`
	}
	require.NoError(t, json.Unmarshal(opts, &doc))
	require.Len(t, doc.PublicKey.Exclude, 1)
	assert.Equal(t, "acme.example", doc.PublicKey.RP.ID)
	assert.Equal(t, "Acme", doc.PublicKey.RP.Name)
	assert.Equal(t, "none", doc.PublicKey.Attestation)
}

func TestLoginOptionsAllowOnlyTheAccountsKeys(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	_, _, err := rp.BeginLogin(u)
	assert.ErrorIs(t, err, webauthn.ErrNoCredentials)

	key := webauthntest.New(rpID, origin)
	u.Credentials = []webauthn.Credential{register(t, rp, u, key)}
	opts, _, err := rp.BeginLogin(u)
	require.NoError(t, err)
	var doc struct {
		PublicKey struct {
			Allow []struct {
				ID string `json:"id"`
			} `json:"allowCredentials"`
			UV string `json:"userVerification"`
		} `json:"publicKey"`
	}
	require.NoError(t, json.Unmarshal(opts, &doc))
	require.Len(t, doc.PublicKey.Allow, 1)
	assert.Equal(t, "preferred", doc.PublicKey.UV)
}

// Every refusal is the same ErrVerification, whatever went wrong.
func TestRegistrationRefusesWhatDoesNotVerify(t *testing.T) {
	rp := relyingParty(t)
	for name, tweak := range map[string]func(*webauthntest.Authenticator){
		"another origin": func(a *webauthntest.Authenticator) { a.Origin = "https://evil.example" },
		"another RP ID":  func(a *webauthntest.Authenticator) { a.RPID = "evil.example" },
		"another challenge": func(a *webauthntest.Authenticator) {
			a.ChallengeOverride = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		},
		"backup state without eligibility": func(a *webauthntest.Authenticator) {
			a.BackupEligible, a.BackupState = false, true
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := person()
			key := webauthntest.New(rpID, origin)
			tweak(key)
			opts, session, err := rp.BeginRegistration(u)
			require.NoError(t, err)
			answer, err := key.Register(opts)
			require.NoError(t, err)
			_, err = rp.FinishRegistration(u, session, answer)
			assert.ErrorIs(t, err, webauthn.ErrVerification)
		})
	}
}

func TestRegistrationRefusesAnotherUsersSessionAndGarbage(t *testing.T) {
	rp := relyingParty(t)
	alice, bob := person(), person()
	key := webauthntest.New(rpID, origin)
	opts, session, err := rp.BeginRegistration(alice)
	require.NoError(t, err)
	answer, _ := key.Register(opts)

	_, err = rp.FinishRegistration(bob, session, answer)
	assert.ErrorIs(t, err, webauthn.ErrVerification, "a session is the begun user's alone")
	_, err = rp.FinishRegistration(alice, session, []byte(`{"not":"a credential"}`))
	assert.ErrorIs(t, err, webauthn.ErrVerification)
	_, err = rp.FinishRegistration(alice, []byte(`not json`), answer)
	assert.ErrorIs(t, err, webauthn.ErrVerification)
}

func TestRegistrationRefusesAnExpiredSession(t *testing.T) {
	rp := relyingParty(t)
	u := person()
	key := webauthntest.New(rpID, origin)
	opts, session, err := rp.BeginRegistration(u)
	require.NoError(t, err)
	var data map[string]any
	require.NoError(t, json.Unmarshal(session, &data))
	data["expires"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	expired, _ := json.Marshal(data)
	answer, _ := key.Register(opts)
	_, err = rp.FinishRegistration(u, expired, answer)
	assert.ErrorIs(t, err, webauthn.ErrVerification)
}

func signedInKey(
	t *testing.T,
	rp *webauthn.Ceremonies,
) (webauthn.User, *webauthntest.Authenticator) {
	t.Helper()
	u := person()
	key := webauthntest.New(rpID, origin)
	u.Credentials = []webauthn.Credential{register(t, rp, u, key)}
	return u, key
}

func TestLoginRefusesWhatDoesNotVerify(t *testing.T) {
	rp := relyingParty(t)
	for name, tweak := range map[string]func(*webauthntest.Authenticator){
		"another origin": func(a *webauthntest.Authenticator) { a.Origin = "https://evil.example" },
		"another RP ID":  func(a *webauthntest.Authenticator) { a.RPID = "evil.example" },
		"another challenge": func(a *webauthntest.Authenticator) {
			a.ChallengeOverride = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		},
		"a broken signature": func(a *webauthntest.Authenticator) { a.CorruptSignature = true },
	} {
		t.Run(name, func(t *testing.T) {
			u, key := signedInKey(t, rp)
			tweak(key)
			opts, session, err := rp.BeginLogin(u)
			require.NoError(t, err)
			answer, err := key.Assert(opts)
			require.NoError(t, err)
			_, err = rp.FinishLogin(u, session, answer)
			assert.ErrorIs(t, err, webauthn.ErrVerification)
		})
	}
}

func TestAnAnswerIsGoodForTheChallengeItWasMadeFor(t *testing.T) {
	rp := relyingParty(t)
	u, key := signedInKey(t, rp)
	opts1, _, err := rp.BeginLogin(u)
	require.NoError(t, err)
	answer, _ := key.Assert(opts1)

	_, session2, err := rp.BeginLogin(u)
	require.NoError(t, err)
	_, err = rp.FinishLogin(u, session2, answer)
	assert.ErrorIs(
		t,
		err,
		webauthn.ErrVerification,
		"a recorded answer does not open a new sign-in",
	)
}

func TestAKeyOfAnotherAccountIsRefused(t *testing.T) {
	rp := relyingParty(t)
	alice, _ := signedInKey(t, rp)
	_, mallory := signedInKey(t, rp) // registered to someone else, not to alice
	opts, session, err := rp.BeginLogin(alice)
	require.NoError(t, err)
	answer, _ := mallory.Assert(opts)
	_, err = rp.FinishLogin(alice, session, answer)
	require.Error(t, err)
	assert.True(t,
		errorsIs(err, webauthn.ErrUnknownCredential) || errorsIs(err, webauthn.ErrVerification),
		"%v", err)
}

func TestACounterThatGoesBackwardsMeansACloneAndZeroZeroDoesNot(t *testing.T) {
	rp := relyingParty(t)
	u, key := signedInKey(t, rp)

	// Forward: fine, and the stored credential follows.
	for range 3 {
		opts, session, err := rp.BeginLogin(u)
		require.NoError(t, err)
		answer, _ := key.Assert(opts)
		updated, err := rp.FinishLogin(u, session, answer)
		require.NoError(t, err)
		u.Credentials = []webauthn.Credential{updated}
	}
	assert.EqualValues(t, 3, u.Credentials[0].SignCount)

	// A copy of the key that only got as far as 1: its next assertion says 2, behind the stored 3.
	key.Counter = 1
	opts, session, err := rp.BeginLogin(u)
	require.NoError(t, err)
	answer, _ := key.Assert(opts)
	_, err = rp.FinishLogin(u, session, answer)
	assert.ErrorIs(t, err, webauthn.ErrCloned)

	// A synced passkey that never counts keeps 0 and is not a clone.
	u2 := person()
	passkey := webauthntest.New(rpID, origin)
	passkey.HoldCounter = true
	passkey.BackupEligible, passkey.BackupState = true, true
	u2.Credentials = []webauthn.Credential{register(t, rp, u2, passkey)}
	assert.True(t, u2.Credentials[0].BackupEligible)
	assert.True(t, u2.Credentials[0].BackupState)
	for range 2 {
		opts, session, err := rp.BeginLogin(u2)
		require.NoError(t, err)
		answer, _ := passkey.Assert(opts)
		updated, err := rp.FinishLogin(u2, session, answer)
		require.NoError(t, err)
		assert.Zero(t, updated.SignCount)
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }

func TestAWorkspaceAtItsOwnAddressHasItsOwnKeys(t *testing.T) {
	const acme, other = "https://acme.shops.example", "https://other.shops.example"
	base, err := webauthn.New(webauthn.Config{
		RPID:          "shops.example",
		RPDisplayName: "Shops",
		Origins:       []string{"https://shops.example"},
	})
	require.NoError(t, err)
	there, ok := webauthn.At(base, acme).(*webauthn.Ceremonies)
	require.True(t, ok)

	u := person()
	key := webauthntest.New("acme.shops.example", acme)
	u.Credentials = []webauthn.Credential{register(t, there, u, key)}
	signIn := func(rp webauthn.Ceremony) error {
		opts, session, err := rp.BeginLogin(u)
		require.NoError(t, err)
		answer, err := key.Assert(opts)
		if err != nil {
			return err
		}
		_, err = rp.FinishLogin(u, session, answer)
		return err
	}
	require.NoError(t, signIn(there))
	require.Error(t, signIn(webauthn.At(base, other)), "another workspace")
	require.Error(t, signIn(base), "the address of the deployment")
}

func TestWorkspacesShareTheRelyingPartyThatWasConfigured(t *testing.T) {
	base, err := webauthn.New(webauthn.Config{
		RPID:          "shops.example",
		RPDisplayName: "Shops",
		Origins:       []string{"https://shops.example"},
		Shared:        true,
	})
	require.NoError(t, err)
	for origin, id := range map[string]string{
		"https://acme.shops.example": "shops.example",
		"https://acme.example.net":   "acme.example.net",
		"https://notshops.example":   "notshops.example",
	} {
		there, ok := webauthn.At(base, origin).(*webauthn.Ceremonies)
		require.True(t, ok)
		register(t, there, person(), webauthntest.New(id, origin))
	}
}

func TestAnAddressWithoutARelyingPartyKeepsTheConfiguredOne(t *testing.T) {
	base := relyingParty(t)
	assert.Same(t, base, webauthn.At(base, ""))
	assert.Same(t, base, webauthn.At(base, origin))
	assert.Same(t, base, webauthn.At(base, "http://acme.example.net"), "http outside localhost")
	assert.NotSame(t, base, webauthn.At(base, "http://acme.localhost:5180"))
	assert.Nil(t, webauthn.At(nil, origin), "security keys are off")
}
