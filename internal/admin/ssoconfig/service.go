// Package ssoconfig is a tenant connecting its identity provider over OpenID Connect or SAML (roadmap
// 115 M7) as an administrative slice: types.go, rules.go (what a configuration may hold, the wire
// forms), the repository interface with its Postgres adapter, and this file. The provider is reached only through
// Provider, so saving a configuration can be tried without a network. Changing a configuration
// creates durable access, so a support session cannot (kernel.Gate.AdminDurable).
package ssoconfig

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/secrets"
)

// SSOConfigRepository is a tenant's single sign-on settings on the shared database: the OIDC and SAML
// configuration, and the email domains they claim. Writes run on the transaction of the unit of work
// in ctx when there is one (kernel.IdentityDB), so a save and its audit entry are one transaction.
type SSOConfigRepository interface {
	// KnownRoles is the tenant's role catalog: what a default role or a role mapping may name.
	KnownRoles(ctx context.Context, tenant uuid.UUID) ([]string, error)
	// Oidc/Saml are what is saved with whether it is switched on (nil when nothing is saved): the
	// default connection of the protocol, which the settings API from before connections acts on.
	Oidc(ctx context.Context, tenant uuid.UUID) (*sso.OidcConfig, bool, error)
	Saml(ctx context.Context, tenant uuid.UUID) (*sso.SamlConfig, bool, error)

	SaveOidc(
		ctx context.Context,
		tenant uuid.UUID,
		cfg *sso.OidcConfig,
		enabled bool,
		domains []string,
	) error
	SaveSaml(
		ctx context.Context,
		tenant uuid.UUID,
		cfg *sso.SamlConfig,
		enabled bool,
		domains []string,
	) error
	DeleteOidc(ctx context.Context, tenant uuid.UUID) error
	DeleteSaml(ctx context.Context, tenant uuid.UUID) error

	Domains(ctx context.Context, tenant uuid.UUID) ([]sso.SSODomain, error)
	// DomainPublished looks up the ownership record (network only, so outside any transaction).
	DomainPublished(ctx context.Context, d sso.SSODomain) bool
	// MarkDomainVerified records the proof; false when the tenant's settings no longer name the domain.
	MarkDomainVerified(
		ctx context.Context,
		tenant uuid.UUID,
		domain string,
		now time.Time,
	) (bool, error)

	// The connections API (roadmap 133).

	Connections(ctx context.Context) ([]sso.Connection, error)
	// Connection is nil when there is none with that id.
	Connection(ctx context.Context, id uuid.UUID) (*sso.Connection, error)
	// CountConnections is how many connections there are, and how many of them the scope holds.
	CountConnections(ctx context.Context, scopeType, scopeID string) (total, inScope int, err error)
	// CreateConnection stores a new connection under c.ID; UpdateConnection replaces one's settings
	// (sso.ErrNoConnection when it is gone).
	CreateConnection(ctx context.Context, c *sso.Connection) error
	UpdateConnection(ctx context.Context, c *sso.Connection) error
	// DeleteConnection removes it with the subjects tied to it; its domains stay proved.
	DeleteConnection(ctx context.Context, id uuid.UUID) error
	DomainsOf(ctx context.Context, connection uuid.UUID) ([]sso.SSODomain, error)
	// AddDomain is sso.ErrDomainTaken when another connection owns the domain.
	// A released domain keeps its proof only with keepProof.
	AddDomain(ctx context.Context, connection uuid.UUID, domain string, keepProof bool) error
	// ReleaseDomain is false when the connection does not own the domain.
	ReleaseDomain(ctx context.Context, connection uuid.UUID, domain string) (bool, error)
}

// Secrets keeps the OIDC client secret (the deployment's secret store).
type Secrets interface {
	GetSecret(ctx context.Context, ref string) (string, error)
	PutSecret(ctx context.Context, ref, value string) error
	DeleteSecret(ctx context.Context, ref string) error
}

