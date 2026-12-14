//go:build integration

package web_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
)

// signedInWith is how the account's newest session was opened, and its audit entry's text.
func signedInWith(t *testing.T, pool *pgxpool.Pool, account uuid.UUID) (method, entry string) {
	t.Helper()
	ctx := context.Background()
	var session uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT id, coalesce(sign_in_method, '') FROM meta_sessions WHERE user_id = $1
		ORDER BY created_at DESC LIMIT 1`, account).Scan(&session, &method))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT payload::text FROM meta_outbox_events
		WHERE topic = $1 AND aggregate_type = 'meta_sessions' AND aggregate_id = $2`,
		audit.Topic, session).Scan(&entry), "the sign-in is audited with its session")
	return method, entry
}

func TestAPasswordSignInRecordsItsMethodInTheSessionAndTheAudit(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	email := uuid.NewString() + "@example.com"
	m, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: uuid.New(),
		Email:    email,
		Password: waPass,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM meta_users WHERE id = $1", m.AccountID)
	})
	state, _ := newTestState(t, pool, httpTestEntity())
	base := startTestServer(t, state, nil)

	res := doRequest(t, "POST", base+"/auth/login", "",
		map[string]any{"email": email, "password": waPass})
	require.Equal(t, 200, res.StatusCode)

	method, entry := signedInWith(t, pool, m.AccountID)
	assert.Equal(t, identity.SignInPassword, method)
	assert.Contains(t, entry, "signInMethod")
	assert.Contains(t, entry, identity.SignInPassword)
	assert.NotContains(t, entry, waPass, "no secret reaches the audit trail")
}

func TestAPasskeySignInIsRecordedAsOne(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(t, w.key, true)
	status, out := w.server(t, nil).signIn(w.key, nil)
	require.Equal(t, 200, status, "%v", out)

	method, entry := signedInWith(t, w.pool, w.account)
	assert.Equal(t, identity.SignInPasskey, method)
	assert.Contains(t, entry, identity.SignInPasskey)
}
