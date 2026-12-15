//go:build integration

package mfa

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/auth/webauthn/webauthntest"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

const (
	testRP     = "acme.example"
	testOrigin = "https://app.acme.example"
	testPass   = "password-1"
)

type keyWorld struct {
	pool *pgxpool.Pool
	svc  *Service
	ctx  context.Context
	id   uuid.UUID // the member, which is also the account here
}

func newKeyWorld(t *testing.T) keyWorld {
	t.Helper()
	pool := testkit.NewPostgres(t)
	tenant := uuid.New()
	m, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: tenant,
		Email:    uuid.NewString() + "@example.com",
		Password: testPass,
	})
	require.NoError(t, err)
	ceremonies, err := webauthn.New(webauthn.Config{
		RPID:          testRP,
		RPDisplayName: "Test",
		Origins:       []string{testOrigin},
	})
	require.NoError(t, err)
	router := tenancy.NewSingleDatabaseRouter(pool, secrets.EnvStore{})
	svc := New(NewPgMFARepository(kernel.IdentityDB{Pool: pool}), nil, nil).
		WithSink(action.NewSink(router)).
		WithWebAuthn(ceremonies)
	ctx := kernel.WithCaller(context.Background(), &permission.RequestContext{
		TenantID: tenant.String(),
		UserID:   m.ID.String(),
	})
	return keyWorld{
		pool: pool,
		svc:  svc,
		ctx:  ctx,
		id:   m.ID,
	}
}

// register runs a whole registration with key and returns the answer.
func (w keyWorld) register(
	t *testing.T,
	key *webauthntest.Authenticator,
	name, password, code string,
) (*WebauthnRegistered, error) {
	t.Helper()
	began, err := w.svc.BeginWebauthn(w.ctx, nil)
	require.NoError(t, err)
	answer, err := key.Register(began.Options)
	require.NoError(t, err)
	return w.svc.ConfirmWebauthn(w.ctx, &WebauthnRegistrationRequest{
		Name:       name,
		Password:   password,
		Code:       code,
		Credential: answer,
	})
}

func codeOf(t *testing.T, err error) (int, string) {
	t.Helper()
	se, ok := action.AsError(err)
	require.True(t, ok, "%v", err)
	return int(se.Status), se.Code
}

func TestTheFirstKeyTurnsTwoStepOnAndBringsTheRecoveryCodes(t *testing.T) {
	w := newKeyWorld(t)
	got, err := w.register(t, webauthntest.New(testRP, testOrigin), "Laptop", testPass, "")
	require.NoError(t, err)
	require.Equal(t, "Laptop", got.Key.Name)
	require.Len(t, got.RecoveryCodes, 10)

	status, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.True(t, status.Enabled)
	require.EqualValues(t, 10, status.RecoveryCodesLeft)
	require.Len(t, status.Webauthn, 1)
	require.Equal(t, got.Key.ID, status.Webauthn[0].ID)
}

func TestASecondKeyNeedsACodeAndBringsNoNewRecoveryCodes(t *testing.T) {
	w := newKeyWorld(t)
	first, err := w.register(t, webauthntest.New(testRP, testOrigin), "One", testPass, "")
	require.NoError(t, err)

	_, err = w.register(t, webauthntest.New(testRP, testOrigin), "Two", testPass, "000000")
	status, code := codeOf(t, err)
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, "mfa_invalid_code", code)

	second, err := w.register(
		t, webauthntest.New(testRP, testOrigin), "Two", testPass, first.RecoveryCodes[0],
	)
	require.NoError(t, err)
	require.Empty(t, second.RecoveryCodes, "the account already has its codes")
	status2, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.Len(t, status2.Webauthn, 2)
	require.EqualValues(t, 9, status2.RecoveryCodesLeft, "the code that proved it is spent")
}

