// Package app is the boot sequence every metadata-driven service built on metap repeats:
// config -> Postgres -> tenant router -> permissions -> JWT keys -> metadata registry ->
// check the schema (never change it; `<service> migrate` does) -> metadata drift check -> CRUD (+audit) -> HTTP.
// A service's main shrinks to its entity list, its port numbers, and its own routes:
// import _ "example.com/scanning/entities"
//
//	func main() {
//		app.Main(app.Options{
//			Name:     "scanning-service",
//			// entities come from the blank-imported entities package's init() (metadata.SubmitEntity)
//			Routes:   scanningservice.MountRoutes,
//		})
//	}
package app

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/permission/policypg"

	"github.com/golang-jwt/jwt/v5"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/attachmentroutes"
	"github.com/metap-org/metap/internal/authctx"
	"github.com/metap-org/metap/internal/cronroutes"
	"github.com/metap-org/metap/internal/dashboardroutes"
	"github.com/metap-org/metap/internal/oauth2routes"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/db"
	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/jobs/scheduler"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/kit/shutdown"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/outbox"
	"github.com/metap-org/metap/pkg/messaging/outmail"
	"github.com/metap-org/metap/pkg/messaging/sms"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/observe/spans"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/secrets/backend"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

// Options describes one service.
type Options struct {
	// Name labels log lines, e.g. "zones-service".
	Name string

	// Entities is normally left empty: every entity the service's packages declare with
	// metadata.SubmitEntity (from an init(), next to the definition) is registered, and its table
	// must exist before the service starts (see Migrations). Set it only to name a different set of
	// stored entities explicitly.
	Entities []metadata.EntityDefinition

	// Migrations are the SQL files that create and change this service's entity tables, written by
	// `<service> migrate generate`, committed, and embedded in the binary. Booting never changes
	// the schema: a service whose database lacks anything does not start (docs/migrations.md).
	// MigrationsDir is where `generate` and `new` write them, relative to where they are run.
	Migrations    fs.FS
	MigrationsDir string

	// WrapBackend, if set, decorates the CRUD backend the REST API serves (/api/{entity}) — e.g.
	// to add service-specific create/update/delete guards. Defaults to state.Crud as-is.
	WrapBackend func(state *web.State) (action.Backend, error)

	// ExternalEntities are entities this service serves whose records live outside its database
	// (a read model over another system): registered and served like the rest (metadata, REST),
	// never reconciled, every call going to the entity's own Backend.
	ExternalEntities []ExternalEntity

	// Actions, if set, registers the handlers for the actions this service's entities declare
	// (EntityDefinition.Actions); they are served over REST (POST /api/{entity}[/{id}]/actions/{action}).
	// Handlers read and write through state.Crud (or the wrapped backend) with the caller's own
	// RequestContext, so permissions bound them exactly like plain CRUD.
	Actions func(state *web.State, registry *action.Registry) error

	// Jobs, if set, returns the handlers of the long jobs this service does (pkg/jobs/queue), by kind.
	// JOBS_SLOTS is how many run at once in this process (default 1, 0 = none here, another process of the
	// service does them). JOBS_KINDS keeps kinds apart: "a,b" does only these here, "-a,-b" all others.
	// Jobs of a kind that no process handles wait. JOBS_LEASE_SECONDS is how long the jobs of a process that crashed
	// stay with it, until another one takes them (default 60). A live one renews them three times in that time.
	Jobs func(state *web.State) (map[string]queue.Handler, error)

	// Dependencies, if set, asks what this service needs besides its database whether it answers, such as a broker
	// or the storage, by name. metap_dependency_up on GET /metrics has the answers, every METRICS_DATABASE_SECONDS.
	// /ready does not use them, as one database that is away would take away all processes at once.
	Dependencies func(state *web.State) (map[string]func(ctx context.Context) error, error)

	// Schedules give every active tenant a job of a kind of Jobs at the times of a cron expression. The processes that
	// do the jobs of a kind also make them, each time once. A service with a Registry needs one that lists its
	// tenants (tenancy.TenantLister); without a Registry the default tenant gets the jobs.
	Schedules []queue.Schedule

	// KeepJobsOfClosedTenants lets the jobs of a suspended or expired tenant wait until it is open again,
	// without an attempt. Those of a deleted one end as failed, and all wait while the registry cannot be read.
	// Without it such jobs run, use up their attempts and fail.
	KeepJobsOfClosedTenants bool

	// Events, if set, makes the sender that takes the events of every tenant's database to a broker: created, updated
	// and deleted records, transitions, and the service's own (pkg/messaging/events). nil sends none; a service
	// with one database and RabbitMQ runs cmd/outbox-publisher for that.
	Events func(state *web.State) (outbox.Sender, error)

	// EventsWanted, if set, says by its topic whether an event is written at all (events.ParseTopic reads it). Without
	// it each one is, also those that the sender leaves out or that nobody takes. It is asked for every write.
	EventsWanted func(topic string) bool

	// Routes mounts the service's own custom HTTP routes next to metap's generic ones.
	Routes web.Mount

	// Configure, if set, runs after the State is built and before anything is served — the
	// escape hatch for per-service State tweaks.
	Configure func(state *web.State) error

	// ScopedRoles, if set, says which scoped roles count for a caller, given those assigned to them:
	// a role held on a group of records can become the role on each record now in the group. It runs
	// on every request of a caller who holds a scoped role, and its answer is not cached, so it must
	// be quick and is always current. What it leaves out grants nothing, in metap's own checks too
	// (an admin role inside a scope opens that scope's SSO connections). An error answers 503.
	// GET /auth/me and the admin screens keep showing the roles as assigned.
	ScopedRoles func(
		ctx context.Context,
		state *web.State,
		tenant uuid.UUID,
		assigned []permission.ScopedRole,
	) ([]permission.ScopedRole, error)

	// ScopeParent, if set, says which scope another lies in: the admins of an account may then manage
	// who holds a role on a group of records in it (/admin/scope-members). The zero ScopeRef means
	// none, and is the answer for a scope that does not exist. It is asked only about a scope the
	// caller does not administer directly.
	ScopeParent func(
		ctx context.Context,
		state *web.State,
		tenant uuid.UUID,
		scope permission.ScopeRef,
	) (permission.ScopeRef, error)

	// PeopleScopes, if set, says whose names a caller with no tenant-wide role may see: GET
	// /tenant-users then lists only the caller and the people who hold a role on the scopes returned.
	// A product with several customers in one tenant sets it, so one customer's people are not shown
	// to another's. rc.ScopedRoles are the roles that count (ScopedRoles). It is not asked about a
	// caller who holds a tenant-wide role (they see everyone) or none at all (only themselves).
	PeopleScopes func(
		ctx context.Context,
		state *web.State,
		rc *permission.RequestContext,
	) ([]permission.ScopeRef, error)

	// SingleDatabase says this service has one database and no tenants (roadmap 128): every tenant
	// id resolves to it. TENANCY_MODE=single sets it from the environment. It is also what a service
	// with no Registry gets: metap keeps no tenant registry of its own.
	SingleDatabase bool

	// Registry answers which database a tenant lives in (a tenancy service's registry, such as
	// tenant-manager's, over tenancy.TenantRegistry). A product with a database per tenant sets it;
	// when it also implements tenancy.TenantLister, the audit drain and bootstrap visit every tenant's
	// database. Ignored when SingleDatabase.
	Registry tenancy.TenantRegistry

	// TenantSecrets, if set, makes the store that resolves the connection string a Registry entry names
	// (tenant-manager's dsn.NewStore, over one template). next is the service's own store, for every
	// other secret of a tenant. nil uses next for both.
	TenantSecrets func(next secrets.Store) (secrets.Store, error)

	// Lifecycle is what this service asks its tenancy service about the workspace it runs in:
	// scheduling and cancelling a deletion, the workspace's name, the workspace behind a hostname (a
	// request without a token or X-Tenant-ID belongs to the one its Host names). nil
	// means none (tenancy.NoLifecycle): workspace deletion answers 501 and /public/config serves the
	// fleet defaults.
	Lifecycle tenancy.WorkspaceLifecycle

	// AccountsFor, if set, makes this service the accounts service of a deployment: the workspaces, which are other
	// services with ACCOUNTS_URL, send people here to sign in. It says whether a hostname is an address of a workspace, as
	// people go back to no other. It needs ACCOUNTS_CLIENT_SECRET, the same at both sides.
	AccountsFor func(ctx context.Context, host string) (bool, error)

	// DefaultTenant is the tenant id a request belongs to when its token and X-Tenant-ID header name none.
	// A single-database service sets the one constant its tokens carry. DEFAULT_TENANT_ID sets it from
	// the environment when this is the zero value.
	DefaultTenant uuid.UUID

	// Modules are the optional route groups to serve next to the core ones. nil means
	// DefaultModules (everything — the behavior before route groups were split out); pass an
	// empty, non-nil slice to serve none.
	Modules []web.Mount
}

