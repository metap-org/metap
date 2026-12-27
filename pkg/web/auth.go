// Role lookup and request-context resolution for every protected route: a Bearer token or API key,
// or the HttpOnly session cookie with its CSRF check.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/internal/authctx"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/web/middleware"
)

// msgBadAuthorization says nothing about which part of the header was wrong.
const msgBadAuthorization = "Missing or invalid authorization header."

type authError struct {
	status  int
	code    string // "" = derived from status
	message string
	// retryAfter is when to try again, 0 to say nothing about it.
	retryAfter time.Duration
}

func unauthorized(message string) *authError {
	return &authError{
		status:  http.StatusUnauthorized,
		message: message,
	}
}
func forbidden(message string) *authError {
	return &authError{
		status:  http.StatusForbidden,
		message: message,
	}
}

func (e *authError) respond(w http.ResponseWriter) {
	code := e.code
	if code == "" {
		code = errcode.Unauthorized
		if e.status == http.StatusForbidden {
			code = errcode.Forbidden
		}
	}
	w.Header().Set(standard.HeaderContentType, standard.MediaTypeJSON)
	if e.retryAfter > 0 {
		w.Header().Set("Retry-After", middleware.RetryAfterSeconds(e.retryAfter))
	}
	w.WriteHeader(e.status)
	body, _ := json.Marshal(
		map[string]any{"error": map[string]string{"code": code, "message": e.message}},
	)
	_, _ = w.Write(body)
}

// contextError answers a caller whose context attributes cannot be judged, nil for any other
// failure. Neither is a 401: the credential is fine, and a client told otherwise signs the person
// out.
func contextError(err error) *authError {
	switch {
	case errors.Is(err, identity.ErrAmbiguousContext):
		return &authError{
			status:  http.StatusForbidden,
			code:    errcode.AuthContextAmbiguous,
			message: "Your account has more than one context record. Ask an administrator to keep one.",
		}
	case errors.Is(err, authctx.ErrAttributesUnavailable):
		return authUnavailable()
	}
	return nil
}

// authenticate resolves the caller. An explicit Authorization header always
// wins when present; otherwise it falls back to the HttpOnly session cookie (the shape a browser
// request takes), CSRF-checked for any state-changing method.
func authenticate(
	ctx context.Context,
	state *State,
	r *http.Request,
) (*permission.RequestContext, *authError) {
	if state.fakes != nil {
		if rc := state.fakes.Caller(r); rc != nil {
			return rc, nil
		}
		return nil, unauthorized(msgBadAuthorization)
	}

	token, refused := presentedToken(r)
	if refused != nil {
		return nil, refused
	}
	if identity.IsAPIKey(token) {
		return authenticateAPIKey(ctx, state, token)
	}
	return authenticateToken(ctx, state, r, token)
}

// presentedToken is the bearer token or, without an Authorization header, the session cookie.
func presentedToken(r *http.Request) (string, *authError) {
	if header := r.Header.Get(standard.HeaderAuthorization); header != "" {
		token, ok := httpx.BearerToken(header)
		if !ok {
			return "", unauthorized(msgBadAuthorization)
		}
		return token, nil
	}
	session, err := r.Cookie(httpx.SessionCookieName)
	if err != nil || session.Value == "" {
		return "", unauthorized(msgBadAuthorization)
	}
	if httpx.RequiresCSRFCheck(r.Method) && !csrfPresented(r) {
		return "", unauthorized("Missing or invalid CSRF token.")
	}
	return session.Value, nil
}

func csrfPresented(r *http.Request) bool {
	value, present := "", false
	if cookie, err := r.Cookie(httpx.CSRFCookieName); err == nil {
		value, present = cookie.Value, true
	}
	header := r.Header.Get(httpx.CSRFHeaderName)
	return httpx.CSRFMatches(value, header, present, header != "")
}

// tooManyRequests refuses a tenant that is over its requests per second, nil while it is not. The tenant must
// come from a credential that was checked: a header would let anybody use up the requests of another tenant.
func tooManyRequests(ctx context.Context, state *State, tenant uuid.UUID) *authError {
	everybody := state.Config.Current().GetU64(config.HTTPTenantRequestsPerSecond)
	limit := state.Router.Limit(ctx, tenant, tenancy.LimitRequestsPerSecond, int64(everybody))
	wait := state.tenantRequests.Take(tenant, limit)
	if wait <= 0 {
		return nil
	}
	return &authError{
		status:     http.StatusTooManyRequests,
		code:       "too_many_requests",
		message:    "Your workspace sends too many requests. Retry later.",
		retryAfter: wait,
	}
}

