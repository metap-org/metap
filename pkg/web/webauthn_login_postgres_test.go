//go:build integration

package web_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/auth/webauthn/webauthntest"
	"github.com/metap-org/metap/pkg/config"
)

const (
	waRP     = "acme.example"
	waOrigin = "https://app.acme.example"
	waPass   = "first-password"
)

// Roadmap 130 PR 4: a person whose second factor is a security key signs in in two steps, the key's
// answer works once, a bad answer burns the challenge, and a tenant can turn keys off.
func TestLoginWithASecurityKey(t *testing.T) {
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
		pool.Exec(context.Background(), "DELETE FROM meta_tenant_configs")
		pool.Exec(
			context.Background(),
			"DELETE FROM meta_mfa_challenges WHERE user_id = $1",
			m.AccountID,
		)
		pool.Exec(
			context.Background(),
			"DELETE FROM meta_webauthn_ceremonies WHERE user_id = $1",
			m.AccountID,
		)
		pool.Exec(
			context.Background(),
			"DELETE FROM meta_webauthn_credentials WHERE user_id = $1",
			m.AccountID,
		)
		pool.Exec(
			context.Background(),
			"DELETE FROM meta_mfa_recovery_codes WHERE user_id = $1",
			m.AccountID,
		)
		pool.Exec(
			context.Background(),
			"DELETE FROM meta_mfa_guard WHERE user_id = $1",
			m.AccountID,
		)
		pool.Exec(context.Background(), "DELETE FROM meta_users WHERE id = $1", m.AccountID)
	})

	ceremonies, err := webauthn.New(webauthn.Config{
		RPID:          waRP,
		RPDisplayName: "Test",
		Origins:       []string{waOrigin},
	})
	require.NoError(t, err)
	key := webauthntest.New(waRP, waOrigin)
	user := webauthn.User{ID: m.AccountID[:], Name: email, DisplayName: email}
	opts, session, err := ceremonies.BeginRegistration(user)
	require.NoError(t, err)
	answer, err := key.Register(opts)
	require.NoError(t, err)
	cred, err := ceremonies.FinishRegistration(user, session, answer)
	require.NoError(t, err)
	_, err = identity.AddWebAuthnKey(ctx, pool, m.AccountID, identity.WebAuthnKey{
		Name:         "Laptop",
		CredentialID: cred.ID,
		PublicKey:    cred.PublicKey,
		SignCount:    cred.SignCount,
		Transports:   cred.Transports,
	}, time.Now())
	require.NoError(t, err)

	state, _ := newTestState(t, pool, httpTestEntity())
	state.WebAuthn = ceremonies
	base := startTestServer(t, state, nil)
	post := func(path string, body map[string]any) (int, map[string]any) {
		res := doRequest(t, "POST", base+path, "", body)
		return res.StatusCode, decodeJSON(t, res)
	}
	login := func() map[string]any {
		status, out := post("/auth/login", map[string]any{"email": email, "password": waPass})
		require.Equal(t, 200, status)
		return out["data"].(map[string]any)
	}
	assertion := func(token string) json.RawMessage {
		status, out := post("/auth/login/webauthn/options", map[string]any{"mfaToken": token})
		require.Equal(t, 200, status, "%v", out)
		raw, err := json.Marshal(out["data"].(map[string]any)["options"])
		require.NoError(t, err)
		got, err := key.Assert(raw)
		require.NoError(t, err)
		return got
	}

	// The password alone no longer gives a session, and the step offers the key and recovery codes.
	step1 := login()
	require.Equal(t, true, step1["mfaRequired"])
	assert.ElementsMatch(t, []any{"webauthn", "recovery"}, step1["mfaMethods"])
	assert.Nil(t, step1["token"])
	token := step1["mfaToken"].(string)

	// A key's answer finishes the sign-in, once.
	answerJSON := assertion(token)
	status, out := post(
		"/auth/login/webauthn",
		map[string]any{"mfaToken": token, "credential": json.RawMessage(answerJSON)},
	)
	require.Equal(t, 200, status, "%v", out)
	assert.NotEmpty(t, out["data"].(map[string]any)["token"])
	status, out = post(
		"/auth/login/webauthn",
		map[string]any{"mfaToken": token, "credential": json.RawMessage(answerJSON)},
	)
	assert.Equal(t, 401, status, "the challenge is used up")
	assert.Equal(t, "mfa_challenge", out["error"].(map[string]any)["code"])

	var used *time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT last_used_at FROM meta_webauthn_credentials WHERE user_id = $1`, m.AccountID).
		Scan(&used))
	assert.NotNil(t, used, "the key's use is recorded")

	// A bad signature is refused and burns the challenge's tries.
	token = login()["mfaToken"].(string)
	key.CorruptSignature = true
	bad := assertion(token)
	key.CorruptSignature = false
	status, out = post(
		"/auth/login/webauthn",
		map[string]any{"mfaToken": token, "credential": json.RawMessage(bad)},
	)
	assert.Equal(t, 401, status)
	assert.Equal(t, "webauthn_invalid", out["error"].(map[string]any)["code"])

	// Without options being asked for first, there is nothing to answer.
	token = login()["mfaToken"].(string)
	status, out = post(
		"/auth/login/webauthn",
		map[string]any{"mfaToken": token, "credential": json.RawMessage(answerJSON)},
	)
	assert.Equal(t, 401, status)
	assert.Equal(t, "webauthn_invalid", out["error"].(map[string]any)["code"])

	// A tenant that turned keys off offers only a recovery code, and refuses the options.
	require.NoError(
		t,
		state.Config.SetTenant(
			ctx, pool, m.TenantID, config.AuthWebAuthnEnabled, json.RawMessage("false"),
		),
	)
	// (a new server: the first one caches the tenant's configuration)
	state2, _ := newTestState(t, pool, httpTestEntity())
	state2.WebAuthn = ceremonies
	base = startTestServer(t, state2, nil)
	off := login()
	assert.ElementsMatch(t, []any{"recovery"}, off["mfaMethods"])
	status, out = post(
		"/auth/login/webauthn/options",
		map[string]any{"mfaToken": off["mfaToken"]},
	)
	assert.Equal(t, 501, status)
	assert.Equal(t, "webauthn_disabled", out["error"].(map[string]any)["code"])
}