// DefaultModules is every optional route group: the OAuth2 authorization server, cron job
// admin, dashboards, and record attachments (which answers 503 until state.ObjectStore is set).
func DefaultModules() []web.Mount {
	return []web.Mount{
		oauth2routes.Mount,
		cronroutes.Mount,
		dashboardroutes.Mount,
		attachmentroutes.Mount,
	}
}

// Main runs the service and exits the process with status 1 on any error.
// `<service> migrate ...` runs the migration command instead of the service.
func Main(opts Options) {
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := MigrateCommand(context.Background(), opts, os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "migrate:", err)
			os.Exit(1)
		}
		return
	}
	if err := Run(context.Background(), opts); err != nil {
		// The list of what is missing, and what to run, as lines a person can read.
		if errors.Is(err, ErrSchemaNotReady) {
			fmt.Fprintln(os.Stderr, err)
			err = ErrSchemaNotReady
		}
		slog.Error(opts.Name+" exited with an error", standard.LogError, err)
		os.Exit(1)
	}
}

// ExternalEntity is one Options.ExternalEntities entry.
type ExternalEntity struct {
	Definition metadata.EntityDefinition
	Backend    func(state *web.State) (action.Backend, error)
}

// Run boots the service and serves until ctx is cancelled, SIGINT/SIGTERM, or a listener failure.
func Run(ctx context.Context, opts Options) error {
	config.InitLogging()
	flush, err := spans.Init(ctx, opts.Name)
	if err != nil {
		return err
	}
	defer flush()
	appCfg, err := config.LoadApp()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	pool, err := db.Connect(ctx, appCfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connecting to postgres: %w", err)
	}
	defer pool.Close()

	secretManager, err := backend.NewManager(ctx, backend.ConfigFromAppConfig(appCfg), pool)
	if err != nil {
		return fmt.Errorf("building secret store: %w", err)
	}
	if ring := secretManager.Sealer(); ring != nil {
		// With SECRETS_ENCRYPTION_KEYS set, a TOTP secret is kept sealed, not as plain text.
		identity.UseMFASecretSealer(ring)
	}
	secretStore, err := tenantSecrets(opts.TenantSecrets, secretManager)
	if err != nil {
		return err
	}
	router := newTenancyRouter(opts.SingleDatabase, opts.Registry, pool, secretStore)
	policies := policypg.NewPostgresPolicyStore(router)
	// The entity-level checks read a tenant's policies from memory for POLICY_CACHE_TTL_SECONDS
	// (default 45, 0 turns it off); a policy changed through this process applies at once, any
	// other change within the TTL (roadmap 120).
	policyStore := permission.NewMatrixStore(
		policies,
		policies.LoadContextPolicies,
		env.Seconds("POLICY_CACHE_TTL_SECONDS", 45*time.Second),
	)
	// Off by default: a record- or field-level policy changed by another process then applies at once.
	if matrix, ok := policyStore.(*permission.MatrixStore); ok &&
		env.Bool("POLICY_CACHE_SNAPSHOTS") {
		matrix.CacheSnapshots()
	}
	permissions := permission.NewPermissionService(policyStore)

	tokens, err := BuildTokenAuth(ctx, appCfg)
	if err != nil {
		return fmt.Errorf("configuring token auth: %w", err)
	}
	slog.InfoContext(ctx, "token auth", "mode", tokens.Mode())

	registry, authContext, err := loadEntities(ctx, pool, opts, appCfg)
	if err != nil {
		return err
	}
	if env.Bool("BOOTSTRAP_ON_BOOT") {
		if err := bootstrapOnBoot(ctx, opts, appCfg, registry, permissions, router); err != nil {
			return fmt.Errorf("bootstrap on boot: %w", err)
		}
	}

	var mdPtr atomic.Pointer[metadata.MetadataRegistry]
	mdPtr.Store(registry)

	var publicKey any
	if tokens.PublicKey != nil {
		publicKey = tokens.PublicKey
	}
	state := web.NewState(
		pool,
		registry,
		&mdPtr,
		permissions,
		tokens.PrivateKeyPEM,
		publicKey,
		router,
	)
	state.TokenSigner, state.TokenVerifier, state.JwksKeys = tokens.Signer, tokens.Verifier, tokens.Keys
	// A role change or revocation applies within this TTL (roadmap 120); a session revocation is
	// checked on every request regardless. 0 turns the cache off.
	state.RolesCache = authctx.NewRolesCache(env.Seconds("ROLE_CACHE_TTL_SECONDS", 45*time.Second))
	defer authctx.SubscribeChanges(state.RolesCache, policyStore)()
	if env.Bool("PERMISSION_CHANGES_AT_ONCE") {
		// The session is read in the database of the accounts, and that one must have the permissions too.
		if !env.Bool("IDENTITY_IN_TENANT_DATABASE") && !opts.SingleDatabase {
			return errors.New(
				"PERMISSION_CHANGES_AT_ONCE needs the accounts of a tenant in its own database: " +
					"set IDENTITY_IN_TENANT_DATABASE too",
			)
		}
		state.PermissionVersions = authctx.NewVersions(state.RolesCache, policyStore)
	}
	if resolve := opts.ScopedRoles; resolve != nil {
		state.ScopedRoles = func(
			ctx context.Context,
			tenant uuid.UUID,
			assigned []permission.ScopedRole,
		) ([]permission.ScopedRole, error) {
			return resolve(ctx, state, tenant, assigned)
		}
	}
	auditStore := audit.NewTenantPostgresStore(router.IdentityPool)
	state.Audit = auditStore
	outbox.Only(opts.EventsWanted)
	startOutboxDrains(ctx, pool, router, opts.Registry, auditStore, opts.Events != nil)
	state.Lifecycle = opts.Lifecycle
	state.TenantsWhileAway = tenantsWhileAway()
	if err := configureState(state, opts, appCfg, authContext, auditStore); err != nil {
		return err
	}
	if err := useProviders(ctx, state, opts); err != nil {
		return err
	}
	opts = reportMembers(state, opts)
	actions, err := buildRecords(state, opts)
	if err != nil {
		return err
	}
	if err := configureNetwork(ctx, state, opts, appCfg); err != nil {
		return err
	}
	state.Identity = identityConfig(state, auditStore, secretManager)
	if state.Identity != nil {
		if state.Identity.InviteLimits, err = inviteLimits(); err != nil {
			return err
		}
	}
	if parent := opts.ScopeParent; parent != nil {
		state.Identity.ScopeParent = func(
			ctx context.Context,
			tenant uuid.UUID,
			scope permission.ScopeRef,
		) (permission.ScopeRef, error) {
			return parent(ctx, state, tenant, scope)
		}
	}
	if scopes := opts.PeopleScopes; scopes != nil {
		state.Identity.PeopleScopes = func(
			ctx context.Context,
			rc *permission.RequestContext,
		) ([]permission.ScopeRef, error) {
			return scopes(ctx, state, rc)
		}
	}
	modules := opts.Modules
	if modules == nil {
		modules = DefaultModules()
	}
	handler, err := buildHandler(state, appCfg.CORSOrigins, append(modules, opts.Routes))
	if err != nil {
		return err
	}
	// Checked after the routes are mounted: an action is served by a registered handler or by a route
	// of the service's own.
	if actions != nil {
		if err := checkActions(state, registry, actions); err != nil {
			return err
		}
	}
	serveCtx, stop := shutdown.Context(ctx)
	defer stop()
	if err := startEvents(serveCtx, state, opts, pool, router); err != nil {
		return err
	}
	metrics := newServiceMetrics(pool, router)
	metrics.sendsEvents = opts.Events != nil
	for _, collector := range []prometheus.Collector{metrics, db.StatementSeconds, sms.Total, outmail.Total} {
		if err := state.Metrics.Registry.Register(collector); err != nil {
			return fmt.Errorf("registering the metrics: %w", err)
		}
	}
	if every := env.Seconds("METRICS_DATABASE_SECONDS", 0); every > 0 {
		go metrics.run(serveCtx, every)
		checks := map[string]func(context.Context) error{"database": pool.Ping}
		if opts.Dependencies != nil {
			more, err := opts.Dependencies(state)
			if err != nil {
				return fmt.Errorf("building the checks of what the service needs: %w", err)
			}
			maps.Copy(checks, more)
		}
		state.Metrics.Watch(serveCtx, every, checks)
	}
	waitForJobs, err := startJobs(serveCtx, state, opts, pool, metrics)
	if err != nil {
		return err
	}
	defer waitForJobs()
	addr := fmt.Sprintf("%s:%d", appCfg.Host, appCfg.Port)
	slog.InfoContext(ctx, opts.Name+" listening", "addr", addr)
	return httpx.ServeApart(untilNoRequests(serveCtx, state), &http.Server{
		Addr:    addr,
		Handler: handler,
	}, env.Int("INTERNAL_PORT", 0), httpx.DefaultShutdownTimeout)
}

