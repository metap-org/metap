package users

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
)

// scopeWorld is a world where viewer is the admin of account a1, and group g1 lies in a1.
func scopeWorld() (*world, context.Context) {
	w := newWorld()
	w.store.known = append(w.store.known, "platform_admin")
	w.svc.gate.ScopeParent = func(
		_ context.Context,
		_ uuid.UUID,
		scope permission.ScopeRef,
	) (permission.ScopeRef, error) {
		switch scope.ID {
		case "g1":
			return permission.ScopeRef{
				Type: "account",
				ID:   "a1",
			}, nil
		case "broken":
			return permission.ScopeRef{}, errors.New("no database")
		}
		return permission.ScopeRef{}, nil
	}
	held := []permission.ScopedRole{{
		Role:      "admin",
		ScopeType: "account",
		ScopeID:   "a1",
	}}
	w.store.scoped[w.viewer.ID] = held
	return w, kernel.WithCaller(context.Background(), &permission.RequestContext{
		TenantID:    w.tenant.String(),
		UserID:      w.viewer.ID.String(),
		HasRoles:    true,
		ScopedRoles: held,
	})
}

func add(email, role, scopeType, scopeID string) *AddScopeMemberRequest {
	return &AddScopeMemberRequest{
		Email:     email,
		Role:      role,
		ScopeType: scopeType,
		ScopeId:   scopeID,
	}
}

func TestAScopeAdminReachesTheirScopeAndWhatLiesInIt(t *testing.T) {
	w, ctx := scopeWorld()
	for _, scope := range [][2]string{{"account", "a1"}, {"zone_group", "g1"}} {
		_, err := w.svc.AddScopeMember(ctx, add("admin2@acme.io", "analyst", scope[0], scope[1]))
		require.NoError(t, err, "%v", scope)
		list, err := w.svc.ListScopeMembers(ctx, &ScopeRequest{
			ScopeType: scope[0],
			ScopeId:   scope[1],
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"admin", "viewer", "analyst"}, list.GrantableRoles)
		_, err = w.svc.RemoveScopeMember(ctx, &RemoveScopeMemberRequest{
			UserId:    w.admin2.ID.String(),
			Role:      "analyst",
			ScopeType: scope[0],
			ScopeId:   scope[1],
		})
		require.NoError(t, err)
	}
	assert.Empty(t, w.store.scoped[w.admin2.ID])
	assert.Len(t, w.audit.entries, 4)
}

func TestAScopeAdminReachesNoOtherScope(t *testing.T) {
	w, ctx := scopeWorld()
	for _, scope := range [][2]string{{"account", "a2"}, {"zone_group", "g2"}, {"zone", "a1"}} {
		_, err := w.svc.AddScopeMember(ctx, add("admin2@acme.io", "analyst", scope[0], scope[1]))
		assert.Equal(t, http.StatusForbidden, statusOf(err), "%v", scope)
		_, err = w.svc.ListScopeMembers(ctx, &ScopeRequest{
			ScopeType: scope[0],
			ScopeId:   scope[1],
		})
		assert.Equal(t, http.StatusForbidden, statusOf(err), "%v", scope)
		_, err = w.svc.RemoveScopeMember(ctx, &RemoveScopeMemberRequest{
			UserId:    w.admin2.ID.String(),
			Role:      "analyst",
			ScopeType: scope[0],
			ScopeId:   scope[1],
		})
		assert.Equal(t, http.StatusForbidden, statusOf(err), "%v", scope)
	}
	_, err := w.svc.AddScopeMember(ctx, add("admin2@acme.io", "analyst", "zone_group", "broken"))
	require.ErrorContains(t, err, "no database")
	_, err = w.svc.AssignRole(ctx, &RoleRequest{
		Id:   w.viewer.ID.String(),
		Role: "admin",
	})
	assert.Equal(t, http.StatusForbidden, statusOf(err), "a role across the workspace")
	assert.Empty(t, w.store.scoped[w.admin2.ID])
}

func TestAddingToAScopeRefusesRolesAndPeopleItMayNot(t *testing.T) {
	w, ctx := scopeWorld()
	w.store.domains = map[string]permission.ScopeRef{
		"other.io": {
			Type: "account",
			ID:   "a2",
		},
		"mine.io": {
			Type: "account",
			ID:   "a1",
		},
	}
	robot, err := w.store.CreateServiceAccount(ctx, w.tenant, "robot", nil)
	require.NoError(t, err)
	w.store.members[robot.ID].Email = "robot@acme.io"
	w.admin2.Status = identity.StatusDisabled
	for name, tc := range map[string]struct {
		req  *AddScopeMemberRequest
		want int
	}{
		"unknown role":          {add("n@acme.io", "ghost", "account", "a1"), 400},
		"the platform's role":   {add("n@acme.io", "platform_admin", "account", "a1"), 400},
		"not an address":        {add("nobody", "viewer", "account", "a1"), 400},
		"malformed scope":       {add("n@acme.io", "viewer", "Account!", "a1"), 400},
		"another scope's staff": {add("n@other.io", "viewer", "account", "a1"), 409},
		"a machine":             {add("robot@acme.io", "viewer", "account", "a1"), 409},
		"a disabled person":     {add("admin2@acme.io", "viewer", "account", "a1"), 409},
	} {
		_, err := w.svc.AddScopeMember(ctx, tc.req)
		assert.Equal(t, tc.want, statusOf(err), name)
	}
	assert.Len(t, w.store.members, 4, "nobody was invited")
	_, err = w.svc.AddScopeMember(ctx, add("n@mine.io", "viewer", "account", "a1"))
	require.NoError(t, err)
	_, err = w.svc.AddScopeMember(
		w.as(w.owner.ID, "admin"),
		add("n@other.io", "viewer", "account", "a1"),
	)
	require.NoError(t, err, "a workspace admin decides")
}

