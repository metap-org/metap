//go:build integration

package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/oauth2routes"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

const strongPassword = "Right-Horse-Battery-9!"

type oneWorkspace struct {
	tenancy.NoLifecycle
	host   string
	tenant uuid.UUID
}

func (o oneWorkspace) TenantForHostname(_ context.Context, host string) (uuid.UUID, bool, error) {
	return o.tenant, host == o.host, nil
}

// deployment is an accounts service at accounts.test and a workspace at shop.test, each with its own database, behind
// one port as at a real edge.
type deployment struct {
	accounts, shop       *web.State
	accountsDB, shopDB   *pgxpool.Pool
	accountsID, shopID   uuid.UUID
	accountsURL, shopURL string
	port                 string
}

func signsWithJWKS(t *testing.T, state *web.State) {
	t.Helper()
	key, err := jwks.GenerateJwksKeyPair("k-" + uuid.NewString())
	require.NoError(t, err)
	store := jwks.NewSharedKeyStore(jwks.NewJwksKeyStore(key))
	state.JwksKeys = store
	state.TokenSigner = &jwks.TokenSigner{Kind: jwks.SignerStore, Store: store}
	state.TokenVerifier = &jwks.TokenVerifier{Kind: jwks.VerifierAuto, Keys: store}
	state.CookieSecure = false
}

func startDeployment(t *testing.T, google *mockIdP) *deployment {
	t.Helper()
	d := &deployment{
		accountsID: uuid.New(),
		shopID:     uuid.New(),
		accountsDB: httpTestPool(t),
		shopDB:     httpTestPool(t),
	}
	d.accounts, _ = newTestState(t, d.accountsDB, httpTestEntity())
	d.shop, _ = newTestState(t, d.shopDB, httpTestEntity())
	signsWithJWKS(t, d.accounts)
	signsWithJWKS(t, d.shop)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, d.port, _ = net.SplitHostPort(listener.Addr().String())
	d.accountsURL, d.shopURL = "http://accounts.test:"+d.port, "http://shop.test:"+d.port
	require.NoError(
		t,
		oauthserver.EnsureOwnClient(context.Background(), d.accountsDB, "workspaces", "shared"),
	)
	d.accounts.PublicAppURL = d.accountsURL
	d.accounts.DefaultTenant = d.accountsID
	d.accounts.OwnClient = &web.OwnClient{
		ID:          "workspaces",
		IsWorkspace: func(_ context.Context, host string) (bool, error) { return host == "shop.test", nil },
	}
	if google != nil {
		d.accounts.Providers = []*sso.Provider{
			{
				Key:          sso.GoogleKey,
				Issuer:       google.srv.URL,
				ClientID:     "client-1",
				ClientSecret: "shh",
				Creates:      true,
			},
		}
	}
	d.shop.PublicAppURL = d.accountsURL
	d.shop.Lifecycle = oneWorkspace{host: "shop.test", tenant: d.shopID}
	d.shop.OnlyAccounts = true
	d.shop.Providers = []*sso.Provider{
		{
			Key:          sso.AccountsKey,
			Accounts:     true,
			Issuer:       d.accountsURL,
			Internal:     "http://" + listener.Addr().String(),
			ClientID:     "workspaces",
			ClientSecret: "shared",
		},
	}
	accounts := web.BuildRouter(d.accounts, nil, oauth2routes.Mount)
	shop := web.BuildRouter(d.shop, nil, oauth2routes.Mount)
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Host, "shop.test") || strings.HasPrefix(r.Host, "other.test") {
				shop.ServeHTTP(w, r)
				return
			}
			accounts.ServeHTTP(w, r)
		}),
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return d
}

func (d *deployment) account(t *testing.T, email string) *identity.Member {
	t.Helper()
	m, _, err := identity.AddMember(context.Background(), d.accountsDB, identity.NewMember{
		TenantID: d.accountsID, Email: email, Password: strongPassword, DisplayName: "Mai",
	})
	require.NoError(t, err)
	return m
}