// authenticateAPIKey: an API key (roadmap 115 M5) authenticates as its member — no JWT, no OAuth
// grant.
func authenticateAPIKey(
	ctx context.Context,
	state *State,
	token string,
) (*permission.RequestContext, *authError) {
	rc, err := authctx.ResolveAPIKeyContext(ctx, state.Router, token, time.Now(),
		authctx.Sources{
			AuthContextEntity: state.AuthContextEntity,
			Metadata:          state.Metadata,
			Attributes:        state.ContextAttributesCache,
			Roles:             state.RolesCache,
			Versions:          state.PermissionVersions,
			ScopedRoles:       state.ScopedRoles,
		})
	if errors.Is(err, identity.ErrAPIKeyInvalid) {
		return nil, unauthorized("Invalid or expired API key.")
	}
	if refused := resolveRefusal(err, "This API key was revoked."); refused != nil {
		return nil, refused
	}
	if tenant, err := uuid.Parse(rc.TenantID); err == nil {
		if refused := tooManyRequests(ctx, state, tenant); refused != nil {
			return nil, refused
		}
	}
	rc.ForwardedBearerToken = token
	return rc, nil
}

// resolveRefusal is why the member behind a credential could not be resolved, nil when it was.
func resolveRefusal(err error, revoked string) *authError {
	switch {
	case errors.Is(err, identity.ErrSessionRevoked):
		return sessionRevoked(revoked)
	case errors.Is(err, identity.ErrDisabled):
		return &authError{
			status:  http.StatusUnauthorized,
			code:    errcode.AccountDisabled,
			message: "This account is disabled.",
		}
	case contextError(err) != nil:
		return contextError(err)
	}
	return checkFailure(err)
}

// checkFailure answers a failure that says nothing about the credential, nil for no error. A database
// that does not answer is a 503: a client that gets a 401 signs the person out. A tenant that is
// suspended or gone stays a 401.
func checkFailure(err error) *authError {
	if err == nil {
		return nil
	}
	var tenant *tenancy.RouterError
	if errors.As(err, &tenant) {
		if e, ok := action.RouterUnavailable(err); ok &&
			(e.Status == http.StatusServiceUnavailable || e.Status == http.StatusMisdirectedRequest) {
			return &authError{
				status:  int(e.Status),
				code:    e.Code,
				message: "This workspace is not available right now. Try again.",
			}
		}
		return unauthorized("This workspace is not available.")
	}
	if !errors.Is(err, context.Canceled) { // the client went away
		slog.Error("cannot check a caller", standard.LogError, err)
	}
	return authUnavailable()
}

func authUnavailable() *authError {
	return &authError{
		status:  http.StatusServiceUnavailable,
		code:    errcode.AuthContextUnavailable,
		message: "Your permissions cannot be checked right now. Try again.",
	}
}

func sessionRevoked(message string) *authError {
	return &authError{
		status:  http.StatusUnauthorized,
		code:    errcode.SessionRevoked,
		message: message,
	}
}

func authenticateToken(
	ctx context.Context,
	state *State,
	r *http.Request,
	token string,
) (*permission.RequestContext, *authError) {
	// 20s leeway (project owner decision) — no revocation list exists, so exp+leeway is the
	// only bound on how long a leaked token stays usable past its stated expiry.
	claims, err := state.VerifyToken(r.Context(), token, jwks.DefaultLeeway)
	if err != nil {
		return nil, unauthorized("Invalid or expired token.")
	}

	tenantID, err := uuid.Parse(claims.TenantID)
	if err != nil {
		return nil, unauthorized("Token is missing required claims.")
	}
	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return nil, unauthorized("Token is missing required claims.")
	}

	// Before the database of the tenant is asked about the session.
	if refused := tooManyRequests(ctx, state, tenantID); refused != nil {
		return nil, refused
	}

	functionID := ""
	if claims.FunctionID != nil {
		functionID = *claims.FunctionID
	}
	rc, err := authctx.ResolveRequestContext(
		ctx,
		state.Router,
		tenantID,
		userID,
		functionID,
		claims.IssuedAt,
		claims.SessionID,
		authctx.Sources{
			AuthContextEntity: state.AuthContextEntity,
			Metadata:          state.Metadata,
			Attributes:        state.ContextAttributesCache,
			Roles:             state.RolesCache,
			Versions:          state.PermissionVersions,
			ScopedRoles:       state.ScopedRoles,
		},
	)
	if errors.Is(err, identity.ErrSessionEnded) {
		return nil, sessionRevoked("Your session was ended, sign in again.")
	}
	if refused := resolveRefusal(err, "Your session was revoked, sign in again."); refused != nil {
		return nil, refused
	}

	// A token minted by the OAuth2 token endpoint carries a granted scope/client
	// — ApplyOAuthGrant records it and PermissionService enforces it. An ordinary session token
	// has no scope claim, so this is a no-op for it.
	if claims.Scope != nil {
		clientID := ""
		hasClientID := claims.ClientID != nil
		if hasClientID {
			clientID = *claims.ClientID
		}
		rc.ApplyOAuthGrant(*claims.Scope, clientID, hasClientID)
	}
	// Calls this request makes to sibling services (recordclient) carry the caller's own
	// token, so they run as the caller — no service ever mints a token on someone's behalf.
	rc.ForwardedBearerToken = token

	return rc, nil
}

