package authctx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/metap-org/metap/pkg/tenancy/tenantctx"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy"
)

// Resolver turns a verified token's claims into a permission.RequestContext: the DB-touching half of
// authentication that jwks.DecodeAccessToken (the pure JWT-verify half) deliberately cannot do itself.
type Resolver struct {
	AuthContextRepository AuthContextRepository
	// AuthContextEntity (empty: none) names the entity whose row for a member supplies extra attributes to
	// policy conditions; Registry resolves it to a table.
	AuthContextEntity string
	Registry          *atomic.Pointer[metadata.MetadataRegistry]
	// Attributes and Roles cache what they name; a nil Roles reads the roles on every request.
	Attributes *ContextAttributesCache
	Roles      *RolesCache
	// ScopedRoles, when set, replaces the scoped roles a member was assigned with those that count.
	ScopedRoles ScopedRolesFunc
}

// ScopedRolesFunc turns the scoped roles a member was assigned into those that count for this
// request. It is called on every request of a member who holds any, and its answer is not cached.
type ScopedRolesFunc func(
	ctx context.Context,
	tenant uuid.UUID,
	assigned []permission.ScopedRole,
) ([]permission.ScopedRole, error)

// Context builds a RequestContext for an already-verified token: the session check (always live), the
// roles (live, or reused for the RolesCache TTL) plus, with AUTH_CONTEXT_ENTITY, the attributes of the
// member's record of that entity (cached). Failing to read the roles or the attributes is an error:
// policies cannot be judged without them.
//
// issuedAt is the token's iat: a token for a member who was disabled or removed, or issued before their
// sessions were revoked, fails with identity.ErrDisabled / identity.ErrSessionRevoked.
func (r *Resolver) Context(
	ctx context.Context,
	tenantID, userID uuid.UUID,
	functionID string,
	issuedAt *time.Time,
) (*permission.RequestContext, error) {
	if err := r.AuthContextRepository.CheckSession(ctx, tenantID, userID, issuedAt); err != nil {
		return nil, err
	}
	return r.allowed(ctx, tenantID, userID, functionID)
}

// LoginContext is Context for a token of a login session, which its "sid" claim names (roadmap 115 M4). A
// session that was ended or is unknown fails with identity.ErrSessionEnded.
func (r *Resolver) LoginContext(
	ctx context.Context,
	tenantID, userID uuid.UUID,
	functionID string,
	issuedAt *time.Time,
	sessionID string,
	now time.Time,
) (*permission.RequestContext, error) {
	session, err := uuid.Parse(sessionID)
	if err != nil {
		return nil, identity.ErrSessionEnded
	}
	if err := r.AuthContextRepository.CheckLogin(
		ctx,
		tenantID,
		userID,
		session,
		issuedAt,
		now,
	); err != nil {
		return nil, err
	}
	rc, err := r.allowed(ctx, tenantID, userID, functionID)
	if err != nil {
		return nil, err
	}
	rc.SessionID = sessionID
	return rc, nil
}