func TestANewPersonIsInvitedAndOnlyAWorkspaceAdminSeesTheLink(t *testing.T) {
	w, ctx := scopeWorld()
	res, err := w.svc.AddScopeMember(ctx, add("New@Acme.io", "viewer", "account", "a1"))
	require.NoError(t, err)
	assert.Equal(t, "New@Acme.io", res.Member.Email)
	assert.Equal(t, identity.StatusInvited, res.Member.Status)
	assert.False(t, res.EmailSent)
	assert.Empty(t, res.AcceptUrl, "it would let them take the address")

	id := uuid.MustParse(res.Member.UserId)
	assert.Empty(t, w.store.roles[id], "nothing across the workspace")
	assert.Equal(t, []permission.ScopedRole{{
		Role:      "viewer",
		ScopeType: "account",
		ScopeID:   "a1",
	}}, w.store.scoped[id])

	res, err = w.svc.AddScopeMember(
		w.as(w.owner.ID, "admin"),
		add("New@Acme.io", "analyst", "account", "a1"),
	)
	require.NoError(t, err)
	assert.Contains(t, res.AcceptUrl, "tok", "still invited: a fresh link")
}

func TestOnlyAScopeAdminHasALimitOnInvitations(t *testing.T) {
	w, ctx := scopeWorld()
	w.svc.WithInviteLimits(identity.InviteLimits{PerInviter: 2})
	for _, email := range []string{"n1@acme.io", "n2@acme.io"} {
		_, err := w.svc.AddScopeMember(ctx, add(email, "viewer", "account", "a1"))
		require.NoError(t, err)
	}
	people, entries := len(w.store.members), len(w.audit.entries)
	for _, email := range []string{"n3@acme.io", "n1@acme.io"} {
		_, err := w.svc.AddScopeMember(ctx, add(email, "analyst", "account", "a1"))
		assert.Equal(t, http.StatusTooManyRequests, statusOf(err), "%s", email)
	}
	assert.Len(t, w.store.members, people)
	assert.Len(t, w.audit.entries, entries, "refused before anything is written")

	_, err := w.svc.AddScopeMember(ctx, add("admin2@acme.io", "viewer", "account", "a1"))
	require.NoError(t, err, "someone who has joined gets no mail")
	for _, email := range []string{"n3@acme.io", "n4@acme.io", "n5@acme.io"} {
		_, err := w.svc.AddScopeMember(
			w.as(w.owner.ID, "admin"), add(email, "viewer", "account", "a1"))
		require.NoError(t, err, "a workspace admin")
	}
}

func TestAFailedInvitationLeavesNobodyBehind(t *testing.T) {
	w, ctx := scopeWorld()
	w.store.linkErr = errors.New("no link")
	_, err := w.svc.AddScopeMember(ctx, add("new@acme.io", "viewer", "account", "a1"))
	require.ErrorContains(t, err, "no link")
	require.Len(t, w.store.removed, 1)
	assert.Empty(t, w.store.scoped[w.store.removed[0]])
}

func TestAScopeAdminKeepsTheirOwnAdminRole(t *testing.T) {
	w, ctx := scopeWorld()
	req := &RemoveScopeMemberRequest{
		UserId:    w.viewer.ID.String(),
		Role:      "admin",
		ScopeType: "account",
		ScopeId:   "a1",
	}
	_, err := w.svc.RemoveScopeMember(ctx, req)
	assert.Equal(t, http.StatusConflict, statusOf(err))
	_, err = w.svc.RemoveScopeMember(w.as(w.owner.ID, "admin"), req)
	require.NoError(t, err)
	assert.Empty(t, w.store.scoped[w.viewer.ID])
}

func TestASupportSessionAddsNobodyToAScope(t *testing.T) {
	w, _ := scopeWorld()
	w.support = true
	_, err := w.svc.AddScopeMember(
		w.as(w.admin2.ID, "admin"),
		add("new@acme.io", "viewer", "account", "a1"),
	)
	assert.Equal(t, http.StatusForbidden, statusOf(err))
}