// untilNoRequests ends SHUTDOWN_DELAY_SECONDS (default 0) after ctx. In between the service still answers, and
// GET /ready says no, so whoever spreads the requests has time to send them to others.
func untilNoRequests(ctx context.Context, state *web.State) context.Context {
	delay := env.Seconds("SHUTDOWN_DELAY_SECONDS", 0)
	later, end := context.WithCancel(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() {
		state.Stopping.Store(true)
		time.AfterFunc(delay, end)
	})
	return later
}

// loadEntities registers what the service declares, checks the database has what it needs, and
// returns the registry with the name of the auth context entity.
func loadEntities(
	ctx context.Context,
	pool *pgxpool.Pool,
	opts Options,
	appCfg *config.App,
) (*metadata.MetadataRegistry, string, error) {
	registry := metadata.NewMetadataRegistry()
	if err := registry.RegisterAllSubmitted(); err != nil {
		return nil, "", fmt.Errorf("registering entities: %w", err)
	}
	if err := registry.ValidateReferences(); err != nil {
		return nil, "", fmt.Errorf("validating entity references: %w", err)
	}
	// Checked before the database is, so a wrong setting is reported at once.
	authContext, err := authContextEntity(appCfg.AuthContextEntity, storedEntities(opts, registry))
	if err != nil {
		return nil, "", err
	}
	// The schema is only read here. Changing it is `<service> migrate`, run by a person or a
	// deploy step, never by a booting service.
	if err := requireSchema(ctx, pool, opts, storedEntities(opts, registry)); err != nil {
		return nil, "", err
	}
	metadata.CheckDrift(ctx, pool, registry.ListEntities())
	for _, ext := range opts.ExternalEntities {
		if err := registry.Register(ext.Definition); err != nil {
			return nil, "", fmt.Errorf(
				"registering external entity %s: %w",
				ext.Definition.Name,
				err,
			)
		}
	}
	return registry, authContext, nil
}

