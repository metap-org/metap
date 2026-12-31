// Package httpapi is the HTTP transport: sign-in and sessions, the generic entity routes
// (/api/{entity}*) and declared actions, the typed administrative operations, SCIM, and the router
// they are registered on. The optional route groups are its subpackages; services reach it through
// pkg/web and pkg/app.
package web

import (
	"context"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/metap-org/metap/pkg/web/internal/testhook"

	"github.com/metap-org/metap/internal/authctx"
	"github.com/metap-org/metap/pkg/action"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/signin"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/messaging/outmail"
	"github.com/metap-org/metap/pkg/messaging/sms"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/storage"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web/middleware"
)

// Optional features (TokenSigner/TokenVerifier/JwksKeys for the JWKS trust root, MetadataResolver,
// AttachmentTables, ObjectStore) start unset.
type State struct {
	// recordPosts are the POST /api/{entity}/{recordId}/{sub} handlers route modules registered (HandleRecordPost).
	recordPosts map[string]http.HandlerFunc
	// fakes is set only by webtest, through internal/testhook.
	fakes *testhook.Fakes

	Pool *pgxpool.Pool
	// tenantRequests holds each tenant to its requests per second (config.HTTPTenantRequestsPerSecond).
	tenantRequests middleware.TenantLimiter
	// Router is the multi-tenant seam — every tenant-scoped query goes through
	// Router.Begin(ctx, tenantID), never Pool directly.
	Router *tenancy.Router
	// Lifecycle is the tenancy service's side of the workspace (deletion, name, hostname); nil means none.
	Lifecycle tenancy.WorkspaceLifecycle
	// TenantsWhileAway is for how long a hostname keeps its last known tenant while Lifecycle cannot be
	// asked. 0 is not at all.
	TenantsWhileAway time.Duration
	// Stopping makes GET /ready say no. The service still answers.
	Stopping atomic.Bool
	// MetadataBase: code-authored entities only, fixed after boot.
	MetadataBase *metadata.MetadataRegistry
	// Metadata is the live, request-serving registry — an atomic.Pointer.
	Metadata    *atomic.Pointer[metadata.MetadataRegistry]
	Permissions *permission.PermissionService
	Crud        *action.Service
	// Records is the record backend the REST entity routes serve (roadmap 116): state.Crud, or a
	// service's decorated one (app.Options.WrapBackend, e.g. create/update/delete guards). nil
	// means Crud.
	Records action.Backend
	// routedActions are the declared actions a service handles in routes of its own (CanRunAction).
	routedActions map[string]bool
	// Actions runs the actions the service's entities declare (EntityDefinition.Actions), served at
	// POST /api/{entity}[/{id}]/actions/{action}; nil when the service declares none.
	Actions action.Invoker
	// Identity serves user, role, tenant and account administration (pkg/adminapi); set on the
	// token issuer only, nil on a verify-only service.
	Identity *admin.IdentityConfig
	// PublicAppURL is the origin people reach this service at (the SSO callback is PublicAppURL + /auth/sso/callback); "" turns SSO off.
	PublicAppURL string
	// Providers are the providers of the deployment people can sign in through (routes_providers.go).
	Providers []*sso.Provider
	// OnlyAccounts turns off the passwords and passkeys of this service itself: its people sign in at the accounts service.
	OnlyAccounts bool
	// OwnClient makes this service the one that others of the deployment ask who somebody is. nil: it is not.
	OwnClient *OwnClient
	// WebAuthn runs security-key registrations and sign-ins (roadmap 130); nil when the deployment has
	// no relying party configured, and the key endpoints then answer 501 webauthn_disabled.
	WebAuthn webauthn.Ceremony
	// Audit is the tenant's audit trail, for the admin export; nil when none is configured.
	Audit audit.Store

	// JWTPrivateKeyPEM/JWTPublicKey: the legacy static-RSA keypair. Used only when
	// TokenSigner/TokenVerifier below are nil. JWTPrivateKeyPEM "" means this service never mints
	// RS256 tokens.
	JWTPrivateKeyPEM string
	JWTPublicKey     any

	// TokenSigner, when set, mints every token (login, refresh, OAuth2) — set only on the one
	// service that is the token issuer. A service with neither TokenSigner nor JWTPrivateKeyPEM
	// is not an issuer: MintToken returns ErrNotTokenIssuer and /auth/login answers 501.
	TokenSigner *jwks.TokenSigner
	// TokenVerifier, when set, verifies every inbound token (typically jwks.VerifierAuto: EdDSA
	// via the issuer's JWKS, optionally still accepting legacy RS256 during a cutover).
	TokenVerifier *jwks.TokenVerifier
	// JwksKeys, when set, makes this service publish GET /.well-known/jwks.json (the issuer).
	JwksKeys *jwks.SharedKeyStore

	// AuthContextEntity: opt-in AUTH_CONTEXT_ENTITY name, "" means unset (the default).
	AuthContextEntity      string
	ContextAttributesCache *authctx.ContextAttributesCache
	// RolesCache reuses a member's resolved roles for its TTL (roadmap 120); nil reads them on every
	// request. The session check is never cached. NewState leaves it nil; pkg/app sets it from
	// ROLE_CACHE_TTL_SECONDS (default 45).
	RolesCache *authctx.RolesCache
	// PermissionVersions ends what RolesCache and the policy store hold with the next request after a
	// change. Nil: after their TTL. pkg/app sets it for PERMISSION_CHANGES_AT_ONCE.
	PermissionVersions *authctx.Versions
	// ScopedRoles, when set, replaces the scoped roles a caller was assigned with those that count
	// (app.Options.ScopedRoles).
	ScopedRoles authctx.ScopedRolesFunc

	Config *config.Store
	// Mailer sends invitation and password-reset emails (roadmap 113 P2); nil sends none.
	Mailer *mail.Mailer
	// SMS sends the text messages of the product. Nil without SMS_URL, and then Send reports sms.ErrNotConfigured.
	SMS *sms.Sender
	// Outmail sends the mails of the product to people outside, with limits. Nil without a relay (SMTP_HOST), and then Send
	// reports outmail.ErrNotConfigured.
	Outmail *outmail.Sender
	// TrustedProxies are the proxies whose X-Forwarded-For is believed when working out the caller's
	// address (httpx.ClientIP): the rate limit and the signup captcha use it. Empty: the TCP peer.
	TrustedProxies []netip.Prefix
	// DefaultTenant is the tenant a request belongs to when neither its token nor an X-Tenant-ID header
	// names one: a service with one database and no tenants (SingleDatabase) has exactly this one.
	DefaultTenant uuid.UUID

	// CookieSecure is the Secure attribute on the session/CSRF cookies — true.
	CookieSecure bool

	// MetadataResolver is opt-in per-tenant metadata resolution — nil means every tenant shares
	// the single Metadata snapshot above, today's behavior.
	MetadataResolver metadata.MetadataResolver

	// ObjectStore backs /api/{entity}/{id}/attachments* — nil (the default) means every
	// attachment route degrades to a 503, same shape any other optional feature not configured.
	ObjectStore storage.ObjectStore
	// AttachmentTables maps an entity name to its own dedicated attachments table; an entity
	// absent from this map uses the shared default table ("attachments").
	AttachmentTables map[string]string

	Metrics *middleware.MetricsRegistry
}