// Provider reaches the identity provider: what saving a configuration checks before it is trusted.
type Provider interface {
	// CheckOidc is nil when issuer is an OpenID Connect provider that answers.
	CheckOidc(ctx context.Context, cfg *sso.OidcConfig, secret string) error
	// FetchSamlMetadata is the provider's SAML metadata at url.
	FetchSamlMetadata(ctx context.Context, url string) ([]byte, error)
}

// OwnerOf is who owns the tenant (uuid.Nil: nobody yet). Requiring SSO is the owner's call alone.
type OwnerOf func(ctx context.Context, tenant uuid.UUID) (uuid.UUID, error)

type Service struct {
	repo      SSOConfigRepository
	secrets   Secrets
	provider  Provider
	ownerOf   OwnerOf
	gate      kernel.Gate
	journal   kernel.Journal
	publicURL string
}

// New is the service over store. publicURL is the address the identity provider sends people back to
// (empty: single sign-on is unavailable on this deployment).
func New(
	repo SSOConfigRepository,
	secrets Secrets,
	provider Provider,
	ownerOf OwnerOf,
	gate kernel.Gate, journal kernel.Journal,
	publicURL string,
) *Service {
	return &Service{
		repo:      repo,
		secrets:   secrets,
		provider:  provider,
		ownerOf:   ownerOf,
		gate:      gate,
		journal:   journal,
		publicURL: publicURL,
	}
}

func (s *Service) redirectURI() string { return callbackURL(s.publicURL) }

