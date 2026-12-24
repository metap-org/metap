package config

import (
	"errors"
	"strings"

	"github.com/joho/godotenv"
	"github.com/metap-org/metap/pkg/kit/env"
)

type NodeEnv int

const (
	NodeEnvDevelopment NodeEnv = iota
	NodeEnvTest
	NodeEnvProduction
)

type App struct {
	NodeEnv           NodeEnv
	Host              string
	Port              int
	DatabaseURL       string
	OutboxDatabaseURL string // "" means: use DatabaseURL
	RabbitMQURL       string // "" when unset; the programs that connect ask with RequireRabbitMQ
	CORSOrigins       []string
	// TrustedProxies: proxies (CIDRs or IPs) whose X-Forwarded-For is believed when working out who
	// is calling (rate limit, signup captcha). Empty: nobody is trusted, the TCP peer is the caller.
	TrustedProxies        []string
	AuthJWTPublicKeyPath  string
	AuthJWTPrivateKeyPath string
	// JWKSKeysDir (JWKS_KEYS_DIR): this service is the token issuer — it signs with the key dir's
	// signing key and publishes /.well-known/jwks.json. JWKSURL (JWKS_URL): this service verifies
	// against that issuer. With either set, AuthJWT*KeyPath become optional (a public key path
	// then only keeps legacy RS256 tokens verifying during a cutover).
	JWKSKeysDir string
	JWKSURL     string
	StaticDir   string

	VaultAddr         string
	VaultToken        string
	VaultRoleID       string
	VaultSecretID     string
	VaultApproleMount string

	AWSSecretsRegion      string
	AWSSecretsAccessKey   string
	AWSSecretsSecretKey   string
	AWSSecretsEndpointURL string
	GCPSecretsProjectID   string

	AuthContextEntity          string
	AuthContextCacheTTLSeconds uint64

	PolicyCacheRedisURL   string
	PolicyCacheTTLSeconds uint64

	SMTPHost     string
	SMTPPort     int
	SMTPUser     string
	SMTPPassword string
	SMTPFrom     string
	// PublicAppURL is the portal origin account emails link to (invitations, password reset).
	PublicAppURL string
	// CookieSecure is the Secure attribute of the session, CSRF and SSO cookies. On unless
	// COOKIE_SECURE=false, which is only for development over plain http.
	CookieSecure bool
}

// cookieSecure is true unless COOKIE_SECURE says "false" or "0": anything else, a typo included,
// keeps the cookies Secure.
func cookieSecure() bool {
	v, _ := env.Lookup("COOKIE_SECURE")
	v = strings.ToLower(strings.TrimSpace(v))
	return v != "false" && v != "0"
}

// OutboxDatabaseURLOrDefault is the URL a worker's outbox/event-publishing DB connection should
// use — OutboxDatabaseURL if set, otherwise DatabaseURL.
func (c *App) OutboxDatabaseURLOrDefault() string {
	if c.OutboxDatabaseURL != "" {
		return c.OutboxDatabaseURL
	}
	return c.DatabaseURL
}

func isURLLike(s string) bool {
	return strings.Contains(s, "://") && strings.TrimSpace(s) != ""
}