// bootstrapOnBoot is the opt-in first-run bootstrap for a single-service product. A product with
// several services should run its one-shot bootstrap process (BootstrapMain) instead: each service
// only knows its own entities, and two services applying at once could both create the same policy.
func bootstrapOnBoot(
	ctx context.Context,
	opts Options,
	appCfg *config.App,
	registry *metadata.MetadataRegistry,
	permissions *permission.PermissionService,
	router *tenancy.Router,
) error {
	decl, err := declaration(nil)
	if err != nil {
		return err
	}
	tenants, err := bootstrapTargets(ctx, opts.Registry, env.String("BOOTSTRAP_TENANT_IDS", ""))
	if err != nil {
		return err
	}
	return ApplyBootstrap(ctx, BootstrapRun{
		Registry:    registry,
		Permissions: permissions,
		Router:      router,
		Tenants:     tenants,
		Declaration: decl,
		Production:  appCfg.NodeEnv == config.NodeEnvProduction,
		Label:       opts.Name + " bootstrap",
	})
}

// configureState applies the configuration and the service's own Configure to the state.
func configureState(
	state *web.State,
	opts Options,
	appCfg *config.App,
	authContext string,
	auditStore *audit.PostgresStore,
) error {
	state.PublicAppURL = appCfg.PublicAppURL
	if err := configureWebAuthn(state, appCfg.PublicAppURL); err != nil {
		return err
	}
	state.Crud = action.WithAudit(state.Router, state.Metadata, state.Permissions, auditStore)
	// Before anything keeps state.Crud: the record backends below are built over it.
	if err := useAuthContext(state, appCfg, authContext); err != nil {
		return err
	}
	state.CookieSecure = appCfg.CookieSecure
	if !state.CookieSecure {
		slog.Warn(
			"COOKIE_SECURE=false: session cookies are sent without the Secure attribute, only for development over plain http",
		)
	}
	state.Mailer = mail.New(mail.Config{
		Host:      appCfg.SMTPHost,
		Port:      appCfg.SMTPPort,
		User:      appCfg.SMTPUser,
		Password:  appCfg.SMTPPassword,
		From:      appCfg.SMTPFrom,
		PublicURL: appCfg.PublicAppURL,
	})
	if state.CanIssueTokens() && !state.Mailer.Configured() {
		slog.Warn(
			"SMTP_HOST/SMTP_FROM not set: invitation and password-reset emails are not sent " +
				"(an invitation's link is returned to the inviting admin instead)",
		)
	}
	var err error
	if state.SMS, err = sms.FromEnv(state.Pool); err != nil {
		return err
	}
	if state.Outmail, err = outmail.FromEnv(state.Mailer, state.Pool); err != nil {
		return err
	}
	if opts.Configure != nil {
		if err := opts.Configure(state); err != nil {
			return fmt.Errorf("configuring app state: %w", err)
		}
	}
	return nil
}