func (s *Service) view(ctx context.Context, tenant uuid.UUID) (*SsoConfig, error) {
	cfg, enabled, err := s.repo.Oidc(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return oidcView(s.redirectURI(), nil, false, false, nil), nil
	}
	_, secretErr := s.secrets.GetSecret(ctx, cfg.ClientSecretRef)
	domains, err := s.repo.Domains(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return oidcView(s.redirectURI(), cfg, enabled, secretErr == nil, domains), nil
}

func (s *Service) samlView(ctx context.Context, tenant uuid.UUID) (*SamlConfig, error) {
	cfg, enabled, err := s.repo.Saml(ctx, tenant)
	if err != nil {
		return nil, err
	}
	domains, err := s.repo.Domains(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return samlView(s.publicURL, tenant, cfg, enabled, domains), nil
}

func (s *Service) GetOidc(ctx context.Context, _ *kernel.Empty) (*SsoConfig, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, c.Tenant)
}

func (s *Service) GetSaml(ctx context.Context, _ *kernel.Empty) (*SamlConfig, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	return s.samlView(ctx, c.Tenant)
}

func unavailable() error {
	return kernel.Err(
		http.StatusServiceUnavailable,
		errcode.SSOFailed,
		"Single sign-on is not available: this deployment has no public URL.",
	)
}

// checkAccess is the shape checks, then what needs the tenant: the roles the settings name must exist,
// and only the owner may require single sign-on (the owner keeps password sign-in as the way back).
func (s *Service) checkAccess(
	ctx context.Context,
	c kernel.Caller,
	in accessInput,
) (*accessSettings, error) {
	a, err := checkAccess(in, s.publicURL)
	if err != nil {
		return nil, err
	}
	if a.defaultRole != "" || len(a.roleMap) > 0 {
		known, err := s.repo.KnownRoles(ctx, c.Tenant)
		if err != nil {
			return nil, err
		}
		if a.defaultRole != "" && kernel.UnknownRoles(known, []string{a.defaultRole}) != nil {
			return nil, bad("`defaultRole` must be a role of this tenant.")
		}
		for _, mapped := range a.roleMap {
			if kernel.UnknownRoles(known, []string{mapped}) != nil {
				return nil, bad("`roleMap` names a role this tenant does not have: " + mapped + ".")
			}
		}
	}
	if in.Enforced {
		owner, err := s.ownerOf(ctx, c.Tenant)
		if err != nil {
			return nil, err
		}
		if owner == uuid.Nil || c.Self != owner {
			return nil, kernel.Err(
				http.StatusForbidden,
				errcode.OwnerProtected,
				"Only the tenant owner can require single sign-on: the owner keeps password sign-in as the way back.",
			)
		}
	}
	return a, nil
}

func (s *Service) SetOidc(ctx context.Context, req *SetSsoConfigRequest) (*SsoConfig, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	if s.redirectURI() == "" {
		return nil, unavailable()
	}
	issuer := strings.TrimSpace(req.IssuerUrl)
	if err := checkIssuer(issuer); err != nil {
		return nil, err
	}
	clientID := strings.TrimSpace(req.ClientId)
	if clientID == "" || len(clientID) > 200 {
		return nil, bad("`clientId` is required.")
	}
	a, err := s.checkAccess(ctx, c, accessInput{
		EmailDomains:      req.EmailDomains,
		PostLoginRedirect: req.PostLoginRedirect,
		DefaultRole:       req.DefaultRole,
		RoleClaim:         req.RoleClaim,
		RoleMap:           req.RoleMap,
		Enabled:           req.Enabled,
		Enforced:          req.Enforced,
	})
	if err != nil {
		return nil, err
	}

	before, _, _ := s.repo.Oidc(ctx, c.Tenant)
	ref := secrets.TenantSecretRef(c.Tenant, SecretKey)
	if before != nil && before.ClientSecretRef != "" {
		ref = before.ClientSecretRef // a connection made through the connections API has its own
	}
	secret := req.ClientSecret
	if secret == "" {
		existing, err := s.secrets.GetSecret(ctx, ref)
		if err != nil {
			return nil, bad("`clientSecret` is required the first time.")
		}
		secret = existing
	}
	scopes := req.Scopes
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
		EmailDomains:      a.domains,
		DefaultRole:       a.defaultRole,
		Enforced:          req.Enforced,
		RoleClaim:         a.roleClaim,
		RoleMap:           a.roleMap,
	}
	// Catch a wrong issuer now, not at someone's first sign-in.
	if err := s.provider.CheckOidc(ctx, cfg, secret); err != nil {
		return nil, bad(
			"The identity provider could not be reached or is not an OpenID Connect issuer.",
		)
	}
	if req.ClientSecret != "" {
		if err := s.secrets.PutSecret(ctx, ref, req.ClientSecret); err != nil {
			return nil, kernel.Err(http.StatusConflict, errcode.Forbidden, err.Error())
		}
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			if err := s.repo.SaveOidc(ctx, c.Tenant, cfg, req.Enabled, a.domains); err != nil {
				return nil, err
			}
			diff := map[string][2]any{
				"issuerUrl": {nil, issuer},
				"enabled":   {nil, req.Enabled},
				"enforced":  {nil, req.Enforced},
			}
			if before != nil {
				diff = map[string][2]any{
					"issuerUrl": {before.IssuerURL, issuer},
					"enforced":  {before.Enforced, req.Enforced},
				}
			}
			return diff, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, c.Tenant)
}

func (s *Service) DeleteOidc(ctx context.Context, _ *kernel.Empty) (*kernel.Empty, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	ref := secrets.TenantSecretRef(c.Tenant, SecretKey)
	if before, _, _ := s.repo.Oidc(ctx, c.Tenant); before != nil && before.ClientSecretRef != "" {
		ref = before.ClientSecretRef
	}
	// Removing an enforced configuration is how the owner (or an admin) restores password sign-in.
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionDelete,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{"sso": {"configured", nil}}, s.repo.DeleteOidc(ctx, c.Tenant)
		},
	)
	if err != nil {
		return nil, err
	}
	_ = s.secrets.DeleteSecret(ctx, ref)
	return &kernel.Empty{}, nil
}

