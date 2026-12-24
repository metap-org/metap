//go:build integration

package web_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/auth/webauthn/webauthntest"
	"github.com/metap-org/metap/pkg/tenancy"
)

// oneAddress is a registry in which "localhost" is the address of one workspace.
type oneAddress struct {
	tenancy.NoLifecycle
	tenant uuid.UUID
}

func (a oneAddress) TenantForHostname(_ context.Context, host string) (uuid.UUID, bool, error) {
	return a.tenant, host == "localhost", nil
}

func TestAPasskeySignsInAtTheAddressOfItsWorkspace(t *testing.T) {
	w := newPasskeyWorld(t)
	const address = "https://localhost"
	there, ok := webauthn.At(w.cer, address).(*webauthn.Ceremonies)
	require.True(t, ok)
	atBase := w.cer
	w.cer, w.key = there, webauthntest.New("localhost", address)
	w.key.UserVerified = true
	w.key.UserHandle = w.account[:]
	w.register(t, w.key, true)

	state, _ := newTestState(t, w.pool, httpTestEntity())
	state.WebAuthn = atBase
	state.PublicAppURL = "https://app.acme.example"
	state.Lifecycle = oneAddress{tenant: w.tenant}
	base := startTestServer(t, state, nil)

	here := passkeyClient{t: t, base: strings.Replace(base, "127.0.0.1", "localhost", 1)}
	status, out := here.signIn(w.key, nil)
	require.Equal(t, 200, status, "%v", out)
	assert.NotEmpty(t, out["data"].(map[string]any)["token"])

	elsewhere := passkeyClient{t: t, base: base}
	status, out = elsewhere.signIn(w.key, &w.tenant)
	assert.Equal(t, 401, status, "the same key at another address: %v", out)
}