func (d *deployment) member(t *testing.T, email string) *identity.Member {
	t.Helper()
	m, _, err := identity.AddMember(context.Background(), d.shopDB,
		identity.NewMember{TenantID: d.shopID, Email: email})
	require.NoError(t, err)
	return m
}

// browser keeps cookies per host and stops at each redirect.
type browser struct {
	*http.Client
	d *deployment
}

func (d *deployment) browser(t *testing.T) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &browser{d: d, Client: &http.Client{
		Jar:           jar,
		CheckRedirect: noFollow.CheckRedirect,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if strings.Contains(addr, ".test:") {
					addr = "127.0.0.1:" + d.port
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		},
	}}
}

func (b *browser) to(t *testing.T, at string) *http.Response {
	t.Helper()
	res, err := b.Get(at)
	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

// follow goes on until an answer is no redirect or leads to a page of the front end (/login, /).
func (b *browser) follow(t *testing.T, at string) string {
	t.Helper()
	for range 8 {
		u, err := url.Parse(at)
		require.NoError(t, err)
		if !strings.HasPrefix(u.Path, "/auth/") && !strings.HasPrefix(u.Path, "/oauth/") &&
			!strings.HasPrefix(u.Path, "/authorize") {
			return at
		}
		res := b.to(t, at)
		require.Equal(t, http.StatusFound, res.StatusCode, at)
		next, err := res.Location()
		require.NoError(t, err)
		at = next.String()
	}
	require.Fail(t, "goes round in circles", at)
	return ""
}

func (b *browser) post(t *testing.T, at string, body any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	res, err := b.Post(at, "application/json", bytes.NewReader(raw))
	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func (b *browser) signIn(t *testing.T, email string) {
	t.Helper()
	res := b.post(
		t,
		b.d.accountsURL+"/auth/login",
		map[string]string{"email": email, "password": strongPassword},
	)
	require.Equal(t, http.StatusOK, res.StatusCode)
}

func (b *browser) open(t *testing.T) string {
	t.Helper()
	return b.follow(t, b.d.shopURL+"/auth/with/accounts/start?next=%2Forders")
}

func loginError(t *testing.T, at string) string {
	t.Helper()
	u, err := url.Parse(at)
	require.NoError(t, err)
	assert.Equal(t, "/login", u.Path)
	return u.Query().Get("error")
}

func TestOneAccountOpensAWorkspace(t *testing.T) {
	d := startDeployment(t, nil)
	d.account(t, "mai@shop.vn")
	m := d.member(t, "MAI@shop.vn")
	b := d.browser(t)

	// Nobody is signed in: the workspace asks the accounts service, which asks for a password and then goes on.
	at := b.open(t)
	u, err := url.Parse(at)
	require.NoError(t, err)
	assert.Equal(t, d.accountsURL+"/login", u.Scheme+"://"+u.Host+u.Path)
	next := u.Query().Get("next")
	assert.True(t, strings.HasPrefix(next, "/oauth/authorize?"), next)
	assert.Equal(t, next, web.PathHere(next))
	b.signIn(t, "mai@shop.vn")
	assert.Equal(t, d.shopURL+"/orders", b.follow(t, d.accountsURL+next))

	res := b.to(t, d.shopURL+"/auth/me")
	require.Equal(t, http.StatusOK, res.StatusCode)
	me := decodeJSON(t, res)["data"].(map[string]any)
	assert.Equal(t, m.ID.String(), me["userId"])
	assert.Equal(t, []any{}, me["roles"], "a page reads a list, also of somebody without a role")

	// A second time nothing is asked, and the person is found by their account although their address here is another now.
	_, err = d.shopDB.Exec(
		t.Context(),
		`UPDATE meta_users SET email = 'mai@other.vn' WHERE id = $1`,
		m.ID,
	)
	require.NoError(t, err)
	assert.Equal(t, d.shopURL+"/orders", b.open(t))

	// The workspace has no passwords of its own left.
	for _, path := range []string{"/auth/login", "/auth/login/passkey", "/auth/password/forgot", "/auth/password/reset"} {
		assert.Equal(
			t,
			http.StatusForbidden,
			b.post(t, d.shopURL+path, map[string]string{}).StatusCode,
			path,
		)
	}
	require.NoError(
		t,
		identity.SetMemberStatus(
			t.Context(),
			d.shopDB,
			d.shopID,
			m.ID,
			identity.StatusDisabled,
			time.Now(),
		),
	)
	assert.Equal(t, "account_disabled", loginError(t, b.open(t)))
	require.NoError(t, identity.RemoveMember(t.Context(), d.shopDB, d.shopID, m.ID, time.Now()))
	assert.Equal(t, "no_tenant_access", loginError(t, b.open(t)))
}

func TestSomebodySignsInAgainToConfirm(t *testing.T) {
	d := startDeployment(t, nil)
	d.account(t, "mai@shop.vn")
	d.member(t, "mai@shop.vn")
	b := d.browser(t)
	b.signIn(t, "mai@shop.vn")
	again := d.shopURL + "/auth/with/accounts/start?again=1&next=%2Fadmin"
	how := func() (method string) {
		require.NoError(t, d.shopDB.QueryRow(
			t.Context(),
			`SELECT sign_in_method FROM meta_sessions ORDER BY created_at DESC LIMIT 1`,
		).Scan(&method))
		return method
	}

	// They just did, so nobody asks.
	assert.Equal(t, d.shopURL+"/admin", b.follow(t, again))
	assert.Equal(t, identity.SignInAccountAgain, how())
	assert.Equal(t, d.shopURL+"/orders", b.open(t))
	assert.Equal(t, identity.SignInAccount, how())

	_, err := d.accountsDB.Exec(t.Context(),
		`UPDATE meta_sessions SET created_at = created_at - interval '20 minutes'`)
	require.NoError(t, err)
	assert.Equal(t, d.shopURL+"/orders", b.open(t))
	at, err := url.Parse(b.follow(t, again))
	require.NoError(t, err)
	assert.Equal(t, "/login", at.Path)
	assert.Equal(t, "1", at.Query().Get("again"))

	// Leaving out that it has to be again does not help: the workspace reads when they signed in.
	asked := at.Query().Get("next")
	assert.Contains(t, asked, "&prompt=login")
	assert.Equal(t, "sso_failed",
		loginError(t, b.follow(t, d.accountsURL+strings.Replace(asked, "&prompt=login", "", 1))))

	at, err = url.Parse(b.follow(t, again))
	require.NoError(t, err)
	b.signIn(t, "mai@shop.vn")
	assert.Equal(t, d.shopURL+"/admin", b.follow(t, d.accountsURL+at.Query().Get("next")))
	assert.Equal(t, identity.SignInAccountAgain, how())
}

func TestAnAccountOpensOnlyWhatItMay(t *testing.T) {
	d := startDeployment(t, nil)
	mai := d.account(t, "mai@shop.vn")
	b := d.browser(t)
	b.signIn(t, "mai@shop.vn")
	assert.Equal(t, "no_tenant_access", loginError(t, b.open(t)))

	// An invitation is accepted by signing in, as the account proves the address. The one that ran out is not.
	m, _, err := identity.AddMember(t.Context(), d.shopDB, identity.NewMember{
		TenantID: d.shopID, Email: "mai@shop.vn", Status: identity.StatusInvited,
	})
	require.NoError(t, err)
	assert.Equal(t, "invitation_invalid", loginError(t, b.open(t)))
	_, _, err = identity.CreateInvitation(t.Context(), d.shopDB, identity.NewInvitation{
		TenantID: d.shopID, MemberID: m.ID, AccountID: m.AccountID,
	}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, d.shopURL+"/orders", b.open(t))
	got, err := identity.GetMember(t.Context(), d.shopDB, d.shopID, m.ID)
	require.NoError(t, err)
	assert.Equal(t, identity.StatusActive, got.Status)

	// A workspace that needs a second factor takes the word of the accounts service for it.
	require.NoError(t, d.shop.Config.SetTenant(
		t.Context(), d.shopDB, d.shopID, config.AuthRequireMFA, json.RawMessage("true")))
	assert.Equal(t, "second_factor_needed", loginError(t, b.open(t)))
	_, err = d.accountsDB.Exec(
		t.Context(),
		`INSERT INTO meta_mfa_factors (user_id, secret, confirmed_at)
		VALUES ($1, '\x00', now())`,
		mai.AccountID,
	)
	require.NoError(t, err)
	assert.Equal(t, d.shopURL+"/orders", b.open(t))
}

func TestACodeIsGoodOnceForOneBrowserAndOneWorkspace(t *testing.T) {
	d := startDeployment(t, nil)
	d.account(t, "mai@shop.vn")
	d.member(t, "mai@shop.vn")
	b := d.browser(t)
	b.signIn(t, "mai@shop.vn")

	start := b.to(t, d.shopURL+"/auth/with/accounts/start")
	authorize := start.Header.Get("Location")
	callback := b.to(t, authorize).Header.Get("Location")
	require.True(
		t,
		strings.HasPrefix(callback, d.shopURL+"/auth/with/accounts/callback?code="),
		callback,
	)

	// Somebody else opens the link: refused, and spent.
	other := d.browser(t)
	assert.Equal(t, "sso_failed", loginError(t, other.follow(t, callback)))
	assert.Equal(t, "sso_failed", loginError(t, b.follow(t, callback)))

	// One that worked does not work again.
	callback = b.to(
		t,
		b.to(t, d.shopURL+"/auth/with/accounts/start").Header.Get("Location"),
	).Header.Get(
		"Location",
	)
	at := b.follow(t, callback)
	assert.Equal(t, d.shopURL+"/", at)
	assert.Equal(t, "sso_failed", loginError(t, b.follow(t, callback)))

	// The accounts service sends a code to a workspace's own callback only, and to nobody in the open.
	u, err := url.Parse(authorize)
	require.NoError(t, err)
	for _, to := range []string{
		"http://evil.test:" + d.port + "/auth/with/accounts/callback",
		"https://shop.test:" + d.port + "/auth/with/accounts/callback",
		"http://shop.test/auth/with/accounts/callback",
		d.shopURL + "/auth/with/accounts/callback?x=1",
		d.shopURL + "/elsewhere",
		"http://shop.test@evil.test:" + d.port + "/auth/with/accounts/callback",
	} {
		q := u.Query()
		q.Set("redirect_uri", to)
		assert.Equal(
			t,
			http.StatusBadRequest,
			b.to(t, d.accountsURL+"/oauth/authorize?"+q.Encode()).StatusCode,
			to,
		)
	}
	q := u.Query()
	q.Del("code_challenge")
	assert.Equal(
		t,
		http.StatusBadRequest,
		b.to(t, d.accountsURL+"/oauth/authorize?"+q.Encode()).StatusCode,
	)

	// Another client still gets JSON, not a page.
	assert.Equal(t, http.StatusUnauthorized,
		d.browser(t).to(t, d.accountsURL+"/oauth/authorize?client_id=x").StatusCode)
	doc := decodeJSON(t, b.to(t, d.accountsURL+"/.well-known/openid-configuration"))
	assert.Equal(t, d.accountsURL, doc["issuer"])
}

func TestTheTokenSaysWhoAndIsNoSession(t *testing.T) {
	d := startDeployment(t, nil)
	d.account(t, "mai@shop.vn")
	token, err := d.accounts.TokenSigner.MintIDToken(jwks.IDToken{
		Issuer:   d.accountsURL,
		ClientID: "workspaces",
		Subject:  uuid.NewString(),
		Email:    "mai@shop.vn",
	}, time.Minute)
	require.NoError(t, err)
	res := doRequest(t, "GET", "http://127.0.0.1:"+d.port+"/auth/me", token, nil)
	defer res.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
	_, err = (&jwks.TokenSigner{Kind: jwks.SignerStatic}).MintIDToken(jwks.IDToken{}, time.Minute)
	assert.Error(t, err)
}

func TestAnOfficeOpensItsWorkspaceFromOneAddress(t *testing.T) {
	d := startDeployment(t, startMockIdP(t))
	b := d.browser(t)
	for range 30 {
		res := b.to(t, d.shopURL+"/auth/with/accounts/start")
		require.Equal(t, http.StatusFound, res.StatusCode)
	}

	// Signing in with Google keeps the limit of the other ways to sign in, a burst of 20.
	last := 0
	for range 30 {
		last = b.to(t, d.accountsURL+"/auth/with/google/start").StatusCode
	}
	assert.Equal(t, http.StatusTooManyRequests, last)
}

func TestGoogleAtTheAccountsService(t *testing.T) {
	google := startMockIdP(t)
	d := startDeployment(t, google)
	start := d.accountsURL + "/auth/with/google/start?next=%2Fnew"

	// An address of gmail.com is Google's own: an account is made, and the second sign-in finds the same one.
	google.signIn("mai@gmail.com", "g-1")
	b := d.browser(t)
	assert.Equal(t, d.accountsURL+"/new", b.follow(t, start))
	google.signIn("mai.new@gmail.com", "g-1")
	assert.Equal(t, d.accountsURL+"/new", d.browser(t).follow(t, start))
	var accounts int
	require.NoError(
		t,
		d.accountsDB.QueryRow(t.Context(), `SELECT count(*) FROM meta_users`).Scan(&accounts),
	)
	assert.Equal(t, 1, accounts)

	// An account with that address is found, and keeps its password.
	lan := d.account(t, "lan@gmail.com")
	google.signIn("lan@gmail.com", "g-2")
	assert.Equal(t, d.accountsURL+"/new", d.browser(t).follow(t, start))
	d.browser(t).signIn(t, "lan@gmail.com")

	// Google does not run the mailbox of shop.vn: no account is opened or made with it, unless the person ties it.
	d.account(t, "an@shop.vn")
	google.signIn("an@shop.vn", "g-3")
	an := d.browser(t)
	assert.Equal(t, "email_not_proven", loginError(t, an.follow(t, start)))
	an.signIn(t, "an@shop.vn")
	assert.Equal(t, d.accountsURL+"/account", an.follow(t,
		d.accountsURL+"/auth/with/google/start?link=1&next=%2Faccount"))
	assert.Equal(t, d.accountsURL+"/new", d.browser(t).follow(t, start))
	google.signInUnverified("binh@gmail.com", "g-4")
	assert.Equal(t, "email_not_proven", loginError(t, d.browser(t).follow(t, start)))

	// A link needs somebody signed in, and the subject of one account goes to no other.
	assert.Equal(t, "unauthorized", loginError(t, d.browser(t).follow(t, start+"&link=1")))
	google.signIn("lan@gmail.com", "g-2")
	assert.Equal(t, "already_member", loginError(t, an.follow(t, start+"&link=1")))

	// Google does not stand in for the second factor.
	_, err := d.accountsDB.Exec(
		t.Context(),
		`INSERT INTO meta_mfa_factors (user_id, secret, confirmed_at)
		VALUES ($1, '\x00', now())`,
		lan.AccountID,
	)
	require.NoError(t, err)
	at, err := url.Parse(d.browser(t).follow(t, start))
	require.NoError(t, err)
	assert.Equal(t, "/login", at.Path)
	assert.Equal(t, "/new", at.Query().Get("next"))
	step, err := url.ParseQuery(at.Fragment)
	require.NoError(t, err)
	assert.NotEmpty(t, step.Get("mfa"))
}

func TestPathHere(t *testing.T) {
	assert.Equal(t, "/a?b=c", web.PathHere("/a?b=c"))
	for _, next := range []string{"", "a", "//evil.vn", `/\evil.vn`, "https://evil.vn", "/\t/evil.vn", "javascript:x"} {
		assert.Equal(t, "/", web.PathHere(next), next)
	}
}
