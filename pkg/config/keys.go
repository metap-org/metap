package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/ascii"
)

// Level is who may write a key — and, for LevelOperator, that nobody may. See Registry's doc
// comment: a key's tier is a property of the key, declared here in Go, never of the caller.
type Level int

const (
	// LevelOperator is deployment-level, env-var only — no API writes it. Keys at this level are
	// still listed in Registry so the write surface can reject them by name. One with an Env name is
	// read from that environment variable at start (the process-wide tier, see SnapshotFromEnv).
	LevelOperator Level = iota
	// LevelTenant is per-tenant, written by that tenant's own admin. A database holds one tenant, so
	// its value is stored in that database; the default is the one declared here.
	LevelTenant
)

// KeyDef is one declared key: its tier, its default, and how to validate a proposed value.
//
// For a Secret key the two value-shaped fields describe different things: Default is the stored
// marker ({}, meaning no credential), while Validate checks the plaintext a caller sends before
// it goes to a secret store.
type KeyDef struct {
	Key   string
	Level Level
	// Env, for an Operator key, is the environment variable that sets it (validated by Validate at
	// start; unset means Default). A key with no Env is read elsewhere by its own name.
	Env      string
	Default  func() json.RawMessage
	Validate func(json.RawMessage) error
	// Public: whether the unauthenticated public-config surface may return this key.
	Public bool
	// Secret: whether this key's value is a credential, stored in a secret store rather than in
	// tenant_configs. A Secret key can never also be Public.
	Secret bool
}

func jsonNumber(v json.RawMessage) (float64, bool) {
	var n float64
	if err := json.Unmarshal(v, &n); err != nil {
		return 0, false
	}
	return n, true
}

func jsonString(v json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", false
	}
	return s, true
}

func boolValue(v json.RawMessage) error {
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		return fmt.Errorf("must be true or false")
	}
	return nil
}

// uuidListValue accepts a JSON array of at most 100 UUID strings.
func uuidListValue(v json.RawMessage) error {
	var list []string
	if err := json.Unmarshal(v, &list); err != nil {
		return fmt.Errorf("must be a list of UUIDs")
	}
	if len(list) > 100 {
		return fmt.Errorf("at most 100 entries")
	}
	for _, s := range list {
		if _, err := uuid.Parse(s); err != nil {
			return fmt.Errorf("%q is not a UUID", s)
		}
	}
	return nil
}

func num(n float64) json.RawMessage {
	b, _ := json.Marshal(n)
	return b
}

