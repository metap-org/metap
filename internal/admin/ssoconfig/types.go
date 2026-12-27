package ssoconfig

// The names and tags are what the OpenAPI document shows, so they stay as they were when these
// lived in package admin.

type SetSsoConfigRequest struct {
	IssuerUrl string `json:"issuerUrl" required:"false"`
	ClientId  string `json:"clientId"  required:"false"`
	// Empty keeps the stored secret (required on first setup).
	ClientSecret string `json:"clientSecret" required:"false"`
	// Default: openid, email, profile.
	Scopes []string `json:"scopes" required:"false"`
	// Only these email domains may sign in; empty = any.
	EmailDomains []string `json:"emailDomains" required:"false"`
	// Role a person provisioned on first sign-in starts with; never admin.
	DefaultRole string `json:"defaultRole" required:"false"`
	Enabled     bool   `json:"enabled"     required:"false"`
	Enforced    bool   `json:"enforced"    required:"false"`
	// Where the browser lands after sign-in (absolute URL); default: the portal root.
	PostLoginRedirect string `json:"postLoginRedirect" required:"false"`
	// The id_token claim that carries groups or roles, and which tenant role each value means.
	// Only the roles named in roleMap follow the provider; never admin.
	RoleClaim string            `json:"roleClaim" required:"false"`
	RoleMap   map[string]string `json:"roleMap"   required:"false"`
}

type SsoConfig struct {
	Configured        bool     `json:"configured"        required:"false"`
	Enabled           bool     `json:"enabled"           required:"false"`
	IssuerUrl         string   `json:"issuerUrl"         required:"false"`
	ClientId          string   `json:"clientId"          required:"false"`
	HasClientSecret   bool     `json:"hasClientSecret"   required:"false"`
	Scopes            []string `json:"scopes"            required:"false"`
	EmailDomains      []string `json:"emailDomains"      required:"false"`
	DefaultRole       string   `json:"defaultRole"       required:"false"`
	Enforced          bool     `json:"enforced"          required:"false"`
	PostLoginRedirect string   `json:"postLoginRedirect" required:"false"`
	RoleClaim         string   `json:"roleClaim"         required:"false"`
	// Never null.
	RoleMap map[string]string `json:"roleMap" required:"false"`
	// Register this redirect URI at the identity provider.
	RedirectUri string `json:"redirectUri" required:"false"`
	// Every email domain named above and whether the workspace has proved it owns it. Only a
	// verified domain routes a sign-in here or lets an address match or create a member.
	Domains []*SsoDomain `json:"domains" required:"false"`
}

type SsoDomain struct {
	Domain string `json:"domain" required:"false"`
	// "pending" or "verified".
	Status string `json:"status" required:"false"`
	// Publish verifyValue as a TXT record at verifyHost, then ask for a check.
	VerifyHost  string `json:"verifyHost"  required:"false"`
	VerifyValue string `json:"verifyValue" required:"false"`
}

// SetSamlConfigRequest sets up SAML single sign-on. Give the provider's metadata as a URL (fetched
// now) or as XML; give neither to keep the metadata already stored.
type SetSamlConfigRequest struct {
	IdpMetadataUrl string `json:"idpMetadataUrl" required:"false"`
	IdpMetadataXml string `json:"idpMetadataXml" required:"false"`
	// The attribute that carries the address; empty uses the NameID when it is an address.
	EmailAttribute string `json:"emailAttribute" required:"false"`
	// "emailAddress" (default) or "persistent". With persistent the provider's opaque identifier is
	// the person's identity, so a changed or reused address does not move the account; the address
	// then has to come from an attribute.
	NameIdFormat string `json:"nameIdFormat" required:"false"`
	// The attribute that lists groups or roles, and which tenant role each value means. Never admin.
	RoleAttribute     string            `json:"roleAttribute"     required:"false"`
	RoleMap           map[string]string `json:"roleMap"           required:"false"`
	EmailDomains      []string          `json:"emailDomains"      required:"false"`
	DefaultRole       string            `json:"defaultRole"       required:"false"`
	Enabled           bool              `json:"enabled"           required:"false"`
	Enforced          bool              `json:"enforced"          required:"false"`
	PostLoginRedirect string            `json:"postLoginRedirect" required:"false"`
}

type SamlConfig struct {
	Configured     bool   `json:"configured"     required:"false"`
	Enabled        bool   `json:"enabled"        required:"false"`
	IdpMetadataUrl string `json:"idpMetadataUrl" required:"false"`
	IdpEntityId    string `json:"idpEntityId"    required:"false"`
	// The provider's sign-in endpoint taken from its metadata.
	IdpSsoUrl         string            `json:"idpSsoUrl"         required:"false"`
	EmailAttribute    string            `json:"emailAttribute"    required:"false"`
	NameIdFormat      string            `json:"nameIdFormat"      required:"false"`
	RoleAttribute     string            `json:"roleAttribute"     required:"false"`
	RoleMap           map[string]string `json:"roleMap"           required:"false"`
	EmailDomains      []string          `json:"emailDomains"      required:"false"`
	DefaultRole       string            `json:"defaultRole"       required:"false"`
	Enforced          bool              `json:"enforced"          required:"false"`
	PostLoginRedirect string            `json:"postLoginRedirect" required:"false"`
	// Register these at the identity provider.
	EntityId    string `json:"entityId"    required:"false"`
	AcsUrl      string `json:"acsUrl"      required:"false"`
	MetadataUrl string `json:"metadataUrl" required:"false"`
	// Each domain above and whether the workspace has proved it owns it.
	Domains []*SsoDomain `json:"domains" required:"false"`
}

type VerifySsoDomainRequest struct {
	Domain string `json:"domain" required:"false"`
}

