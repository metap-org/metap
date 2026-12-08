//go:build integration

package admin

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metap-org/metap/internal/admin/account"
	"github.com/metap-org/metap/internal/admin/roles"
	"github.com/metap-org/metap/internal/admin/trail"
	"github.com/metap-org/metap/internal/admin/users"
	"github.com/metap-org/metap/internal/authctx"
	"github.com/metap-org/metap/pkg/permission/rolestore"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/jwks"
	accountmail "github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

type identityHarness struct {
	t       *testing.T
	pool    *pgxpool.Pool
	privPEM string
	client  *testClient
	mail    *capturedMail
	auth    testAuthConfig
	cfg     IdentityConfig
	// lifecycle stands in for the tenancy service (workspace deletion, names).
	lifecycle *tenancy.MemoryLifecycle
}

// capturedMail records what the mailer sent (to + raw message).
type capturedMail struct {
	mu   sync.Mutex
	sent [][2]string
}

func (m *capturedMail) send(_ context.Context, _ accountmail.Config, to string, msg []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, [2]string{to, string(msg)})
	return nil
}

func (m *capturedMail) last(t *testing.T, to string) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.sent) - 1; i >= 0; i-- {
		if m.sent[i][0] == to {
			return m.sent[i][1]
		}
	}
	require.Failf(t, "no email", "no email to %s", to)
	return ""
}

// newIdentityHarness serves the identity services with a capturing mailer; withMailer false leaves
// email unconfigured.
func newIdentityHarness(t *testing.T, withMailer ...bool) *identityHarness {
	pool := testkit.NewPostgres(t)
	privPEM, pubKey := genRSAKeyPair(t)
	var mdPtr atomic.Pointer[metadata.MetadataRegistry]
	mdPtr.Store(metadata.NewMetadataRegistry())
	router := testRouterFor(pool)
	auth := testAuthConfig{
		Verifier: &jwks.TokenVerifier{
			Kind:      jwks.VerifierStatic,
			PublicKey: pubKey,
			Leeway:    20 * time.Second,
		},
		Router:                 router,
		Metadata:               &mdPtr,
		ContextAttributesCache: authctx.NewContextAttributesCache(60 * time.Second),
	}
	mail := &capturedMail{}
	lifecycle := tenancy.NewMemoryLifecycle()
	cfg := IdentityConfig{
		Shared:    pool,
		Router:    router,
		Lifecycle: lifecycle,
		Audit:     audit.NewPostgresStore(pool),
		Sink:      action.NewSink(router),
		PublicURL: "http://portal.test",
		PasswordPolicy: func(ctx context.Context, tenant uuid.UUID) int {
			var n int
			if err := pool.QueryRow(ctx, `SELECT value::int FROM meta_tenant_configs
				WHERE key = 'auth.passwordMinLength'`).Scan(&n); err != nil {
				return identity.MinPasswordLength
			}
			return n
		},
		APIKeyMaxDays: func(ctx context.Context, tenant uuid.UUID) int {
			var n int
			if err := pool.QueryRow(ctx, `SELECT value::int FROM meta_tenant_configs
				WHERE key = 'auth.apiKeyMaxLifetimeDays'`).Scan(&n); err != nil {
				return 0
			}
			return n
		},
	}
	if len(withMailer) == 0 || withMailer[0] {
		cfg.Mailer = accountmail.New(accountmail.Config{
			Host:      "mail",
			Port:      1025,
			From:      "no-reply@example.com",
			PublicURL: "http://portal.test",
		}).WithSender(mail.send)
	}
	h := &identityHarness{
		t:         t,
		pool:      pool,
		privPEM:   privPEM,
		mail:      mail,
		auth:      auth,
		cfg:       cfg,
		lifecycle: lifecycle,
	}
	h.client = newTestClient(cfg)
	activeAuth = auth
	return h
}

func (h *identityHarness) as(tenant, user uuid.UUID) context.Context {
	token, err := jwks.MintRSAJWT(h.privPEM, tenant, user, 3600)
	require.NoError(h.t, err)
	return CallContext(context.Background(), token)
}

func (h *identityHarness) member(tenant uuid.UUID, email string, roles ...string) *identity.Member {
	m, _, err := identity.AddMember(context.Background(), h.pool, identity.NewMember{
		TenantID: tenant,
		Email:    email,
		Password: "password-1",
	})
	require.NoError(h.t, err)
	for _, r := range roles {
		testkit.SeedRole(h.t, h.pool, tenant, m.ID, r)
	}
	return m
}

// policyRole adds a policy naming role, registering the role in the catalog the way the policy
// store does.
func (h *identityHarness) policyRole(tenant uuid.UUID, role string) {
	_, err := h.pool.Exec(context.Background(), `INSERT INTO meta_policies (entity, action, roles)
		VALUES ('test.things', 'read', jsonb_build_array($1::text))`, role)
	require.NoError(h.t, err)
	require.NoError(
		h.t,
		rolestore.EnsureRoles(context.Background(), h.pool, tenant, []string{role}, nil),
	)
}

