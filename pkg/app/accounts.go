package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/web"
)

// ownClientID is the id of the deployment's own OAuth2 client, at both sides.
const ownClientID = "workspaces"

// membersJob is the kind of the job that reports the members of a workspace (tenancy.MemberDirectory).
const membersJob = "metap.members"

// useProviders sets up signing in through the accounts service of the deployment (ACCOUNTS_*) and through Google
// (GOOGLE_*), and being that accounts service (Options.AccountsFor).
func useProviders(ctx context.Context, state *web.State, opts Options) error {
	secret := env.String("ACCOUNTS_CLIENT_SECRET", "")
	if opts.AccountsFor != nil {
		if secret == "" || state.PublicAppURL == "" || state.TokenSigner == nil ||
			state.JwksKeys == nil {
			return errors.New(
				"the accounts service needs ACCOUNTS_CLIENT_SECRET, PUBLIC_APP_URL and signing keys " +
					"that it publishes (JWKS)",
			)
		}
		if err := oauthserver.EnsureOwnClient(ctx, state.Pool, ownClientID, secret); err != nil {
			return fmt.Errorf("storing the client of the workspaces: %w", err)
		}
		state.OwnClient = &web.OwnClient{ID: ownClientID, IsWorkspace: opts.AccountsFor}
	} else if url := env.String("ACCOUNTS_URL", ""); url != "" {
		if secret == "" || state.PublicAppURL == "" {
			return errors.New("ACCOUNTS_URL needs ACCOUNTS_CLIENT_SECRET and PUBLIC_APP_URL")
		}
		state.Providers = append(state.Providers, &sso.Provider{
			Key:          sso.AccountsKey,
			Accounts:     true,
			Issuer:       strings.TrimRight(url, "/"),
			Internal:     env.String("ACCOUNTS_INTERNAL_URL", ""),
			ClientID:     ownClientID,
			ClientSecret: secret,
		})
		state.OnlyAccounts = !env.Bool("ACCOUNTS_KEEP_PASSWORDS")
	}
	if id := env.String("GOOGLE_CLIENT_ID", ""); id != "" {
		google := &sso.Provider{
			Key:          sso.GoogleKey,
			Issuer:       env.String("GOOGLE_ISSUER", "https://accounts.google.com"),
			ClientID:     id,
			ClientSecret: env.String("GOOGLE_CLIENT_SECRET", ""),
			Creates:      opts.AccountsFor != nil,
		}
		if google.ClientSecret == "" || state.PublicAppURL == "" {
			return errors.New("GOOGLE_CLIENT_ID needs GOOGLE_CLIENT_SECRET and PUBLIC_APP_URL")
		}
		state.Providers = append(state.Providers, google)
	}
	return nil
}

// memberDirectory is who wants to know the members of the workspaces, nil for nobody: only a deployment with an
// accounts service has a use for it.
func memberDirectory(state *web.State, opts Options) tenancy.MemberDirectory {
	for _, p := range state.Providers {
		if p.Accounts {
			directory, _ := opts.Lifecycle.(tenancy.MemberDirectory)
			return directory
		}
	}
	return nil
}

// reportMembers has each change of a workspace's members make a job in the same database, and all workspaces report once
// a night, which repairs what a lost job left. Without Options.Jobs nobody would do those jobs.
func reportMembers(state *web.State, opts Options) Options {
	directory := memberDirectory(state, opts)
	if directory == nil || opts.Jobs == nil {
		return opts
	}
	identity.OnMembersChanged(func(ctx context.Context, db identity.DBTX, tenant uuid.UUID) error {
		if tenant = tenantctx.Or(ctx, tenant); tenant == uuid.Nil {
			return nil
		}
		event, err := queue.Event(tenant, membersJob, tenant, struct{}{})
		if err != nil {
			return err
		}
		return events.Emit(ctx, db, event)
	})
	jobs := opts.Jobs
	opts.Jobs = func(state *web.State) (map[string]queue.Handler, error) {
		handlers, err := jobs(state)
		if err != nil {
			return nil, err
		}
		all := map[string]queue.Handler{membersJob: membersReport(state, directory)}
		maps.Copy(all, handlers)
		return all, nil
	}
	opts.Schedules = append(
		opts.Schedules[:len(opts.Schedules):len(opts.Schedules)],
		queue.Schedule{
			Kind: membersJob,
			Cron: "40 3 * * *",
			Over: 2 * time.Hour,
		},
	)
	return opts
}

func membersReport(state *web.State, directory tenancy.MemberDirectory) queue.Handler {
	return queue.Handler{Run: func(ctx context.Context, job queue.Job) error {
		pool, err := state.Router.PoolFor(ctx, job.Tenant)
		if err != nil {
			return err
		}
		var at time.Time
		// Before the list, so of two reports the later one never has the older list.
		if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
			return err
		}
		people, err := identity.People(ctx, pool)
		if err != nil {
			return err
		}
		return directory.ReportMembers(ctx, job.Tenant, at, people)
	}}
}