// SsoConnection is one identity provider the workspace signs people in through (roadmap 133). Secrets
// are never shown.
type SsoConnection struct {
	Id   string `json:"id"   required:"false"`
	Name string `json:"name" required:"false"`
	// "oidc" or "saml".
	Protocol string `json:"protocol" required:"false"`
	Enabled  bool   `json:"enabled"  required:"false"`
	// Enforced: people whose address is in one of the connection's verified domains cannot sign in with a
	// password or a passkey (the workspace owner still can). Other addresses are not affected.
	Enforced bool `json:"enforced" required:"false"`
	// Both empty for a connection of the whole workspace.
	ScopeType string `json:"scopeType,omitempty" required:"false"`
	ScopeId   string `json:"scopeId,omitempty"   required:"false"`
	// Role a person provisioned on first sign-in starts with; never admin.
	DefaultRole       string `json:"defaultRole"       required:"false"`
	PostLoginRedirect string `json:"postLoginRedirect" required:"false"`
	// The id_token claim (OpenID Connect) or the attribute (SAML) that lists groups or roles, and which
	// role each value means. Never null.
	RoleClaim string            `json:"roleClaim" required:"false"`
	RoleMap   map[string]string `json:"roleMap"   required:"false"`
	// The domains the connection owns. Only a verified one routes a sign-in here, lets an address match
	// or create a member, or is enforced.
	Domains []*SsoDomain       `json:"domains"        required:"false"`
	Oidc    *SsoConnectionOidc `json:"oidc,omitempty" required:"false"`
	Saml    *SsoConnectionSaml `json:"saml,omitempty" required:"false"`
}

type SsoConnectionOidc struct {
	IssuerUrl       string   `json:"issuerUrl"       required:"false"`
	ClientId        string   `json:"clientId"        required:"false"`
	HasClientSecret bool     `json:"hasClientSecret" required:"false"`
	Scopes          []string `json:"scopes"          required:"false"`
	// Register this redirect URI at the identity provider (the same for every connection).
	RedirectUri string `json:"redirectUri" required:"false"`
}

type SsoConnectionSaml struct {
	IdpMetadataUrl string `json:"idpMetadataUrl" required:"false"`
	IdpEntityId    string `json:"idpEntityId"    required:"false"`
	IdpSsoUrl      string `json:"idpSsoUrl"      required:"false"`
	EmailAttribute string `json:"emailAttribute" required:"false"`
	NameIdFormat   string `json:"nameIdFormat"   required:"false"`
	// Register these at the identity provider.
	EntityId    string `json:"entityId"    required:"false"`
	AcsUrl      string `json:"acsUrl"      required:"false"`
	MetadataUrl string `json:"metadataUrl" required:"false"`
}

type ListSsoConnectionsResponse struct {
	Connections []*SsoConnection `json:"connections" required:"false"`
}

// SaveSsoConnectionRequest creates a connection (POST) or replaces its settings (PUT). Its domains are
// changed through their own operations.
type SaveSsoConnectionRequest struct {
	// Shown to administrators only (people are routed by their address, not by a list of names).
	Name string `json:"name" required:"false"`
	// "oidc" or "saml"; fixed once the connection exists (PUT may leave it empty).
	Protocol string `json:"protocol" required:"false"`
	// The scope whose admins run the connection and inside which the roles it hands out are held;
	// both empty for the whole workspace. Fixed once the connection exists (PUT may leave them empty).
	ScopeType         string            `json:"scopeType,omitempty" required:"false"`
	ScopeId           string            `json:"scopeId,omitempty"   required:"false"`
	Enabled           bool              `json:"enabled"             required:"false"`
	Enforced          bool              `json:"enforced"            required:"false"`
	DefaultRole       string            `json:"defaultRole"         required:"false"`
	PostLoginRedirect string            `json:"postLoginRedirect"   required:"false"`
	RoleClaim         string            `json:"roleClaim"           required:"false"`
	RoleMap           map[string]string `json:"roleMap"             required:"false"`
	// The protocol's settings: oidc for "oidc", saml for "saml".
	Oidc *SaveSsoConnectionOidc `json:"oidc,omitempty" required:"false"`
	Saml *SaveSsoConnectionSaml `json:"saml,omitempty" required:"false"`
}

type SaveSsoConnectionOidc struct {
	IssuerUrl string `json:"issuerUrl" required:"false"`
	ClientId  string `json:"clientId"  required:"false"`
	// Empty keeps the stored secret (required when the connection is created).
	ClientSecret string `json:"clientSecret" required:"false"`
	// Default: openid, email, profile.
	Scopes []string `json:"scopes" required:"false"`
}

// SaveSsoConnectionSaml takes the provider's metadata as a URL (fetched now) or as XML; neither keeps
// the metadata already stored.
type SaveSsoConnectionSaml struct {
	IdpMetadataUrl string `json:"idpMetadataUrl" required:"false"`
	IdpMetadataXml string `json:"idpMetadataXml" required:"false"`
	EmailAttribute string `json:"emailAttribute" required:"false"`
	// "emailAddress" (default) or "persistent" (then emailAttribute is required).
	NameIdFormat string `json:"nameIdFormat" required:"false"`
}

type AddSsoDomainRequest struct {
	Domain string `json:"domain" required:"false"`
}

// SsoConnectionTest is what asking the provider found: ok, or the problem in words. Nobody is signed
// in.
type SsoConnectionTest struct {
	Ok      bool   `json:"ok"      required:"false"`
	Problem string `json:"problem" required:"false"`
}

// ConnectionIDRequest names one connection.
type ConnectionIDRequest struct {
	Id string
}

// ConnectionDomainRequest names one domain of one connection.
type ConnectionDomainRequest struct {
	Id     string
	Domain string
}
