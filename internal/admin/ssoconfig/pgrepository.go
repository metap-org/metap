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

func (s *PgSSOConfigRepository) Connections(ctx context.Context) ([]sso.Connection, error) {
	return sso.ListConnections(ctx, s.db())
}

func (s *PgSSOConfigRepository) Connection(
	ctx context.Context,
	id uuid.UUID,
) (*sso.Connection, error) {
	return sso.ConnectionByID(ctx, s.db(), id)
}

func (s *PgSSOConfigRepository) CountConnections(
	ctx context.Context,
	scopeType, scopeID string,
) (int, int, error) {
	return sso.CountConnections(ctx, s.db(), scopeType, scopeID)
}

func (s *PgSSOConfigRepository) CreateConnection(ctx context.Context, c *sso.Connection) error {
	return sso.CreateConnection(ctx, s.db(), c)
}

func (s *PgSSOConfigRepository) UpdateConnection(ctx context.Context, c *sso.Connection) error {
	_, err := sso.SaveConnection(ctx, s.db(), c)
	return err
}

func (s *PgSSOConfigRepository) DeleteConnection(ctx context.Context, id uuid.UUID) error {
	return sso.DeleteConnection(ctx, s.db(), id)
}

func (s *PgSSOConfigRepository) DomainsOf(
	ctx context.Context,
	connection uuid.UUID,
) ([]sso.SSODomain, error) {
	return sso.DomainsOf(ctx, s.db(), connection)
}

func (s *PgSSOConfigRepository) AddDomain(
	ctx context.Context,
	connection uuid.UUID,
	domain string,
	keepProof bool,
) error {
	return sso.AddDomain(ctx, s.db(), connection, domain, keepProof)
}

func (s *PgSSOConfigRepository) ReleaseDomain(
	ctx context.Context,
	connection uuid.UUID,
	domain string,
) (bool, error) {
	return sso.ReleaseDomain(ctx, s.db(), connection, domain)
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
