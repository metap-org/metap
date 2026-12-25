// cron-scheduler is the dispatch loop for the cron package's job definitions. Runs 3 loops
// concurrently (ticker, executor, trigger listener) plus the OAuth2 expired-token cleanup sweep and
// audit partition maintenance.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/metap-org/metap/migrations"
	dbmigrate "github.com/metap-org/metap/pkg/db/migrate"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/shutdown"
	"github.com/metap-org/metap/pkg/recordclient"
	"github.com/metap-org/metap/pkg/secrets"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/jobs/scheduler"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/eventbus"
	"github.com/metap-org/metap/pkg/secrets/backend"
)

func main() {
	config.InitLogging()
	if err := run(); err != nil {
		slog.Error("cron-scheduler exited with an error", standard.LogError, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadApp()
	if err == nil {
		err = cfg.RequireRabbitMQ()
	}
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	ctx, cancel := signalContext()
	defer cancel()

	tickerConfig := scheduler.TickerConfig{
		Interval:  time.Duration(env.Int("CRON_TICK_MS", 5000)) * time.Millisecond,
		BatchSize: int64(env.Int("CRON_BATCH_SIZE", 50)),
	}
	targetBaseURL, ok := env.Lookup("CRON_TARGET_BASE_URL")
	if !ok {
		targetBaseURL = fmt.Sprintf("http://localhost:%d", cfg.Port)
	}
	serviceToken := serviceTokenSource(ctx, targetBaseURL)

	slog.Info("connecting to postgres...")
	pool, err := pgxpool.New(ctx, cfg.OutboxDatabaseURLOrDefault())
	if err != nil {
		return fmt.Errorf("connecting to postgres: %w", err)
	}
	defer pool.Close()
	if err := dbmigrate.Require(ctx, pool, migrations.FS); err != nil {
		return fmt.Errorf("the database is not migrated: %w", err)
	}

	executorConfig := &scheduler.ExecutorConfig{
		TargetBaseURL: targetBaseURL,
		TargetBackend: targetBackend(serviceToken),
		ServiceToken:  serviceToken,
		SMTP: scheduler.SmtpConfig{
			Host:     cfg.SMTPHost,
			Port:     cfg.SMTPPort,
			User:     cfg.SMTPUser,
			Password: cfg.SMTPPassword,
			From:     cfg.SMTPFrom,
		},
		Webhook: scheduler.WebhookPolicyFromEnv(),
		Secrets: secretBackend(ctx, cfg, pool),

		DirectConcurrency: env.Int("CRON_DIRECT_CONCURRENCY", 0),
		DefaultTenant:     defaultTenant(),
	}

	slog.Info(
		"ready, ticking and listening",
		"tick_ms",
		tickerConfig.Interval,
		"batch_size",
		tickerConfig.BatchSize,
		"target_base_url",
		targetBaseURL,
	)

	connect := func() (eventbus.EventBus, error) { return eventbus.ConnectRabbitEventBus(cfg.RabbitMQURL) }
	g, gctx := errgroup.WithContext(ctx)
	main := &mainDatabase{
		cfg:    cfg,
		outbox: pool,
	}
	defer main.close()
	if err := startMaintenance(gctx, g, main); err != nil {
		return err
	}
	g.Go(func() error { return scheduler.RunTicker(gctx, pool, executorConfig, tickerConfig) })
	g.Go(func() error { return scheduler.RunExecutor(gctx, connect, pool, executorConfig) })
	g.Go(func() error { return scheduler.RunTriggerListener(gctx, connect, pool, executorConfig) })
	return g.Wait()
}

// serviceTokenSource logs into the target's own POST /auth/login and keeps the token fresh in the
// background. This process also runs job types (webhook, email) that need no credential, so a
// missing or failing login degrades to an empty token (workflow_transition/bulk_query_action jobs
// then fail, logged per job) rather than refusing to start.
func serviceTokenSource(ctx context.Context, targetBaseURL string) *httpx.ServiceTokenSource {
	loginURL, ok := env.Lookup("CRON_LOGIN_URL")
	if !ok {
		loginURL = strings.TrimSuffix(targetBaseURL, "/") + "/auth/login"
	}
	email, hasEmail := env.Lookup("CRON_SERVICE_EMAIL")
	password, hasPassword := env.Lookup("CRON_SERVICE_PASSWORD")
	if !hasEmail || !hasPassword {
		slog.WarnContext(
			ctx,
			"CRON_SERVICE_EMAIL/CRON_SERVICE_PASSWORD are unset — workflow_transition/bulk_query_action jobs will fail; webhook jobs are unaffected. Provision one with `dev-tools create-user`/`dev-tools seed-admin` and grant it whatever role the jobs it runs need.",
		)
		return httpx.NewStaticServiceTokenSource("")
	}
	source, err := httpx.StartServiceTokenSource(
		ctx,
		httpx.DefaultClient(),
		loginURL,
		email,
		password,
	)
	if err != nil {
		slog.WarnContext(
			ctx,
			"failed to log in with CRON_SERVICE_EMAIL/CRON_SERVICE_PASSWORD — workflow_transition/bulk_query_action jobs will fail until this is fixed; webhook jobs are unaffected",
			standard.LogError,
			err,
		)
		return httpx.NewStaticServiceTokenSource("")
	}
	return source
}

// targetBackend is the owning app's REST API, which workflow_transition and bulk_query_action jobs
// write through (roadmap 116). Without it only those two job types fail.
func targetBackend(token *httpx.ServiceTokenSource) action.Backend {
	if url, ok := env.Lookup("CRON_TARGET_URL"); ok && url != "" {
		return recordclient.New(url, token)
	}
	slog.Warn(
		"CRON_TARGET_URL is unset — workflow_transition/bulk_query_action jobs will fail; webhook/email jobs are unaffected. Point it at the owning app's HTTP base URL.",
	)
	return nil
}

// secretBackend is the same picker every other binary uses, so a deployment configures
// Vault/AWS/GCP once. A backend that cannot be built degrades to nil: only the jobs that ask for a
// credential should fail.
func secretBackend(ctx context.Context, cfg *config.App, pool *pgxpool.Pool) secrets.Store {
	manager, err := backend.NewManager(ctx, backend.ConfigFromAppConfig(cfg), pool)
	if err != nil {
		slog.WarnContext(
			ctx,
			"no secret backend available — webhook jobs requesting their tenant's stored credential will fail; every other job type is unaffected",
			standard.LogError,
			err,
		)
		return nil
	}
	return manager
}

// mainDatabase is the pool of DATABASE_URL, which is the outbox pool unless OUTBOX_DATABASE_URL
// points the outbox somewhere else. It is opened on first use.
type mainDatabase struct {
	cfg         *config.App
	outbox, own *pgxpool.Pool
}

func (m *mainDatabase) pool(ctx context.Context) (*pgxpool.Pool, error) {
	if m.cfg.OutboxDatabaseURLOrDefault() == m.cfg.DatabaseURL {
		return m.outbox, nil
	}
	if m.own != nil {
		return m.own, nil
	}
	pool, err := pgxpool.New(ctx, m.cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("connecting to postgres for maintenance: %w", err)
	}
	m.own = pool
	return pool, nil
}

func (m *mainDatabase) close() {
	if m.own != nil {
		m.own.Close()
	}
}

// startMaintenance runs the OAuth2 expired-token sweep and the audit partition upkeep, both against
// the main database (where /oauth/token and meta_audit_trail_entries live). An interval of 0 turns
// one off.
func startMaintenance(ctx context.Context, g *errgroup.Group, main *mainDatabase) error {
	if every := env.Int("OAUTH_CLEANUP_INTERVAL_SECONDS", 3600); every != 0 {
		pool, err := main.pool(ctx)
		if err != nil {
			return err
		}
		g.Go(func() error {
			scheduler.RunOAuthCleanup(ctx, pool, time.Duration(every)*time.Second)
			return nil
		})
	}
	if every := env.Int("AUDIT_PARTITION_INTERVAL_SECONDS", 86400); every != 0 {
		pool, err := main.pool(ctx)
		if err != nil {
			return err
		}
		monthsAhead := env.Int("AUDIT_PARTITION_MONTHS_AHEAD", 3)
		g.Go(func() error {
			scheduler.RunAuditPartitionMaintenance(
				ctx,
				pool,
				time.Duration(every)*time.Second,
				monthsAhead,
			)
			return nil
		})
	}
	return nil
}

func signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		shutdown.Wait()
		cancel()
	}()
	return ctx, cancel
}
