# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What This Is

Metap is a metadata-driven platform. The core idea: entity behavior (fields, list views, validation, workflow) is declared once as metadata, and CRUD/list/workflow behavior is generated from it — but each concern (metadata, permission, query planning, workflow, outbox) is an explicit service with a fixed boundary, not a grab-bag helper.

When working **locally**, do not commit after completing a feature — keep the diff intact so I can review it first. In a **cloud/remote session, commit and push as normal**: the pull request is the review gate there, so holding the diff back only strands it in a container that gets reclaimed (clarified 2026-09-03 — this line used to read as an unconditional "never commit", which contradicts the repo's own cloud-session workflow and the stop hook that enforces it). **Telling the two apart** (clarified 2026-09-05, root `../CLAUDE.md` audit): a cloud/remote session is one running inside a container Claude Code itself provisioned for this task (ephemeral, reclaimed on exit) with a stop hook enforcing push-before-exit configured for it — not merely "the model is doing the work." A normal interactive CLI session against this checkout on the user's own machine is **local**, even for a long-running or autonomous task, and defaults to the root `../CLAUDE.md`-wide rule (never commit without being explicitly asked) unless that cloud-session signal is actually present. Making roadmap stay updated. Respond in Vietnamese.

**metap speaks HTTP/JSON only — GraphQL and gRPC removed (2026-11-21, roadmap 116 in `../metap-docs`).**
`pkg/grpcapi` (gRPC CRUD/actions/identity services, `proto/`, `pb/`) and `pkg/graphqlgateway` were deleted; every
gRPC/GraphQL mention below is history. Today:
- Entity CRUD is REST `/api/{entity}` (list, `?ids=` batch read, get, create, PATCH, DELETE, transitions, `POST
  /api/{entity}/aggregate`); `ids`, `expand`, `fields` are reserved query keys. Declared actions are `POST
  /api/{entity}[/{id}]/actions/{action}` (`{"input":{}}` in, `{"data":...}` out). Routes serve `State.RecordBackend()` —
  the service's `app.Options.WrapBackend` decorator when it has one, so a product's guards hold on REST.
- Typed (non-CRUD) operations are huma v2 operations (`pkg/web/typedapi.go`, OpenAPI at `/metadata/api.json`): the
  caller's account (`/me`, `/me/mfa*`, `/me/sessions*`, `/tenant-users`) and administration (`/admin/users*`,
  `/admin/invitations`, `/admin/roles*`, `/admin/permission-resources`, `/admin/service-accounts`, `/admin/api-keys/{id}`,
  `/admin/scope-members`, `/admin/audit*`, `/admin/support-grants*`, `/admin/owner*`, `/admin/sso`) in `ops_admin.go`, on the token issuer only
  (`State.Identity`). The services themselves are plain Go in `internal/admin` (request/response structs in `types.go`,
  failures are `*action.Error`, the caller comes from `admin.WithCaller`/`WithAuthenticator`); SCIM (`/scim/v2`)
  runs `admin.UserAdminService` in-process.
- **Who is calling** (rate limit, signup captcha, session IP) is `httpx.ClientIP(r, state.TrustedProxies)`: the TCP peer, unless
  the peer is in `TRUSTED_PROXIES` (CIDRs/IPs), then `X-Forwarded-For` read right to left skipping trusted proxies. Never read
  that header directly. Behind a reverse proxy or load balancer every user shares its address, so a service must list it in
  `TRUSTED_PROXIES` or the portal shares one rate-limit bucket (`RATE_LIMIT_PER_MS`/`RATE_LIMIT_BURST`). The limiter forgets a caller
  silent for a minute and tracks at most 100,000 at once (`pkg/web/middleware`).

- **Secure by default** (2026-11-28, roadmap 124): session/CSRF/SSO cookies are `Secure` unless `COOKIE_SECURE=false` (plain-http
  development only). A password attempt is counted (`claimAttempt`, one `UPDATE`) before the password is looked at, and a locked
  identity's password is not judged: sign-in then answers `invalid_credentials`. SAML and OIDC sign-ins are bound to the browser
  that started them. Every `EntityAction` declares `Requires`, `Roles` or `AnyMember`, or the metadata does not compile.

**`docs/` moved to a separate repo, `../metap-docs` (2026-08-31, `docs/roadmap.md`
in that repo).** Every `docs/...` path mentioned anywhere below in this file, in `README.md`, or in
any `crates/*.rs` doc comment (150+ occurrences, none rewritten — see that phase entry for why) now
resolves relative to `../metap-docs` instead of this repo, i.e. `docs/roadmap.md` means
`../metap-docs/docs/roadmap.md`. "Making roadmap stay updated" above means that repo's
`docs/roadmap.md`, not a file in this one.

**Frontend verification policy (set 2026-08-11):** do not self-verify FE changes with browser automation (Playwright or similar) — write the code, run typecheck/lint, then report done and hand it to the user to check themselves in the browser. This overrides the general instinct to browser-test UI changes before declaring them complete.

**Docs language policy (set 2026-08-10, all of `docs/` translated to Vietnamese same day):** write docs and project artifacts in Vietnamese for now — this is a deliberate temporary policy while the team is still small, revisit and switch to English once the project takes on non-Vietnamese-speaking contributors. Technical terms stay in English inside Vietnamese prose: code identifiers (crate/package/function/type names, file paths, commands, flags), proper nouns/product names (PostgreSQL, RabbitMQ, axum, sqlx, Rust, React, TypeScript, Docker, JWT, ...), and this project's own glossary/framework vocabulary (`docs/architectures/12-glossary/00-index.md`'s entries — Entity, Tenant, Outbox pattern, EventBus, Workflow transition, Keyset pagination, RBAC/ABAC, etc. — plus arc42/C4 section-name vocabulary like "Building Block View", "ADR"). Code identifiers, comments, commit messages, and CLAUDE.md itself stay in English regardless of this policy.

