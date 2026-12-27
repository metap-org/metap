package sso

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ProviderOIDC is the protocol name of an OpenID Connect connection (ProviderSAML is the other one).
const ProviderOIDC = "oidc"

// Connection is one identity provider a database signs people in through (roadmap 133). An address is
// routed to the connection that owns its verified domain (meta_sso_domains.connection_id).
type Connection struct {
	ID       uuid.UUID
	Name     string
	Protocol string // ProviderOIDC or ProviderSAML
	Enabled  bool
	// Enforced turns password sign-in off (the owner keeps it as the way back in).
	Enforced bool
	// ScopeType and ScopeID are both empty for a connection of the whole tenant. Set, they name the
	// resource set the roles of people who sign in through it are limited to.
	ScopeType string
	ScopeID   string
	// The protocol's settings: Oidc for ProviderOIDC, Saml for ProviderSAML. Their EmailDomains and
	// Enforced are filled in from the connection when it is read, and are not stored in the settings.
	Oidc *OidcConfig
	Saml *SamlConfig
	// Domains are the domains the connection owns, verified or not, lower case, oldest first.
	Domains []string
}

// Mapping is the connection's group-to-role mapping.
func (c *Connection) Mapping() RoleMapping {
	if c.Saml != nil {
		return c.Saml.Mapping()
	}
	return c.Oidc.Mapping()
}

// DefaultRole is the role a person provisioned on first sign-in starts with ("" = none).
func (c *Connection) DefaultRole() string {
	if c.Saml != nil {
		return c.Saml.DefaultRole
	}
	return c.Oidc.DefaultRole
}

// PostLoginRedirect is where the browser lands after a sign-in through the connection.
func (c *Connection) PostLoginRedirect() string {
	if c.Saml != nil {
		return c.Saml.PostLoginRedirect
	}
	return c.Oidc.PostLoginRedirect
}

// EmailAllowed reports whether address may sign in through the connection: its domain is one of the
// connection's (everything is allowed when it owns none).
func (c *Connection) EmailAllowed(address string) bool {
	return emailInDomains(c.Domains, address)
}

// SamlURLs are the connection's SAML endpoints. A connection made from the settings saved before
// connections existed keeps the tenant's endpoints, which its provider is registered with.
func (c *Connection) SamlURLs(publicURL string, tenant uuid.UUID) SamlURLs {
	if c.Saml != nil && c.Saml.TenantURLs {
		return SamlURLsFor(publicURL, tenant)
	}
	base := strings.TrimRight(publicURL, "/") + "/auth/saml/c/" + c.ID.String()
	return SamlURLs{
		EntityID: base + "/metadata",
		Metadata: base + "/metadata",
		ACS:      base + "/acs",
	}
}

func (c *Connection) settings() (any, error) {
	switch c.Protocol {
	case ProviderOIDC:
		if c.Oidc == nil {
			return nil, errors.New("an OpenID Connect connection needs its settings")
		}
		cfg := *c.Oidc
		cfg.EmailDomains, cfg.Enforced = nil, false
		return cfg, nil
	case ProviderSAML:
		if c.Saml == nil {
			return nil, errors.New("a SAML connection needs its settings")
		}
		cfg := *c.Saml
		cfg.EmailDomains, cfg.Enforced = nil, false
		return cfg, nil
	}
	return nil, fmt.Errorf("unknown single sign-on protocol %q", c.Protocol)
}

