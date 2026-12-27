package ssoconfig

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/sso"
)

// PgSSOConfigRepository keeps the settings in meta_sso_connections and meta_sso_domains.
type PgSSOConfigRepository struct {
	dbs    kernel.Databases
	lookup sso.TXTLookup
}

// PgSSOConfigRepository is checked against the interface at compile time.
var _ SSOConfigRepository = (*PgSSOConfigRepository)(nil)

// NewPgSSOConfigRepository is the store over the shared database. lookup resolves the TXT record that proves a
// domain (nil: the system resolver).
func NewPgSSOConfigRepository(dbs kernel.Databases, lookup sso.TXTLookup) *PgSSOConfigRepository {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupTXT
	}
	return &PgSSOConfigRepository{
		dbs:    dbs,
		lookup: lookup,
	}
}

func (s *PgSSOConfigRepository) KnownRoles(
	ctx context.Context,
	tenant uuid.UUID,
) ([]string, error) {
	return s.dbs.KnownRoles(ctx, tenant)
}

func (s *PgSSOConfigRepository) db() kernel.IdentityDB { return s.dbs.DB() }

// The settings API from before connections reads and writes the oldest tenant-wide connection of each
// protocol (sso.DefaultConnection); the connections API replaces it in v2 (roadmap 133).

func (s *PgSSOConfigRepository) Oidc(
	ctx context.Context,
	_ uuid.UUID,
) (*sso.OidcConfig, bool, error) {
	c, err := sso.DefaultConnection(ctx, s.db(), sso.ProviderOIDC)
	if err != nil || c == nil {
		return nil, false, err
	}
	return c.Oidc, c.Enabled, nil
}

func (s *PgSSOConfigRepository) Saml(
	ctx context.Context,
	_ uuid.UUID,
) (*sso.SamlConfig, bool, error) {
	c, err := sso.DefaultConnection(ctx, s.db(), sso.ProviderSAML)
	if err != nil || c == nil {
		return nil, false, err
	}
	return c.Saml, c.Enabled, nil
}

func (s *PgSSOConfigRepository) ActiveOidc(
	ctx context.Context,
	t uuid.UUID,
) (*sso.OidcConfig, error) {
	cfg, on, err := s.Oidc(ctx, t)
	if !on {
		return nil, err
	}
	return cfg, err
}

func (s *PgSSOConfigRepository) ActiveSaml(
	ctx context.Context,
	t uuid.UUID,
) (*sso.SamlConfig, error) {
	cfg, on, err := s.Saml(ctx, t)
	if !on {
		return nil, err
	}
	return cfg, err
}

// save writes the protocol's default connection (made on first save) and the domains it owns.
func (s *PgSSOConfigRepository) save(
	ctx context.Context,
	next sso.Connection,
	domains []string,
) error {
	cur, err := sso.DefaultConnection(ctx, s.db(), next.Protocol)
	if err != nil {
		return err
	}
	if cur != nil {
		next.ID, next.Name = cur.ID, cur.Name
	}
	id, err := sso.SaveConnection(ctx, s.db(), &next)
	if err != nil {
		return err
	}
	return sso.SyncDomains(ctx, s.db(), id, domains)
}

func (s *PgSSOConfigRepository) SaveOidc(
	ctx context.Context,
	_ uuid.UUID,
	cfg *sso.OidcConfig,
	enabled bool,
	domains []string,
) error {
	return s.save(ctx, sso.Connection{
		Name:     "OpenID Connect",
		Protocol: sso.ProviderOIDC,
		Enabled:  enabled,
		Enforced: cfg.Enforced,
		Oidc:     cfg,
	}, domains)
}

func (s *PgSSOConfigRepository) SaveSaml(
	ctx context.Context,
	_ uuid.UUID,
	cfg *sso.SamlConfig,
	enabled bool,
	domains []string,
) error {
	keep := *cfg
	keep.TenantURLs = true // the endpoints this API shows (sso.SamlURLsFor)
	return s.save(ctx, sso.Connection{
		Name:     "SAML",
		Protocol: sso.ProviderSAML,
		Enabled:  enabled,
		Enforced: cfg.Enforced,
		Saml:     &keep,
	}, domains)
}

func (s *PgSSOConfigRepository) remove(ctx context.Context, protocol string) error {
	c, err := sso.DefaultConnection(ctx, s.db(), protocol)
	if err != nil || c == nil {
		return err
	}
	return sso.DeleteConnection(ctx, s.db(), c.ID)
}

func (s *PgSSOConfigRepository) DeleteOidc(ctx context.Context, _ uuid.UUID) error {
	return s.remove(ctx, sso.ProviderOIDC)
}

func (s *PgSSOConfigRepository) DeleteSaml(ctx context.Context, _ uuid.UUID) error {
	return s.remove(ctx, sso.ProviderSAML)
}

// Domains are the domains of the two default connections.
func (s *PgSSOConfigRepository) Domains(ctx context.Context, _ uuid.UUID) ([]sso.SSODomain, error) {
	var ids []uuid.UUID
	for _, protocol := range []string{sso.ProviderOIDC, sso.ProviderSAML} {
		c, err := sso.DefaultConnection(ctx, s.db(), protocol)
		if err != nil {
			return nil, err
		}
		if c != nil {
			ids = append(ids, c.ID)
		}
	}
	return sso.DomainsOf(ctx, s.db(), ids...)
}

func (s *PgSSOConfigRepository) DomainPublished(ctx context.Context, d sso.SSODomain) bool {
	return sso.DomainRecordPublished(ctx, s.lookup, d)
}

func (s *PgSSOConfigRepository) MarkDomainVerified(
	ctx context.Context,
	_ uuid.UUID,
	domain string,
	now time.Time,
) (bool, error) {
	return sso.MarkDomainVerified(ctx, s.db(), domain, now)
}

// NetProvider reaches the identity provider over the network.
type NetProvider struct{ Client *http.Client }

func (p NetProvider) CheckOidc(ctx context.Context, cfg *sso.OidcConfig, secret string) error {
	_, _, _, _, err := sso.OidcAuthorizeURL(ctx, cfg, secret)
	return err
}

func (p NetProvider) FetchSamlMetadata(ctx context.Context, url string) ([]byte, error) {
	return sso.FetchIdpMetadata(ctx, p.Client, url)
}