type callerKey struct{}

// RC is the authenticated caller of a request that passed through Authenticated or Admin. Handlers behind those middleware read it instead of authenticating again.
func RC(r *http.Request) *permission.RequestContext {
	rc, _ := r.Context().Value(callerKey{}).(*permission.RequestContext)
	return rc
}

func withCaller(r *http.Request, rc *permission.RequestContext) *http.Request {
	// From here on the request belongs to the token's tenant, whatever X-Tenant-ID says.
	ctx := tenantctx.WithID(r.Context(), rc.TenantID)
	ctx = logs.With(ctx, slog.String(standard.LogUserID, rc.UserID))
	return r.WithContext(context.WithValue(ctx, callerKey{}, rc))
}

// Access labels of the route groups (router.Route.Labels); every registered route must sit in one.
const (
	LabelPublic        = "public"        // no credentials needed (health, login, discovery)
	LabelAuthenticated = "authenticated" // any signed-in caller
	LabelAdmin         = "admin"         // tenant admin
	LabelSelfAuth      = "self-auth"     // authenticates inside (a bearer of another kind: SCIM, typed operations, OAuth2 client auth)
)

// RoutesWithoutOneAccessRule lists the routes of r that do not sit in exactly one access group, as
// "PATTERN [labels]". None, or a request can reach a handler that nobody said who may call.
func RoutesWithoutOneAccessRule(r *router.Router) []string {
	rules := map[string]bool{
		LabelPublic: true, LabelAuthenticated: true, LabelAdmin: true, LabelSelfAuth: true,
	}
	var bad []string
	for _, route := range r.Routes() {
		n := 0
		for _, l := range route.Labels {
			if rules[l] {
				n++
			}
		}
		if n != 1 {
			bad = append(bad, fmt.Sprintf("%s %v", route.Pattern, route.Labels))
		}
	}
	return bad
}

// Authenticated refuses a request with no valid session, token or API key and puts the caller in
// the request (RC).
func authenticatedOnly(state *State) router.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc, authErr := authenticate(r.Context(), state, r)
			if authErr != nil {
				authErr.respond(w)
				return
			}
			next.ServeHTTP(w, withCaller(r, rc))
		})
	}
}

// Admin is Authenticated plus the tenant admin role (and, for an OAuth2 token, the admin scope).
func adminOnly(state *State) router.Middleware { return atLevel(state, access.Admin) }

// atLevel is Authenticated plus whatever level asks of the caller (internal/access decides).
func atLevel(state *State, level access.Level) router.Middleware {
	return func(next http.Handler) http.Handler {
		return authenticatedOnly(
			state,
		)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if why := access.Refusal(level, RC(r)); why != "" {
					forbidden(why).respond(w)
					return
				}
				next.ServeHTTP(w, r)
			}),
		)
	}
}

// Access are the access groups of a router, each labelled so a test can list any route that
// sits in none.
type Access struct {
	Public, Authenticated, Admin, SelfAuth *router.Router
}

// AccessGroups derives the labelled groups from r.
func AccessGroups(r *router.Router, state *State) Access {
	return Access{
		Public:        r.Labelled(LabelPublic),
		Authenticated: r.Labelled(LabelAuthenticated, authenticatedOnly(state)),
		Admin:         r.Labelled(LabelAdmin, adminOnly(state)),
		SelfAuth:      r.Labelled(LabelSelfAuth),
	}
}

// RequireAuth is for a handler that cannot sit behind the middleware: it returns the caller the
// middleware already resolved, else authenticates and answers the failure itself.
func RequireAuth(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
) (*permission.RequestContext, bool) {
	if rc := RC(r); rc != nil {
		return rc, true
	}
	rc, authErr := authenticate(r.Context(), state, r)
	if authErr != nil {
		authErr.respond(w)
		return nil, false
	}
	*r = *withCaller(r, rc) // the handler goes on with r, so its context must be the caller's
	return rc, true
}

func RequireAdmin(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
) (*permission.RequestContext, bool) {
	return requireAt(w, r, state, access.Admin)
}

func requireAt(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
	level access.Level,
) (*permission.RequestContext, bool) {
	rc, ok := RequireAuth(w, r, state)
	if !ok {
		return nil, false
	}
	if why := access.Refusal(level, rc); why != "" {
		forbidden(why).respond(w)
		return nil, false
	}
	return rc, true
}