// VerifyDomain looks for the ownership record and, if it is there, marks the domain verified. A record
// that is not there yet answers 409 so the page can say "not found yet, try again".
func (s *Service) VerifyDomain(
	ctx context.Context,
	req *VerifySsoDomainRequest,
) (*SsoConfig, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	domains, err := s.repo.Domains(ctx, c.Tenant)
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
		return nil, kernel.Err(
			http.StatusNotFound,
			errcode.NotFound,
			"That domain is not in this workspace's single sign-on settings.",
		)
	}
	// A domain already proved stays proved: nothing changes and nothing is recorded.
	if found.VerifiedAt == nil {
		if err := s.markVerified(ctx, c, c.Tenant, *found); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, c.Tenant)
}

func (s *Service) SetSaml(ctx context.Context, req *SetSamlConfigRequest) (*SamlConfig, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	if s.redirectURI() == "" {
		return nil, unavailable()
	}
	a, err := s.checkAccess(ctx, c, accessInput{
		EmailDomains:      req.EmailDomains,
		PostLoginRedirect: req.PostLoginRedirect,
		DefaultRole:       req.DefaultRole,
		RoleClaim:         req.RoleAttribute,
		RoleMap:           req.RoleMap,
		Enabled:           req.Enabled,
		Enforced:          req.Enforced,
	})
	if err != nil {
		return nil, err
	}

	before, _, _ := s.repo.Saml(ctx, c.Tenant)
	format := strings.TrimSpace(req.NameIdFormat)
	if err := checkNameID(format, req.EmailAttribute); err != nil {
		return nil, err
	}
	cfg := &sso.SamlConfig{
		NameIDFormat:      format,
		EmailAttribute:    strings.TrimSpace(req.EmailAttribute),
		RoleAttribute:     a.roleClaim,
		RoleMap:           a.roleMap,
		EmailDomains:      a.domains,
		DefaultRole:       a.defaultRole,
		Enforced:          req.Enforced,
		PostLoginRedirect: a.postLoginRedirect,
	}
	switch {
	case strings.TrimSpace(req.IdpMetadataXml) != "":
		if len(req.IdpMetadataXml) > 1<<20 {
			return nil, bad("The metadata is larger than 1 MB.")
		}
		if _, err := sso.ParseIdpMetadata([]byte(req.IdpMetadataXml)); err != nil {
			return nil, bad("`idpMetadataXml` is not usable: " + err.Error() + ".")
		}
		cfg.IdpMetadataXML = req.IdpMetadataXml
	case strings.TrimSpace(req.IdpMetadataUrl) != "":
		url := strings.TrimSpace(req.IdpMetadataUrl)
		xml, err := s.provider.FetchSamlMetadata(ctx, url)
		if err != nil {
			return nil, bad(
				"The identity provider's metadata could not be used: " + err.Error() + ".",
			)
		}
		cfg.IdpMetadataXML, cfg.IdpMetadataURL = string(xml), url
	case before != nil:
		cfg.IdpMetadataXML, cfg.IdpMetadataURL = before.IdpMetadataXML, before.IdpMetadataURL
	default:
		return nil, bad("Give the identity provider's metadata, as a URL or as XML.")
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			if err := s.repo.SaveSaml(ctx, c.Tenant, cfg, req.Enabled, a.domains); err != nil {
				return nil, err
			}
			diff := map[string][2]any{
				"saml":     {nil, "configured"},
				"enabled":  {nil, req.Enabled},
				"enforced": {nil, req.Enforced},
			}
			if before != nil {
				diff = map[string][2]any{
					"saml":     {"configured", "updated"},
					"enforced": {before.Enforced, req.Enforced},
				}
			}
			return diff, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return s.samlView(ctx, c.Tenant)
}

func (s *Service) DeleteSaml(ctx context.Context, _ *kernel.Empty) (*kernel.Empty, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	// Removing an enforced configuration is how the owner (or an admin) restores password sign-in.
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionDelete,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{"saml": {"configured", nil}}, s.repo.DeleteSaml(ctx, c.Tenant)
		},
	)
	if err != nil {
		return nil, err
	}
	return &kernel.Empty{}, nil
}
