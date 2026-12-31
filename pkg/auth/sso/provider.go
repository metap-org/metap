package sso

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Provider is an OpenID Connect provider of the deployment, not of one tenant: the accounts service that all its
// workspaces share, or a public one such as Google. Its settings come from the environment (pkg/app).
type Provider struct {
	// Key names it in its routes (/auth/with/{key}/start) and in meta_user_providers.
	Key string
	// Issuer is the origin browsers reach it at, and what its tokens name as their issuer.
	Issuer                 string
	ClientID, ClientSecret string
	// Accounts says it is the accounts service (web.OwnClient at the other side). Its endpoints are metap's, so they are not
	// looked up, and it only signs in people who are members or invited already.
	Accounts bool
	// Internal is the origin this service reaches the accounts service at, "" for Issuer.
	Internal string
	// Creates lets a person who has no account here get one.
	Creates bool

	mu    sync.Mutex
	known *oidc.Provider
}

// AccountsKey and GoogleKey are the keys of the two providers pkg/app can set up.
const (
	AccountsKey = "accounts"
	GoogleKey   = "google"
)

// Person is who a provider says is signing in.
type Person struct {
	Subject, Email, Name string
	// Proven: the address is theirs now, on the word of whoever runs its mailbox. Only then may it find an account.
	Proven bool
	// SecondFactor: they have a second factor there, and used it.
	SecondFactor bool
	// SignedIn is when they signed in there, zero when the provider does not say.
	SignedIn time.Time
}

func providerHTTPClient() *http.Client {
	c := noRedirectHTTPClient()
	c.Timeout = 10 * time.Second
	return c
}

// connect looks the provider up once and keeps it; its keys are fetched again by go-oidc when one is new.
func (p *Provider) connect(ctx context.Context) (*oidc.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known != nil {
		return p.known, nil
	}
	ctx = oidc.ClientContext(ctx, providerHTTPClient())
	if p.Accounts {
		issuer := strings.TrimRight(p.Issuer, "/")
		internal := issuer
		if p.Internal != "" {
			internal = strings.TrimRight(p.Internal, "/")
		}
		p.known = (&oidc.ProviderConfig{
			IssuerURL:  issuer,
			AuthURL:    issuer + "/oauth/authorize",
			TokenURL:   internal + "/oauth/token",
			JWKSURL:    internal + "/.well-known/jwks.json",
			Algorithms: []string{oidc.EdDSA},
		}).NewProvider(ctx)
		return p.known, nil
	}
	found, err := oidc.NewProvider(ctx, p.Issuer)
	if err != nil {
		return nil, err
	}
	p.known = found
	return found, nil
}

func (p *Provider) client(known *oidc.Provider, returnTo string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		Endpoint:     known.Endpoint(),
		RedirectURL:  returnTo,
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
	}
}

// AuthorizeURL is where the browser goes to sign in, and what has to be kept until it comes back to returnTo. again asks
// the accounts service to have the person sign in although they have a session there.
func (p *Provider) AuthorizeURL(
	ctx context.Context,
	returnTo string,
	again bool,
) (url, state, nonce, verifier string, err error) {
	known, err := p.connect(ctx)
	if err != nil {
		return "", "", "", "", err
	}
	state, nonce, verifier = generateRandomToken(), generateRandomToken(), oauth2.GenerateVerifier()
	options := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)}
	switch {
	case p.Accounts && again:
		options = append(options, oauth2.SetAuthURLParam("prompt", "login"))
	case !p.Accounts:
		// Somebody with several accounts at the provider chooses one, and does not get the last one in silence.
		options = append(options, oauth2.SetAuthURLParam("prompt", "select_account"))
	}
	return p.client(known, returnTo).AuthCodeURL(state, options...), state, nonce, verifier, nil
}

// Verify exchanges the code that the browser came back with, and reads who it is for.
func (p *Provider) Verify(
	ctx context.Context,
	returnTo, code, nonce, verifier string,
) (*Person, error) {
	known, err := p.connect(ctx)
	if err != nil {
		return nil, err
	}
	ctx = oidc.ClientContext(ctx, providerHTTPClient())
	token, err := p.client(known, returnTo).Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, err
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return nil, errors.New("the answer has no id_token")
	}
	id, err := known.VerifierContext(ctx, &oidc.Config{ClientID: p.ClientID}).Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	if id.Nonce != nonce {
		return nil, errors.New("the nonce of the id_token is another one")
	}
	var claims struct {
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Name          string          `json:"name"`
		HostedDomain  string          `json:"hd"`
		Methods       []string        `json:"amr"`
		SignedIn      int64           `json:"auth_time"`
	}
	if err := id.Claims(&claims); err != nil {
		return nil, err
	}
	if id.Subject == "" || claims.Email == "" {
		return nil, errors.New("the id_token has no subject or no email")
	}
	who := &Person{Subject: id.Subject, Email: claims.Email, Name: claims.Name}
	if claims.SignedIn > 0 {
		who.SignedIn = time.Unix(claims.SignedIn, 0)
	}
	who.Proven = claimTrue(claims.EmailVerified) &&
		(p.Accounts || p.runsMailbox(claims.Email, claims.HostedDomain))
	for _, m := range claims.Methods {
		who.SecondFactor = who.SecondFactor || m == "mfa"
	}
	return who, nil
}

// runsMailbox: Google also has accounts with an address of another mail provider. It checked that address once, at any
// time in the past, and it can be somebody else's now. It only runs the mailboxes of gmail.com and of the domains of its
// customers ("hd"). Another provider's email_verified is not enough either.
func (p *Provider) runsMailbox(email, hosted string) bool {
	if p.Key != GoogleKey {
		return false
	}
	_, domain, _ := strings.Cut(strings.ToLower(email), "@")
	return domain == "gmail.com" || (hosted != "" && strings.EqualFold(domain, hosted))
}