// errCode calls fn with a trailer and returns the ServiceError's code ("" on success).
func errCode(t *testing.T, fn func() error) string {
	t.Helper()
	err := fn()
	if err == nil {
		return ""
	}
	var se *action.Error
	require.ErrorAs(t, err, &se)
	return se.Code
}

func TestUserAdminLifecycle(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	h.policyRole(tenant, "analyst")
	ctx := h.as(tenant, admin.ID)

	roles, err := h.client.Roles.List(ctx, &roles.ListRolesRequest{})
	require.NoError(t, err)
	names := map[string]int32{}
	for _, r := range roles.Roles {
		if r.Name == "platform_admin" { // seeded by migration 0041 for the platform sentinel; not this account's
			continue
		}
		names[r.Name] = r.UserCount
	}
	assert.Equal(t, map[string]int32{"admin": 1, "analyst": 0}, names)

	assert.Equal(t, "validation_failed", errCode(t, func() error {
		_, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{
			Email:    "x@acme.io",
			Password: "password-1",
			Roles:    []string{"ghost"},
		})
		return err
	}), "a role outside the catalog is a typo")
	assert.Equal(t, "weak_password", errCode(t, func() error {
		_, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{
			Email:    "x@acme.io",
			Password: "short",
		})
		return err
	}))
	assert.Equal(t, "weak_password", errCode(t, func() error {
		_, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{Email: "x@acme.io"})
		return err
	}), "a brand-new account needs a password until invitations exist")

	created, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{
		Email:       "bob@acme.io",
		Password:    "bob-password",
		DisplayName: "Bob",
		Roles:       []string{"analyst"},
	})
	require.NoError(t, err)
	assert.True(t, created.CreatedIdentity)
	bob := created.User
	assert.Equal(t, []string{"analyst"}, bob.Roles)
	assert.Equal(t, "Bob", bob.DisplayName)
	bobID := uuid.MustParse(bob.Id)

	assert.Equal(t, "already_member", errCode(t, func() error {
		_, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{
			Email:    "BOB@acme.io",
			Password: "bob-password",
		})
		return err
	}))

	list, err := h.client.Admin.List(ctx, &users.ListUsersRequest{Role: "analyst"})
	require.NoError(t, err)
	require.EqualValues(t, 1, list.Total)
	assert.Equal(t, "bob@acme.io", list.Users[0].Email)
	list, err = h.client.Admin.List(ctx, &users.ListUsersRequest{
		Search: "acme",
		Limit:  1,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 2, list.Total)
	assert.Len(t, list.Users, 1)

	_, err = h.client.Admin.ResetPassword(ctx, &users.ResetPasswordRequest{
		Id:       bob.Id,
		Password: "reset-by-acme",
	})
	require.NoError(t, err)

	// Guards: no self-harm.
	assert.Equal(t, "self_modification", errCode(t, func() error {
		_, err := h.client.Admin.Disable(ctx, &users.UserIdRequest{Id: admin.ID.String()})
		return err
	}))
	assert.Equal(t, "self_modification", errCode(t, func() error {
		_, err := h.client.Admin.RevokeRole(ctx, &users.RoleRequest{
			Id:   admin.ID.String(),
			Role: "admin",
		})
		return err
	}))
	// A non-person admin (service principal) cannot take away the last person admin either.
	svc := uuid.New()
	testkit.SeedRole(t, h.pool, tenant, svc, "admin")
	assert.Equal(t, "last_admin", errCode(t, func() error {
		_, err := h.client.Admin.Remove(
			h.as(tenant, svc),
			&users.UserIdRequest{Id: admin.ID.String()},
		)
		return err
	}))

	// Disable: Bob's existing session dies at once; enable does not resurrect it.
	bobCtx := h.as(tenant, bobID)
	_, err = h.client.Account.Get(bobCtx, &Empty{})
	require.NoError(t, err)
	disabled, err := h.client.Admin.Disable(ctx, &users.UserIdRequest{Id: bob.Id})
	require.NoError(t, err)
	assert.Equal(t, "disabled", disabled.Status)
	_, err = h.client.Account.Get(bobCtx, &Empty{})
	require.Error(t, err)
	_, err = h.client.Admin.Enable(ctx, &users.UserIdRequest{Id: bob.Id})
	require.NoError(t, err)

	_, err = h.client.Admin.AssignRole(ctx, &users.RoleRequest{
		Id:   bob.Id,
		Role: "admin",
	})
	require.NoError(t, err)
	updated, err := h.client.Admin.Update(ctx, &users.UpdateUserRequest{
		Id:          bob.Id,
		DisplayName: "Robert",
	})
	require.NoError(t, err)
	assert.Equal(t, "Robert", updated.DisplayName)
	assert.ElementsMatch(t, []string{"admin", "analyst"}, updated.Roles)

	_, err = h.client.Admin.Remove(ctx, &users.UserIdRequest{Id: bob.Id})
	require.NoError(t, err)
	assert.Equal(t, "not_found", errCode(t, func() error {
		_, err := h.client.Admin.Get(ctx, &users.UserIdRequest{Id: bob.Id})
		return err
	}))
	gone, err := rolestore.GetRolesForUser(context.Background(), h.pool, tenant, bobID)
	require.NoError(t, err)
	assert.Empty(t, gone, "removing a member drops their roles")

	h.drainAudit()

	hist, err := h.client.Admin.ListAudit(ctx, &users.ListUserAuditRequest{
		Id:    bob.Id,
		Limit: 3,
	})
	require.NoError(t, err)
	require.Len(t, hist.Events, 3)
	assert.Equal(t, "delete", hist.Events[0].Action, "newest first")
	assert.Equal(t, admin.ID.String(), hist.Events[0].ActorUserId)
	assert.NotEmpty(t, hist.NextCursor)
	h.drainAudit()
	rest, err := h.client.Admin.ListAudit(ctx, &users.ListUserAuditRequest{
		Id:     bob.Id,
		Cursor: hist.NextCursor,
	})
	require.NoError(t, err)
	// create, reset password, disable, enable, assign admin, rename, remove = 7 entries.
	assert.Len(t, rest.Events, 4)
	assert.Empty(t, rest.NextCursor)
}

