//go:build integration

package web_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/auth/webauthn/webauthntest"
	"github.com/metap-org/metap/pkg/config"
)

type passkeyWorld struct {
	pool    *pgxpool.Pool
	tenant  uuid.UUID
	account uuid.UUID
	email   string
	key     *webauthntest.Authenticator
	cer     *webauthn.Ceremonies
}

// newPasskeyWorld is one account with a password and a registered passkey (passwordless) and, when
// plain is set, one more key that is only a second factor.
func newPasskeyWorld(t *testing.T) passkeyWorld {
	t.Helper()
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	email := uuid.NewString() + "@example.com"
	m, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: tenant,
		Email:    email,
		Password: waPass,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE FROM meta_tenant_configs",
			"DELETE FROM meta_tenant_auth_configs",
			"DELETE FROM meta_webauthn_ceremonies",
			"DELETE FROM meta_webauthn_credentials",
			"DELETE FROM meta_mfa_recovery_codes",
			"DELETE FROM meta_mfa_challenges",
			"DELETE FROM meta_mfa_guard",
		} {
			pool.Exec(context.Background(), q)
		}
		pool.Exec(context.Background(), "DELETE FROM meta_users WHERE id = $1", m.AccountID)
	})
	cer, err := webauthn.New(webauthn.Config{
		RPID:          waRP,
		RPDisplayName: "Test",
		Origins:       []string{waOrigin},
	})
	require.NoError(t, err)
	key := webauthntest.New(waRP, waOrigin)
	key.UserVerified = true
	key.UserHandle = m.AccountID[:]
	return passkeyWorld{
		pool:    pool,
		tenant:  tenant,
		account: m.AccountID,
		email:   email,
		key:     key,
		cer:     cer,
	}
}

// register stores key as the account's key, a passkey or not.
func (w passkeyWorld) register(t *testing.T, key *webauthntest.Authenticator, passkey bool) {
	t.Helper()
	u := webauthn.User{ID: w.account[:], Name: w.email, DisplayName: w.email}
	begin := w.cer.BeginRegistration
	if passkey {
		begin = w.cer.BeginPasskeyRegistration
	}
	opts, session, err := begin(u)
	require.NoError(t, err)
	answer, err := key.Register(opts)
	require.NoError(t, err)
	cred, err := w.cer.FinishRegistration(u, session, answer)
	require.NoError(t, err)
	_, err = identity.AddWebAuthnKey(context.Background(), w.pool, w.account, identity.WebAuthnKey{
		Name:         "k",
		CredentialID: cred.ID,
		PublicKey:    cred.PublicKey,
		SignCount:    cred.SignCount,
		Transports:   cred.Transports,
		Passwordless: passkey && cred.UserVerified,
	}, time.Now())
	require.NoError(t, err)
}

type passkeyClient struct {
	t    *testing.T
	base string
}

func (c passkeyClient) post(path string, body map[string]any) (int, map[string]any) {
	res := doRequest(c.t, "POST", c.base+path, "", body)
	return res.StatusCode, decodeJSON(c.t, res)
}

// signIn runs both steps with key and returns the second answer.
func (c passkeyClient) signIn(
	key *webauthntest.Authenticator,
	tenant *uuid.UUID,
) (int, map[string]any) {
	c.t.Helper()
	status, out := c.post("/auth/login/passkey/options", nil)
	require.Equal(c.t, 200, status, "%v", out)
	data := out["data"].(map[string]any)
	opts, err := json.Marshal(data["options"])
	require.NoError(c.t, err)
	answer, err := key.Assert(opts)
	require.NoError(c.t, err)
	body := map[string]any{
		"ceremonyId": data["ceremonyId"],
		"credential": json.RawMessage(answer),
	}
	if tenant != nil {
		body["tenantId"] = tenant.String()
	}
	return c.post("/auth/login/passkey", body)
}

func (w passkeyWorld) server(t *testing.T, _ any) passkeyClient {
	t.Helper()
	state, _ := newTestState(t, w.pool, httpTestEntity())
	state.WebAuthn = w.cer
	return passkeyClient{t: t, base: startTestServer(t, state, nil)}
}

func (w passkeyWorld) setTenant(t *testing.T, key string, value string) {
	t.Helper()
	state, _ := newTestState(t, w.pool, httpTestEntity())
	require.NoError(
		t,
		state.Config.SetTenant(
			context.Background(), w.pool, w.tenant, key, json.RawMessage(value),
		),
	)
}

func TestSignInWithAPasskeyNeedsNoPasswordAndNoEmail(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	c := w.server(t, nil)

	status, out := c.signIn(w.key, nil)
	require.Equal(t, 200, status, "%v", out)
	assert.NotEmpty(t, out["data"].(map[string]any)["token"])
	var used *time.Time
	require.NoError(t, w.pool.QueryRow(context.Background(),
		`SELECT last_used_at FROM meta_webauthn_credentials WHERE user_id = $1`, w.account).
		Scan(&used))
	assert.NotNil(t, used)
}