func NewState(
	pool *pgxpool.Pool,
	metadataBase *metadata.MetadataRegistry,
	md *atomic.Pointer[metadata.MetadataRegistry],
	permissions *permission.PermissionService,
	jwtPrivateKeyPEM string,
	jwtPublicKey any,
	router *tenancy.Router,
) *State {
	crudService := action.NewService(router, md, permissions)
	return &State{
		Pool:                   pool,
		Router:                 router,
		MetadataBase:           metadataBase,
		Metadata:               md,
		Permissions:            permissions,
		Crud:                   crudService,
		JWTPrivateKeyPEM:       jwtPrivateKeyPEM,
		JWTPublicKey:           jwtPublicKey,
		ContextAttributesCache: authctx.NewContextAttributesCache(contextAttributesCacheTTL),
		Config:                 config.Unloaded(pool),
		CookieSecure:           true,
		Metrics:                middleware.NewMetricsRegistry(),
	}
}

// ErrNotTokenIssuer: this service verifies tokens but does not issue them (single-issuer JWKS
// deployments) — log in at the issuer instead.
var ErrNotTokenIssuer = signin.ErrNotTokenIssuer

// VerifyToken verifies a Bearer/session token — the one place AuthContext decodes a token.
func (s *State) VerifyToken(
	ctx context.Context,
	token string,
	leeway time.Duration,
) (*jwks.AccessClaims, error) {
	if s.TokenVerifier != nil {
		return jwks.DecodeWithVerifier(ctx, token, s.TokenVerifier, &leeway)
	}
	return jwks.DecodeAccessToken(token, s.JWTPublicKey, leeway)
}

// CanIssueTokens reports whether this service mints tokens (TokenSigner or an RSA private key).
func (s *State) CanIssueTokens() bool { return s.TokenSigner != nil || s.JWTPrivateKeyPEM != "" }

// MintToken mints a session token (TokenSigner first, else the static RSA key).
func (s *State) MintToken(tenantID, userID uuid.UUID, ttlSeconds uint64) (string, error) {
	switch {
	case s.TokenSigner != nil:
		return jwks.MintWithSigner(s.TokenSigner, tenantID, userID, nil, ttlSeconds)
	case s.JWTPrivateKeyPEM != "":
		return jwks.MintRSAJWT(s.JWTPrivateKeyPEM, tenantID, userID, ttlSeconds)
	default:
		return "", ErrNotTokenIssuer
	}
}