func TestUserAdminNeedsTheAdminRole(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	plain := h.member(tenant, "plain@acme.io")
	_, err := h.client.Admin.List(h.as(tenant, plain.ID), &users.ListUsersRequest{})
	require.Error(t, err)
	se := asServiceError(err)
	assert.EqualValues(t, 403, se.Status)

	me, err := h.client.Account.UpdateProfile(
		h.as(tenant, plain.ID),
		&account.UpdateProfileRequest{DisplayName: "Plain Person"},
	)
	require.NoError(t, err)
	assert.Equal(t, "Plain Person", me.DisplayName)
	assert.Equal(t, "plain@acme.io", me.Email)
}

var inviteToken = regexp.MustCompile(`accept-invite\?token=([A-Za-z0-9_%\-]+)`)

func tokenFrom(t *testing.T, text string) string {
	t.Helper()
	m := inviteToken.FindStringSubmatch(text)
	require.Len(t, m, 2, "an accept-invite link")
	tok, err := url.QueryUnescape(m[1])
	require.NoError(t, err)
	return tok
}

func TestInviteUserEmailsALinkAndResendReplacesIt(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	_, err := h.pool.Exec(
		context.Background(),
		`UPDATE meta_users SET display_name = 'Alice' WHERE id = $1`,
		admin.ID,
	)
	require.NoError(t, err)
	h.policyRole(tenant, "analyst")
	ctx := h.as(tenant, admin.ID)
	bg := context.Background()
	email := uuid.NewString() + "@example.com"

	res, err := h.client.Admin.Invite(ctx, &users.InviteUserRequest{
		Email:       email,
		DisplayName: "Bob",
		Roles:       []string{"analyst"},
	})
	require.NoError(t, err)
	assert.True(t, res.EmailSent)
	assert.Empty(t, res.AcceptUrl, "the link only goes to the invitee once the email went out")
	u := res.User
	assert.Equal(t, "invited", u.Status)
	assert.Equal(t, []string{"analyst"}, u.Roles)
	assert.NotEmpty(t, u.InvitationExpiresAt)
	msg := h.mail.last(t, email)
	assert.Contains(t, msg, "Alice", "signed by the inviter")
	first := tokenFrom(t, msg)
	inv, err := identity.FindInvitation(bg, h.pool, first, time.Now())
	require.NoError(t, err)
	assert.True(t, inv.NewIdentity)

	assert.Equal(t, "already_member", errCode(t, func() error {
		_, err := h.client.Admin.Invite(ctx, &users.InviteUserRequest{Email: email})
		return err
	}))
	assert.Equal(t, "already_member", errCode(t, func() error {
		_, err := h.client.Admin.ResendInvitation(ctx, &users.UserIdRequest{Id: admin.ID.String()})
		return err
	}), "only an invited member gets a link")

	_, err = h.client.Admin.ResendInvitation(ctx, &users.UserIdRequest{Id: u.Id})
	require.NoError(t, err)
	second := tokenFrom(t, h.mail.last(t, email))
	assert.NotEqual(t, first, second)
	_, err = identity.FindInvitation(bg, h.pool, first, time.Now())
	assert.ErrorIs(t, err, identity.ErrInvitationInvalid, "a resend retires the previous link")

	_, err = h.client.Admin.Remove(ctx, &users.UserIdRequest{Id: u.Id})
	require.NoError(t, err)
	_, err = identity.FindInvitation(bg, h.pool, second, time.Now())
	assert.ErrorIs(
		t,
		err,
		identity.ErrInvitationInvalid,
		"removing the member withdraws the invitation",
	)

	h.drainAudit()

	trail, err := h.client.Admin.ListAudit(ctx, &users.ListUserAuditRequest{Id: u.Id})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(trail.Events), 3, "invite, resend, remove")
}

