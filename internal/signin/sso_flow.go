package signin

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	saml2 "github.com/russellhaering/gosaml2"

	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// SSOProviderOIDC is the auth provider of members provisioned through OIDC.
const SSOProviderOIDC = sso.ProviderOIDC

// SSODiscovery says which sign-in route an email address should use.
type SSODiscovery struct {
	Available      bool
	TenantID       uuid.UUID
	Protocol       string
	ConnectionID   uuid.UUID
	ConnectionName string
	StartURL       string
}

// SSODiscover routes an address to the enabled connection that proved it owns the address's domain.
func (s *Service) SSODiscover(ctx context.Context, email string) (*SSODiscovery, error) {
	email = strings.TrimSpace(email)
	at := strings.LastIndex(email, "@")
	if at <= 0 || at == len(email)-1 {
		return nil, serviceErr(
			http.StatusBadRequest,
			errcode.ValidationFailed,
			"`email` must be an email address.",
			nil,
		)
	}
	if s.publicURL == "" {
		return &SSODiscovery{}, nil
	}
	conn, err := s.repo.ConnectionForDomain(ctx, email[at+1:])
	if err != nil || conn == nil {
		return &SSODiscovery{}, err
	}
	return &SSODiscovery{
		Available:      true,
		TenantID:       tenantctx.From(ctx),
		Protocol:       conn.Protocol,
		ConnectionID:   conn.ID,
		ConnectionName: conn.Name,
		StartURL:       "/auth/sso/" + conn.ID.String() + "/start",
	}, nil
}

// SSOConnection is the enabled connection with that id; a missing or disabled one is not set up.
func (s *Service) SSOConnection(ctx context.Context, id uuid.UUID) (*sso.Connection, error) {
	conn, err := s.repo.Connection(ctx, id)
	return usable(conn, err)
}

// DefaultSSOConnection is the connection the routes from before connections sign in through: the
// oldest tenant-wide one of protocol, when it is enabled.
func (s *Service) DefaultSSOConnection(
	ctx context.Context,
	protocol string,
) (*sso.Connection, error) {
	conn, err := s.repo.DefaultConnection(ctx, protocol)
	return usable(conn, err)
}

func usable(conn *sso.Connection, err error) (*sso.Connection, error) {
	if err != nil {
		return nil, err
	}
	if conn == nil || !conn.Enabled {
		return nil, errSSONotSetUp()
	}
	return conn, nil
}

func (s *Service) oidcRedirectURI() string {
	return strings.TrimRight(s.publicURL, "/") + "/auth/sso/callback"
}

// oidcSettings is the connection's OIDC settings with the client secret and this service's callback.
func (s *Service) oidcSettings(
	ctx context.Context,
	conn *sso.Connection,
) (*sso.OidcConfig, string, error) {
	if conn.Oidc == nil || s.publicURL == "" {
		return nil, "", errSSONotSetUp()
	}
	secret, err := s.repo.ClientSecret(ctx, conn.Oidc.ClientSecretRef)
	if err != nil {
		return nil, "", errSSOUnavailable()
	}
	cfg := *conn.Oidc
	cfg.RedirectURI = s.oidcRedirectURI()
	return &cfg, secret, nil
}

// SSOStart is where to send the browser to sign in at a connection's provider, and the state it
// carries: the HTTP layer binds it to the browser (a cookie) so the answer only counts from there.
type SSOStart struct {
	RedirectURL string
	State       string
	Protocol    string
}

// StartSSO begins a sign-in through the connection, whichever its protocol.
func (s *Service) StartSSO(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
) (*SSOStart, error) {
	if conn.Protocol == sso.ProviderSAML {
		return s.SAMLStart(ctx, tenant, conn)
	}
	return s.OIDCStart(ctx, conn)
}

// OIDCStart begins an OIDC sign-in: PKCE and nonce, kept in a single-use state row that names the
// connection, so the one callback URL serves every connection.
func (s *Service) OIDCStart(ctx context.Context, conn *sso.Connection) (*SSOStart, error) {
	cfg, secret, err := s.oidcSettings(ctx, conn)
	if err != nil {
		return nil, err
	}
	authURL, csrf, nonce, verifier, err := sso.OidcAuthorizeURL(ctx, cfg, secret)
	if err != nil {
		return nil, errSSOUnreachable()
	}
	if err := s.repo.CreateSSOState(ctx, conn.ID, csrf, nonce, verifier, s.now()); err != nil {
		return nil, err
	}
	return &SSOStart{
		RedirectURL: authURL,
		State:       csrf,
		Protocol:    sso.ProviderOIDC,
	}, nil
}

// SSOResult is a finished SSO sign-in: the session, and where the browser lands.
type SSOResult struct {
	Grant   *Grant
	Landing string
}

func (s *Service) landing(postLogin string) string {
	if SameOrigin(postLogin, s.publicURL) {
		return postLogin
	}
	return strings.TrimRight(s.publicURL, "/") + "/"
}

func errSSOOtherBrowser() error {
	return serviceErr(
		http.StatusBadRequest,
		errcode.SSOFailed,
		"This sign-in was started in another browser. Start again here.",
		nil,
	)
}

// OIDCCallbackRequest is what the provider sent the browser back with. SameBrowser says whether the
// request carries the binding the start set: a state is only valid from the browser that began it.
type OIDCCallbackRequest struct {
	Code, State string
	IdPError    bool
	SameBrowser bool
}