func TestAWrongPasswordIsRefusedAndCounted(t *testing.T) {
	w := newKeyWorld(t)
	for i := 0; i < identity.MaxFailedLogins; i++ {
		_, err := w.register(t, webauthntest.New(testRP, testOrigin), "K", "wrong-password", "")
		status, code := codeOf(t, err)
		if i < identity.MaxFailedLogins-1 {
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, "wrong_password", code)
		}
	}
	_, err := w.register(t, webauthntest.New(testRP, testOrigin), "K", testPass, "")
	status, _ := codeOf(t, err)
	require.Equal(t, http.StatusTooManyRequests, status, "the wrong attempts were kept")
}

func TestARegistrationOnAnotherOriginOrOutOfOrderIsRefused(t *testing.T) {
	w := newKeyWorld(t)
	_, err := w.svc.ConfirmWebauthn(w.ctx, &WebauthnRegistrationRequest{
		Password:   testPass,
		Credential: []byte(`{}`),
	})
	status, code := codeOf(t, err)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "webauthn_invalid", code, "nothing was begun")

	_, err = w.register(t, webauthntest.New(testRP, "https://evil.example"), "K", testPass, "")
	status, code = codeOf(t, err)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "webauthn_invalid", code)

	// The begun registration is used up even by a refusal: it cannot be retried with another answer.
	st, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.False(t, st.Enabled)
}

func TestAnExpiredRegistrationIsRefused(t *testing.T) {
	w := newKeyWorld(t)
	began, err := w.svc.BeginWebauthn(w.ctx, nil)
	require.NoError(t, err)
	_, err = w.pool.Exec(
		context.Background(),
		`UPDATE meta_webauthn_ceremonies SET expires_at = now() - interval '1 minute'`,
	)
	require.NoError(t, err)
	answer, err := webauthntest.New(testRP, testOrigin).Register(began.Options)
	require.NoError(t, err)
	_, err = w.svc.ConfirmWebauthn(w.ctx, &WebauthnRegistrationRequest{
		Password:   testPass,
		Credential: answer,
	})
	_, code := codeOf(t, err)
	require.Equal(t, "webauthn_invalid", code)
}

func TestTheSameKeyCannotBeRegisteredTwice(t *testing.T) {
	w := newKeyWorld(t)
	key := webauthntest.New(testRP, testOrigin)
	first, err := w.register(t, key, "One", testPass, "")
	require.NoError(t, err)
	_, err = w.register(t, key, "Again", testPass, first.RecoveryCodes[0])
	status, code := codeOf(t, err)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "webauthn_invalid", code, "the browser excludes it, and the store refuses it")
}

func TestAnAccountHasAtMostTenKeys(t *testing.T) {
	w := newKeyWorld(t)
	first, err := w.register(t, webauthntest.New(testRP, testOrigin), "K0", testPass, "")
	require.NoError(t, err)
	for i := 1; i < identity.MaxWebAuthnKeys; i++ {
		_, err := w.register(
			t, webauthntest.New(testRP, testOrigin), "K", testPass, first.RecoveryCodes[i-1],
		)
		require.NoError(t, err)
	}
	_, err = w.register(
		t,
		webauthntest.New(testRP, testOrigin),
		"K",
		testPass,
		first.RecoveryCodes[9],
	)
	status, code := codeOf(t, err)
	require.Equal(t, http.StatusConflict, status)
	require.Equal(t, "webauthn_limit", code)
}

func TestRenameAndRemoveAndTheLastKeyTakesTheRecoveryCodes(t *testing.T) {
	w := newKeyWorld(t)
	got, err := w.register(t, webauthntest.New(testRP, testOrigin), "Old", testPass, "")
	require.NoError(t, err)

	require.NoError(t, w.svc.RenameWebauthn(w.ctx, got.Key.ID, &WebauthnRename{Name: " New "}))
	st, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.Equal(t, "New", st.Webauthn[0].Name)

	err = w.svc.RenameWebauthn(w.ctx, uuid.NewString(), &WebauthnRename{Name: "x"})
	status, _ := codeOf(t, err)
	require.Equal(t, http.StatusNotFound, status)
	err = w.svc.RenameWebauthn(w.ctx, got.Key.ID, &WebauthnRename{Name: string(make([]byte, 200))})
	status, _ = codeOf(t, err)
	require.Equal(t, http.StatusUnprocessableEntity, status)

	err = w.svc.RemoveWebauthn(w.ctx, got.Key.ID, &WebauthnProof{Password: testPass, Code: "nope"})
	status, _ = codeOf(t, err)
	require.Equal(
		t,
		http.StatusUnauthorized,
		status,
		"a code is needed while it is the only factor",
	)

	require.NoError(t, w.svc.RemoveWebauthn(w.ctx, got.Key.ID, &WebauthnProof{
		Password: testPass,
		Code:     got.RecoveryCodes[0],
	}))
	st, err = w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.False(t, st.Enabled)
	require.Empty(t, st.Webauthn)
	require.EqualValues(t, 0, st.RecoveryCodesLeft, "no factor left, so no recovery codes")
}

