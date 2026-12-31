//go:build integration

package web_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/testkit"
)

// The admin of an account sends only so many invitations a day, also with requests at once, and one
// address gets only so many from all of them.
func TestAScopeAdminSendsOnlySoManyInvitations(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	state, _ := newTestState(t, pool, httpTestEntity())
	state.Identity = &admin.IdentityConfig{
		Shared: pool,
		Router: state.Router,
		Audit:  audit.NewPostgresStore(pool),
		InviteLimits: identity.InviteLimits{
			PerInviter: 4,
			PerAddress: 2,
		},
	}
	base := startTestServerWithPublicURL(t, state)
	signIn := func(email string, scoped bool) string {
		m, _, err := identity.AddMember(ctx, pool, identity.NewMember{
			TenantID: tenant,
			Email:    email,
			Password: "Member-Passw0rd!",
		})
		require.NoError(t, err)
		if scoped {
			require.NoError(t, rolestore.AssignScopedRole(ctx, pool, tenant, m.ID,
				permission.ScopedRole{
					Role:      "admin",
					ScopeType: "account",
					ScopeID:   "a1",
				}, nil))
		} else {
			require.NoError(t, identity.SetOwner(ctx, pool, tenant, m.ID))
			testkit.SeedRole(t, pool, tenant, m.ID, "admin")
		}
		res := doRequest(t, "POST", base+"/auth/login", "", map[string]any{
			"email":    email,
			"password": "Member-Passw0rd!",
			"tenantId": tenant.String(),
		})
		require.Equal(t, 200, res.StatusCode)
		return decodeJSON(t, res)["data"].(map[string]any)["token"].(string)
	}
	owner := signIn("owner@acme.io", false)
	alice, bob := signIn("alice@acme.io", true), signIn("bob@acme.io", true)
	give := func(token, email string) (int, map[string]any) {
		res := doRequest(t, "POST", base+"/admin/scope-members", token, map[string]any{
			"email":     email,
			"role":      "admin",
			"scopeType": "account",
			"scopeId":   "a1",
		})
		return res.StatusCode, decodeJSON(t, res)
	}

	// One address, in any spelling and from anybody.
	for _, email := range []string{"new@acme.io", "NEW@acme.io"} {
		status, _ := give(alice, email)
		require.Equal(t, 200, status)
	}
	status, body := give(bob, "New@acme.io")
	assert.Equal(t, 429, status)
	assert.Equal(t, "invite_limit", body["error"].(map[string]any)["code"])
	status, _ = give(owner, "new@acme.io")
	assert.Equal(t, 200, status, "a workspace admin")

	// Two of alice's four are left. Eight requests at once get no more than those.
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		passed int
	)
	for i := range 8 {
		wg.Go(func() {
			status, _ := give(alice, fmt.Sprintf("p%d@acme.io", i))
			mu.Lock()
			defer mu.Unlock()
			if status == 200 {
				passed++
			} else {
				assert.Equal(t, 429, status)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 2, passed)
	var people int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM meta_users
		WHERE email LIKE 'p%@acme.io' AND deleted_at IS NULL`).Scan(&people))
	assert.Equal(t, 2, people, "a refused one leaves nobody behind")

	status, _ = give(alice, "bob@acme.io")
	assert.Equal(t, 200, status, "someone who has joined gets no mail")

	// The next day.
	_, err := pool.Exec(ctx,
		`UPDATE meta_invitations SET created_at = created_at - interval '25 hours'`)
	require.NoError(t, err)
	status, _ = give(alice, "new@acme.io")
	assert.Equal(t, 200, status)
}