// buildRecords sets the record backend and the actions REST serves: the service's decorated backend
// when it has one, so its guards hold on every route.
func buildRecords(state *web.State, opts Options) (*action.Registry, error) {
	var err error
	if opts.WrapBackend != nil {
		if state.Records, err = opts.WrapBackend(state); err != nil {
			return nil, fmt.Errorf("building record backend: %w", err)
		}
	}
	if len(opts.ExternalEntities) > 0 {
		external := make(map[string]action.Backend, len(opts.ExternalEntities))
		for _, ext := range opts.ExternalEntities {
			if external[ext.Definition.Name], err = ext.Backend(state); err != nil {
				return nil, fmt.Errorf("building backend for %s: %w", ext.Definition.Name, err)
			}
		}
		state.Records = action.RouteBackends(state.RecordBackend(), external)
	}
	if opts.Actions == nil {
		return nil, nil
	}
	reg := action.NewRegistry()
	if err := opts.Actions(state, reg); err != nil {
		return nil, fmt.Errorf("registering actions: %w", err)
	}
	state.Actions = reg
	return reg, nil
}

// configureNetwork sets the proxies whose forwarded address is believed, and the tenant a request
// that names none belongs to.
func configureNetwork(
	ctx context.Context,
	state *web.State,
	opts Options,
	appCfg *config.App,
) error {
	// The rate limits and the longest session (config.Registry). Without this they keep their defaults.
	if err := state.Config.Reload(ctx); err != nil {
		return err
	}
	trusted, err := httpx.ParseTrustedProxies(appCfg.TrustedProxies)
	if err != nil {
		return fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	state.TrustedProxies = trusted
	state.DefaultTenant = opts.DefaultTenant
	if state.DefaultTenant == uuid.Nil {
		if id, err := uuid.Parse(os.Getenv("DEFAULT_TENANT_ID")); err == nil {
			state.DefaultTenant = id
		}
	}
	return nil
}

func checkActions(
	state *web.State,
	registry *metadata.MetadataRegistry,
	actions *action.Registry,
) error {
	for _, def := range registry.Definitions() {
		for _, a := range def.Actions {
			if !actions.Has(def.Name, a.Name) && !state.ActionRouted(def.Name, a.Name) {
				return fmt.Errorf(
					"entity %s declares action %s but no handler is registered",
					def.Name,
					a.Name,
				)
			}
		}
	}
	return nil
}

// buildHandler is the router the service serves. It refuses one with a route outside the access
// groups: such a route answers anyone, and a service that has no test of its own for it would
// otherwise ship it.
func buildHandler(
	state *web.State,
	corsOrigins []string,
	mounts []web.Mount,
) (http.Handler, error) {
	handler := web.BuildRouter(state, corsOrigins, mounts...)
	r, ok := handler.(*router.Router)
	if !ok {
		return nil, fmt.Errorf(
			"checking route access: BuildRouter returned %T, not a router",
			handler,
		)
	}
	if bad := web.RoutesWithoutOneAccessRule(r); len(bad) > 0 {
		return nil, fmt.Errorf(
			"routes outside the access groups (register each through one of web.Public, "+
				"web.Authenticated, web.Admin, web.SelfAuth): %s",
			strings.Join(bad, "; "),
		)
	}
	return r, nil
}

// identityConfig serves user administration on the token issuer only (it owns identities); a
// verify-only service returns nil.
func identityConfig(
	state *web.State,
	auditStore audit.Store,
	manager *backend.Manager,
) *admin.IdentityConfig {
	if !state.CanIssueTokens() {
		return nil
	}
	return &admin.IdentityConfig{
		Shared:         state.Router.IdentityDB(),
		Router:         state.Router,
		Lifecycle:      state.Lifecycle,
		Audit:          auditStore,
		Sink:           action.NewSink(state.Router),
		Mailer:         state.Mailer,
		PasswordPolicy: state.PasswordPolicy(),
		APIKeyMaxDays:  state.APIKeyMaxDays,
		PublicURL:      state.PublicAppURL,
		Credentials:    credentialAdapter{manager},
		HTTPClient:     metadataHTTPClient(),
	}
}

// inviteLimits is how many invitations an admin of a scope sends (INVITES_PER_ADMIN) and one address
// gets (INVITES_PER_ADDRESS) in 24 hours. 0 is the usual number, as for MAIL_PER_ADDRESS.
func inviteLimits() (identity.InviteLimits, error) {
	limits := identity.InviteLimits{
		PerInviter: env.Int("INVITES_PER_ADMIN", 0),
		PerAddress: env.Int("INVITES_PER_ADDRESS", 0),
	}
	if limits.PerInviter < 0 || limits.PerAddress < 0 {
		return limits, errors.New(
			"a limit for invitations (INVITES_PER_ADMIN, INVITES_PER_ADDRESS) is below 0")
	}
	if limits.PerInviter == 0 {
		limits.PerInviter = 50
	}
	if limits.PerAddress == 0 {
		limits.PerAddress = 5
	}
	return limits, nil
}

// metadataHTTPClient fetches a SAML provider's metadata from a URL a tenant admin typed in. It
// refuses to connect to loopback, private and link-local addresses (checked on the address actually
// dialled, so a name that resolves inward is caught too) unless SSO_METADATA_ALLOW_PRIVATE_HOSTS is
// set, which a development stack with its provider on the same host needs.
func metadataHTTPClient() *http.Client {
	allow, _ := env.Lookup("SSO_METADATA_ALLOW_PRIVATE_HOSTS")
	if allow == "true" {
		return &http.Client{Timeout: 15 * time.Second}
	}
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip := net.ParseIP(host); ip == nil || scheduler.IsBlockedIP(ip) {
				return fmt.Errorf("metadata fetches may not connect to %s", host)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext},
	}
}