// LoadApp loads .env (if present), then the YAML file CONFIG_FILE names (pkg/config, file.go), then
// reads every setting: from the environment first, the file second, the default last.
func LoadApp() (*App, error) {
	_ = godotenv.Load()
	if err := LoadFileFromEnv(); err != nil {
		return nil, err
	}

	nodeEnv := NodeEnvDevelopment
	switch env.String("NODE_ENV", "") {
	case "test":
		nodeEnv = NodeEnvTest
	case "production":
		nodeEnv = NodeEnvProduction
	}

	hostStr := env.String("HOST", "0.0.0.0")

	port := env.Int("PORT", 3000)
	if port <= 0 {
		port = 3000
	}

	databaseURL, err := env.Require("DATABASE_URL")
	if err != nil {
		return nil, err
	}
	if !isURLLike(databaseURL) {
		return nil, errors.New("DATABASE_URL must be a valid URL")
	}

	outboxDatabaseURL := ""
	if v, ok := env.Lookup("OUTBOX_DATABASE_URL"); ok {
		if !isURLLike(v) {
			return nil, errors.New("OUTBOX_DATABASE_URL must be a valid URL")
		}
		outboxDatabaseURL = v
	}

	rabbitmqURL := env.String("RABBITMQ_URL", "")
	if rabbitmqURL != "" && !isURLLike(rabbitmqURL) {
		return nil, errors.New("RABBITMQ_URL must be a valid URL")
	}

	corsOrigins := env.List("CORS_ORIGINS")
	trustedProxies := env.List("TRUSTED_PROXIES")

	jwksKeysDir := env.String("JWKS_KEYS_DIR", "")
	jwksURL := env.String("JWKS_URL", "")
	authJWTPublicKeyPath := env.String("AUTH_JWT_PUBLIC_KEY_PATH", "")
	authJWTPrivateKeyPath := env.String("AUTH_JWT_PRIVATE_KEY_PATH", "")
	if jwksKeysDir == "" && jwksURL == "" {
		// Legacy static-RSA mode: every service signs and verifies with the shared keypair.
		if authJWTPublicKeyPath == "" {
			return nil, errors.New(
				"AUTH_JWT_PUBLIC_KEY_PATH is required (or configure JWKS_KEYS_DIR / JWKS_URL)",
			)
		}
		if authJWTPrivateKeyPath == "" {
			return nil, errors.New(
				"AUTH_JWT_PRIVATE_KEY_PATH is required (or configure JWKS_KEYS_DIR / JWKS_URL)",
			)
		}
	}

	staticDir, _ := env.Lookup("STATIC_DIR")
	vaultAddr, _ := env.Lookup("VAULT_ADDR")
	vaultToken, _ := env.Lookup("VAULT_TOKEN")
	vaultRoleID, _ := env.Lookup("VAULT_ROLE_ID")
	vaultSecretID, _ := env.Lookup("VAULT_SECRET_ID")
	vaultApproleMount, _ := env.Lookup("VAULT_APPROLE_MOUNT")

	awsSecretsRegion, _ := env.Lookup("AWS_SECRETS_REGION")
	awsSecretsAccessKey, _ := env.Lookup("AWS_SECRETS_ACCESS_KEY")
	awsSecretsSecretKey, _ := env.Lookup("AWS_SECRETS_SECRET_KEY")
	awsSecretsEndpointURL, _ := env.Lookup("AWS_SECRETS_ENDPOINT_URL")
	gcpSecretsProjectID, _ := env.Lookup("GCP_SECRETS_PROJECT_ID")

	authContextEntity, _ := env.Lookup("AUTH_CONTEXT_ENTITY")
	authContextCacheTTLSeconds := uint64(env.Int("AUTH_CONTEXT_CACHE_TTL_SECONDS", 30))

	policyCacheRedisURL, _ := env.Lookup("POLICY_CACHE_REDIS_URL")
	policyCacheTTLSeconds := uint64(env.Int("POLICY_CACHE_TTL_SECONDS", 30))

	smtpHost, _ := env.Lookup("SMTP_HOST")
	smtpPort := env.Int("SMTP_PORT", 1025)
	smtpUser, _ := env.Lookup("SMTP_USER")
	smtpPassword, _ := env.Lookup("SMTP_PASSWORD")
	smtpFrom, _ := env.Lookup("SMTP_FROM")
	publicAppURL, _ := env.Lookup("PUBLIC_APP_URL")

	return &App{
		NodeEnv:                    nodeEnv,
		Host:                       hostStr,
		Port:                       port,
		DatabaseURL:                databaseURL,
		OutboxDatabaseURL:          outboxDatabaseURL,
		RabbitMQURL:                rabbitmqURL,
		CORSOrigins:                corsOrigins,
		TrustedProxies:             trustedProxies,
		AuthJWTPublicKeyPath:       authJWTPublicKeyPath,
		AuthJWTPrivateKeyPath:      authJWTPrivateKeyPath,
		JWKSKeysDir:                jwksKeysDir,
		JWKSURL:                    jwksURL,
		StaticDir:                  staticDir,
		VaultAddr:                  vaultAddr,
		VaultToken:                 vaultToken,
		VaultRoleID:                vaultRoleID,
		VaultSecretID:              vaultSecretID,
		VaultApproleMount:          vaultApproleMount,
		AWSSecretsRegion:           awsSecretsRegion,
		AWSSecretsAccessKey:        awsSecretsAccessKey,
		AWSSecretsSecretKey:        awsSecretsSecretKey,
		AWSSecretsEndpointURL:      awsSecretsEndpointURL,
		GCPSecretsProjectID:        gcpSecretsProjectID,
		AuthContextEntity:          authContextEntity,
		AuthContextCacheTTLSeconds: authContextCacheTTLSeconds,
		PolicyCacheRedisURL:        policyCacheRedisURL,
		PolicyCacheTTLSeconds:      policyCacheTTLSeconds,
		SMTPHost:                   smtpHost,
		SMTPPort:                   smtpPort,
		SMTPUser:                   smtpUser,
		SMTPPassword:               smtpPassword,
		SMTPFrom:                   smtpFrom,
		PublicAppURL:               publicAppURL,
		CookieSecure:               cookieSecure(),
	}, nil
}

// RequireRabbitMQ is an error when RABBITMQ_URL is not set. A service serves without it (its events
// wait in the outbox); outbox-publisher and cron-scheduler cannot run.
func (c *App) RequireRabbitMQ() error {
	if c.RabbitMQURL == "" {
		return errors.New("RABBITMQ_URL must be set")
	}
	return nil
}