func TestKeysAreAuditedWithoutTheirContent(t *testing.T) {
	w := newKeyWorld(t)
	got, err := w.register(t, webauthntest.New(testRP, testOrigin), "Laptop", testPass, "")
	require.NoError(t, err)
	require.NoError(t, w.svc.RenameWebauthn(w.ctx, got.Key.ID, &WebauthnRename{Name: "Desk"}))
	require.Equal(t, 2, outboxAudits(t, w.pool, w.id))
	var diff string
	require.NoError(t, w.pool.QueryRow(
		context.Background(),
		`SELECT payload::text FROM meta_outbox_events WHERE topic = 'audit.entry' ORDER BY created_at LIMIT 1`,
	).
		Scan(&diff))
	require.Contains(t, diff, "securityKey")
	require.NotContains(t, diff, "public")
}

func TestWithoutARelyingPartyTheEndpointsAnswerDisabled(t *testing.T) {
	w := newKeyWorld(t)
	off := New(NewPgMFARepository(kernel.IdentityDB{Pool: w.pool}), nil, nil)
	_, err := off.BeginWebauthn(w.ctx, nil)
	status, code := codeOf(t, err)
	require.Equal(t, http.StatusNotImplemented, status)
	require.Equal(t, "webauthn_disabled", code)
}

func TestATenantThatTurnedKeysOffCannotRegisterOne(t *testing.T) {
	w := newKeyWorld(t)
	off := w.svc.WithEnabled(func(context.Context, uuid.UUID) bool { return false })
	_, err := off.BeginWebauthn(w.ctx, nil)
	status, code := codeOf(t, err)
	require.Equal(t, http.StatusNotImplemented, status)
	require.Equal(t, "webauthn_disabled", code)
}

// stepUp runs a whole key assertion and returns the one-use token it earns.
func (w keyWorld) stepUp(t *testing.T, key *webauthntest.Authenticator) (*WebauthnStepUp, error) {
	t.Helper()
	began, err := w.svc.StepUpOptions(w.ctx)
	require.NoError(t, err)
	answer, err := key.Assert(began.Options)
	require.NoError(t, err)
	return w.svc.StepUp(w.ctx, &WebauthnAssertion{Credential: answer})
}