// MintSessionToken mints a login-session token carrying the session id ("sid"); a "" id mints a
// plain session token like MintToken.
func (s *State) MintSessionToken(
	tenantID, userID uuid.UUID,
	ttlSeconds uint64,
	sessionID string,
) (string, error) {
	if sessionID == "" {
		return s.MintToken(tenantID, userID, ttlSeconds)
	}
	switch {
	case s.TokenSigner != nil:
		return jwks.MintSessionWithSigner(s.TokenSigner, tenantID, userID, ttlSeconds, sessionID)
	case s.JWTPrivateKeyPEM != "":
		return jwks.MintRSASessionJWT(s.JWTPrivateKeyPEM, tenantID, userID, ttlSeconds, sessionID)
	default:
		return "", ErrNotTokenIssuer
	}
}

// MintOAuthToken mints an access token carrying the OAuth2 grant's scope/clientId claims.
func (s *State) MintOAuthToken(
	tenantID, userID uuid.UUID,
	ttlSeconds uint64,
	scope, clientID string,
) (string, error) {
	switch {
	case s.TokenSigner != nil:
		return jwks.MintOAuthTokenWithSigner(
			s.TokenSigner,
			tenantID,
			userID,
			ttlSeconds,
			scope,
			clientID,
		)
	case s.JWTPrivateKeyPEM != "":
		return jwks.MintRSAOAuthAccessToken(
			s.JWTPrivateKeyPEM,
			tenantID,
			userID,
			ttlSeconds,
			scope,
			clientID,
		)
	default:
		return "", ErrNotTokenIssuer
	}
}

// MetadataFor is the registry tenantID should see right now.
func (s *State) MetadataFor(
	ctx context.Context,
	tenantID uuid.UUID,
) (*metadata.MetadataRegistry, error) {
	if s.MetadataResolver != nil {
		return s.MetadataResolver.Resolve(ctx, tenantID)
	}
	return s.Metadata.Load(), nil
}

// PasswordPolicy is each tenant's minimum password length (auth.passwordMinLength).
func (s *State) PasswordPolicy() identity.PasswordPolicy {
	return func(ctx context.Context, tenantID uuid.UUID) int {
		if s.Config == nil {
			return identity.MinPasswordLength
		}
		return int(s.EffectiveConfig(ctx, tenantID).GetU64(config.AuthPasswordMinLength))
	}
}

// APIKeyMaxDays is each tenant's cap on an API key's lifetime (auth.apiKeyMaxLifetimeDays), 0 = none.
func (s *State) APIKeyMaxDays(ctx context.Context, tenantID uuid.UUID) int {
	if s.Config == nil {
		return 0
	}
	return int(s.EffectiveConfig(ctx, tenantID).GetU64(config.AuthAPIKeyMaxLifetimeDays))
}

// EffectiveConfig is one tenant's effective configuration — cache-first; a lookup failure
// degrades to the fleet-wide values rather than propagating.
func (s *State) EffectiveConfig(ctx context.Context, tenantID uuid.UUID) *config.EffectiveConfig {
	if cached, ok := s.Config.CachedTenant(tenantID); ok {
		return s.Config.Effective(cached)
	}
	tx, err := s.Router.Begin(ctx, tenantID)
	if err != nil {
		return s.Config.Effective(nil)
	}
	snapshot, err := s.Config.LoadTenant(ctx, tx, tenantID)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		return s.Config.Effective(nil)
	}
	tx.Commit(ctx) //nolint:errcheck
	return s.Config.Effective(snapshot)
}

// contextAttributesCacheTTL is how long a user's resolved context attributes are reused before the
// next request re-reads them (an explicit invalidation also clears the entry).
const contextAttributesCacheTTL = 30 * time.Second

// RecordBackend is the backend entity routes read and write through: Records when set, else Crud.
func (s *State) RecordBackend() action.Backend {
	if s.Records != nil {
		return s.Records
	}
	return s.Crud
}

// ActionDeps is what a service builds its typed actions (pkg/action) with: the record backend entity
// routes use, so an action reads and writes as the caller and through any wrapper the service
// added, and a sink that enqueues events on the caller's tenant database and records audit entries.
func (s *State) ActionDeps() action.Deps {
	return action.Deps{
		Records: s.RecordBackend(),
		Sink:    action.NewSink(s.Router),
	}
}

// Signin is the sign-in service on this state's database, configuration and signing key.
func (s *State) Signin() *signin.Service {
	repo := signin.NewPgSignInRepository(
		s.Router.IdentityDB(),
		s.Router,
		s.PasswordPolicy(),
		s.Lifecycle,
	)
	return signin.New(repo, s.MintSessionToken, s.EffectiveConfig).
		WithMailer(s.Mailer).
		WithWebAuthn(s.WebAuthn).
		WithPublicURL(s.PublicAppURL).
		WithProviders(s.Providers...)
}