func TestInviteWithoutEmailReturnsTheLinkAndPolicyAppliesToAdminPasswords(t *testing.T) {
	h := newIdentityHarness(t, false)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	ctx := h.as(tenant, admin.ID)
	_, err := h.pool.Exec(context.Background(), `INSERT INTO meta_tenant_configs (key, value)
		VALUES ('auth.passwordMinLength', '12')`)
	require.NoError(t, err)

	res, err := h.client.Admin.Invite(
		ctx,
		&users.InviteUserRequest{Email: uuid.NewString() + "@example.com"},
	)
	require.NoError(t, err)
	assert.False(t, res.EmailSent)
	require.Contains(
		t,
		res.AcceptUrl,
		"/accept-invite?token=",
		"no SMTP: the admin passes the link on",
	)

	assert.Equal(t, "weak_password", errCode(t, func() error {
		_, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{
			Email:    uuid.NewString() + "@example.com",
			Password: "ten-chars!",
		})
		return err
	}), "the tenant's 12-character policy")
	_, err = h.client.Admin.Create(ctx, &users.CreateUserRequest{
		Email:    uuid.NewString() + "@example.com",
		Password: "twelve-chars",
	})
	require.NoError(t, err)
}

// Roadmap 115 M9: the tenant's audit trail is searchable by person/object/time, admin changes made
// through these services land in a verifiable chain, and a forged row is reported.
func TestAuditAdminSearchAndVerify(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	bob := h.member(tenant, "bob@acme.io", "reviewer")
	ctx := h.as(tenant, admin.ID)

	// Two audited admin changes by the admin.
	_, err := h.client.Admin.Disable(ctx, &users.UserIdRequest{Id: bob.ID.String()})
	require.NoError(t, err)
	_, err = h.client.Admin.Enable(ctx, &users.UserIdRequest{Id: bob.ID.String()})
	require.NoError(t, err)

	h.drainAudit()

	res, err := h.client.Trail.Search(
		ctx,
		&trail.SearchAuditRequest{ActorUserId: admin.ID.String()},
	)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(res.Entries), 2)
	for _, e := range res.Entries {
		assert.Equal(t, admin.ID.String(), e.ActorUserId)
		assert.NotZero(t, e.Seq)
		assert.NotEmpty(t, e.Hash)
	}
	h.drainAudit()
	byObject, err := h.client.Trail.Search(ctx, &trail.SearchAuditRequest{
		Entity:   AuditEntityUsers,
		RecordId: bob.ID.String(),
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(byObject.Entries), 2)
	h.drainAudit()
	none, err := h.client.Trail.Search(
		ctx,
		&trail.SearchAuditRequest{ActorUserId: uuid.NewString()},
	)
	require.NoError(t, err)
	assert.Empty(t, none.Entries)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	h.drainAudit()
	late, err := h.client.Trail.Search(ctx, &trail.SearchAuditRequest{From: future})
	require.NoError(t, err)
	assert.Empty(t, late.Entries)
	h.drainAudit()
	_, err = h.client.Trail.Search(ctx, &trail.SearchAuditRequest{From: "yesterday"})
	assert.Equal(t, http.StatusBadRequest, statusOf(err))

	h.drainAudit()

	_, err = h.client.Trail.Search(h.as(tenant, bob.ID), &trail.SearchAuditRequest{})
	assert.Equal(t, http.StatusForbidden, statusOf(err), "admins only")
	h.drainAudit()
	_, err = h.client.Trail.Verify(h.as(tenant, bob.ID))
	assert.Equal(t, http.StatusForbidden, statusOf(err))

	h.drainAudit()

	rep, err := h.client.Trail.Verify(ctx)
	require.NoError(t, err)
	assert.True(t, rep.Ok, "%+v", rep)
	assert.GreaterOrEqual(t, rep.Checked, int64(2))

	_, err = h.pool.Exec(context.Background(),
		`UPDATE meta_audit_trail_entries SET diff = '{"x":1}' WHERE seq = 1`)
	require.NoError(t, err)
	h.drainAudit()
	rep, err = h.client.Trail.Verify(ctx)
	require.NoError(t, err)
	assert.False(t, rep.Ok)
	assert.EqualValues(t, 1, rep.BrokenSeq)
}
