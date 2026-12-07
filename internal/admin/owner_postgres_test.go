//go:build integration

package admin

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"testing"
	"time"

	ownerslice "github.com/metap-org/metap/internal/admin/owner"
	"github.com/metap-org/metap/internal/admin/users"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
)

// Roadmap 115 M8: the owner is protected from other admins; ownership moves by the owner's own
// transfer or by a recovery (made by the tenancy service) the tenant's admins can cancel during the wait.
func TestOwnerIsProtectedAndRecoveryWaits(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	owner := h.member(tenant, "owner@acme.io", "admin")
	other := h.member(tenant, "admin2@acme.io", "admin")
	viewer := h.member(tenant, "viewer@acme.io", "viewer")
	asOwner, asOther := h.as(tenant, owner.ID), h.as(tenant, other.ID)
	vendor := h.member(uuid.New(), "agent@vendor.io", RolePlatformAdmin)

	// The oldest admin is the owner, and the user list says so.
	st, err := h.client.Owner.GetStatus(asOther, &Empty{})
	require.NoError(t, err)
	assert.Equal(t, owner.ID.String(), st.OwnerMemberId)
	listed, err := h.client.Admin.List(asOwner, &users.ListUsersRequest{})
	require.NoError(t, err)
	for _, u := range listed.Users {
		assert.Equal(t, u.Id == owner.ID.String(), u.IsOwner, u.Email)
	}

	// Another admin cannot touch the owner.
	oid := &users.UserIdRequest{Id: owner.ID.String()}
	_, err = h.client.Admin.Disable(asOther, oid)
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	_, err = h.client.Admin.Remove(asOther, oid)
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	_, err = h.client.Admin.RevokeRole(asOther, &users.RoleRequest{
		Id:   owner.ID.String(),
		Role: "admin",
	})
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	_, err = h.client.Admin.ResetPassword(asOther, &users.ResetPasswordRequest{
		Id:       owner.ID.String(),
		Password: "Another-Passw0rd!",
	})
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	_, err = h.client.Admin.ResetMfa(asOther, oid)
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	// Ordinary members are still administered as before.
	_, err = h.client.Admin.Disable(asOther, &users.UserIdRequest{Id: viewer.ID.String()})
	assert.NoError(t, err)

	// Only the owner transfers, and only to an active admin.
	_, err = h.client.Owner.Transfer(
		asOther,
		&ownerslice.TransferOwnershipRequest{MemberId: other.ID.String()},
	)
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	_, err = h.client.Owner.Transfer(
		asOwner,
		&ownerslice.TransferOwnershipRequest{MemberId: viewer.ID.String()},
	)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "not an admin")

	// A recovery is requested by the platform's tenancy service (tenant-manager); here it is made the same way.
	_, err = identity.RequestOwnerRecovery(
		context.Background(),
		h.pool,
		identity.RecoveryRequest{
			TenantID:    tenant,
			NewOwner:    other.ID,
			RequestedBy: vendor.ID,
			Email:       vendor.Email,
			Reason:      "owner left the company",
		},
		time.Now(),
	)
	require.NoError(t, err)
	st, err = h.client.Owner.GetStatus(asOwner, &Empty{})
	require.NoError(t, err)
	assert.NotNil(t, st.PendingRecovery, "the tenant sees the pending recovery")

	// An admin cancels it: nothing changes.
	st, err = h.client.Owner.CancelRecovery(asOther, &Empty{})
	require.NoError(t, err)
	assert.Nil(t, st.PendingRecovery)
	assert.Equal(t, owner.ID.String(), st.OwnerMemberId)

	// The owner can still hand ownership over by themselves.
	back, err := h.client.Owner.Transfer(
		asOwner,
		&ownerslice.TransferOwnershipRequest{MemberId: other.ID.String()},
	)
	require.NoError(t, err)
	assert.Equal(t, other.ID.String(), back.OwnerMemberId)
	// The old owner is now an ordinary admin, and the new owner is protected from them.
	_, err = h.client.Admin.Disable(asOwner, &users.UserIdRequest{Id: other.ID.String()})
	assert.Equal(t, http.StatusForbidden, statusOf(err))
}