// ReadPublicKey loads a PEM public key: PKIX ("PUBLIC KEY", any algorithm) first, falling back to
// PKCS#1 RSA ("RSA PUBLIC KEY").
func ReadPublicKey(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, jwt.ErrKeyMustBePEMEncoded
	}
	if pub, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		return pub, nil
	}
	return jwt.ParseRSAPublicKeyFromPEM(data)
}

// credentialAdapter presents the backend.Manager to adminapi, which cannot import the package
// (it links the cloud SDKs).
type credentialAdapter struct{ m *backend.Manager }

func (a credentialAdapter) Capabilities() admin.CredentialCapabilities {
	c := a.m.Capabilities()
	return admin.CredentialCapabilities{
		Database:     c.Database,
		External:     c.External,
		ExternalKind: c.Kind,
	}
}

func (a credentialAdapter) Put(ctx context.Context, ref, source, value string) error {
	return a.m.Put(ctx, ref, source, value)
}

func (a credentialAdapter) Remove(
	ctx context.Context,
	ref string,
) error {
	return a.m.Remove(ctx, ref)
}

func (a credentialAdapter) Get(ctx context.Context, ref string) (string, error) {
	return a.m.GetSecret(ctx, ref)
}

// tenantSecrets is the store wrap makes over next, or next itself.
func tenantSecrets(
	wrap func(secrets.Store) (secrets.Store, error),
	next secrets.Store,
) (secrets.Store, error) {
	if wrap == nil {
		return next, nil
	}
	store, err := wrap(next)
	if err != nil {
		return nil, fmt.Errorf("building the tenants' secret store: %w", err)
	}
	return store, nil
}

