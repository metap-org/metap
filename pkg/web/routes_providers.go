// Signing in through a provider of the deployment (sso.Provider): the accounts service that its workspaces share, or a
// public one such as Google.
//
//	GET /auth/with                       which there are, and whether a password works here
//	GET /auth/with/{provider}/start      ?next= a path to go to afterwards, ?link=1 to tie a signed-in account,
//	                                     ?again=1 to prove once more who one is (accounts only)
//	GET /auth/with/{provider}/callback
//
// A failure sends the browser to /login?error=<code>, as nobody can do anything with a JSON answer there.
package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/signin"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/permission"
)

// OwnClient lets the other services of the deployment ask this one who somebody is, with OpenID Connect
// (internal/oauth2routes).
type OwnClient struct {
	ID, Secret string
	// IsWorkspace says whether host is an address people are sent back to with a code.
	IsWorkspace func(ctx context.Context, host string) (bool, error)
}

const (
	withBindCookieName = "metap_with_bind"
	withNextCookieName = "metap_with_next"
	withPath           = "/auth/with"
)

// PathHere is next when it is a path of this same address, else "/". A browser reads "//host" and "/\host" as another one.
func PathHere(next string) string {
	u, err := url.Parse(next)
	if err != nil || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsAny(next, "\\\r\n\t") || u.Host != "" || u.Scheme != "" {
		return "/"
	}
	return next
}

func (h signinRoutes) withCookie(name, value string, maxAge int) *http.Cookie {
	c := baseCookie(name, value, true, h.cookieSecure, maxAge)
	c.Path = withPath
	return c
}

func toLogin(w http.ResponseWriter, r *http.Request, err error) {
	code := errcode.SSOFailed
	if refused, ok := errors.AsType[*action.Error](err); ok {
		code = refused.Code
	} else if closed, ok := action.RouterUnavailable(err); ok {
		code = closed.Code
	} else {
		slog.ErrorContext(r.Context(), "signing in through a provider", standard.LogError, err)
	}
	redirectTo(w, "/login?error="+url.QueryEscape(code))
}

func (h signinRoutes) providers(passwords bool, all []*sso.Provider) http.HandlerFunc {
	keys := make([]string, len(all))
	for i, p := range all {
		keys[i] = p.Key
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{"providers": keys, "password": passwords},
		})
	}
}

func (h signinRoutes) withStart(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	p, err := h.signin.Provider(r.PathValue("provider"))
	if err != nil {
		toLogin(w, r, err)
		return
	}
	q, why := r.URL.Query(), signin.ToSignIn
	switch {
	case q.Get("link") != "":
		why = signin.ToLink
	case q.Get("again") != "" && p.Accounts:
		why = signin.ToConfirm
	}
	start, err := h.signin.StartProvider(r.Context(), p, why)
	if err != nil {
		toLogin(w, r, err)
		return
	}
	next := url.QueryEscape(PathHere(q.Get("next")))
	http.SetCookie(
		w,
		h.withCookie(withBindCookieName, ssoBindValue(start.State), ssoBindTTLSeconds),
	)
	http.SetCookie(w, h.withCookie(withNextCookieName, next, ssoBindTTLSeconds))
	redirectTo(w, start.RedirectURL)
}

func (h signinRoutes) withCallback(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	next := "/"
	if c, err := r.Cookie(withNextCookieName); err == nil {
		if value, err := url.QueryUnescape(c.Value); err == nil {
			next = PathHere(value)
		}
	}
	http.SetCookie(w, h.withCookie(withBindCookieName, "", -1))
	http.SetCookie(w, h.withCookie(withNextCookieName, "", -1))
	p, err := h.signin.Provider(r.PathValue("provider"))
	if err != nil {
		toLogin(w, r, err)
		return
	}
	member := uuid.Nil
	if rc, refused := h.authenticate(r.Context(), r); refused == nil && rc.SessionID != "" {
		member, _ = uuid.Parse(rc.UserID)
	}
	q := r.URL.Query()
	done, err := h.signin.ProviderCallback(r.Context(), p, signin.ProviderReturn{
		OIDCCallbackRequest: signin.OIDCCallbackRequest{
			Code:        q.Get("code"),
			State:       q.Get("state"),
			IdPError:    q.Get("error") != "",
			SameBrowser: boundBy(r, withBindCookieName, q.Get("state")),
		},
		Member: member,
	}, h.clientOf(r))
	switch {
	case err != nil:
		toLogin(w, r, err)
	case done.Linked:
		redirectTo(w, next)
	case done.CompanyURL != "":
		redirectTo(w, done.CompanyURL)
	default:
		h.goOn(w, done.Outcome, next)
	}
}

// goOn opens the session, or has the page ask for the second factor. The token of that step is in the fragment, which
// goes into no log and no Referer.
func (h signinRoutes) goOn(w http.ResponseWriter, out *signin.Outcome, next string) {
	step := url.Values{}
	switch {
	case out.Session != nil:
		h.setSessionCookies(w, out.Session)
		redirectTo(w, next)
		return
	case out.MFARequired != nil:
		step.Set("mfa", out.MFARequired.Token)
		step.Set("methods", strings.Join(out.MFARequired.Methods, ","))
	case out.MFASetupRequired != nil:
		step.Set("setup", out.MFASetupRequired.Token)
	}
	redirectTo(w, "/login?next="+url.QueryEscape(next)+"#"+step.Encode())
}

func mountProviders(r *router.Router, state *State, guard router.Middleware) {
	if len(state.Providers) == 0 {
		return
	}
	h := newSigninRoutes(state)
	acc := AccessGroups(r, state)
	acc.Public.Get(withPath, h.providers(!state.OnlyAccounts, state.Providers))
	r.Labelled(LabelPublic, exceptToAccounts(state.Providers, guard)).
		Get(withPath+"/{provider}/start", h.withStart)
	acc.Public.Get(withPath+"/{provider}/callback", h.withCallback)
}

// exceptToAccounts leaves the way to the product's own accounts out of guard. Each opening of a workspace starts there,
// a whole office does so from one address, and there is nothing to guess: who has no session gets the sign-in page,
// which has a guard of its own. The limit for all requests still counts it.
func exceptToAccounts(all []*sso.Provider, guard router.Middleware) router.Middleware {
	return func(next http.Handler) http.Handler {
		guarded := guard(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, p := range all {
				if p.Accounts && p.Key == r.PathValue("provider") {
					next.ServeHTTP(w, r)
					return
				}
			}
			guarded.ServeHTTP(w, r)
		})
	}
}

// ownSignIn refuses the ways to sign in here that State.OnlyAccounts turns off.
func ownSignIn(state *State) router.Middleware {
	return func(next http.Handler) http.Handler {
		if !state.OnlyAccounts {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			Error(w, action.NewError(http.StatusForbidden, errcode.UseAccounts,
				"Sign in with your account: this address has no passwords of its own."))
		})
	}
}

// SessionOf is the caller whose browser has a login session here. An API key or an OAuth2 token is none.
func SessionOf(r *http.Request, state *State) (*permission.RequestContext, bool) {
	rc, refused := authenticate(r.Context(), state, r)
	if refused != nil || rc.SessionID == "" {
		return nil, false
	}
	return rc, true
}