// UC-81: only the owner deletes the workspace, by typing its name; every admin is emailed a link
// that cancels it (the workspace is suspended, so the admin area cannot), usable once.
func TestOwnerDeletesTheWorkspaceAndTheLinkCancelsIt(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	h.lifecycle.SetName(tenant, "Acme Ltd")
	owner := h.member(tenant, "owner@acme.io", "admin")
	other := h.member(tenant, "admin2@acme.io", "admin")
	asOwner, asOther := h.as(tenant, owner.ID), h.as(tenant, other.ID)
	ctx := context.Background()

	// Not the owner; wrong name.
	_, err := h.client.Owner.RequestWorkspaceDeletion(
		asOther,
		&ownerslice.RequestWorkspaceDeletionRequest{ConfirmName: "Acme Ltd"},
	)
	assert.Equal(t, http.StatusForbidden, statusOf(err))
	_, err = h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{ConfirmName: "acme"},
	)
	assert.Equal(t, http.StatusBadRequest, statusOf(err))

	// The name alone is not enough: the owner's password is asked for again, and a wrong one counts
	// toward the sign-in lockout (audit 07 #5).
	_, err = h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{ConfirmName: "Acme Ltd"},
	)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "no password")
	_, err = h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{
			ConfirmName: "Acme Ltd",
			Password:    "not-it",
		},
	)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "wrong password")

	// With a second factor set up, a code is asked for too.
	secret, _, err := identity.BeginMFAEnrollment(
		ctx,
		h.pool,
		owner.AccountID,
		"owner@acme.io",
		time.Now(),
	)
	require.NoError(t, err)
	code, err := identity.TOTPAt(secret, time.Now())
	require.NoError(t, err)
	_, err = identity.ConfirmMFAEnrollment(ctx, h.pool, owner.AccountID, code, time.Now())
	require.NoError(t, err)
	_, err = h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{
			ConfirmName: "Acme Ltd",
			Password:    "password-1",
		},
	)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "no second-factor code")
	_, err = h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{
			ConfirmName: "Acme Ltd",
			Password:    "password-1",
			MfaCode:     "000000",
		},
	)
	assert.Equal(t, http.StatusUnauthorized, statusOf(err), "wrong second-factor code")
	// A TOTP step is single use, so the next valid code is a later one.
	code, err = identity.TOTPAt(secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	out, err := h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{
			ConfirmName: "Acme Ltd",
			Password:    "password-1",
			MfaCode:     code,
		},
	)
	require.NoError(t, err)
	assert.NotEmpty(t, out.EffectiveAt)
	assert.Empty(t, out.CancelLink, "the link is in the emails when mail works")
	_, scheduled := h.lifecycle.DeletionAt(tenant)
	assert.True(t, scheduled, "the tenancy service was asked to delete the workspace")

	// Both admins were emailed the same working link.
	token := cancelTokenFrom(t, h.mail.last(t, "owner@acme.io"))
	assert.Equal(t, token, cancelTokenFrom(t, h.mail.last(t, "admin2@acme.io")))

	_, err = h.client.Owner.RequestWorkspaceDeletion(
		asOwner,
		&ownerslice.RequestWorkspaceDeletionRequest{
			ConfirmName: "Acme Ltd",
			Password:    "password-1",
		},
	)
	assert.Error(t, err, "already scheduled")

	// The link reopens the workspace once; a second use, or a wrong token, does nothing.
	got, err := identity.ConsumeDeletionCancelToken(ctx, h.pool, "not-a-token", time.Now())
	assert.ErrorIs(t, err, identity.ErrCancelInvalid)
	assert.Equal(t, uuid.Nil, got)
	got, err = identity.ConsumeDeletionCancelToken(ctx, h.pool, token, time.Now())
	require.NoError(t, err)
	_ = got // the token no longer names a tenant: the database it is redeemed in is the tenant
	require.NoError(t, h.lifecycle.CancelDeletion(ctx, tenant, time.Now()))
	_, err = identity.ConsumeDeletionCancelToken(ctx, h.pool, token, time.Now())
	assert.ErrorIs(t, err, identity.ErrCancelInvalid, "a link works once")
	_, scheduled = h.lifecycle.DeletionAt(tenant)
	assert.False(t, scheduled)
}

// A link stops working once the deletion would have taken effect.
func TestDeletionCancelTokenExpires(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	ctx := context.Background()
	token, err := identity.CreateDeletionCancelToken(
		ctx,
		h.pool,
		tenant,
		time.Now().Add(-time.Minute),
	)
	require.NoError(t, err)
	_, err = identity.ConsumeDeletionCancelToken(ctx, h.pool, token, time.Now())
	assert.ErrorIs(t, err, identity.ErrCancelInvalid)
}

var cancelToken = regexp.MustCompile(`/cancel-deletion\?token=([^\s&]+)`)

func cancelTokenFrom(t *testing.T, text string) string {
	t.Helper()
	m := cancelToken.FindStringSubmatch(text)
	require.Len(t, m, 2, "a cancel-deletion link")
	tok, err := url.QueryUnescape(m[1])
	require.NoError(t, err)
	return tok
}
