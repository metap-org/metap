//go:build integration

package web_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
)

// A 401 makes a client sign the person out, so a database that does not answer must not be one.
func TestADatabaseThatDoesNotAnswerSignsNobodyOut(t *testing.T) {
	pool := httpTestPool(t)
	tenant := uuid.New()
	member, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: tenant,
		Email:    uuid.NewString() + "@example.com",
		Password: "member-password",
	})
	require.NoError(t, err)
	state, _ := newTestState(t, pool, httpTestEntity())
	base := startTestServer(t, state, nil)
	res := doRequest(t, "POST", base+"/auth/login", "",
		map[string]any{"email": member.Email, "password": "member-password"})
	require.Equal(t, 200, res.StatusCode)
	token := decodeJSON(t, res)["data"].(map[string]any)["token"].(string)
	require.Equal(t, 200, doRequest(t, "GET", base+"/auth/me", token, nil).StatusCode)

	pool.Close()

	res = doRequest(t, "GET", base+"/auth/me", token, nil)
	require.Equal(t, 503, res.StatusCode)
	require.Equal(
		t,
		"auth_context_unavailable",
		decodeJSON(t, res)["error"].(map[string]any)["code"],
	)
	require.Equal(t, 401, doRequest(t, "GET", base+"/auth/me", "not-a-token", nil).StatusCode)
}