func TestAKeyAssertionStandsForACodeOnceAndOnlyBriefly(t *testing.T) {
	w := newKeyWorld(t)
	key := webauthntest.New(testRP, testOrigin)
	first, err := w.register(t, key, "Laptop", testPass, "")
	require.NoError(t, err)

	// The token replaces the code that removing a key asks for, and only once.
	proof, err := w.stepUp(t, key)
	require.NoError(t, err)
	require.Contains(t, proof.Token, identity.StepUpProofPrefix)
	require.EqualValues(t, 120, proof.ExpiresInSeconds)
	second, err := w.register(t, webauthntest.New(testRP, testOrigin), "Two", testPass, proof.Token)
	require.NoError(t, err)
	require.Empty(t, second.RecoveryCodes)

	_, err = w.register(t, webauthntest.New(testRP, testOrigin), "Three", testPass, proof.Token)
	status, code := codeOf(t, err)
	require.Equal(
		t,
		http.StatusUnauthorized,
		status,
		"a proof is used up by the request it confirmed",
	)
	require.Equal(t, "mfa_invalid_code", code)

	// A token that has outlived its time is refused.
	proof, err = w.stepUp(t, key)
	require.NoError(t, err)
	_, err = w.pool.Exec(
		context.Background(),
		`UPDATE meta_webauthn_ceremonies SET expires_at = now() - interval '1 second' WHERE kind = 'proof'`,
	)
	require.NoError(t, err)
	err = w.svc.RemoveWebauthn(w.ctx, first.Key.ID, &WebauthnProof{
		Password: testPass,
		Code:     proof.Token,
	})
	status, _ = codeOf(t, err)
	require.Equal(t, http.StatusUnauthorized, status)

	// And it turns two-step sign-in off like a code would.
	proof, err = w.stepUp(t, key)
	require.NoError(t, err)
	require.NoError(t, w.svc.Disable(w.ctx, &MfaCodeRequest{Code: proof.Token}))
	st, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.False(t, st.Enabled)
}

func TestAStepUpNeedsABeginAKeyAndARightSignature(t *testing.T) {
	w := newKeyWorld(t)
	_, err := w.svc.StepUpOptions(w.ctx)
	_, code := codeOf(t, err)
	require.Equal(t, "webauthn_invalid", code, "no key, nothing to assert")

	key := webauthntest.New(testRP, testOrigin)
	_, err = w.register(t, key, "Laptop", testPass, "")
	require.NoError(t, err)

	_, err = w.svc.StepUp(w.ctx, &WebauthnAssertion{Credential: []byte(`{}`)})
	_, code = codeOf(t, err)
	require.Equal(t, "webauthn_invalid", code, "no assertion was begun")

	key.CorruptSignature = true
	_, err = w.stepUp(t, key)
	_, code = codeOf(t, err)
	require.Equal(t, "webauthn_invalid", code)
}

// A proof is worth nothing to an account that has no key (a code is all it has).
func TestAProofIsNotACodeForAnAccountWithoutAKey(t *testing.T) {
	w := newKeyWorld(t)
	enrol, err := w.svc.Begin(w.ctx)
	require.NoError(t, err)
	totp, err := identity.TOTPAt(enrol.Secret, time.Now())
	require.NoError(t, err)
	_, err = w.svc.Confirm(w.ctx, &MfaCodeRequest{Code: totp})
	require.NoError(t, err)
	err = w.svc.Disable(w.ctx, &MfaCodeRequest{Code: identity.StepUpProofPrefix + "forged"})
	status, _ := codeOf(t, err)
	require.Equal(t, http.StatusUnauthorized, status)
}

// registerPasskey runs a registration begun as a passkey.
func (w keyWorld) registerPasskey(
	t *testing.T,
	key *webauthntest.Authenticator,
	name, code string,
) (*WebauthnRegistered, error) {
	t.Helper()
	began, err := w.svc.BeginWebauthn(w.ctx, &WebauthnRegistrationBegin{Passkey: true})
	require.NoError(t, err)
	answer, err := key.Register(began.Options)
	require.NoError(t, err)
	return w.svc.ConfirmWebauthn(w.ctx, &WebauthnRegistrationRequest{
		Name:       name,
		Password:   testPass,
		Code:       code,
		Credential: answer,
	})
}

func TestAPasskeyRegistrationMarksTheKeyPasswordless(t *testing.T) {
	w := newKeyWorld(t)
	key := webauthntest.New(testRP, testOrigin)
	key.UserVerified = true
	got, err := w.registerPasskey(t, key, "Phone", "")
	require.NoError(t, err)
	require.True(t, got.Key.Passkey)

	// A plain registration stays a second factor only, even from a key that verifies the person.
	plain := webauthntest.New(testRP, testOrigin)
	plain.UserVerified = true
	second, err := w.register(t, plain, "Laptop", testPass, got.RecoveryCodes[0])
	require.NoError(t, err)
	require.False(t, second.Key.Passkey)

	st, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.Len(t, st.Webauthn, 2)
	require.True(t, st.Webauthn[0].Passkey)
	require.False(t, st.Webauthn[1].Passkey)
}

