package ssoconfig

// The connections API (roadmap 133): each identity provider is its own connection, with its own
// domains. The settings API in service.go acts on the default connection of each protocol until v2.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/secrets"
)

func noConnection() error {
	return kernel.Err(
		http.StatusNotFound,
		errcode.NotFound,
		"There is no single sign-on connection with that id.",
	)
}

// connection is the connection id names, or the 404: also when the caller does not administer the
// connection's scope, so an admin of one scope cannot learn of another scope's connections.
func (s *Service) connection(
	ctx context.Context,
	caller kernel.Caller,
	id string,
) (*sso.Connection, error) {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return nil, noConnection()
	}
	c, err := s.repo.Connection(ctx, parsed)
	if err != nil {
		return nil, err
	}
	if c == nil || !access.AdminOfScope(caller.RC, c.ScopeType, c.ScopeID) {
		return nil, noConnection()
	}
	return c, nil
}

func (s *Service) connectionView(
	ctx context.Context,
	tenant uuid.UUID,
	c *sso.Connection,
) (*SsoConnection, error) {
	domains, err := s.repo.DomainsOf(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	hasSecret := false
	if c.Oidc != nil {
		_, secretErr := s.secrets.GetSecret(ctx, c.Oidc.ClientSecretRef)
		hasSecret = secretErr == nil
	}
	return connectionView(s.publicURL, tenant, c, hasSecret, domains), nil
}

func (s *Service) ListConnections(
	ctx context.Context,
	_ *kernel.Empty,
) (*ListSsoConnectionsResponse, error) {
	caller, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.repo.Connections(ctx)
	if err != nil {
		return nil, err
	}
	out := &ListSsoConnectionsResponse{Connections: make([]*SsoConnection, 0, len(all))}
	for i := range all {
		if !access.AdminOfScope(caller.RC, all[i].ScopeType, all[i].ScopeID) {
			continue
		}
		v, err := s.connectionView(ctx, caller.Tenant, &all[i])
		if err != nil {
			return nil, err
		}
		out.Connections = append(out.Connections, v)
	}
	return out, nil
}

func (s *Service) GetConnection(
	ctx context.Context,
	req *ConnectionIDRequest,
) (*SsoConnection, error) {
	caller, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.connection(ctx, caller, req.Id)
	if err != nil {
		return nil, err
	}
	return s.connectionView(ctx, caller.Tenant, c)
}

// CreateConnection adds an identity provider. It routes nobody until it owns a verified domain.
func (s *Service) CreateConnection(
	ctx context.Context,
	req *SaveSsoConnectionRequest,
) (*SsoConnection, error) {
	caller, err := s.gate.ScopeAdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	next, secret, err := s.prepareConnection(ctx, caller, req, nil)
	if err != nil {
		return nil, err
	}
	total, inScope, err := s.repo.CountConnections(ctx, next.ScopeType, next.ScopeID)
	if err != nil {
		return nil, err
	}
	if total >= sso.MaxConnections ||
		(next.ScopeType != "" && inScope >= sso.MaxConnectionsPerScope) {
		return nil, kernel.Err(
			http.StatusConflict,
			errcode.SSOConnectionLimit,
			"This workspace (or this scope) has the most single sign-on connections it may have.",
		)
	}
	next.ID = uuid.New()
	if next.Oidc != nil {
		next.Oidc.ClientSecretRef = secrets.TenantSecretRef(
			caller.Tenant,
			SecretKey+"."+next.ID.String(),
		)
		// A secret stored for a connection whose row then fails to save is unused, never wrong.
		if err := s.secrets.PutSecret(ctx, next.Oidc.ClientSecretRef, secret); err != nil {
			return nil, kernel.Err(http.StatusConflict, errcode.Forbidden, err.Error())
		}
	}
	err = s.journal.Change(
		ctx,
		caller,
		AuditEntity,
		next.ID,
		audit.ActionCreate,
		func(ctx context.Context) (map[string][2]any, error) {
			if err := s.repo.CreateConnection(ctx, next); err != nil {
				return nil, err
			}
			return map[string][2]any{
				"name":     {nil, next.Name},
				"protocol": {nil, next.Protocol},
				"enabled":  {nil, next.Enabled},
				"enforced": {nil, next.Enforced},
				"scope":    {nil, scopeLabel(next)},
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return s.connectionView(ctx, caller.Tenant, next)
}

// UpdateConnection replaces a connection's settings; its protocol and domains stay.
func (s *Service) UpdateConnection(
	ctx context.Context,
	id string,
	req *SaveSsoConnectionRequest,
) (*SsoConnection, error) {
	caller, err := s.gate.ScopeAdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	before, err := s.connection(ctx, caller, id)
	if err != nil {
		return nil, err
	}
	next, secret, err := s.prepareConnection(ctx, caller, req, before)
	if err != nil {
		return nil, err
	}
	next.ID = before.ID
	if next.Oidc != nil && next.Oidc.ClientSecretRef == "" {
		next.Oidc.ClientSecretRef = secrets.TenantSecretRef(
			caller.Tenant,
			SecretKey+"."+next.ID.String(),
		)
	}
	if next.Oidc != nil && req.Oidc.ClientSecret != "" {
		if err := s.secrets.PutSecret(ctx, next.Oidc.ClientSecretRef, secret); err != nil {
			return nil, kernel.Err(http.StatusConflict, errcode.Forbidden, err.Error())
		}
	}
	err = s.journal.Change(
		ctx,
		caller,
		AuditEntity,
		next.ID,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			err := s.repo.UpdateConnection(ctx, next)
			if errors.Is(err, sso.ErrNoConnection) {
				return nil, noConnection()
			}
			if err != nil {
				return nil, err
			}
			return changed(map[string][2]any{
				"name":     {before.Name, next.Name},
				"enabled":  {before.Enabled, next.Enabled},
				"enforced": {before.Enforced, next.Enforced},
				"settings": {"configured", "updated"},
			}), nil
		},
	)
	if err != nil {
		return nil, err
	}
	return s.connectionView(ctx, caller.Tenant, next)
}

// scopeLabel names a connection's scope in the audit trail ("" for the whole tenant).
func scopeLabel(c *sso.Connection) string {
	if c.ScopeType == "" {
		return ""
	}
	return c.ScopeType + ":" + c.ScopeID
}

// changed keeps the entries whose two sides differ.
func changed(diff map[string][2]any) map[string][2]any {
	for k, v := range diff {
		if v[0] == v[1] {
			delete(diff, k)
		}
	}
	return diff
}

// prepareConnection checks a save and builds the connection it stores (before nil: a new one),
// with the OIDC client secret to keep (the given one, else the stored one).
func (s *Service) prepareConnection(
	ctx context.Context,
	caller kernel.Caller,
	req *SaveSsoConnectionRequest,
	before *sso.Connection,
) (*sso.Connection, string, error) {
	if s.redirectURI() == "" {
		return nil, "", unavailable()
	}
	current := ""
	if before != nil {
		current = before.Protocol
	}
	protocol, err := checkConnectionProtocol(req, current)
	if err != nil {
		return nil, "", err
	}
	name, err := checkConnectionName(req.Name)
	if err != nil {
		return nil, "", err
	}
	scopeType, scopeID, err := checkConnectionScope(req, before)
	if err != nil {
		return nil, "", err
	}
	if before == nil && scopeType+scopeID != "" &&
		rolestore.ValidateScope(scopeType, scopeID) != nil {
		return nil, "", bad(
			"`scopeType` must match ^[a-z][a-z0-9_]*$ and `scopeId` be 1 to 200 characters; give both or neither.",
		)
	}
	if !access.AdminOfScope(caller.RC, scopeType, scopeID) {
		return nil, "", kernel.Err(
			http.StatusForbidden,
			errcode.Forbidden,
			"Only an admin of the workspace, or of that scope, can manage its connections.",
		)
	}
	// Only the owner turns enforcement on (the owner keeps password sign-in as the way back); any
	// admin may turn it off, as any admin may delete the connection.
	turnsOn := req.Enforced && (before == nil || !before.Enforced)
	in := accessInput{
		PostLoginRedirect: req.PostLoginRedirect,
		DefaultRole:       req.DefaultRole,
		RoleClaim:         req.RoleClaim,
		RoleMap:           req.RoleMap,
		Enabled:           req.Enabled,
		Enforced:          turnsOn,
	}
	if req.Enforced && !req.Enabled {
		return nil, "", bad("Single sign-on must be enabled to be enforced.")
	}
	a, err := s.checkAccess(ctx, caller, in)
	if err != nil {
		return nil, "", err
	}
	next := &sso.Connection{
		Name:      name,
		Protocol:  protocol,
		Enabled:   req.Enabled,
		Enforced:  req.Enforced,
		ScopeType: scopeType,
		ScopeID:   scopeID,
	}
	if protocol == sso.ProviderSAML {
		var prev *sso.SamlConfig
		if before != nil {
			prev = before.Saml
		}
		cfg, err := s.samlSettings(ctx, req.Saml, a, prev)
		if err != nil {
			return nil, "", err
		}
		next.Saml = cfg
		return next, "", nil
	}
	var prev *sso.OidcConfig
	if before != nil {
		prev = before.Oidc
	}
	cfg, secret, err := s.oidcSettings(ctx, req.Oidc, a, prev)
	if err != nil {
		return nil, "", err
	}
	next.Oidc = cfg
	return next, secret, nil
}

func (s *Service) oidcSettings(
	ctx context.Context,
	in *SaveSsoConnectionOidc,
	a *accessSettings,
	prev *sso.OidcConfig,
) (*sso.OidcConfig, string, error) {
	issuer := strings.TrimSpace(in.IssuerUrl)
	if err := checkIssuer(issuer); err != nil {
		return nil, "", err
	}
	clientID := strings.TrimSpace(in.ClientId)
	if clientID == "" || len(clientID) > 200 {
		return nil, "", bad("`oidc.clientId` is required.")
	}
	secret := in.ClientSecret
	ref := ""
	if prev != nil {
		ref = prev.ClientSecretRef
	}
	if secret == "" {
		if ref == "" {
			return nil, "", bad("`oidc.clientSecret` is required when the connection is created.")
		}
		existing, err := s.secrets.GetSecret(ctx, ref)
		if err != nil {
			return nil, "", bad("`oidc.clientSecret` is required: none is stored.")
		}
		secret = existing
	}
	scopes := in.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	cfg := &sso.OidcConfig{
		IssuerURL:         issuer,
		ClientID:          clientID,
		ClientSecretRef:   ref,
		RedirectURI:       s.redirectURI(),
		Scopes:            scopes,
		PostLoginRedirect: a.postLoginRedirect,
		DefaultRole:       a.defaultRole,
		RoleClaim:         a.roleClaim,
		RoleMap:           a.roleMap,
	}
	// Catch a wrong issuer now, not at someone's first sign-in.
	if err := s.provider.CheckOidc(ctx, cfg, secret); err != nil {
		return nil, "", bad(
			"The identity provider could not be reached or is not an OpenID Connect issuer.",
		)
	}
	return cfg, secret, nil
}

func (s *Service) samlSettings(
	ctx context.Context,
	in *SaveSsoConnectionSaml,
	a *accessSettings,
	prev *sso.SamlConfig,
) (*sso.SamlConfig, error) {
	format := strings.TrimSpace(in.NameIdFormat)
	if err := checkNameID(format, in.EmailAttribute); err != nil {
		return nil, err
	}
	cfg := &sso.SamlConfig{
		NameIDFormat:      format,
		EmailAttribute:    strings.TrimSpace(in.EmailAttribute),
		RoleAttribute:     a.roleClaim,
		RoleMap:           a.roleMap,
		DefaultRole:       a.defaultRole,
		PostLoginRedirect: a.postLoginRedirect,
	}
	if prev != nil {
		cfg.TenantURLs = prev.TenantURLs // the endpoints the provider is registered with stay
	}
	switch {
	case strings.TrimSpace(in.IdpMetadataXml) != "":
		if len(in.IdpMetadataXml) > 1<<20 {
			return nil, bad("The metadata is larger than 1 MB.")
		}
		if _, err := sso.ParseIdpMetadata([]byte(in.IdpMetadataXml)); err != nil {
			return nil, bad("`saml.idpMetadataXml` is not usable: " + err.Error() + ".")
		}
		cfg.IdpMetadataXML = in.IdpMetadataXml
	case strings.TrimSpace(in.IdpMetadataUrl) != "":
		url := strings.TrimSpace(in.IdpMetadataUrl)
		xml, err := s.provider.FetchSamlMetadata(ctx, url)
		if err != nil {
			return nil, bad(
				"The identity provider's metadata could not be used: " + err.Error() + ".",
			)
		}
		cfg.IdpMetadataXML, cfg.IdpMetadataURL = string(xml), url
	case prev != nil:
		cfg.IdpMetadataXML, cfg.IdpMetadataURL = prev.IdpMetadataXML, prev.IdpMetadataURL
	default:
		return nil, bad("Give the identity provider's metadata, as a URL or as XML.")
	}
	return cfg, nil
}

// DeleteConnection removes a connection and the subjects tied to it. Members stay, and sign in another
// way if the workspace allows one; the connection's domains stay proved.
func (s *Service) DeleteConnection(
	ctx context.Context,
	req *ConnectionIDRequest,
) (*kernel.Empty, error) {
	caller, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.connection(ctx, caller, req.Id)
	if err != nil {
		return nil, err
	}
	err = s.journal.Change(
		ctx,
		caller,
		AuditEntity,
		c.ID,
		audit.ActionDelete,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{"connection": {c.Name, nil}},
				s.repo.DeleteConnection(ctx, c.ID)
		},
	)
	if err != nil {
		return nil, err
	}
	if c.Oidc != nil && c.Oidc.ClientSecretRef != "" {
		_ = s.secrets.DeleteSecret(ctx, c.Oidc.ClientSecretRef)
	}
	return &kernel.Empty{}, nil
}

// maxDomainsPerConnection is how many domains one connection may own.
const maxDomainsPerConnection = 20

// AddConnectionDomain gives a domain to the connection. It routes sign-ins only once verified.
func (s *Service) AddConnectionDomain(
	ctx context.Context,
	id string,
	req *AddSsoDomainRequest,
) (*SsoConnection, error) {
	caller, err := s.gate.ScopeAdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.connection(ctx, caller, id)
	if err != nil {
		return nil, err
	}
	domain, err := checkDomain(req.Domain)
	if err != nil {
		return nil, err
	}
	owned := false
	for _, d := range c.Domains {
		owned = owned || d == domain
	}
	if !owned {
		if len(c.Domains) >= maxDomainsPerConnection {
			return nil, bad("A connection owns at most 20 domains.")
		}
		err = s.journal.Change(
			ctx,
			caller,
			AuditEntity,
			c.ID,
			audit.ActionUpdate,
			func(ctx context.Context) (map[string][2]any, error) {
				// A connection of a scope proves a released domain afresh: its admins
				// must not inherit a proof someone else made.
				err := s.repo.AddDomain(ctx, c.ID, domain, c.ScopeType == "")
				if errors.Is(err, sso.ErrDomainTaken) {
					return nil, kernel.Err(
						http.StatusConflict,
						errcode.SSODomainTaken,
						"Another connection of this workspace owns "+domain+": remove it there first.",
					)
				}
				return map[string][2]any{"domain": {nil, domain}}, err
			},
		)
		if err != nil {
			return nil, err
		}
	}
	return s.GetConnection(ctx, &ConnectionIDRequest{Id: c.ID.String()})
}

// RemoveConnectionDomain takes a domain from the connection: sign-ins from it no longer come here, and
// its enforcement ends. The proof stays, so adding it back needs none.
func (s *Service) RemoveConnectionDomain(
	ctx context.Context,
	req *ConnectionDomainRequest,
) (*kernel.Empty, error) {
	caller, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.connection(ctx, caller, req.Id)
	if err != nil {
		return nil, err
	}
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	err = s.journal.Change(
		ctx,
		caller,
		AuditEntity,
		c.ID,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			ok, err := s.repo.ReleaseDomain(ctx, c.ID, domain)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, noDomain()
			}
			return map[string][2]any{"domain": {domain, nil}}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return &kernel.Empty{}, nil
}

func noDomain() error {
	return kernel.Err(
		http.StatusNotFound,
		errcode.NotFound,
		"That domain is not one of this connection's.",
	)
}

// VerifyConnectionDomain looks for the domain's ownership record and, if it is there, marks it
// verified. A record not there yet answers 409 so the page can say "try again".
func (s *Service) VerifyConnectionDomain(
	ctx context.Context,
	req *ConnectionDomainRequest,
) (*SsoConnection, error) {
	caller, err := s.gate.ScopeAdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.connection(ctx, caller, req.Id)
	if err != nil {
		return nil, err
	}
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	domains, err := s.repo.DomainsOf(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	var found *sso.SSODomain
	for i := range domains {
		if domains[i].Domain == domain {
			found = &domains[i]
		}
	}
	if found == nil {
		return nil, noDomain()
	}
	if found.VerifiedAt == nil {
		if err := s.markVerified(ctx, caller, c.ID, *found); err != nil {
			return nil, err
		}
	}
	return s.connectionView(ctx, caller.Tenant, c)
}

// markVerified asks DNS (before the transaction opens), then records the proof and its audit entry as
// one change under record.
func (s *Service) markVerified(
	ctx context.Context,
	caller kernel.Caller,
	record uuid.UUID,
	d sso.SSODomain,
) error {
	notYet := kernel.Err(
		http.StatusConflict,
		errcode.DomainNotVerified,
		"The record "+d.VerifyHost()+" was not found with the expected value yet. DNS changes can take a while; try again shortly.",
	)
	if !s.repo.DomainPublished(ctx, d) {
		return notYet
	}
	return s.journal.Change(
		ctx,
		caller,
		AuditEntity,
		record,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			ok, err := s.repo.MarkDomainVerified(ctx, caller.Tenant, d.Domain, s.journal.Now())
			switch {
			case errors.Is(err, sso.ErrDomainClaimed):
				return nil, kernel.Err(
					http.StatusConflict,
					errcode.UniqueViolation,
					"Another workspace has already verified this domain.",
				)
			case err != nil:
				return nil, err
			case !ok:
				return nil, notYet
			}
			return map[string][2]any{"verifiedDomain": {nil, d.Domain}}, nil
		},
	)
}

// TestConnection asks the provider what saving would: the OIDC discovery document, or the SAML
// metadata. It signs nobody in and changes nothing.
func (s *Service) TestConnection(
	ctx context.Context,
	req *ConnectionIDRequest,
) (*SsoConnectionTest, error) {
	caller, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.connection(ctx, caller, req.Id)
	if err != nil {
		return nil, err
	}
	if c.Oidc != nil {
		secret, err := s.secrets.GetSecret(ctx, c.Oidc.ClientSecretRef)
		if err != nil {
			return &SsoConnectionTest{
				Problem: "No client secret is stored for this connection.",
			}, nil
		}
		if err := s.provider.CheckOidc(ctx, c.Oidc, secret); err != nil {
			return &SsoConnectionTest{
				Problem: "The identity provider could not be reached or is not an OpenID Connect issuer.",
			}, nil
		}
		return &SsoConnectionTest{Ok: true}, nil
	}
	xml := []byte(c.Saml.IdpMetadataXML)
	if c.Saml.IdpMetadataURL != "" {
		xml, err = s.provider.FetchSamlMetadata(ctx, c.Saml.IdpMetadataURL)
		if err != nil {
			return &SsoConnectionTest{
				Problem: "The identity provider's metadata could not be fetched: " + err.Error() + ".",
			}, nil
		}
	}
	if _, err := sso.ParseIdpMetadata(xml); err != nil {
		return &SsoConnectionTest{
			Problem: "The identity provider's metadata is not usable: " + err.Error() + ".",
		}, nil
	}
	return &SsoConnectionTest{Ok: true}, nil
}