func str(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func emptyObjectMarker() json.RawMessage {
	return json.RawMessage(`{}`)
}

// positiveIntIn rejects anything that is not a positive integer within [min, max].
func positiveIntIn(minimum, maximum float64) func(json.RawMessage) error {
	return func(v json.RawMessage) error {
		n, ok := jsonNumber(v)
		if !ok {
			return fmt.Errorf("must be a positive integer")
		}
		if n != float64(int64(n)) || n < minimum || n > maximum {
			return fmt.Errorf("must be between %v and %v, got %v", minimum, maximum, n)
		}
		return nil
	}
}

// hexColor rejects anything that is not a #rgb/#rrggbb hex color — this value is served
// unauthenticated and lands in a CSS custom property in the browser, so accepting arbitrary
// strings would hand anyone who can write a tenant's config a CSS injection.
func hexColor(v json.RawMessage) error {
	s, ok := jsonString(v)
	if !ok {
		return fmt.Errorf("must be a string")
	}
	hex, ok := cutPrefix(s, "#")
	if !ok {
		return fmt.Errorf("must start with '#'")
	}
	if len(hex) != 3 && len(hex) != 6 {
		return fmt.Errorf("must be #rgb or #rrggbb, got %d hex digits", len(hex))
	}
	for _, c := range hex {
		if !ascii.IsHexDigit(c) {
			return fmt.Errorf("must contain hex digits only")
		}
	}
	return nil
}

func cutPrefix(s, prefix string) (string, bool) {
	if strings.HasPrefix(s, prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// logoURL accepts an absolute https:// URL or a site-relative path, and nothing else.
func logoURL(v json.RawMessage) error {
	s, ok := jsonString(v)
	if !ok {
		return fmt.Errorf("must be a string")
	}
	if len(s) > 2048 {
		return fmt.Errorf("must be at most 2048 characters")
	}
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return nil
	}
	if strings.HasPrefix(s, "https://") && len(s) > len("https://") {
		return nil
	}
	return fmt.Errorf("must be an https:// URL or a site-relative path starting with '/'")
}

// headerCredential validates a credential that will be sent verbatim as an HTTP header value.
// The CR/LF rejection is header-injection prevention, not tidiness.
func headerCredential(v json.RawMessage) error {
	s, ok := jsonString(v)
	if !ok {
		return fmt.Errorf("must be a string")
	}
	if s == "" {
		return fmt.Errorf("must not be empty — clear the key instead to remove the credential")
	}
	if len(s) > 4096 {
		return fmt.Errorf("must be at most 4096 characters")
	}
	for _, c := range s {
		if c == '\t' {
			continue
		}
		if c < ' ' || c > '~' {
			return fmt.Errorf(
				"must contain only printable ASCII (no newlines, no control characters)",
			)
		}
	}
	return nil
}

// displayText is plain single-line text, bounded. Control characters are rejected rather than
// stripped — a silently-altered value is harder to debug than a refused one.
func displayText(maxLen int) func(json.RawMessage) error {
	return func(v json.RawMessage) error {
		s, ok := jsonString(v)
		if !ok {
			return fmt.Errorf("must be a string")
		}
		if len([]rune(s)) > maxLen {
			return fmt.Errorf("must be at most %d characters", maxLen)
		}
		for _, c := range s {
			if unicode.IsControl(c) {
				return fmt.Errorf("must not contain control characters")
			}
		}
		return nil
	}
}

func operatorOnly(json.RawMessage) error {
	return fmt.Errorf("operator-only key")
}

const (
	HTTPRateLimitPerMs             = "http.rateLimitPerMillisecond"
	HTTPRateLimitBurst             = "http.rateLimitBurst"
	HTTPTenantRequestsPerSecond    = "http.tenantRequestsPerSecond"
	HTTPRequestsAtOnce             = "http.requestsAtOnce"
	HTTPAuthRateLimitPerMs         = "http.authRateLimitPerMillisecond"
	HTTPAuthRateLimitBurst         = "http.authRateLimitBurst"
	AuthSessionTTLSeconds          = "auth.sessionTtlSeconds"
	AuthSessionAbsoluteMaxSeconds  = "auth.sessionAbsoluteMaxSeconds"
	AuthPasswordMinLength          = "auth.passwordMinLength"
	AuthRequireMFA                 = "auth.requireMfa"
	AuthWebAuthnEnabled            = "auth.webauthnEnabled"
	AuthPasskeyLoginEnabled        = "auth.passkeyLoginEnabled"
	AuthWebAuthnAllowSyncedKeys    = "auth.webauthnAllowSyncedKeys"
	AuthWebAuthnAllowedAAGUIDs     = "auth.webauthnAllowedAaguids"
	AuthAPIKeyMaxLifetimeDays      = "auth.apiKeyMaxLifetimeDays"
	AuthMaxConcurrentSessions      = "auth.maxConcurrentSessions"
	CronWebhookAuthorization       = "cron.webhookAuthorization"
	ThemePrimaryColor              = "theme.primaryColor"
	ThemeLogoURL                   = "theme.logoUrl"
	ThemeDisplayName               = "theme.displayName"
	CronWebhookAllowPrivateTargets = "cron.webhookAllowPrivateTargets"
	CronWebhookAllowedHosts        = "cron.webhookAllowedHosts"
	CORSOrigins                    = "http.corsOrigins"
)

// Registry is every key the platform knows. Adding one here is the only way to make it settable.
var Registry = []KeyDef{
	// --- Process-wide, set by the operator through the environment (formerly platform-admin writable) ---
	{
		Key:      HTTPRateLimitPerMs,
		Level:    LevelOperator,
		Env:      "RATE_LIMIT_PER_MS",
		Default:  func() json.RawMessage { return num(200) },
		Validate: positiveIntIn(1, 60_000),
	},
	{
		Key:      HTTPRateLimitBurst,
		Level:    LevelOperator,
		Env:      "RATE_LIMIT_BURST",
		Default:  func() json.RawMessage { return num(300) },
		Validate: positiveIntIn(1, 100_000),
	},
	// Signed-in requests of a whole tenant to one process, so that one tenant cannot take it from the others.
	// 0 is no limit. The registry can give a tenant another one (tenancy.LimitRequestsPerSecond).
	{
		Key:      HTTPTenantRequestsPerSecond,
		Level:    LevelOperator,
		Env:      "TENANT_REQUESTS_PER_SECOND",
		Default:  func() json.RawMessage { return num(0) },
		Validate: positiveIntIn(0, 100_000),
	},
	// Requests that one process works on at the same time. More get a 503 at once. 0 is no limit.
	{
		Key:      HTTPRequestsAtOnce,
		Level:    LevelOperator,
		Env:      "REQUESTS_AT_ONCE",
		Default:  func() json.RawMessage { return num(0) },
		Validate: positiveIntIn(0, 100_000),
	},
	// The stricter per-IP bucket for the public routes a guesser would hammer (login, MFA code,
	// signup, invitation, password reset): one token every 3s, burst 20, shared by all of them.
	{
		Key:      HTTPAuthRateLimitPerMs,
		Level:    LevelOperator,
		Env:      "AUTH_RATE_LIMIT_PER_MS",
		Default:  func() json.RawMessage { return num(3000) },
		Validate: positiveIntIn(1, 3_600_000),
	},
	{
		Key:      HTTPAuthRateLimitBurst,
		Level:    LevelOperator,
		Env:      "AUTH_RATE_LIMIT_BURST",
		Default:  func() json.RawMessage { return num(20) },
		Validate: positiveIntIn(1, 10_000),
	},
	// --- Tenant: written by the tenant's own admin ---
	{
		Key:      AuthSessionTTLSeconds,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return num(3600) },
		Validate: positiveIntIn(60, 2_592_000),
	},
	// The shortest password a member of the tenant may choose (roadmap 113 P2). A person in several
	// tenants must satisfy the strictest of them: their password is one, shared by every tenant.
	{
		Key:      AuthPasswordMinLength,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return num(8) },
		Validate: positiveIntIn(8, 128),
	},
	// Every member signing in to this tenant must pass a second factor (roadmap 115 M3); one who has
	// none is made to set it up first.
	{
		Key:      AuthRequireMFA,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return json.RawMessage("false") },
		Validate: boolValue,
	},
	// Members of this tenant may register and sign in with security keys and passkeys (roadmap 130). Off
	// stops new keys and hides the key step at sign-in; keys already registered stay, and recovery codes
	// still work.
	{
		Key:      AuthWebAuthnEnabled,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return json.RawMessage("true") },
		Validate: boolValue,
	},
	// Members of this tenant may sign in with a passkey, without a password (roadmap 131). Off refuses
	// that sign-in into this tenant; the keys stay and still work as a second factor
	// (auth.webauthnEnabled off turns both off).
	{
		Key:      AuthPasskeyLoginEnabled,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return json.RawMessage("true") },
		Validate: boolValue,
	},
	// Whether a member may register a key that is synced to a cloud account (a passkey in a phone or a
	// password manager). Off allows only device-bound keys, which cannot be copied off the device. It
	// is checked when a key is registered; keys already registered are not removed.
	{
		Key:      AuthWebAuthnAllowSyncedKeys,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return json.RawMessage("true") },
		Validate: boolValue,
	},
	// The authenticator models (AAGUIDs, as UUIDs) a member may register. Empty allows any. Checked when
	// a key is registered, like auth.webauthnAllowSyncedKeys.
	{
		Key:      AuthWebAuthnAllowedAAGUIDs,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return json.RawMessage("[]") },
		Validate: uuidListValue,
	},
	// The longest an API key of this tenant may live (roadmap 115 M11). 0 = no tenant cap (the
	// platform's own 3650-day limit still applies); with a cap set, a key must carry an expiry and
	// it may not exceed the cap.
	{
		Key:      AuthAPIKeyMaxLifetimeDays,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return num(0) },
		Validate: positiveIntIn(0, 3650),
	},
	{
		Key:      AuthMaxConcurrentSessions,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return num(0) },
		Validate: positiveIntIn(0, 1000),
	},
	{
		Key:      AuthSessionAbsoluteMaxSeconds,
		Level:    LevelOperator,
		Env:      "AUTH_SESSION_ABSOLUTE_MAX_SECONDS",
		Default:  func() json.RawMessage { return num(86_400) },
		Validate: positiveIntIn(3600, 2_592_000),
	},
	// --- Tenant + secret ---
	{
		Key:      CronWebhookAuthorization,
		Level:    LevelTenant,
		Default:  emptyObjectMarker,
		Validate: headerCredential,
		Secret:   true,
	},
	// --- Tenant + public ---
	{
		Key:     ThemePrimaryColor,
		Level:   LevelTenant,
		Default: func() json.RawMessage { return str("") },
		Public:  true,
		Validate: func(v json.RawMessage) error {
			if s, ok := jsonString(v); ok && s == "" {
				return nil
			}
			return hexColor(v)
		},
	},
	{
		Key:      ThemeLogoURL,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return str("") },
		Public:   true,
		Validate: logoURL,
	},
	{
		Key:      ThemeDisplayName,
		Level:    LevelTenant,
		Default:  func() json.RawMessage { return str("") },
		Public:   true,
		Validate: displayText(64),
	},
	// --- Operator: declared only so the write surface can refuse them by name ---
	{
		Key:      CronWebhookAllowPrivateTargets,
		Level:    LevelOperator,
		Default:  func() json.RawMessage { return json.RawMessage("false") },
		Validate: operatorOnly,
	},
	{
		Key:      CronWebhookAllowedHosts,
		Level:    LevelOperator,
		Default:  func() json.RawMessage { return json.RawMessage("[]") },
		Validate: operatorOnly,
	},
	{
		Key:      CORSOrigins,
		Level:    LevelOperator,
		Default:  func() json.RawMessage { return json.RawMessage("[]") },
		Validate: operatorOnly,
	},
}

// Lookup returns the KeyDef for key, or nil if it isn't declared.
func Lookup(key string) *KeyDef {
	for i := range Registry {
		if Registry[i].Key == key {
			return &Registry[i]
		}
	}
	return nil
}