func TestAPasskeyRegistrationNeedsThePersonVerified(t *testing.T) {
	w := newKeyWorld(t)
	key := webauthntest.New(testRP, testOrigin) // reports no user verification
	_, err := w.registerPasskey(t, key, "Phone", "")
	_, code := codeOf(t, err)
	require.Equal(t, "webauthn_invalid", code)
	st, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.Empty(t, st.Webauthn, "nothing was stored")
}

func TestBeginningAgainReplacesTheEarlierKindOfRegistration(t *testing.T) {
	w := newKeyWorld(t)
	plainBegin, err := w.svc.BeginWebauthn(w.ctx, nil)
	require.NoError(t, err)
	_, err = w.svc.BeginWebauthn(w.ctx, &WebauthnRegistrationBegin{Passkey: true})
	require.NoError(t, err)
	// The plain options' answer no longer matches the waiting (passkey) ceremony.
	answer, err := webauthntest.New(testRP, testOrigin).Register(plainBegin.Options)
	require.NoError(t, err)
	_, err = w.svc.ConfirmWebauthn(w.ctx, &WebauthnRegistrationRequest{
		Password:   testPass,
		Credential: answer,
	})
	_, code := codeOf(t, err)
	require.Equal(t, "webauthn_invalid", code)
	var kinds []string
	rows, err := w.pool.Query(
		context.Background(),
		`SELECT kind FROM meta_webauthn_ceremonies WHERE user_id = $1 AND kind IN ('register', 'passkey')`,
		w.id,
	)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		kinds = append(kinds, k)
	}
	require.Equal(t, []string{"passkey"}, kinds, "only the latest begin waits")
}

// Status says whether an authenticator app is set up, apart from whether any second factor is: a person with only
// a security key is enabled without one.
func TestStatusTellsAnAuthenticatorAppFromAKeyAlone(t *testing.T) {
	w := newKeyWorld(t)
	_, err := w.register(t, webauthntest.New(testRP, testOrigin), "Laptop", testPass, "")
	require.NoError(t, err)
	st, err := w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.True(t, st.Enabled)
	require.False(t, st.TOTP, "a key is not an authenticator app")

	enrol, err := w.svc.Begin(w.ctx)
	require.NoError(t, err)
	totp, err := identity.TOTPAt(enrol.Secret, time.Now())
	require.NoError(t, err)
	_, err = w.svc.Confirm(w.ctx, &MfaCodeRequest{Code: totp})
	require.NoError(t, err)
	st, err = w.svc.Status(w.ctx)
	require.NoError(t, err)
	require.True(t, st.TOTP)
}

func TestTheTenantKeyPolicyRefusesSyncedAndUnlistedKeys(t *testing.T) {
	w := newKeyWorld(t)
	policy := KeyPolicy{}
	w.svc.WithKeyPolicy(func(context.Context, uuid.UUID) KeyPolicy { return policy })

	synced := webauthntest.New(testRP, testOrigin)
	synced.BackupEligible = true
	_, err := w.register(t, synced, "Phone", testPass, "")
	status, code := codeOf(t, err)
	require.Equal(t, 403, status)
	require.Equal(
		t,
		"webauthn_key_not_allowed",
		code,
		"AllowSynced is off: a synced key is refused",
	)

	policy = KeyPolicy{AllowSynced: false, AAGUIDs: []string{uuid.NewString()}}
	_, err = w.register(t, webauthntest.New(testRP, testOrigin), "Other model", testPass, "")
	status, code = codeOf(t, err)
	require.Equal(t, 403, status)
	require.Equal(t, "webauthn_key_not_allowed", code, "a model outside the list is refused")

	policy = KeyPolicy{AllowSynced: false, AAGUIDs: []string{uuid.Nil.String()}}
	_, err = w.register(t, webauthntest.New(testRP, testOrigin), "Listed", testPass, "")
	require.NoError(t, err, "a device-bound key of a listed model is accepted")
}