**Go conventions added the same pass (2026-11-07) — follow these for new code:**
- **Tests: unit vs. integration.** Anything needing real Postgres/Redis carries
  `//go:build integration` and gets its database from `pkg/testkit` (`testkit.NewPostgres(t)` —
  a fresh database per call, cloned from a template migrated with the embedded `migrations.FS`;
  `WithSearchPath(...)` option; `NewDatabaseURL`/`NewEmptyDatabaseURL`; `RedisURL`; `SeedRole`).
  testkit **fails, never skips**, when the service is unreachable. `go test ./...` = unit only (no
  services needed); `go test -tags integration ./...` = everything (`docker compose up -d postgres
  dragonfly`, `REDIS_URL=redis://127.0.0.1:6379`; testkit defaults to the compose Postgres on
  `localhost:5433`, override with `METAP_TEST_DATABASE_URL`/`DATABASE_URL`). Never hand-roll a
  per-package `testPool` again, and never rely on another test having created a table — each
  test's database starts from migrations only (the move to per-test databases surfaced exactly
  one such hidden dependency, `web`'s OAuth2 test needing `entities.test_orders`).
  Gotcha baked into testkit: `CREATE DATABASE ... TEMPLATE` does not copy `ALTER DATABASE ... SET`
  settings (migration 0028's `search_path`), so testkit re-applies them to each clone.
- **Assertions: testify** (`require`/`assert`) for new and touched tests; no bulk rewrite of
  existing ones.
- **Test doubles: a fake when the test needs behaviour, a mockery mock when it only checks a call
  (2026-12-15).** A double that must *remember* (store then read back, enforce uniqueness, record what
  was published) is a hand-written in-memory fake or spy, as `docs/guides/02-admin-slice-template.md`
  describes; a mock there is longer and ties the test to call order (tried on `EventBus` and
  `events.Tx`: no shorter). Every such double carries `var _ Iface = (*Fake)(nil)` right after its
  type, so an interface change fails to compile. A seam that is only "was it called, with what, did it
  fail" (`action.TxBeginner`, `action.PermissionChecker`, `action.Backend`) uses a generated mock.
  Do not convert a fake to a mock for its own sake. Generated mocks: mockery v3, testify template (`.mockery.yml`, `go generate ./pkg/action/...`; the
  version is pinned in the `//go:generate go run ...@v3.8.1` line so no tool dependency enters
  `go.mod`). Package-private mocks → `mocks_test.go` beside the interface; mocks downstream repos
  need → an exported `<pkg>mock` package (`pkg/action/actionmock.Backend`, used by `../waap`).
  Define small interfaces at the consumer (`action.TxBeginner`, `action.PermissionChecker`,
  `query.TenantScoper`) and accept them in constructors — concrete types still satisfy them.
  Never mock pgx/SQL; database behavior is an integration test.
- **`pkg/kit/httpx` is the one HTTP baseline (2026-11-14, audit P0):** `NewServer`/`ServeContext` apply read-header/read/idle timeouts (slowloris), `DecodeJSON`/`DecodeJSONOrFail` bound a JSON body (1 MiB default, 413 `payload_too_large`), `WriteJSON`/`WriteError` are the one `{"error":{code,message}}` shape, `Recover` and `MaxBody` are middleware, `SecretEqual` compares shared secrets in constant time and `BearerToken` parses the header. Any listener — including ones not built on `pkg/web` — uses these rather than a local copy; `web.DecodeJSONBody` is the handler-side form and every route that takes a JSON body goes through it (never `json.NewDecoder(r.Body)` directly). `Recover` sits just inside the `httpx.RequestContext` middleware in `BuildRouter`, so a recovered panic still carries `x-request-id`/`requestId`. Attachment uploads are capped by `ATTACHMENT_MAX_BYTES` (default 25 MiB, 413 beyond), webhook responses are read at most 1 MiB, and `S3ObjectStore.Get` refuses an object over `MaxGetBytes` (256 MiB) — never `io.ReadAll` an untrusted or unbounded body without a limit.
- **Errors: `*action.Error`, not a result struct (2026-11-14, audit P1).** `action.Service`/`action.Backend` return `(T, error)`; a business failure (404, 403, 409, 400 with field errors, ...) is a `*action.Error{Status, Code, Message, FieldErrors}` that implements `error`, and a plain error is an internal one. `action.ServiceResult`/`IsOk` no longer exist. Handlers map the error once: `web.Error(w, err)` (plain handlers), `apiErr(err)` (typed huma operations), `recordclient` turns a sibling's error envelope back into the same `*action.Error` (`FieldErrors`/`Details` kept), and `action.AsError(err)` for anything else; never hand-roll a status/code switch or a `Message *string` unwrap. `List` returns `action.ListResult{Data, Page}`; `CheckRecordPermission` returns only `error`.
- **Entity declaration: one DSL, one registration path (2026-11-14, audit P1).** Declare fields with
  `pkg/metadata/dsl.go` — `metadata.NewField/EnumField/RefField(...)` plus chainable `.Require().Index().Sort().Search().Uniq()`
  (each returns a copy), `metadata.Transition(...)` for an unguarded workflow transition, `metadata.Ptr(v)` for optional
  members. Never write a local `field/enumField/refField/boolPtr/strPtr` helper again (four divergent copies existed in
  `../waap`). Register an entity once, from an `init()` next to its definition (`metadata.SubmitEntity`); `app.Main`
  registers every submitted entity and reconciles them in dependency order (`MetadataRegistry.Definitions()`: a Reference
  target first, ties by name) — `app.Options.Entities` is now only an explicit override, normally empty. A service's
  `main.go` therefore blank-imports its entities package instead of listing entities by hand.
- **Events: `pkg/events` is the one place that knows a topic or a payload (2026-11-14, audit P1).** Build a topic with
  `events.WorkflowTransitioned(entity)` / `events.Record(entity, action)` and subscribe with `events.AnyTransition` /
  `events.RecordPattern("waf.*", "")`; classify a received routing key with `events.ParseTopic` and decode with the typed
  payloads (`events.Transitioned`, `events.RecordEvent`, `events.Envelope`, `events.Decode[T]`) — never concatenate or
  `CutSuffix` a topic, never unmarshal into `map[string]any`. Platform payloads carry `"v"` (`PayloadVersion`); adding a
  field is not a bump, renaming/removing is. A service publishes its own domain event with `events.Emit(ctx, tx, events.Event{
  Topic, AggregateType, AggregateID, Payload})` in the business transaction (topic validated: namespaced, no wildcards, not a
  platform lifecycle topic) — never `infra.OutboxEvent` by hand, never RabbitMQ directly. In a consumer use
  `event.AckLogged()` / `NackLogged(requeue)`, never `_ = event.Ack()`: a failed ack means redelivery, so handlers stay idempotent. An event carries a stable identity (the outbox row's id, set as the AMQP `MessageId` by `eventbus.WithMessageID`, kept across retries; `ConsumedEvent.MessageID()`), so a consumer that must not act twice keys on it: `cron_job_runs.trigger_event_id` with a unique `(job_id, trigger_event_id)` index (migration 0060) makes a redelivered event start no second run.
- **A list or aggregate filter that is not allowed is a 400, never dropped (2026-11-28).** `query.PlanList` allows the list
  view's `Filters` (the named view, else the first), `PlanAggregate` the union of every view's; anything else is
  `UnknownFilterError` -> `validation_failed` naming the field. Dropping it answered with *more* records than asked, so
  code filtering for "this tenant's"/"this domain's" records acted on all of them. Code that filters on a field declares
  it there, including server-side lookups. This also covers `bulk_query_action`/`workflow_transition` job filters.
- **A cron run is claimed before it runs (2026-11-28, migration 0061).** `cron.ClaimRun` sets a lease token with an expiry
  in one conditional UPDATE; `scheduler.Execute` renews it while the job runs, cancels the job if it is lost, and records
  through `cron.FinishClaimedRun` (result and retry in one transaction, only by the holder). A delivery whose run is held
  is `ConsumedEvent.Defer`red (`cron.executor.retry.1`, 15s), never acked away. At least once, not exactly once.
  Direct jobs and resumed chains run in the background, `CRON_DIRECT_CONCURRENCY` (8) at a time; Direct stays
  fire-and-forget. Migrate before starting a new scheduler.
- **`pkg/bootstrap` — first-run roles, grants and initial accounts (2026-11-14
  in `../metap-docs`).** Declare `bootstrap.Bootstrap{Roles, Grants, Users}` in Go next to the entities
  (`bootstrap.Submit` from an `init()`, gathered by `Collect`), apply with `bootstrap.Apply(ctx, Deps, tenantID, b, Options{Production})`.
  **Additive only**: a policy row is created only when no identical basic one exists, an existing account is never touched
  (password and roles included) — never turn this into a sync that overwrites or deletes (`SyncBasicPolicies` does that, on purpose
  not used). Wildcard entity patterns (`*`, `waf.*`) are expanded against the registry at apply time into concrete rows; a pattern
  matching nothing is an error. Passwords come only from `SecretRef` via a `PasswordSource` (env var by default) — no default
  password; `Production` makes a missing one for a new user abort before anything is written. Wiring: a product ships one tiny binary that
  blank-imports its services' entity/bootstrap packages and calls `app.BootstrapMain` (one-shot, like `db-migrate`; env
  `BOOTSTRAP_TENANT_IDS` = ids or `all`, `BOOTSTRAP_FILE` = JSON overlay via `bootstrap.LoadFile`, `NODE_ENV=production` makes a
  missing password fatal); `app.Run` applies it itself only when `BOOTSTRAP_ON_BOOT=true` (single-service products — with several
  services two could race and create the same policy); `dev-tools apply-bootstrap <tenant> <file> [entity.json...]` applies a JSON
  declaration; `provision-tenant` prints the follow-up. `bootstrap.ScopedIdentity` resolves a dedicated_db tenant's own database.
  Policies carry no `source` marker, so an admin-deleted bootstrap policy comes back on re-run.
- **Entity actions — declared, served over REST (2026-11-14, transport changed to REST
  2026-11-21 by roadmap 116).** A named operation that is neither CRUD nor a workflow transition (verify DNS, run a scan,
  correlate) is declared once on its entity (`EntityDefinition.Actions`: `Name` camelCase, `Scope` record|entity), registered with
  `action.Registry` through `app.Options.Actions` (boot refuses a declared action with no handler), and served at `POST
  /api/{entity}/{id}/actions/{action}` (record scope) or `POST /api/{entity}/actions/{action}` (entity scope); an undeclared
  action or the wrong scope is 404 `action_not_found`. A handler must read/write through a `action.Backend` with `call.RC` — it
  adds no permission of its own, so an action can never do more than the caller could with plain CRUD *on records*; an action that does something else (probes an address, calls a service) declares `EntityAction.Requires` (`read|create|update|delete|transition`, checked on the entity before the handler runs) or authorizes itself — signed in is not enough. `recordclient.Client`
  implements `action.Invoker` for calling a sibling's actions.
- **Names are declared once (2026-11-14).** Error codes come from
  `pkg/kit/errcode` (`errcode.ValidationFailed`, `RecordNotFound`, ...), never a quoted string; `ServiceError` constructors take
  `http.Status*`, not a number; the admin role and policy action names are `permission.RoleAdmin` / `permission.PolicyAction*`;
  the JWT clock-skew tolerance is `jwks.DefaultLeeway`. A new code, role, action or tunable goes in that one place first.
  **`pkg/kit/standard` (wave 2)** holds the rest of what services must agree on: timestamp layouts (`TimestampMillis`,
  `TimestampNanos`, `NowRFC3339()`), header and media-type names (`HeaderContentType`, `MediaTypeJSON`, `BearerPrefix`, ...),
  Postgres schema names (`SchemaMetadata`/`SchemaControl`/`SchemaPublic`) and slog attribute keys (`LogError`, `LogTenantID`, ...);
  `errcode` also carries the OAuth2 protocol codes (`OAuthInvalidClient`, ...). Never retype `"Content-Type"`,
  `"application/json"`, a `time` layout string or `"error"` as a log key.
- **A `table_name` may carry no schema (2026-12-01).** `"waf_zones"` lives in the connection's `current_schema()`, where `CREATE TABLE`
  puts it, so one set of definitions (and one generated migration, which then has no `CREATE SCHEMA`) serves a schema per tenant.
  `Introspect` reads only the current schema, never a same-named table further down the `search_path`; a reference's table is qualified
  like the referencing one; a bare name may not start with `meta_` or be `records`. Open for schema-per-tenant: a `searchable` field
  needs pg_trgm's operator class on the `search_path`, and `tenancy.Router` sets it to the tenant's schema only.
- **Handlers in two layers, audit written atomically (2026-11-24, roadmap 120 section 2.8 and 122 in `../metap-docs`).** `pkg/action` has an
  explicit layer (`action.Custom` with `a.Decode`, `a.LoadRecord`, `a.Step`, `a.Audit`, `a.Emit`: every step is a line in the handler)
  and generic shortcuts (`action.Record`/`action.Entity`) built on it; `action.Unit` is the entity-independent core (caller, tenant, `Step`,
  `AuditEntry`, `Emit`, `Close`) for operations that are not entity actions. `Emit` is valid only inside a `Step` (`ErrEmitOutsideStep`),
  steps do not nest. An audit entry is no longer written after the commit: `action.Service` writes and `Step`s put it in the outbox in the
  write's own transaction (`audit.Enqueue`, topic `audit.entry`, never sent to the broker), and `audit.Drain`/`RunDrain` move it into the
  tenant's hash chain, idempotently (`PostgresStore.Move` writes a batch in one statement and deletes its outbox rows in that transaction; the outbox row id is the entry id). Several new records that belong together go through `action.Creator` (`CreateAll`), one trip to Postgres. `app.Run` and `cmd/outbox-publisher`
  run the drain (`AUDIT_DRAIN_DISABLED=true` turns it off; of dedicated tenant databases `app.Run` drains those in use, and looks at the
  others every `AUDIT_DRAIN_SWEEP_SECONDS`, 300; handled outbox rows go after `OUTBOX_KEEP_DAYS`, 7); audit is therefore eventually consistent (poll 500 ms), and a test that reads it
  right after a write calls `audit.DrainAll`. Every `internal/admin` slice writes its entry in the change's transaction (`kernel.Change` with the Sink `app.Run` builds);
  the Fallback auditor (`kernel.WriteAudit`) only serves a service built without a Sink, and logs a failed write instead of dropping it.
  **Audit partitions are kept by every process that drains** (2026-12-11, audit 129 #4): `audit.RunPartitionMaintenance` runs from `app.Run` and
  `cmd/outbox-publisher` as well as `cmd/cron-scheduler` (`AUDIT_PARTITION_INTERVAL_SECONDS`, 0 = off; `AUDIT_PARTITION_MONTHS_AHEAD`, 3), under an
  advisory lock so only one process creates a month at a time; a product without the scheduler (waap) no longer fills the default partition. `app.Run` does the same for the dedicated databases of tenants in use (`audit.RunTenantPartitionMaintenance`).
- **Invariants of the platform features** (details and history: `../metap-docs/docs/reference-nen-tang-ghi-chu.md`):
  - *Tenancy.* A database holds one tenant and no table has a `tenant_id`; the tenant is only a routing key (`RequestContext.TenantID`,
    `tenancy.Router`; `tenantctx.From(ctx)` = `X-Tenant-ID` header, else the tenant of the Host (`Options.Lifecycle`), else `State.DefaultTenant`). metap keeps no tenant registry: it is
    `app.Options.Registry`, and the workspace's name, deletion and hostname map are `app.Options.Lifecycle` (nil = `NoLifecycle`, 501
    `not_supported`). Accounts, sessions and the audit chain are in the service's
    own database, or in each tenant's with `IDENTITY_IN_TENANT_DATABASE=true` (needed with `../tenant-manager`): reach them through
    `Router.IdentityDB()`/`IdentityPool`, never `SharedPool()`. They follow `tenantctx`, so once a caller is known the context must
    carry the token's tenant (`withCaller`, `authed`, `kernel.WithCaller` do it), never the header's. Only `tenancy.ErrWrongState` from a lifecycle is a state conflict (409). Config shared by every tenant is the
    operator's, read from the environment at start (`LevelOperator`); a tenant's own is in `meta_tenant_configs`. `platform_admin` is just a
    role name a tenancy service checks; it opens no route here.
  - *Accounts and sessions.* `metadata.users` is the account, one per tenant. Every sign-in ends in `signin.Service.Issue`, which writes
    a `meta_sessions` row and mints a token carrying its `sid`; a revoked or missing row is 401 `session_revoked`. API keys (`mk_`,
    SHA-256 only) and service accounts authenticate AS their member. Any password-only path must refuse an account with a second factor
    of any kind (`identity.SecondFactorsOf`/`MFAEnabled`: TOTP or a registered security key; `identity.VerifyCredentials`); one lockout
    (`meta_mfa_guard`) covers every way of checking a second factor, and recovery codes belong to the account, not to the TOTP row; the TOTP secret is sealed at rest with `SECRETS_ENCRYPTION_KEYS`. SSO is OIDC/SAML through
    connections (`meta_sso_connections`, roadmap 133): an address goes to the connection that proved its domain, and a provider's
    subject is tied to a member per connection (`meta_user_identities`, `identity.FindLinkedMember`), never by `meta_users.external_subject`
    (that column now serves service accounts and OAuth2 principals only). A provider's say-so about an address counts only for a domain its
    own connection proved. The routes and `/admin/sso` from before connections act on the oldest tenant-wide connection of each protocol
    until v2. "Enforced" is per connection and refuses the password and passkey of addresses in its verified domains only (`sso.SSOEnforcedFor`); the owner keeps password sign-in. Connections are managed at `/admin/sso/connections*` (level `access.ScopeAdmin`). A connection with a scope is run by that scope's admins
    (`access.AdminOfScope`; another scope's connection is a 404 to them), gives its roles inside the scope only, never takes over a member with
    access beyond the scope, and proves a released domain afresh. A scoped admin is still no tenant admin anywhere else. A passkey (`passwordless` key, user verified) signs in with no password and no second step; SSO enforced closes it like the password (`auth.passkeyLoginEnabled`, `auth.webauthnEnabled`). Never build a session by hand.
  - *Roles scoped to a resource set.* Access is the OR of role groups (tenant-wide plus one per scoped role set); evaluate record
    policies per group, never with the union of every role a user holds (`TestScopedRoleDoesNotLeakAcrossScopes`). Use
    `snapshot.CanAccessRecord`, `PlanAccess` + `query.WithAccessPlan`, `CanCreateInScope`. A scoped `admin` is not a tenant admin.
    A product may replace the scoped roles a caller was assigned with those that count (`app.Options.ScopedRoles`, run per request, never
    cached): checks read `ScopedRoles`, screens read `GrantedScopedRoles`.
    A scope's admin manages who is in it, and in the scopes lying in it (`app.Options.ScopeParent`), at `/admin/scope-members` only: ask
    `kernel.Gate.AdminOf`, and never show them an invitation link (whoever opens it owns that address).
    What they invite is limited (`kernel.Config.InviteLimits`, `INVITES_PER_ADMIN`/`INVITES_PER_ADDRESS`, 429 `invite_limit`), a workspace admin is not.
    With `app.Options.PeopleScopes`, `GET /tenant-users` shows a caller who holds no tenant-wide role only the people of the scopes it
    returns; any new route that lists people to non-admins must apply the same rule (`account.Service.visible`).
  - *Permissions without an entity.* Declare a resource with `permission.DeclareResource`; enforce with `PermissionService.CheckResource`.
  - *Audit.* The chain is tamper-evident: `metadata.audit_entry_hash` is the one definition of the hash (never recompute it in Go) and
    the table is never pruned. Entries go through the outbox in the write's transaction (`audit.Enqueue`) and `audit.Drain` moves them
    into the chain (eventually consistent; tests call `audit.DrainAll`). Every admin change goes through `kernel.Change`.
  - *Owner, support, SCIM.* The owner (`is_owner`) cannot be disabled, demoted or reset by other admins (`owner_protected`). Support
    access is a time-boxed service account with one granted role, attributed in the audit trail. SCIM is a skin over the admin
    services; never reimplement a rule in it. SCIM Groups are the tenant-wide roles (`displayName` = role name, members via
    `users.AssignRole/RevokeRole`, create/delete via `roles.Create/Delete`).
  - *Credentials and secrets.* A tenant credential's value lives under `secrets.TenantCredentialRef(tenant, id)`, derived from the row,
    never typed; values are write-only and never in the audit trail. Every binary that reads tenant secrets builds `secrets.Manager`.
  - *Virtual entities* (`pkg/virtual`): access is explicit (`AccessByEntity`, ...), no record- or field-level policy applies, writes
    are not atomic with their audit.
  - *Dead code* is deleted, not kept "for later": the policy cache, `HandlerRegistry`, `action.Gated`, and `RunMigration` are gone.
- **Package layout** (older names in dated notes or in `../metap-docs` are history). `pkg/kit` (stdlib-only: `env`, `shutdown`, `httpx`
  with `httpx/router`, `errcode`, `standard`) · data core `metadata`, `permission` (+`rolestore`, `policypg`), `query`, `workflow`,
  `audit`, `action` (record service, declared actions, `*action.Error`; was `crud`), `reconciler`, `virtual` · `tenancy` (router,
  registry and lifecycle interfaces) · `auth/` (`identity`, `jwks`, `sso`, `oauthserver`, `captcha`, `mail`, `workspace`, `webauthn`: relying-party ceremonies behind `Ceremony`, tier 2) · `messaging/`
  (`outbox`, `eventbus`, `events`, `notify`) · `jobs/` (`cron`, `scheduler`) · `secrets` (dependency-free; cloud stores, `Manager` and
  `Build` in `secrets/backend`) · `config` · `db` (`Connect`, `db/migrate`) · `web` (the whole HTTP side in one package, with
  `web/middleware`) · `recordclient`, `app`, `bootstrap`, `testkit`. `internal/`: route groups `attachmentroutes`, `cronroutes`,
  `dashboardroutes`, `oauth2routes`; `admin/<slice>` (`users`, `account`, `roles`, `policies`, `owner`, `ssoconfig`, `credentials`,
  `settings`, `support`, `trail`, `tenants`, `apikeys`, `mfa`, `sessions`, `preferences`, each `types`/`rules`/`pgrepository`/`service` (each slice names its interface after itself (`MFARepository`, `UserRepository`, `SignInRepository`, ... so a search finds one), declared in `service.go` beside the service that uses it; the Postgres one is `PgMFARepository`, `PgUserRepository`, ... in `pgrepository.go`, and `var _ MFARepository = (*PgMFARepository)(nil)` checks it at compile time)
  over `internal/admin/kernel`; a slice never imports another, `rules.go` imports neither pgx nor `net/http`; template:
  `docs/guides/02-admin-slice-template.md`); `signin`, `scim`, `access` (who an administrative operation lets in), `authctx` (token, API key
  or session to a RequestContext). Never add a function that only calls another with the same arguments; export the one that does the
  work. Code that writes an API needs `web` (routes; `web.Respond`, `web.Error`) and `action` (services; `action.Invalid/BadRequest/
  Forbidden/NotFound/Conflict/NewError`).
- **Which way to write an HTTP operation.** Take the first row that fits; the others exist for what it cannot do.

  | Need | Write |
  |---|---|
  | Read or change records | No handler: declare the entity. Extra rules: `app.Options.WrapBackend`; records kept elsewhere: `ExternalEntities`. |
  | Any other operation, in metap or a service | A declared action with `pkg/action`. Start with `action.Custom`; `Entity`/`Record` only when decode (and read) then one function is all of it. |
  | A service's own declared action, when the logic is a method that takes the caller (and an id and input) | Either way serves the same URL `POST /api/{entity}[/{id}]/actions/{action}` and the same gate. **Registry** (`app.Options.Actions` + `action.Registry`, `action.Custom`/`Record`/`Entity`): metap decodes, authorizes and audits; use it when the handler works through `a.Records`. **Own route** (`web.CanRunAction` + `web.RecordAction`/`CollectionAction[With]` in the service's `routes.go`, as `../waap` does): use it when the logic is a plain service method with its own dependencies and no `action.Unit`. Never both for one action; `CanRunAction` tells `app.Run` the action is served. `web.Record*Action` and `action.Record` are different things. |
  | Something an action cannot express (another kind of credential, a body that is not `{"input": ...}`, a response that is not `{"data": ...}`) | A service: a route in `app.Options.Routes` through a `web` access gate. In metap: a `mountXxx` or `xxxroutes` handler through `AccessGroups`. |
  | metap administration, account and platform operations | A typed operation (`adminOp`/`adminNoContent`) with its level in `operationAccess`, logic in an `internal/admin/<slice>`. Not available to services. |
  | A protocol with its own routing and error shape (SCIM) | An `http.Handler` mounted through a gate. |

  Inside an action read and write through `a.Records`, never a backend taken from the state, so `actiontest` and the
  backend the service chose both apply. Do not register a `action.CallHandler` by hand unless `pkg/action` cannot do it.
  A handler writes no SQL: put the query in the package that owns the table. A new hand-written route in metap takes what it uses, not the
  `State`: a constructor over the services it calls (`listWorkflowEvents(crud, perms, router)`), or, for a group that shares
  them, a method on a small routes struct built in the mount function (`signinRoutes`, `recordRoutes`). Only route
  composition (`mount*`, `register*Operations`, `BuildRouter`) and the access middleware read `*State`.
- **`AUTH_CONTEXT_ENTITY` (fixed 2026-11-28; before that the setting did nothing, so policies on context attributes
  were judged without them: a deny never matched).** With it, policy conditions read the fields of the record of that
  entity whose `userId` is the caller (`pkg/app/authcontext.go`). The boot fails when the service does not store the
  entity or it has no `userId` field, so set it only on a service that does. A request is refused when the attributes
  cannot be read (503 `auth_context_unavailable`) or the member has more than one such record (403
  `auth_context_ambiguous`), never with a 401, which clients take for a dead session. Fields named `tenantId`, `userId`, `roles`, `functionId`,
  `oauthScope` or `oauthClientId` are not taken from the record. Any write through the service drops the cached
  attributes of the members the record names before and after (when the surrounding unit of work commits); a change by
  another process or by plain SQL shows within `AUTH_CONTEXT_CACHE_TTL_SECONDS` (default 30, 0 to 3600, 0 = no cache).
  **Still true of the policy engine, so write policies for it:** a member with no record has no attributes, and a
  missing attribute is `null`, which an `eq` never matches and a `neq`/`notIn` always does. Prefer allow rules that
  require a value over deny rules that test one, and let only trusted roles write the context entity.
- **Migrations are run by a person (2026-11-28, `../metap-docs/docs/migrations.md`, roadmap 126).** `app.Run` never changes
  the schema: it checks the platform's migrations, the service's own (`app.Options.Migrations`) and every entity's real table,
  and refuses to start when something is missing (`ErrSchemaNotReady`). `<service> migrate generate` writes up/down SQL from
  `reconciler.Generate` against the committed `schema.snapshot.json`, with no database; `migrate up/down/status/baseline`
  runs it (`pkg/db/migrate`). The platform migrations are 0100-0108 (0000-0073 were squashed into 0100-0103, ADR-131; a database migrated by the old files runs `db-migrate adopt` once, and `RunFS`/`Require` refuse it with `ErrLegacyHistory` until then); every platform migration needs a `.down.sql` (a test enforces it). `reconciler.Reconcile`
  is for tests and tools: never call it from a boot path. Every statement elsewhere in this file about reconciling or
  migrating at boot is history.
- **What the HTTP side refuses on its own (2026-11-28).** `app.Run` does not start a service with a route outside the access
  groups (or in two of them): register it through `web.Public`/`Authenticated`/`Admin`/`PlatformAdmin`/`SelfAuth`. An action's
  body is `{"input": {...}}` and any other key is a 400 (it used to be dropped, running the action with no input). A route with
  a new HTTP method needs that method in `BuildRouter`'s CORS list (`TestThePreflightAllowsEveryMethodARouteUses`).
- **A service with one database and no tenants (2026-11-30, roadmap 128 P1-B).** `app.Options.SingleDatabase` (or `TENANCY_MODE=single`) builds `tenancy.NewSingleDatabaseRouter`: a Router whose registry has a row for nobody, so every tenant id resolves to the one database and `control.tenants` is never read (a suspended row is ignored). It is the seam a tenancy repository replaces: a product with a database per tenant brings its own registry through `tenancy.NewRouter`. The tenant id is still a value everywhere (identity and `tenant_id` columns are removed in later phases of roadmap 128).
- **One HTTP router and a layered HTTP side (roadmap 118, 2026-11-23, done).** `pkg/kit/httpx/router` is a thin layer over the standard `http.ServeMux` (`"GET /items/{id}"`, `r.PathValue`) adding only middleware groups (`Group`, `Labelled`), `Mount` under a prefix, the standard error envelope for 404/405, `Err` for handlers that return an error, and `Routes()`. Standard-library-only, so the edge and the analytics API use it too. **Never `chi`, never a bare `ServeMux`** (depguard `one-router`). Three layers, one direction (depguard `application-below-transport`, `transport-no-driver`): **transport** (`pkg/web`: decode, cookies, redirects, status, JSON; holds the pgx pool only as a handle) → **application services** (`internal/admin` users/roles/policies/config/preferences/credentials/SSO config…, `internal/signin` password sign-in, second factor, tenant switch, password change, invitation, reset, signup, finishing an SSO sign-in, `action`, `identity`; plain Go, failures are `*action.Error`) → domain/store. **Access is declared once per route group**: `web.AccessGroups(r, state)` returns `Public`, `Authenticated`, `Admin` (middleware resolve the caller once; read it with `web.RC(r)`) and `SelfAuth` (typed huma operations and SCIM, which authenticate per operation, and the OAuth2 client endpoints). Every route must sit in exactly one such group — `TestRouteInventory` fails otherwise, and `pkg/web/testdata/routes.golden` records each route's rule (`UPDATE_GOLDEN=1 go test -tags integration -run TestRouteInventory ./pkg/web` regenerates it, with `api.golden.json`, the typed-operation OpenAPI). New JSON endpoints are typed operations over an `admin` service (`adminOp` in `ops_admin.go`); a handler is hand-written only for cookies, redirects, streams, uploads or a public Host-header read. A new sign-in path ends in `signin.Service.Issue` (never build a session by hand). The OIDC/SAML start/callback exchange (`signin.OIDCStart/OIDCCallback/SAMLStart/SAMLACS`), session renewal (`signin.Renew`) and `/auth/token` are in `internal/signin` too; the SCIM handler is `pkg/web/scim.go` (a REST skin over `admin.UserAdminService`), so `internal/admin` holds no HTTP handler.
- **`pkg/kit/*` is standard-library-only** (`env`, `shutdown`, `httpx`, `errcode`, `standard`), usable by code not built on the platform
  (`../waap`'s edge and analytics API import only these); depguard rejects any other import there. `httpx` holds CORS, security
  headers, cookie/CSRF constants, the error body, request ids, trace context, `RequestContext`, `ServiceTokenSource`; the parts that need a
  third-party library (`MetricsRegistry`, `RateLimit`) are in `pkg/web/middleware`.
- **`pkg/secrets` is dependency-free; the cloud stores are in `pkg/secrets/backend`** (`backend.NewManager`/`Build`), so only a binary that
  builds one links an AWS/GCP/Vault SDK. `VaultStore` targets OpenBao (`VAULT_*` variables, same API as HashiCorp Vault); its integration
  test needs `VAULT_ADDR`/`VAULT_TOKEN` and runs in `e2e-manual.yml`.
- **Optional HTTP route groups are their own packages** (`internal/{oauth2routes,cronroutes,dashboardroutes,attachmentroutes}`, each with
  `Mount`). `web.BuildRouter(state, cors, mounts...)` serves the core groups plus what is passed; `app` passes `DefaultModules()` unless
  `Options.Modules` says otherwise. Modules use the exported helpers of `pkg/web`; `web`'s own tests are an external `web_test` package.
- **`pkg/storage` is the `ObjectStore` interface only; S3 lives in `pkg/storage/s3store`.**
  Before this, the HTTP side imported `storage` and so linked the AWS SDK (69 packages) into every
  service, although nothing constructs an S3 store yet. `storage.ScopedKey` is the shared
  tenant-prefixing rule every `ObjectStore` implementation must use.
- **All tests use testify** — every `t.Fatal`/`t.Fatalf`/`t.Error`/`t.Errorf` was rewritten to
  `require`/`assert` (2026-11-07, by a type-aware AST rewrite: `error` → `NoError`/`Error`,
  untyped constants → `EqualValues`, pointers → `Same`, `a || b` → sequential `require`s; an
  `if` whose failure message has side effects, e.g. reads a response body, keeps its `if` with
  `require.FailNow` inside so the side effect still only runs on failure). Don't reintroduce
  bare `t.Fatal`.
- **Token auth: one JWKS issuer, everyone else verifies.** `app.BuildTokenAuth` has three modes: issuer (`JWKS_KEYS_DIR`: signs EdDSA with
  the `signing-kid`, serves `/.well-known/jwks.json`), verifier (`JWKS_URL`: never signs; `/auth/login` and `/auth/token` answer 501
  `not_token_issuer`), legacy static RSA. `AUTH_JWT_PUBLIC_KEY_PATH` keeps kid-less RS256 tokens verifying during a cutover. Both paths set
  `RequestContext.ForwardedBearerToken`, so a service calling a sibling (`recordclient`) acts as the caller; never mint a token on a
  caller's behalf. Rotation needs no restart (`jwks.WatchKeyDir`, `SignerStore`; `JwksClient` refetches an unknown kid at most every 5 s).
  Tooling: `dev-tools gen-jwks-key <dir> [kid]`, `JWKS_KEYS_DIR=<dir> dev-tools mint-token`.
- **`pkg/app` — the service bootstrap** (`app.Main(app.Options{Name, Entities, WrapBackend,
  ExternalEntities, Actions, Routes, Configure})`): config → pool → router → permissions → JWT keys → metadata
  → check the schema is migrated (never changes it) → CRUD+audit → wrapped backend +
  actions → HTTP (REST only since roadmap 116). This *is* the `metap-app` equivalent the paragraph above says was skipped — `../waap`'s
  three management-plane services needed it (each `main.go` was ~150 copied lines, now ~20).

**Entity fields are native typed columns, no `data jsonb`.** Each field of an `EntityDefinition` is its own typed nullable column
(`FieldKindSQLType`); `code`/`status` are framework columns. `RecordDto.Data` is still a JSON object: the JSON/column translation lives in
`pkg/action/record_sql.go`, and `pkg/query` compares typed columns (casting bound text). Read-back differences: `datetime` in Postgres ISO
form (`+00:00`), `money` with 4 decimals, a NULL column is an absent key. A table that still has `data` is refused
(`reconciler.ErrLegacyDataColumn`); move it with `dev-tools migrate-to-native-columns` (snapshot first). Integration tests build their
tables through the reconciler (`reconcileEntities`), never by hand.
## Code layout

A struct literal with two or more fields has one field per line, nested ones too; a single short
field stays on one line. Lines are at most 100 characters: `golangci-lint fmt ./...` fixes them and
`golangci-lint run ./...` (CI) refuses longer ones. The field rule is checked in review only.

## Architecture

A request goes one way through three layers, and a layer never skips the one below it:

```
transport    pkg/web (decode, cookies, status, JSON) — access declared once per route group
  -> services  action.Service, internal/admin/<slice>, internal/signin   (failures are *action.Error)
    -> core      pkg/metadata, pkg/permission, pkg/query, pkg/workflow, pkg/audit
      -> Postgres (pgx, opened per request through tenancy.Router)  +  outbox -> messaging/eventbus -> RabbitMQ
```

Fixed boundaries (a review should enforce them):

- **Dependencies (2026-12-15).** A constructor takes what it uses: required pieces as parameters, optional ones
  through `With...` methods that return the receiver (`signin.New(repo, mint, tenantCfg).WithMailer(m)`). A struct
  that gathers many dependencies exists only at the composition root (`app.Run`, `internal/admin/wiring.go`,
  route composition in `pkg/web`) and is never passed down a layer; a handler never takes `*State`. Admin slices take `kernel.Gate` and
  `kernel.Journal`, their repositories `kernel.Databases`. No DI framework.

- **`metadata.MetadataRegistry`** owns entity definitions (fields, list views, workflow, actions, scopes); read-only after boot.
- **`action.Service`** is the only thing routes call for record operations: permission check, field-metadata validation, query planning,
  write, workflow status, outbox enqueue, audit enqueue, in one transaction.
- **`permission`**: entity-level is deny-by-default; field- and record-level are allow-by-default when no policy exists for that field or
  action. Read the roles live on every request, never from the token.
  Where the caller is known, read a snapshot through `permission.SnapshotFor`, not `LoadSnapshot`: the admin role is bound by no
  policy, so it costs that caller no query. A new method of `PermissionSnapshot` belongs in the list of `snapshotfor_test.go`.
- **`query.PlanList`/`PlanAggregate`** are the only place a list or filter becomes SQL; filters, sort and fields must come from entity
  metadata, never from a client-supplied operator.
- **Workflow and events**: side effects go through the outbox in the business transaction (`events.Emit`, `audit.Enqueue`), never straight
  to RabbitMQ. `cmd/outbox-publisher` drains it (`app.Run` drains only the audit entries, never the broker events).
- Route code never imports pgx or an AMQP client; handlers write no SQL. No library package in `pkg/` knows a business entity: that is a
  product's code (`../waap`, `../tenant-manager`).
- Every business route assumes real authentication and a caller context (`web.RC(r)`); tenant is a routing key, not data.

## Frontend

metap has no frontend. `@metap/platform-ui` (`../platform-ui`) and `@metap/ui` (`../design-system`) are separate repos with their own
README/CLAUDE.md; a consumer app (such as `../waap`'s `m-web`) runs them. Facts the backend must keep true for them:

- The session is an `HttpOnly` cookie plus a readable CSRF cookie; a cookie-authenticated mutation needs the `X-CSRF-Token` header. Bearer
  and API-key requests are unaffected. The client derives "signed in" from `GET /auth/me`, which also renews the session while the user is
  active, up to the operator's absolute cap (`AUTH_SESSION_ABSOLUTE_MAX_SECONDS`).
- A 401 means the session ended: the client sends the user to `/login`. A missing or revoked session row is 401 `session_revoked`.
- `GET /metadata/openapi.json` is public (no tenant data, only the shape). platform-ui's `src/metadata/generated-types.ts` is generated
  from it and never edited by hand: after a change to `pkg/metadata/openapi*.go`, start a backend and run `pnpm generate:types` in
  `../platform-ui`. A property added to the schema gets a `description` there, or the generated type loses its comment.
- Do not browser-test frontend changes from here (policy above): typecheck, lint, hand over.