// allowed is the context of a member whose session was checked.
func (r *Resolver) allowed(
	ctx context.Context,
	tenantID, userID uuid.UUID,
	functionID string,
) (*permission.RequestContext, error) {
	held, err := r.Roles.get(ctx, tenantID, userID, func(ctx context.Context) (callerRoles, error) {
		h, err := r.AuthContextRepository.Roles(ctx, tenantID, userID)
		return callerRoles{
			roles:  h.Roles,
			scoped: h.Scoped,
		}, err
	})
	if err != nil {
		return nil, err
	}
	scoped, granted := held.scoped, []permission.ScopedRole(nil)
	if r.ScopedRoles != nil && len(held.scoped) > 0 {
		granted = held.scoped
		scoped, err = r.ScopedRoles(ctx, tenantID, slices.Clone(held.scoped))
		if err != nil {
			return nil, fmt.Errorf("resolving scoped roles: %w", err)
		}
	}
	attributes, err := r.attributes(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	return &permission.RequestContext{
		TenantID:           tenantID.String(),
		UserID:             userID.String(),
		Roles:              held.roles,
		ScopedRoles:        scoped,
		GrantedScopedRoles: granted,
		HasRoles:           true,
		FunctionID:         functionID,
		ContextAttributes:  attributes,
		// Not a forwarding source — this is the shared server-side "decode a token, look up roles" path
		// every static-verifier server runs, not a gateway's own inbound-request auth.
		ForwardedBearerToken: "",
	}, nil
}

// attributes are the member's context attributes: nil when AUTH_CONTEXT_ENTITY is off or the member
// has no record of it. Anything that keeps them from being read is an error, never "none": a policy
// that denies on an attribute would not match without it.
func (r *Resolver) attributes(
	ctx context.Context,
	tenantID, userID uuid.UUID,
) (map[string]json.RawMessage, error) {
	if r.AuthContextEntity == "" {
		return nil, nil
	}
	if r.Registry == nil || r.Registry.Load() == nil {
		return nil, fmt.Errorf(
			"%w: no metadata to resolve %q in",
			ErrAttributesUnavailable,
			r.AuthContextEntity,
		)
	}
	entity, ok := r.Registry.Load().GetEntity(r.AuthContextEntity)
	if !ok {
		return nil, fmt.Errorf(
			"%w: AUTH_CONTEXT_ENTITY %q is not a registered entity",
			ErrAttributesUnavailable,
			r.AuthContextEntity,
		)
	}
	attrs, err := r.Attributes.GetWith(
		ctx,
		tenantID,
		userID,
		func(ctx context.Context) (map[string]any, error) {
			return r.AuthContextRepository.ContextAttributes(
				ctx,
				tenantID,
				entity.TableName,
				userID,
			)
		},
	)
	if err != nil {
		slog.ErrorContext(
			ctx,
			"failed to resolve context attributes, refusing the request",
			standard.LogTenantID,
			tenantID,
			"user_id",
			userID,
			standard.LogError,
			err,
		)
		return nil, fmt.Errorf("%w: %w", ErrAttributesUnavailable, err)
	}
	return attributesJSON(attrs), nil
}

// ErrAttributesUnavailable: the context attributes could not be read. It says nothing about the
// caller's credentials.
var ErrAttributesUnavailable = errors.New("context attributes are unavailable")

// reservedAttributes are what the platform itself says about a caller. A field of the context record
// with one of these names is left out: a record someone can edit must not speak for the caller.
var reservedAttributes = []string{
	"tenantId",
	"userId",
	"roles",
	"functionId",
	permission.OAuthScopeAttribute,
	permission.OAuthClientIDAttribute,
}

// attributesJSON is the attributes as raw JSON values; a value that cannot be encoded is left out. Pure.
func attributesJSON(attrs map[string]any) map[string]json.RawMessage {
	if attrs == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(attrs))
	for k, v := range attrs {
		if slices.Contains(reservedAttributes, k) {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		out[k] = b
	}
	return out
}

// APIKey authenticates a presented API key ("mk_...") and resolves the request context of the member it
// belongs to. The key counts as a session issued when it was created, so "revoke sessions" on the member
// kills older keys too, and a disabled member's keys stop working.
func (r *Resolver) APIKey(
	ctx context.Context,
	token string,
	now time.Time,
) (*permission.RequestContext, error) {
	key, err := r.AuthContextRepository.ResolveAPIKey(ctx, token, now)
	if err != nil {
		return nil, err
	}
	created := key.CreatedAt
	return r.Context(ctx, tenantctx.Or(ctx, key.TenantID), key.MemberID, "", &created)
}

// The two functions below are the Resolver over the Postgres store, for callers that hold a router.

func pgResolver(router *tenancy.Router, from Sources) *Resolver {
	return &Resolver{
		AuthContextRepository: &PgAuthContextRepository{router: router, versions: from.Versions},
		AuthContextEntity:     from.AuthContextEntity,
		Registry:              from.Metadata,
		Attributes:            from.Attributes,
		Roles:                 from.Roles,
		ScopedRoles:           from.ScopedRoles,
	}
}

// Sources are where a request context gets its attributes and roles from.
type Sources struct {
	AuthContextEntity string
	Metadata          *atomic.Pointer[metadata.MetadataRegistry]
	Attributes        *ContextAttributesCache
	Roles             *RolesCache
	// Versions, when set, ends what Roles and the policy store hold with the request after a change.
	Versions *Versions
	// ScopedRoles is Resolver.ScopedRoles.
	ScopedRoles ScopedRolesFunc
}

// ResolveRequestContext is Resolver.Context over the Postgres store, or Resolver.LoginContext when the token
// names a session.
func ResolveRequestContext(
	ctx context.Context,
	router *tenancy.Router,
	tenantID uuid.UUID,
	userID uuid.UUID,
	functionID string,
	issuedAt *time.Time,
	sessionID *string,
	from Sources,
) (*permission.RequestContext, error) {
	resolver := pgResolver(router, from)
	if sessionID == nil {
		return resolver.Context(ctx, tenantID, userID, functionID, issuedAt)
	}
	return resolver.LoginContext(
		ctx,
		tenantID,
		userID,
		functionID,
		issuedAt,
		*sessionID,
		time.Now(),
	)
}

// ResolveAPIKeyContext is Resolver.APIKey over the Postgres store.
func ResolveAPIKeyContext(
	ctx context.Context,
	router *tenancy.Router,
	token string,
	now time.Time,
	from Sources,
) (*permission.RequestContext, error) {
	return pgResolver(router, from).APIKey(ctx, token, now)
}