// OIDCCallback verifies the provider's answer and signs the person in.
func (s *Service) OIDCCallback(
	ctx context.Context,
	req OIDCCallbackRequest,
	c Client,
) (*SSOResult, error) {
	if req.IdPError {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.SSOFailed,
			"The identity provider refused the sign-in.",
			nil,
		)
	}
	st, err := s.repo.ConsumeSSOState(ctx, req.State, s.now())
	if err != nil {
		return nil, errSSOState()
	}
	tenant := tenantctx.From(ctx)
	// The state is spent either way; it only counts from the browser that started the sign-in.
	if !req.SameBrowser {
		return nil, errSSOOtherBrowser()
	}
	var conn *sso.Connection
	if st.Connection == uuid.Nil { // started before connections existed
		conn, err = s.DefaultSSOConnection(ctx, sso.ProviderOIDC)
	} else {
		conn, err = s.SSOConnection(ctx, st.Connection)
	}
	if err != nil {
		return nil, err
	}
	cfg, secret, err := s.oidcSettings(ctx, conn)
	if err != nil {
		return nil, err
	}
	who, err := sso.OidcVerifyCallback(ctx, cfg, secret, req.Code, st.Nonce, st.PKCEVerifier)
	if err != nil {
		slog.WarnContext(
			ctx,
			"sso callback verification failed",
			"tenant_id",
			tenant,
			"connection",
			conn.ID,
			"error",
			err,
		)
		return nil, errSSOUnverified()
	}
	g, err := s.FinishSSO(ctx, tenant, conn, who, c)
	if err != nil {
		return nil, err
	}
	return &SSOResult{
		Grant:   g,
		Landing: s.landing(conn.PostLoginRedirect()),
	}, nil
}

// samlProvider builds the service provider of a SAML connection.
func (s *Service) samlProvider(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
) (*saml2.SAMLServiceProvider, error) {
	if conn.Saml == nil || s.publicURL == "" {
		return nil, errSSONotSetUp()
	}
	sp, err := conn.Saml.ServiceProvider(conn.SamlURLs(s.publicURL, tenant))
	if err != nil {
		slog.ErrorContext(
			ctx,
			"saml: building the service provider",
			"connection",
			conn.ID,
			"error",
			err,
		)
		return nil, errSSOUnavailable()
	}
	return sp, nil
}

// SAMLMetadata is what an admin registers at the identity provider: the connection's entity ID and
// assertion consumer URL.
func (s *Service) SAMLMetadata(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
) ([]byte, error) {
	if _, err := s.samlProvider(ctx, tenant, conn); err != nil {
		return nil, err
	}
	return sso.ServiceProviderMetadata(conn.SamlURLs(s.publicURL, tenant), conn.Saml)
}

// SAMLStart begins a SAML sign-in: where to send the browser, and the relay state it is to be bound
// to. The relay state is our own single-use state row; the AuthnRequest's ID rides in it so the
// response can be bound to this sign-in (InResponseTo).
func (s *Service) SAMLStart(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
) (*SSOStart, error) {
	sp, err := s.samlProvider(ctx, tenant, conn)
	if err != nil {
		return nil, err
	}
	relay := sso.NewStateToken()
	target, requestID, err := sso.StartRedirect(sp, relay)
	if err != nil {
		slog.ErrorContext(
			ctx,
			"saml: building the sign-in request",
			"connection",
			conn.ID,
			"error",
			err,
		)
		return nil, errSSOUnreachable()
	}
	if err := s.repo.CreateSSOState(ctx, conn.ID, relay, requestID, "", s.now()); err != nil {
		return nil, err
	}
	return &SSOStart{
		RedirectURL: target.String(),
		State:       relay,
		Protocol:    sso.ProviderSAML,
	}, nil
}

// SAMLResponse is what the provider posted to a connection's assertion consumer URL. SameBrowser says
// whether the request carries the binding the start set.
type SAMLResponse struct {
	RelayState, Response string
	SameBrowser          bool
}

// SAMLACS checks the provider's signed response against the single-use request this sign-in made, with
// the connection's own certificates, and signs the person in.
func (s *Service) SAMLACS(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
	in SAMLResponse,
	c Client,
) (*SSOResult, error) {
	sp, err := s.samlProvider(ctx, tenant, conn)
	if err != nil {
		return nil, err
	}
	st, err := s.repo.ConsumeSSOState(ctx, in.RelayState, time.Now())
	if err != nil {
		return nil, errSSOState()
	}
	// The state is spent either way; it only counts from the browser that started the sign-in, and
	// at the connection it was started for.
	if !in.SameBrowser {
		return nil, errSSOOtherBrowser()
	}
	if st.Connection != uuid.Nil && st.Connection != conn.ID {
		return nil, errSSOState()
	}
	who, err := conn.Saml.VerifyResponse(sp, in.Response, st.Nonce)
	if err != nil {
		slog.WarnContext(
			ctx,
			"saml response verification failed",
			"connection",
			conn.ID,
			"error",
			err,
		)
		return nil, errSSOUnverified()
	}
	g, err := s.FinishSSO(ctx, tenant, conn, who, c)
	if err != nil {
		return nil, err
	}
	return &SSOResult{
		Grant:   g,
		Landing: s.landing(conn.PostLoginRedirect()),
	}, nil
}