// newTenancyRouter is the one place a service's Router is built, so every binary (the service,
// bootstrap) agrees on where a tenant's data lives.
// tenantsWhileAway is for how long tenants and hostnames that were known go on working while the list of
// tenants, or the service that has it, cannot be reached. 0, the default, is not at all.
func tenantsWhileAway() time.Duration { return env.Seconds("TENANT_REGISTRY_STALE_SECONDS", 0) }

func newTenancyRouter(
	single bool,
	registry tenancy.TenantRegistry,
	pool *pgxpool.Pool,
	secretStore secrets.Store,
) *tenancy.Router {
	if single || registry == nil || os.Getenv("TENANCY_MODE") == "single" {
		return tenancy.NewSingleDatabaseRouter(pool, secretStore)
	}
	cache := tenancy.NewRegistryCache(registry)
	if away := tenantsWhileAway(); away > 0 {
		cache.KeepWhileAway(away)
	}
	router := tenancy.NewRouter(pool, cache, secretStore)
	// Set it when the tenants come from tenant-manager, which makes the first account of a workspace
	// in the workspace's own database.
	if env.Bool("IDENTITY_IN_TENANT_DATABASE") {
		router.KeepIdentityWithTenant()
	}
	return router
}

// configureWebAuthn turns security keys on when there is a relying party to bind them to (WEBAUTHN_RP_ID
// or the public app URL). Nothing to derive one from, or a public app URL without TLS, leaves them off; a
// configuration that is there but wrong stops the boot, since a key registered under a wrong RP ID could never be used.
func configureWebAuthn(state *web.State, publicAppURL string) error {
	cfg, err := webauthn.ConfigFromEnv(publicAppURL)
	if errors.Is(err, webauthn.ErrNotConfigured) {
		return nil
	}
	if errors.Is(err, webauthn.ErrPlainHTTP) {
		slog.Warn("security keys and passkeys are off: they need https", "url", publicAppURL)
		return nil
	}
	if err != nil {
		return err
	}
	ceremonies, err := webauthn.New(cfg)
	if err != nil {
		return err
	}
	state.WebAuthn = ceremonies
	return nil
}