func TestAPasskeyCeremonyAnswersOnce(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	c := w.server(t, nil)

	status, out := c.post("/auth/login/passkey/options", nil)
	require.Equal(t, 200, status)
	data := out["data"].(map[string]any)
	opts, _ := json.Marshal(data["options"])
	answer, err := w.key.Assert(opts)
	require.NoError(t, err)
	body := map[string]any{"ceremonyId": data["ceremonyId"], "credential": json.RawMessage(answer)}
	status, _ = c.post("/auth/login/passkey", body)
	require.Equal(t, 200, status)
	status, out = c.post("/auth/login/passkey", body)
	assert.Equal(t, 401, status, "the same ceremony cannot be answered twice")
	assert.Equal(t, "webauthn_invalid", out["error"].(map[string]any)["code"])

	status, out = c.post("/auth/login/passkey", map[string]any{
		"ceremonyId": uuid.NewString(),
		"credential": json.RawMessage(answer),
	})
	assert.Equal(t, 401, status, "an unknown ceremony")
	assert.Equal(t, "webauthn_invalid", out["error"].(map[string]any)["code"])
}

func TestSignInWithAPasskeyRefusesWhatIsNotOne(t *testing.T) {
	invalid := func(t *testing.T, status int, out map[string]any) {
		t.Helper()
		assert.Equal(t, 401, status, "%v", out)
		assert.Equal(t, "webauthn_invalid", out["error"].(map[string]any)["code"])
	}

	t.Run("a key that is only a second factor", func(t *testing.T) {
		w := newPasskeyWorld(t)
		w.register(t, w.key, false)
		status, out := w.server(t, nil).signIn(w.key, nil)
		invalid(t, status, out)
	})
	t.Run("a bad signature", func(t *testing.T) {
		w := newPasskeyWorld(t)
		w.register(t, w.key, true)
		w.key.CorruptSignature = true
		status, out := w.server(t, nil).signIn(w.key, nil)
		invalid(t, status, out)
	})
	t.Run("the person was not verified", func(t *testing.T) {
		w := newPasskeyWorld(t)
		w.register(t, w.key, true)
		w.key.UserVerified = false
		status, out := w.server(t, nil).signIn(w.key, nil)
		invalid(t, status, out)
	})
	t.Run("a handle that is not the owner's", func(t *testing.T) {
		w := newPasskeyWorld(t)
		w.register(t, w.key, true)
		other := uuid.New()
		w.key.UserHandle = other[:]
		status, out := w.server(t, nil).signIn(w.key, nil)
		invalid(t, status, out)
	})
	t.Run("a key nobody registered", func(t *testing.T) {
		w := newPasskeyWorld(t)
		w.register(t, w.key, true)
		stranger := webauthntest.New(waRP, waOrigin)
		stranger.UserVerified = true
		stranger.UserHandle = w.account[:]
		status, out := w.server(t, nil).signIn(stranger, nil)
		invalid(t, status, out)
	})
	t.Run("a disabled account", func(t *testing.T) {
		w := newPasskeyWorld(t)
		w.register(t, w.key, true)
		_, err := w.pool.Exec(context.Background(),
			`UPDATE meta_users SET status = 'disabled' WHERE id = $1`, w.account)
		require.NoError(t, err)
		status, out := w.server(t, nil).signIn(w.key, nil)
		invalid(t, status, out)
	})
}

func TestAPasskeyIsBothFactorsSoATenantThatRequiresMFAAsksForNoSecondStep(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	w.setTenant(t, config.AuthRequireMFA, "true")
	c := w.server(t, nil)

	status, out := c.signIn(w.key, nil)
	require.Equal(t, 200, status, "%v", out)
	data := out["data"].(map[string]any)
	assert.NotEmpty(t, data["token"])
	assert.Nil(t, data["mfaRequired"])

	// The same account's password still goes through the second step.
	res := doRequest(t, "POST", c.base+"/auth/login", "",
		map[string]any{"email": w.email, "password": waPass})
	pw := decodeJSON(t, res)["data"].(map[string]any)
	assert.Equal(t, true, pw["mfaRequired"])
}

func TestAPasskeyIsRefusedWhereSSOIsEnforced(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	require.NoError(t, sso.SaveOidcConfig(context.Background(), w.pool, w.tenant, &sso.OidcConfig{
		IssuerURL:    "https://idp.example.com",
		ClientID:     "metap",
		EmailDomains: []string{"example.com"},
		Enforced:     true,
	}, true))
	status, out := w.server(t, nil).signIn(w.key, nil)
	assert.Equal(t, 403, status, "%v", out)
	assert.Equal(t, "sso_required", out["error"].(map[string]any)["code"])
}

func TestATenantCanTurnPasskeySignInOff(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	w.setTenant(t, config.AuthPasskeyLoginEnabled, "false")
	status, out := w.server(t, nil).signIn(w.key, nil)
	assert.Equal(t, 403, status, "%v", out)
	assert.Equal(t, "passkey_disabled", out["error"].(map[string]any)["code"])
}

func TestATenantThatTurnedKeysOffRefusesPasskeysToo(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	w.setTenant(t, config.AuthWebAuthnEnabled, "false")
	status, out := w.server(t, nil).signIn(w.key, nil)
	assert.Equal(t, 403, status, "%v", out)
	assert.Equal(t, "passkey_disabled", out["error"].(map[string]any)["code"])
}

func TestWithoutARelyingPartyPasskeySignInIsOff(t *testing.T) {
	w := newPasskeyWorld(t)
	state, _ := newTestState(t, w.pool, httpTestEntity())
	c := passkeyClient{t: t, base: startTestServer(t, state, nil)}
	status, out := c.post("/auth/login/passkey/options", nil)
	assert.Equal(t, 501, status)
	assert.Equal(t, "webauthn_disabled", out["error"].(map[string]any)["code"])
}