// SaveConnection stores c: a new row when c.ID is uuid.Nil, else the row with that id. It returns the
// connection's id. Domains are not saved here (SyncDomains).
func SaveConnection(ctx context.Context, db DBTX, c *Connection) (uuid.UUID, error) {
	cfg, err := c.settings()
	if err != nil {
		return uuid.Nil, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return uuid.Nil, err
	}
	scopeType, scopeID := nullable(c.ScopeType), nullable(c.ScopeID)
	if c.ID == uuid.Nil {
		var id uuid.UUID
		err := db.QueryRow(ctx, `INSERT INTO meta_sso_connections
			(name, protocol, enabled, enforced, config, scope_type, scope_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			c.Name, c.Protocol, c.Enabled, c.Enforced, raw, scopeType, scopeID).Scan(&id)
		return id, err
	}
	tag, err := db.Exec(ctx, `UPDATE meta_sso_connections SET name = $2, enabled = $3,
		enforced = $4, config = $5, scope_type = $6, scope_id = $7, updated_at = now()
		WHERE id = $1 AND protocol = $8`,
		c.ID, c.Name, c.Enabled, c.Enforced, raw, scopeType, scopeID, c.Protocol)
	if err != nil {
		return uuid.Nil, err
	}
	if tag.RowsAffected() == 0 {
		return uuid.Nil, ErrNoConnection
	}
	return c.ID, nil
}

// CreateConnection inserts c under c.ID, which the caller chose (so what is stored elsewhere under the
// id, such as the OIDC client secret, can be named before the row exists).
func CreateConnection(ctx context.Context, db DBTX, c *Connection) error {
	if c.ID == uuid.Nil {
		return errors.New("a new connection needs its id")
	}
	cfg, err := c.settings()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = db.Exec(
		ctx,
		`INSERT INTO meta_sso_connections
		(id, name, protocol, enabled, enforced, config, scope_type, scope_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		c.ID,
		c.Name,
		c.Protocol,
		c.Enabled,
		c.Enforced,
		raw,
		nullable(c.ScopeType),
		nullable(c.ScopeID),
	)
	return err
}

// ErrNoConnection: no connection has that id (or it is of another protocol).
var ErrNoConnection = errors.New("no single sign-on connection with that id")

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

const connectionColumns = `c.id, c.name, c.protocol, c.enabled, c.enforced, c.config,
	coalesce(c.scope_type, ''), coalesce(c.scope_id, ''),
	coalesce((SELECT array_agg(d.domain ORDER BY d.created_at, d.domain)
		FROM meta_sso_domains d WHERE d.connection_id = c.id), '{}')`

func scanConnection(row pgx.Row) (*Connection, error) {
	var c Connection
	var raw []byte
	if err := row.Scan(&c.ID, &c.Name, &c.Protocol, &c.Enabled, &c.Enforced, &raw,
		&c.ScopeType, &c.ScopeID, &c.Domains); err != nil {
		return nil, err
	}
	switch c.Protocol {
	case ProviderOIDC:
		c.Oidc = &OidcConfig{}
		if err := json.Unmarshal(raw, c.Oidc); err != nil {
			return nil, err
		}
		c.Oidc.EmailDomains, c.Oidc.Enforced = c.Domains, c.Enforced
	case ProviderSAML:
		c.Saml = &SamlConfig{}
		if err := json.Unmarshal(raw, c.Saml); err != nil {
			return nil, err
		}
		c.Saml.EmailDomains, c.Saml.Enforced = c.Domains, c.Enforced
	}
	return &c, nil
}

func oneConnection(row pgx.Row) (*Connection, error) {
	c, err := scanConnection(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// ConnectionByID is the connection with that id, enabled or not, or (nil, nil).
func ConnectionByID(ctx context.Context, db DBTX, id uuid.UUID) (*Connection, error) {
	return oneConnection(db.QueryRow(ctx, `SELECT `+connectionColumns+`
		FROM meta_sso_connections c WHERE c.id = $1`, id))
}

// DefaultConnection is the oldest connection of the whole tenant for protocol, enabled or not, or
// (nil, nil): the one the settings API and routes from before connections read and write.
func DefaultConnection(ctx context.Context, db DBTX, protocol string) (*Connection, error) {
	return oneConnection(db.QueryRow(ctx, `SELECT `+connectionColumns+`
		FROM meta_sso_connections c WHERE c.protocol = $1 AND c.scope_type IS NULL
		ORDER BY c.created_at, c.id LIMIT 1`, protocol))
}

// ConnectionForDomain is the enabled connection that owns domain and has proved it, or (nil, nil).
// Naming a domain routes nobody: only a proved one does.
func ConnectionForDomain(ctx context.Context, db DBTX, domain string) (*Connection, error) {
	return oneConnection(db.QueryRow(ctx, `SELECT `+connectionColumns+`
		FROM meta_sso_connections c
		JOIN meta_sso_domains d ON d.connection_id = c.id
		WHERE d.domain = $1 AND d.verified_at IS NOT NULL AND c.enabled`,
		strings.ToLower(strings.TrimSpace(domain))))
}

// DomainOwner is the connection that has proved the domain of address, enabled or not, or (nil, nil).
func DomainOwner(ctx context.Context, db DBTX, address string) (*Connection, error) {
	return oneConnection(db.QueryRow(ctx, `SELECT `+connectionColumns+`
		FROM meta_sso_connections c
		JOIN meta_sso_domains d ON d.connection_id = c.id
		WHERE d.domain = $1 AND d.verified_at IS NOT NULL`,
		strings.ToLower(strings.TrimSpace(address[strings.LastIndex(address, "@")+1:]))))
}

// ListConnections is every connection, oldest first.
func ListConnections(ctx context.Context, db DBTX) ([]Connection, error) {
	rows, err := db.Query(ctx, `SELECT `+connectionColumns+`
		FROM meta_sso_connections c ORDER BY c.created_at, c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// DeleteConnection removes the connection and the subjects tied to it. Its domains stay proved, owned
// by nobody, so a connection that names them again needs no new proof.
func DeleteConnection(ctx context.Context, db DBTX, id uuid.UUID) error {
	_, err := db.Exec(ctx, `DELETE FROM meta_sso_connections WHERE id = $1`, id)
	return err
}

// MaxConnections is how many connections one database may hold (roadmap 133, Q5).
const MaxConnections = 50

// MaxConnectionsPerScope is how many connections one scope may hold, so the admins of one scope cannot
// use up the database's MaxConnections.
const MaxConnectionsPerScope = 3

// CountConnections is how many connections the database holds, enabled or not, and how many of them
// belong to the scope (scopeType "": none counted).
func CountConnections(
	ctx context.Context,
	db DBTX,
	scopeType, scopeID string,
) (total, inScope int, err error) {
	err = db.QueryRow(ctx, `SELECT count(*),
		count(*) FILTER (WHERE scope_type = $1 AND scope_id = $2)
		FROM meta_sso_connections`, scopeType, scopeID).Scan(&total, &inScope)
	return total, inScope, err
}

// SSOEnforcedFor reports whether address may not sign in with a password or a passkey: its domain is
// proved by an enabled connection that is enforced. Other addresses of the same workspace keep them.
func SSOEnforcedFor(ctx context.Context, db DBTX, address string) (bool, error) {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return false, nil
	}
	var on bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM meta_sso_connections c
		JOIN meta_sso_domains d ON d.connection_id = c.id
		WHERE d.domain = $1 AND d.verified_at IS NOT NULL AND c.enabled AND c.enforced)`,
		strings.ToLower(strings.TrimSpace(address[at+1:]))).Scan(&on)
	return on, err
}
