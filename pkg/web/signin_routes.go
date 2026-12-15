package web

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/metap-org/metap/internal/signin"
	"github.com/metap-org/metap/pkg/permission"
)

// signinRoutes are the hand-written sign-in routes (cookies and redirects): /auth/*, the second step,
// SSO and SAML, invitations and password reset. Each handler is a method, so what it can reach is what
// this struct holds, not the whole State.
type signinRoutes struct {
	signin *signin.Service
	// issuer is whether this service signs tokens (a verifier answers sign-ins with 501).
	issuer bool
	// cookieSecure marks the session cookies Secure (COOKIE_SECURE).
	cookieSecure bool
	// proxies are the trusted proxies a caller's address is read behind (TRUSTED_PROXIES).
	proxies []netip.Prefix
	// authenticate resolves the caller of a request (logout ends that caller's session).
	authenticate func(ctx context.Context, r *http.Request) (*permission.RequestContext, *authError)
}

// newSigninRoutes takes what the sign-in routes need from the state, once, when they are mounted.
func newSigninRoutes(state *State) signinRoutes {
	return signinRoutes{
		signin:       state.Signin(),
		issuer:       state.CanIssueTokens(),
		cookieSecure: state.CookieSecure,
		proxies:      state.TrustedProxies,
		authenticate: func(ctx context.Context, r *http.Request) (*permission.RequestContext, *authError) {
			return authenticate(ctx, state, r)
		},
	}
}
