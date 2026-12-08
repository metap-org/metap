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
  caller's account (`/me`, `/me/tenants`, `/me/mfa*`, `/me/sessions*`, `/tenant-users`) and administration (`/admin/users*`,
  `/admin/invitations`, `/admin/roles*`, `/admin/permission-resources`, `/admin/service-accounts`, `/admin/api-keys/{id}`,
  `/admin/scope-members`, `/admin/audit*`, `/admin/support-grants*`, `/admin/owner*`, `/admin/sso`, `/platform/tenants*`,
  `/platform/support-sessions`, `/platform/owner-recovery*`) in `ops_admin.go`, on the token issuer only
  (`State.Identity`). The services themselves are plain Go in `internal/admin` (request/response structs in `types.go`,
  failures are `*action.Error`, the caller comes from `admin.WithCaller`/`WithAuthenticator`); SCIM (`/scim/v2`)
  runs `admin.UserAdminService` in-process.
- **Tenant credentials: many named ones, two homes (2026-11-21).** A tenant keeps any number of credentials
  (`metadata.tenant_credentials`: id, name, kind `authorization`|`secret`, where it lives; no value) and other features link to one
  by id — a cron webhook's `targetConfig.credentialId` (validated on create/update; `cron.ReferencedCredentials` also feeds the
  tab's "used by", and a credential in use cannot be removed: 409 `record_referenced`). The value lives under
  `control.TenantCredentialRef(tenant, id)` — derived from the row, never typed, so a job can only ever reach its own tenant's
  credential. `secrets.Manager` is the deployment's `control.SecretStore`: reads look in the metap database first
  (`metadata.tenant_secrets`, AES-256-GCM, the reference as authenticated data; keys from
  `SECRETS_ENCRYPTION_KEYS="id:base64[,old...]"`, first is active, so rotation = new key first) and then in the external manager
  (Vault/AWS/GCP, else the read-only environment). The Credentials tab (`/admin/credentials*`, `admin.CredentialsService`)
  chooses a home per credential (`database` or `external`), keeps one copy, values are write-only (moving needs the value again),
  and the audit trail never holds one. The legacy `authorizationFromSecret` flag (config key `cron.webhookAuthorization`) still
  works for existing jobs. Kinds: `authorization` (a header value), `secret` (opaque) and `userpass` (username shown from the row,
  password write-only; both are stored as one value `control.EncodeUserPass` — a reserved `userpass:` prefix no other kind may use —
  and a webhook sends it as HTTP Basic via `control.AuthorizationFromCredential`; a new username keeps the password). Every binary that reads tenant secrets (cron-scheduler too) builds the Manager, or it would not see the
  database copy.
- A service calling a sibling uses `pkg/recordclient` (a `action.Backend` + `action.Invoker` over REST, forwarding
  the caller's token); `cmd/cron-scheduler` reaches its target the same way (`CRON_TARGET_URL`).
- A multi-service product puts `pkg/apigateway` in front (`cmd/api-gateway`, or `apigateway.Main()` from the product's own
  binary): entity routes go to whichever service lists the entity in its `/metadata/entities`, `?expand=` resolves reference
  fields across services (`EntityField.RefersTo` marks a cross-service link: a plain column, no FK), `/metadata/entities` and
  `/metadata/entity-access` are merged, other routes go by prefix (`UPSTREAMS`). It authenticates nobody.
- An entity whose records live elsewhere (a read model) is `app.Options.ExternalEntities`: registered and served like the
  rest, never reconciled, every call going to its own backend (`action.RouteBackends`).
- `GET /api/{entity}` takes `limit`, `sort` (one field), `cursor`/`offset`, `withTotal`, `search`, `listView`, `field=value`
  (list-view filters), `jql` (anything nested/ranged: AND/OR/NOT, comparisons, IN, IS EMPTY, ORDER BY), `ids`, `fields` (trim
  `data`; unknown name = 400; the gateway also asks for the `expand` fields and drops them again) and `expand`. The generic
  routes are in `/metadata/openapi.json` (`pkg/metadata/openapi_entity.go`). Conventions: `docs/architectures/08-cross-cutting`
  "Quy ước REST" in `../metap-docs`.
- **Who is calling** (rate limit, signup captcha, session IP) is `httpx.ClientIP(r, state.TrustedProxies)`: the TCP peer, unless
  the peer is in `TRUSTED_PROXIES` (CIDRs/IPs), then `X-Forwarded-For` read right to left skipping trusted proxies. Never read
  that header directly. Behind a gateway every user shares the gateway's address, so a service must list the gateway in
  `TRUSTED_PROXIES` or the portal shares one rate-limit bucket; the gateway lists nginx/LB and rate limits per caller itself
  (`RATE_LIMIT_PER_MS`/`RATE_LIMIT_BURST`).

- **Secure by default** (2026-11-28, roadmap 124): session/CSRF/SSO cookies are `Secure` unless `COOKIE_SECURE=false` (plain-http
  development only). A password attempt is counted (`claimAttempt`, one `UPDATE`) before the password is looked at, and a locked
  identity's password is not judged: sign-in then answers `invalid_credentials`. SAML and OIDC sign-ins are bound to the browser
  that started them. Every `EntityAction` declares `Requires`, `Roles` or `AnyMember`, or the metadata does not compile.

**`docs/` moved to a separate repo, `../metap-docs` (2026-08-31, `docs/roadmap/54-docs-repo-split.md`
in that repo).** Every `docs/...` path mentioned anywhere below in this file, in `README.md`, or in
any `crates/*.rs` doc comment (150+ occurrences, none rewritten — see that phase entry for why) now
resolves relative to `../metap-docs` instead of this repo, i.e. `docs/roadmap.md` means
`../metap-docs/docs/roadmap.md`. "Making roadmap stay updated" above means that repo's
`docs/roadmap.md`, not a file in this one.

**Frontend verification policy (set 2026-08-11):** do not self-verify FE changes with browser automation (Playwright or similar) — write the code, run typecheck/lint, then report done and hand it to the user to check themselves in the browser. This overrides the general instinct to browser-test UI changes before declaring them complete.

**Docs language policy (set 2026-08-10, all of `docs/` translated to Vietnamese same day):** write docs and project artifacts in Vietnamese for now — this is a deliberate temporary policy while the team is still small, revisit and switch to English once the project takes on non-Vietnamese-speaking contributors. Technical terms stay in English inside Vietnamese prose: code identifiers (crate/package/function/type names, file paths, commands, flags), proper nouns/product names (PostgreSQL, RabbitMQ, axum, sqlx, Rust, React, TypeScript, Docker, JWT, ...), and this project's own glossary/framework vocabulary (`docs/architectures/12-glossary/00-index.md`'s entries — Entity, Tenant, Outbox pattern, EventBus, Workflow transition, Keyset pagination, RBAC/ABAC, etc. — plus arc42/C4 section-name vocabulary like "Building Block View", "ADR"). Code identifiers, comments, commit messages, and CLAUDE.md itself stay in English regardless of this policy.

## Backend history, in one paragraph

metap's backend was TypeScript (Fastify + Zod + Drizzle), then Rust (axum + sqlx, 2026-08-07 to 2026-10-30), and is **Go only** since
2026-10-30. The Go module is `github.com/metap-org/metap` at the repo root (since 2026-11-07): library packages in `pkg/`, binaries in
`cmd/`, private code in `internal/`, SQL migrations embedded from `migrations/` (`migrations.FS`). Every `crates/`, `Cargo.toml`, `cargo`,
`go/...`, `metap-*` crate, GraphQL or gRPC mention in `../metap-docs` is history; read a crate name through the package map below. The full
account, with the reasons, is `../metap-docs/docs/history/claude-md-metap-2026-12.md` (the previous version of this file, unedited).
Commands, from the repo root: `go build ./...`, `go vet ./...`, `go test ./...` (unit), `go test -tags integration ./...` (needs
Postgres/Redis, see "Go conventions"), `gofmt -l .`, `golangci-lint run ./...`. Sibling repos that were built on the Rust crates (decided 2026-12-05, `../metap-docs/docs/roadmap/128-tenancy-out-of-core.md`, section 10):
`../metap-lowcode` is archived (its Go code imports packages that no longer exist and is built around tenants; not ported), `../metap-demo-crm`
is dropped, and `../metap-demo-jira` is undecided. Use `../waap` as the one real downstream app.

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
- **Mocks: mockery v3, testify template** (`.mockery.yml`, `go generate ./pkg/action/...`; the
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
- **`pkg/graphqlgateway` — removed (2026-11-21, roadmap 116).** It was the generic GraphQL BFF over gRPC upstreams; its
  job is now `pkg/apigateway` (see the REST-only note at the top of this file).
- **`pkg/bootstrap` — first-run roles, grants and initial accounts (2026-11-14, `docs/roadmap/108-bootstrap-roles-accounts-permissions.md`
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
- **Entity actions — declared, served over REST (2026-11-14 `docs/roadmap/109-grpc-first-actions.md`, transport changed to REST
  2026-11-21 by roadmap 116).** A named operation that is neither CRUD nor a workflow transition (verify DNS, run a scan,
  correlate) is declared once on its entity (`EntityDefinition.Actions`: `Name` camelCase, `Scope` record|entity), registered with
  `action.Registry` through `app.Options.Actions` (boot refuses a declared action with no handler), and served at `POST
  /api/{entity}/{id}/actions/{action}` (record scope) or `POST /api/{entity}/actions/{action}` (entity scope); an undeclared
  action or the wrong scope is 404 `action_not_found`. A handler must read/write through a `action.Backend` with `call.RC` — it
  adds no permission of its own, so an action can never do more than the caller could with plain CRUD *on records*; an action that does something else (probes an address, calls a service) declares `EntityAction.Requires` (`read|create|update|delete|transition`, checked on the entity before the handler runs) or authorizes itself — signed in is not enough. `recordclient.Client`
  implements `action.Invoker` for calling a sibling's actions.
- **Names are declared once (2026-11-14, `docs/roadmap/110-magic-literals-audit.md` in `../metap-docs`).** Error codes come from
  `pkg/kit/errcode` (`errcode.ValidationFailed`, `RecordNotFound`, ...), never a quoted string; `ServiceError` constructors take
  `http.Status*`, not a number; the admin role and policy action names are `permission.RoleAdmin` / `permission.PolicyAction*`;
  the JWT clock-skew tolerance is `jwks.DefaultLeeway`. A new code, role, action or tunable goes in that one place first.
  **`pkg/kit/standard` (wave 2)** holds the rest of what services must agree on: timestamp layouts (`TimestampMillis`,
  `TimestampNanos`, `NowRFC3339()`), header and media-type names (`HeaderContentType`, `MediaTypeJSON`, `BearerPrefix`, ...),
  Postgres schema names (`SchemaMetadata`/`SchemaControl`/`SchemaPublic`) and slog attribute keys (`LogError`, `LogTenantID`, ...);
  `errcode` also carries the OAuth2 protocol codes (`OAuthInvalidClient`, ...). Never retype `"Content-Type"`,
  `"application/json"`, a `time` layout string or `"error"` as a log key.
- **Roles scoped to a resource set (2026-11-18, roadmap 115 M1).** `user_roles` stays the tenant-wide role; a row in
  `metadata.role_assignments` (migration 0045) gives a role only inside one scope — "analyst on zone Z". An entity declares
  which scopes its records belong to with `EntityDefinition.Scopes` (`metadata.Scope("zone", "zoneId")`, `ScopeIn` for a list
  field, `ScopeSelf` when the entity IS the scope); an entity with no binding for a type is never reached by a role scoped to
  that type. `RequestContext.ScopedRoles` is loaded with the roles on every request (never cached); `Roles` and `IsAdmin()`
  still mean tenant-wide only, so a scoped `admin` is not a tenant admin. **The rule that keeps it safe** (`pkg/permission/scope.go`):
  access is the OR of *role groups* — the tenant-wide group plus one per distinct role set scoped assignments produce — and a
  record is reachable iff some group allows the action on the entity, covers the record, and passes the record-level policies
  under THAT group's roles alone. Never evaluate policies with the union of every role a user holds anywhere: a role granted on
  zone A would leak onto zone B (`TestScopedRoleDoesNotLeakAcrossScopes`). Use `snapshot.CanAccessRecord` (not
  `CanPerformRecordCondition`) for any per-record check, `PlanAccess` + `query.WithAccessPlan` for lists and aggregates,
  `CanCreateInScope` for create; each falls back to the old behaviour when the caller has no scoped roles. Admin API:
  `AssignRole`/`RevokeRole` with `scope_type`+`scope_id`, `ListScopeMembers`; gateway `assignUserRole(..., scopeType, scopeId)`,
  `scopeMembers`. Limitation: deny policies are evaluated per group, so a deny gated to a role the user holds on scope A does
  not apply on scope B.
- **API keys and service accounts (2026-11-19, roadmap 115 M5).** A service account is a password-less member
  (`identity.ServiceAccountProvider`, hidden from `ListMembers`, listed by `ListServiceAccounts`); an API key
  (`metadata.api_keys`, migration 0046, only the SHA-256 hash stored, `mk_` prefix) authenticates AS its member, so it
  has exactly that member's roles. `web.authenticate` branches on
  `identity.IsAPIKey(token)` to `control.ResolveAPIKeyContext`, which treats the key as a session issued at its
  creation: disabling the member or "revoke sessions" kills its keys at once, revoke/expiry are checked in SQL. A key
  carries no OAuth scope. Admin API on `UserAdminService`: `CreateServiceAccount`, `ListServiceAccounts`,
  `CreateApiKey` (token returned once), `ListApiKeys`, `RevokeApiKey`; gateway fields `serviceAccounts`, `apiKeys(userId)`, `createServiceAccount`, `createApiKey`, `revokeApiKey`. A tenant caps key lifetime with `auth.apiKeyMaxLifetimeDays` (Tenant tier, 0 = no cap; with a cap a key must expire within it, checked in `CreateApiKey`). Not built yet:
  per-key scopes.
- **Two-factor authentication, TOTP (2026-11-19, roadmap 115 M3).** One factor per *identity* (a person in several tenants has one),
  `metadata.mfa_factors`/`mfa_recovery_codes`/`mfa_challenges` (migration 0047, `pkg/identity/mfa.go`, RFC 6238 over stdlib, ±1 step,
  a matched step is recorded so a code is single use; 10 recovery codes stored hashed, one use each). `/auth/login` calls `mfaGate`
  after the password and tenant are settled: an enrolled person gets `{mfaRequired, mfaToken}` and posts the code to `/auth/login/mfa`
  (5 wrong tries kill the 5-minute challenge); a tenant with `auth.requireMfa` (Tenant-tier bool) and a person without a factor gets
  `{mfaSetupRequired, mfaToken}` and enrols through `/auth/mfa/setup` + `/auth/mfa/setup/confirm`, which also finishes the sign-in and
  returns the recovery codes once. **Any password-only path must refuse an enrolled identity** — `peripherals.VerifyCredentials` (HTTP Basic and
  what is built on it) returns nil for one; a script uses an API key. Account API on `AccountService` (`GetMfaStatus`, `BeginMfaEnrollment`,
  `ConfirmMfaEnrollment`, `DisableMfa`/`RegenerateRecoveryCodes` need a current or recovery code) and `UserAdminService.ResetMfa` (same
  shared-identity guard as `ResetPassword`); gateway `mfaStatus`, `beginMfaEnrollment`, `confirmMfaEnrollment`, `disableMfa`,
  `regenerateRecoveryCodes`, `resetUserMfa`. Not built: WebAuthn, encryption of the TOTP secret at rest (plain column), MFA for the OIDC/OAuth2
  provider logins (the IdP is the second factor there), a per-tenant enrolment grace period.
- **Self-service signup is gone from metap (2026-11-30, roadmap 128 step 4).** `/auth/signup`, `/auth/signup/verify`, `/auth/signup/status`, the `signup.enabled` and `signup.blockedTenantNames` keys, the tenant-name blocklist, `CAPTCHA_PROVIDER`/`CAPTCHA_SECRET` wiring and `signin.Service`'s signup methods were removed: creating a workspace (a tenant with its own database and first admin) is `../tenant-manager`'s `signup/`. What stays here because that repo imports it: `identity.CreateSignup/ConsumeSignup/RestoreSignup/PurgeSignups` and the `metadata.signups` table (migration 0048), `mail.SendSignupVerification`, `pkg/auth/captcha` (a plain library, no longer wired by `app.Run`), `workspace.CreateFirstAdmin`, and the `signup_*`/`captcha_failed` error codes. A deployment that wants public signup runs tenant-manager.
- **Platform tenancy routes are gone from metap (2026-11-30, roadmap 128 step 4).** `/platform/tenants*`, `/platform/support-sessions` and
  `/platform/owner-recovery*` (and `internal/admin/tenants`, `support.Service.Start`, `owner.PlatformTenantOwner/RequestRecovery/CompleteRecovery`)
  were removed: listing, suspending and deleting workspaces, opening a support session under a tenant's grant and moving ownership of a
  tenant whose owner is gone are `../tenant-manager`'s (`tm.tenants` actions, `platform/`), which reaches the tenant's own database. What
  stays on the tenant side: `/admin/support-grants*` (grant, list, revoke), `/admin/owner*` (status, transfer, cancel a recovery, workspace
  deletion) and `/platform/config*` (platform-wide configuration, not tenancy). The tables (`metadata.support_grants`, `owner_recoveries`)
  and the `identity.*` functions tenant-manager calls are unchanged. Every `/platform/tenants`, support-session or owner-recovery mention
  above is history.
- **`tenant_id` is gone from the database (2026-11-30, roadmap 128 P3, migration 0064).** A database holds one tenant, so the platform tables in
  `metadata` (users, roles, policies, sessions, audit, cron, oauth, ... except `low_code_*`, `lowcode_*`, `reconciler_entity_*` and `control.*`) and every entity
  table have no `tenant_id` column, and no key or index names one: users are unique by `lower(email)`, `user_roles` by `(user_id, role)`, `tenant_configs`
  by `(key)`, and there is **one audit chain per database** (`audit_chain_heads` is a singleton row; `metadata.audit_entry_hash` no longer takes a tenant, and
  0064 re-chains existing rows in time order). 0064 fails on a database that still holds several tenants (a unique key would repeat): split it first.
  The tenant is still a **routing key**, never stored: `RequestContext.TenantID` (the token's claim) picks the database through `tenancy.Router`, and Go
  functions keep their `tenantID` parameters (often unused now). What a row cannot tell you comes from the request: `tenantctx.From(ctx)` is the
  `X-Tenant-ID` header, else `State.DefaultTenant` (`app.Options.DefaultTenant` or `DEFAULT_TENANT_ID`); sign-in, MFA, invitations, SSO, OAuth2 and API-key
  resolution read it, and `cron-scheduler` takes `DEFAULT_TENANT_ID` for a job's webhook credentials. A single-database product sets `DefaultTenant` to its one
  constant (waap: `model.SingleTenantID`). Removed with it: schema-per-tenant cloning (`CreateTenantSchema`, `ProvisionSchemaTenant`, `dev-tools
  provision-tenant ... schema`). **`scope.Scope` carries no tenant (roadmap 128 P4):** `scope.All()` is the one valid starting scope (the zero Scope is still refused), `Plan(columns)` adds no tenant clause, `ScopeFromPlan(plan, bindings)` and `virtual.Memory.Add(dims, rec)` lost their tenant argument, and waap's ClickHouse `security_events` has no `tenant_id` (a-api's read token still carries a `tenantId` claim, set from `ReadTokens.Tenant`). **Not done:** `tenancy.Router`/`PLATFORM_TENANT_ID`/`/platform/config*` stay, as do the `low_code_*` tables and `control.*` (they still have `tenant_id`), and the token claim, `RequestContext.TenantID` and the rule-set contract still carry the routing key.
- **Splitting a shared database for 0064 (2026-12-01).** A pre-0064 database holding several tenants fails 0064 on purpose (a key that was
  per tenant is now database-wide). `dev-tools list-tenants` shows the tenant ids in `DATABASE_URL`'s database; on a COPY of it,
  `dev-tools keep-tenant <tenantId> [--apply]` (`pkg/tenancy/split`) deletes every other tenant's rows from each table with a `tenant_id`
  (foreign-key order worked out by retrying, one transaction, no `--apply` = counted then rolled back; nil-tenant rows go too; `control.*`,
  `low_code_*`, `lowcode_*`, `reconciler_entity_*` untouched). Guide: `docs/guides/03-tach-db-nhieu-tenant.md` in `../metap-docs`.
- **A `table_name` may carry no schema (2026-12-01).** `"waf_zones"` lives in the connection's `current_schema()`, where `CREATE TABLE`
  puts it, so one set of definitions (and one generated migration, which then has no `CREATE SCHEMA`) serves a schema per tenant.
  `Introspect` reads only the current schema, never a same-named table further down the `search_path`; a reference's table is qualified
  like the referencing one; a bare name may not start with `meta_` or be `records`. Open for schema-per-tenant: a `searchable` field
  needs pg_trgm's operator class on the `search_path`, and `tenancy.Router` sets it to the tenant's schema only.
- **A tenant's database holds no other layer's tables (2026-12-03/04, migrations 0066-0068, roadmap 128 P4).** **No fleet-wide config tier in the database (0069, 2026-12-04):** `meta_platform_configs` and `/platform/config*` are gone. A database holds one tenant, so a stored "platform" tier was only a second per-database tier. What every tenant shares is the operator's, read from the environment at start (`config.SnapshotFromEnv`, `KeyDef.Env`): `RATE_LIMIT_PER_MS`, `RATE_LIMIT_BURST`, `AUTH_RATE_LIMIT_PER_MS`, `AUTH_RATE_LIMIT_BURST`, `AUTH_SESSION_ABSOLUTE_MAX_SECONDS` (an invalid value stops the start, naming the variable; no hot update). `config.LevelPlatformGlobal` is gone, those keys are `LevelOperator`; a Tenant key's fleet default is its declared one, and the tenant's own override is in `meta_tenant_configs` (name kept). A tenant admin gets 403 `config_key_not_writable` on an operator key. **metap keeps no tenant registry (0068, hướng A):** `meta_tenants` and `meta_tenant_hostnames` are gone. Which database a tenant lives in is `app.Options.Registry` (a `tenancy.TenantRegistry`, optionally also `tenancy.TenantLister` so the audit drain and `BOOTSTRAP_TENANT_IDS=all` visit every tenant); with none, every tenant id resolves to the one database. What a service asks its tenancy service about its own workspace is `app.Options.Lifecycle` (`tenancy.WorkspaceLifecycle`: `RequestDeletion`, `CancelDeletion`, `Name`, `TenantForHostname`); nil is `tenancy.NoLifecycle`, so `/admin/owner/delete` answers 501 `not_supported` and `/public/config` serves the fleet defaults. `tenancy.PostgresTenantRegistry`, `ProvisionDedicatedDbTenant`, `SetTenantHostname`, the cron-scheduler's tenant purge sweep and `dev-tools provision-tenant`/`set-tenant-hostname` were removed (tenant-manager's job); `tenancy.MemoryRegistry`/`MemoryLifecycle` are the in-memory doubles for tests. No tenancy service implements `WorkspaceLifecycle` yet (tenant-manager needs REST endpoints and a client), so workspace deletion is unavailable until it does. Pending signups (`meta_signups`, migration 0067) are tenant-manager's own table `tm.tm_signups`; `identity.CreateSignup/ConsumeSignup/RestoreSignup/PurgeSignups` are gone (`identity.NormalizeEmail` stays). The low-code tables (`meta_low_code_*`,
  `meta_lowcode_impersonation_sessions`) and the reconciler's fleet queue (`meta_reconciler_entity_deployments`) are dropped: nothing in this repo
  reads them, they belong to `../metap-lowcode` (not in use, still on the old `metadata.*`/`control.*` names), which must ship its own tables when
  it comes back. `migrations/baseline/baseline.sql` was regenerated. **`PlatformTenantID` and the platform-admin gate are gone (2026-12-04):** `access.PlatformAdmin`, `web.AccessGroups().PlatformAdmin`, `web.PlatformAdmin`/`RequirePlatformAdmin`, `kernel.Deps.PlatformAdmin`, `LabelPlatformAdmin`, `tenancy.PlatformTenantID` and `dev-tools bootstrap-platform-admin` were removed: nothing in metap or a downstream repo used the gate once `/platform/*` left. `platform_admin` is only a role name a tenancy service checks on its own actions (`access.RolePlatformAdmin` stays so an IdP group can never map to it, and `rolestore` still creates it as a built-in in the nil tenant for tenant-manager); it opens no route here (`TestThePlatformRoleDoesNotOpenTheTenantAdminGate`). Nothing is left in every database that is not the tenant's own.
- **A new table's migration holds no redundant `ADD COLUMN` (2026-12-01).** `reconciler.Diff` treats the nine framework columns as present when
  the table is created (CREATE TABLE has them), so `migrate generate` emits only the entity's own fields.
- **Login sessions (2026-11-19, roadmap 115 M4).** Every sign-in (`startSessionWith`: login, MFA step, signup, invitation, password change, switch-tenant)
  inserts a row in `metadata.sessions` (migration 0049: identity, member, tenant, created/last-seen/expires, `RemoteAddr` ip, user agent) and mints a
  token carrying its id as the `sid` claim (`MintSessionJWT`, `jwks.MintSessionWithSigner`, `State.MintSessionToken`; `AccessClaims.SessionID`).
  `control.ApplySessionClaim` runs in `web.authenticate`: a revoked **or missing** session row is
  `ErrSessionRevoked` (401 `session_revoked`) whatever the token's `exp`, and `RequestContext.SessionID` is set; last-seen is written at most once a
  minute. A token with no `sid` (API key, OAuth2, service token, `dev-tools mint-token`) is not a session and is untouched. `/auth/me` renewal and
  `/auth/token` re-mint with the same sid (renewal also moves `expires_at`); `/auth/logout` now revokes the session server-side, so a copied token
  dies. API on `AccountService`: `ListMySessions` (all tenants, current one flagged), `RevokeMySession` (own only; another person's id is a 404),
  `RevokeOtherSessions`; gateway `mySessions`, `revokeSession`, `revokeOtherSessions`. The older "revoke all" (`sessions_revoked_at`, used on
  password change/disable) still applies on top. Not built: an admin view of a member's sessions, a cap on concurrent sessions, geo-IP/device
  names, notifying the person of a new sign-in.
- **Permissions that belong to no entity (2026-11-20, roadmap 115 M6).** A product declares a virtual resource from an `init()`
  (`permission.DeclareResource(Resource{Name: "waf.requestdata", Actions: [...]})`; panics on a bad or duplicate name) with its
  own free-form action names. Policies for it live in the same table under the entity key `resource:<name>` (`ResourceKey`), so
  they never collide with an entity; `SetRolePermissions` accepts such a grant only when `ValidResourceGrant(key, action)` (declared
  resource, declared action), and `ListPermissionResources` (gateway `permissionResources`) tells an admin UI what can be granted.
  Enforce with `PermissionService.CheckResource(ctx, rc, name, action)` (`CheckResourceIn` adds a `ScopeRef` for roles scoped to a
  resource set). Same order as entity checks: OAuth scope first (`resource:*`, `resource:<name>:*`, `resource:<name>:<action>`
  tokens — an empty scope grants nothing), then the admin bypass, then policies; deny by default; an undeclared resource/action is
  an error, not a quiet deny. Not built: record-level conditions on a resource.
- **Tamper-evident audit, search and export (2026-11-20, roadmap 115 M9).** Every entry of `metadata.audit_trail_entries` carries `seq`
  (per tenant, from 1), `prev_hash` and `hash`; `audit.PostgresStore.Record` writes in its own transaction under a `FOR UPDATE` lock on the
  tenant's row in `metadata.audit_chain_heads`, so one tenant's chain is strictly sequential and tenants never wait for each other.
  `metadata.audit_entry_hash(...)` (migration 0050) is the single definition of the hash — writer and `VerifyChain` both call it, never
  recompute it in Go (jsonb text, UTC microseconds). Rows from before the chain have `seq` NULL and are outside it. `VerifyChain` reports
  the first bad position (`gap`, `prev_hash`, `hash`, `head`); it is tamper-*evident* only — whoever owns the database can rewrite chain and
  head, so keep `headHash` somewhere they cannot. Read side: `Store.Search` (tenant-wide, by actor/entity/record/actions/time),
  `AuditAdminService.SearchAudit`/`VerifyAuditChain` (admin), gateway `auditEntries`/`verifyAuditChain`, REST `GET /admin/audit/export`
  (csv|json, same filters, streams every page). Never add pruning to this table.
- **Handlers in two layers, audit written atomically (2026-11-24, roadmap 120 section 2.8 and 122 in `../metap-docs`).** `pkg/action` has an
  explicit layer (`action.Custom` with `a.Decode`, `a.LoadRecord`, `a.Step`, `a.Audit`, `a.Emit`: every step is a line in the handler)
  and generic shortcuts (`action.Record`/`action.Entity`) built on it; `action.Unit` is the entity-independent core (caller, tenant, `Step`,
  `AuditEntry`, `Emit`, `Close`) for operations that are not entity actions. `Emit` is valid only inside a `Step` (`ErrEmitOutsideStep`),
  steps do not nest. An audit entry is no longer written after the commit: `action.Service` writes and `Step`s put it in the outbox in the
  write's own transaction (`audit.Enqueue`, topic `audit.entry`, never sent to the broker), and `audit.Drain`/`RunDrain` move it into the
  tenant's hash chain, idempotently (`PostgresStore.RecordOnce`, the outbox row id is the entry id). `app.Run` and `cmd/outbox-publisher`
  run the drain (`AUDIT_DRAIN_DISABLED=true` turns it off); audit is therefore eventually consistent (poll 500 ms), and a test that reads it
  right after a write calls `audit.DrainAll`. `internal/admin` and `ops_sessions` still write audit the old way until their slices move
  (roadmap 122, P2/P3).
- **SCIM 2.0 user provisioning (2026-11-20, roadmap 115 M12).** `/scim/v2` (`web.SCIMHandler`, `pkg/web/scim.go`, mounted on the token issuer) is a
  REST skin over `UserAdminService`, called in-process with the caller authenticated by the same `web.authenticate` every route uses — so authentication (an API
  key of an admin service account), the admin check, last-admin guards, invitations and audit are the admin API's own; never reimplement a
  rule in the SCIM layer. Users only: list (`filter=userName eq "..."`), get, create (= invite by email), PUT/PATCH (`active` bool or "True"/"False",
  `displayName`, `name.formatted`; `userName` immutable), delete; plus ServiceProviderConfig/ResourceTypes/Schemas. Not built: Groups, roles, bulk,
  other filters.
- **Support access (2026-11-20, roadmap 115 M10).** A tenant admin grants the vendor time-boxed access (`GrantSupportAccess{reason, role, hours}`;
  reason required, role must exist in the tenant, 1-168 h, default 24; `metadata.support_grants`, migration 0051). A platform admin then calls
  `StartSupportSession{tenantId}` under the tenant's newest active grant: it creates a service account `Support: <email>` in the tenant holding exactly the
  granted role plus an API key that expires with the grant and at most 8 h after issue (`identity.SupportSessionMaxHours`) — no new auth path, so
  everything support does is attributed to that member in the audit trail and the tenant sees it in its service-account list. `RevokeSupportGrant` revokes
  every key and removes every session member at once; `ListSupportGrants` also sweeps members of lapsed grants. Grant, revoke and session start are audited
  under `metadata.support_grants` (the start under the support person's id). API: `SupportAccessService`; gateway `supportGrants`, `grantSupportAccess`,
  `revokeSupportGrant`, `startSupportSession`. Not built: tenant-side approval before each session, notifying the tenant by email, per-session reason.
- **Tenant owner and recovery (2026-11-20, roadmap 115 M8).** `metadata.users.is_owner` (migration 0052, one per tenant by partial unique index) marks the
  owner, assigned lazily to the oldest active admin the first time anything asks (`identityDeps.ensureOwner`; no backfill). Other admins cannot disable, remove,
  demote, reset the password or MFA of the owner (`guardOwner`, 403 `owner_protected`; the last-admin check still comes first). `OwnerService`: `GetOwnerStatus`,
  `TransferOwnership` (owner only, to an active admin), `CancelOwnerRecovery` (any admin), and for platform admins `RequestOwnerRecovery{tenantId,
  newOwnerMemberId, reason}` / `CompleteOwnerRecovery`: a recovery emails every tenant admin, waits `identity.OwnerRecoveryWait` (72 h) and only then can complete,
  making the new owner an admin; one pending recovery per tenant. Owner changes are audited under `metadata.tenant_owner`. Gateway `ownerStatus`,
  `transferOwnership`, `cancelOwnerRecovery`, `requestOwnerRecovery`, `completeOwnerRecovery`, `User.isOwner`. The owner is also what M7's "SSO enforced" keeps a
  password-login escape hatch for.
- **Single sign-on over OIDC (2026-11-20, roadmap 115 M7).** The Go port had the OIDC library (`pkg/tenantauth`) but no login routes; now: `GET /auth/sso/discover?email=`
  (routes an address to a tenant only when exactly one tenant claims its domain — domains are not verified, so the callback's `EmailAllowed` check is the real safeguard),
  `GET /auth/sso/start?tenant=` (PKCE + nonce, state in `metadata.sso_states`, migration 0053, single use, 10 min) and `GET /auth/sso/callback` (verifies the id_token,
  finds the member by IdP subject, else ties an existing member with that address to the subject, else provisions one with the config's `DefaultRole`, then
  `issueSession` + redirect to `PostLoginRedirect`, which must be on the service's own origin — enforced at save time and again at the callback via `SameOrigin`; redirects go through `redirectTo`, not `http.Redirect`, because every target is server-validated and Semgrep's open-redirect rule fires on any request-passing redirect). No MFA step after SSO: the IdP is the second factor. Needs `PublicAppURL` (the callback is
  `PublicAppURL + /auth/sso/callback`); `startSessionWith` was split into `issueSession` (cookies) so the redirect flow reuses it. A tenant's settings are the `oidc` row of
  `tenant_auth_configs` (`OidcConfig` gained `EmailDomains`, `DefaultRole`, `Enforced`); the client secret lives in the SecretStore under
  `control.TenantSecretRef(tenant, "sso.clientSecret")` and is never returned (`has_client_secret` only). `SsoAdminService` (tenant admin): `GetSsoConfig`, `SetSsoConfig`
  (https issuer, reachable OIDC discovery checked at save time, default role never admin), `DeleteSsoConfig`; gateway `ssoConfig`, `setSsoConfig`, `deleteSsoConfig`.
  **Enforced SSO** (`Enforced` — only the tenant owner may switch it on) makes `/auth/login` and `/auth/switch-tenant` answer 403 `sso_required` for every member but the
  owner, who keeps password sign-in as the way back (M8); deleting the config restores passwords. Not built: SAML, signing the IdP's `email_verified` claim into the
  check, group/role mapping from IdP claims, enforcing SSO on invitation acceptance and password reset, domain verification. `control.MemorySecretStore` is the in-process
  SecretStore for tests and single-process development.
- **Package groups after the 2026-11-23 merge.** Everything that runs work on a schedule or an event is under `pkg/jobs/`: `jobs/cron` (job and run records, schedule math, claims, retries, Steps runs — formerly `pkg/cron`) and `jobs/scheduler` (ticker, executor, trigger listener, webhook/email/workflow targets, housekeeping loops — formerly `pkg/cronscheduler`; imports `cron`, never the reverse); the binary stays `cmd/cron-scheduler`. The YAML configuration file loader is `pkg/config`'s `file.go` (`config.LoadFileFromEnv`, `ParseFile`, `LoadFile`, `FilePathVar`; formerly `pkg/configfile`, same behavior); the tiered database-backed configuration is the rest of that package. Any older `pkg/cron`, `pkg/cronscheduler` or `pkg/configfile` path in this file or in `../metap-docs` is history.
- **Package layout (roadmap 119, 2026-11-23).** `pkg/kit` (stdlib-only) · the data core `metadata`, `permission` (+`rolestore` roles, `policypg` Postgres policy store, `cache`), `query`, `workflow`, `audit`, `action` (the record service, declared actions and errors; was `crud` + `action`), `reconciler` · `tenancy` (tenant registry, router, provisioning; was `control`) · `auth/` (`identity`, `jwks` — both the EdDSA/JWKS and the static-RSA token paths, `sso`, `oauthserver`, `captcha`, `mail`) · `messaging/` (`outbox` — enqueue and the publisher loop, `eventbus`, `events`, `notify`) · `jobs/` (`cron`, `scheduler`) · `secrets` (dependency-free: `Store`, `DbCreds`, `EnvStore`, the derived refs, userpass; the Vault/AWS/GCP/DB stores, `Manager` and `Build` are `secrets/backend`, so a cloud SDK is linked only by a binary that builds one) · `config` (startup `config.App`/`LoadApp`/`InitLogging`, the tiered DB keys, the YAML file) · `db` (`Connect`, `HealthCheck`, `db/migrate`) · `web` (the whole HTTP side: `web.State`, the routes, typed administrative operations, SCIM, sign-in endpoints, the response helpers and the access gates; one package, no wrapper layer), `httpmw` (metrics, rate limit; was `runtime`), `apigateway`, `recordclient`, `app`, `bootstrap`, `testkit`. `internal/` holds the optional route groups (`attachmentroutes`, `cronroutes`, `dashboardroutes`, `oauth2routes`), `admin` (wiring only since 2026-11-26: the slices `users`, `account`, `roles`, `policies`, `owner`, `ssoconfig`, `credentials`, `settings`, `support`, `trail`, `tenants`, `apikeys`, `mfa`, `sessions`, `preferences` each live in `internal/admin/<slice>/` as `types`/`rules`/`store`/`pgstore`/`service` over the shared `internal/admin/kernel`; a slice never imports another, what it needs of one is an interface taken in `New` and satisfied in `admin/wiring.go`; `rules.go` imports neither pgx nor `net/http`, it names statuses through `kernel.Status*` — roadmap 122, `docs/guides/02-admin-slice-template.md` in `../metap-docs`), `signin` (a `Store` port, `PgStore`, pure `rules.go`), `scim` (the pure half of SCIM; the HTTP skin is `httpapi/scim.go`), `access` (the one definition of who an administrative operation lets in) and `authctx` (a `Resolver` over a `Store`: token, API key or session to a RequestContext). `internal/httpapi` was merged into `pkg/web` on 2026-12-07 (it and `pkg/web` forwarded every helper two or three times): an older mention of `internal/httpapi`, `httpapi.X` or `AppState` means `pkg/web`, `web.X`, `web.State`. Never add a function that only calls another with the same arguments; export the one that does the work. Since 2026-12-07 `pkg/crud` is `pkg/action` (`CrudService`->`Service`, `RecordBackend`->`Backend`, `RecordDto`->`Record`, `JsonObject`->`Object`, `ServiceError`->`Error`). Code that writes an API needs two packages: `web` (routes, handlers; `web.Respond`, `web.Error` is the one error writer) and `action` (services; errors by `action.Invalid/InvalidFields/BadRequest/Forbidden/NotFound/Conflict/NewError`). `peripherals` and `infra` no longer exist: any older mention of `pkg/peripherals`, `pkg/infra`, `pkg/control`, `pkg/tenantauth`, `pkg/accountmail`, `pkg/dbmigrate`, `pkg/outboxpublisher`, `pkg/notificationworker` or `pkg/runtime` in this file or in `../metap-docs` is history; read it with this map. Names inside the dated notes above are as of their date; today `control.TenantCredentialRef`/`TenantSecretRef`/`EncodeUserPass`/`AuthorizationFromCredential`/`SecretStore` are in `secrets` (`MemorySecretStore` is `secrets.MemoryStore`), `control.ResolveAPIKeyContext`/`ApplySessionClaim` are in `internal/authctx`, `peripherals.VerifyCredentials` is `identity.VerifyCredentials`, and a `UserAdminService`, `CredentialsService`, `AccountService`, `OwnerService`, `SupportAccessService`, `SsoAdminService` or `AuditAdminService` is the `Service` of the matching slice in `internal/admin/<slice>` (`users`, `credentials`, `account`, `owner`, `support`, `ssoconfig`, `trail`).
- **Which way to write an HTTP operation.** Take the first row that fits; the others exist for what it cannot do.

  | Need | Write |
  |---|---|
  | Read or change records | No handler: declare the entity. Extra rules: `app.Options.WrapBackend`; records kept elsewhere: `ExternalEntities`. |
  | Any other operation, in metap or a service | A declared action with `pkg/action`. Start with `action.Custom`; `Entity`/`Record` only when decode (and read) then one function is all of it. |
  | Something an action cannot express (another kind of credential, a body that is not `{"input": ...}`, a response that is not `{"data": ...}`) | A service: a route in `app.Options.Routes` through a `web` access gate. In metap: a `mountXxx` or `xxxroutes` handler through `AccessGroups`. |
  | metap administration, account and platform operations | A typed operation (`adminOp`/`adminNoContent`) with its level in `operationAccess`, logic in an `internal/admin/<slice>`. Not available to services. |
  | A protocol with its own routing and error shape (SCIM) | An `http.Handler` mounted through a gate. |

  Inside an action read and write through `a.Records`, never a backend taken from the state, so `actiontest` and the
  backend the service chose both apply. Do not register a `action.CallHandler` by hand unless `pkg/action` cannot do it.
  A handler writes no SQL: put the query in the package that owns the table. A new hand-written route in metap takes a
  named `func(w, r, state)` handler registered through the file's `wrap`; older inline closures change when next edited.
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
  runs it (`pkg/db/migrate`). A platform migration after 0061 needs a `.down.sql` (a test enforces it). `reconciler.Reconcile`
  is for tests and tools: never call it from a boot path. Every statement elsewhere in this file about reconciling or
  migrating at boot is history.
- **What the HTTP side refuses on its own (2026-11-28).** `app.Run` does not start a service with a route outside the access
  groups (or in two of them): register it through `web.Public`/`Authenticated`/`Admin`/`PlatformAdmin`/`SelfAuth`. An action's
  body is `{"input": {...}}` and any other key is a 400 (it used to be dropped, running the action with no input). A route with
  a new HTTP method needs that method in `BuildRouter`'s CORS list (`TestThePreflightAllowsEveryMethodARouteUses`).
- **Virtual entities over a store metap does not own (2026-11-30, roadmap 127).** An entity whose records live in Mongo, ClickHouse or
  another service is declared in code and served by `pkg/virtual`: `virtual.Declare(def, repo, access)` then `virtual.New(perms, entities...)`
  gives a `action.Backend` (register it as an `app.ExternalEntity`). You write only a `virtual.Repository` (`Find`/`FindOne`/`Aggregate`,
  each given a mandatory `scope.Scope`) and optionally a `virtual.Writer`; `virtualtest.Run` is the conformance suite every store passes.
  The adapter does what `PlanList` does for Postgres (unknown filter 400, limit cap, sort fallback, capability not supported 400
  `unsupported_query`) and refuses a scope that is not valid. Access is explicit: `AccessByEntity` (the RBAC matrix, scoped roles through
  `ScopeFromPlan`, closed when roles span several scope types), `AccessByRoles`, `AccessByResource` (read only), `AccessAny`. No record- or
  field-level policy applies. Writes go to the store first, then audit and `<entity>.record.*` to the outbox in a separate transaction
  (`Journal`, `PgJournal`): not atomic, a journal failure is logged and the write stands. `Declare` refuses a workflow, unique constraints,
  audit and reference fields. First consumer: `waf.security_events` in waap.
- **Indexes never mention a tenant (2026-11-30, roadmap 128 P1-A).** `reconciler.Compile` adds no `tenant_id` index and puts no `tenant_id` in front of a field or composite index; `unique` means unique in the database and `uniqueScope` no longer exists (`metadata.UniqueScope`, `UniqGlobal`, `EntityUniqueConstraint.Scope` are gone). `tenant_id` stays a bare column until roadmap 128 P3 removes it. A database already created keeps its old indexes until `migrate generate` writes the corrective migration (drop and rebuild, review it before running); check beforehand that no unique value repeats across tenants, because the rebuilt index is database-wide.
- **A service with one database and no tenants (2026-11-30, roadmap 128 P1-B).** `app.Options.SingleDatabase` (or `TENANCY_MODE=single`) builds `tenancy.NewSingleDatabaseRouter`: a Router whose registry has a row for nobody, so every tenant id resolves to the one database and `control.tenants` is never read (a suspended row is ignored). It is the seam a tenancy repository replaces: a product with a database per tenant brings its own registry through `tenancy.NewRouter`. The tenant id is still a value everywhere (identity and `tenant_id` columns are removed in later phases of roadmap 128).
- **A person does not move between tenants (2026-11-30, roadmap 128 P2, 1 of 3).** `POST /auth/switch-tenant` and `GET /me/tenants` (`listMyTenants`) are gone, with `signin.Service.SwitchTenant` and `account.Service.ListMyTenants`: signing in to another tenant is a new sign-in (`/auth/login` with `tenantId`). Login still lists the memberships of a person who has several (`selectTenant`) until the identity and membership tables are merged (the next two steps); every mention of switching tenant above is history.
- **One account per tenant (2026-11-30, roadmap 128 P2, 2-3 of 3, migrations 0062-0063).** `metadata.users` is the account: it keeps `password_hash`, `failed_logins`, `locked_until`, `sessions_revoked_at`; `metadata.identities` and `users.identity_id` are gone (0063); the dependent tables' `identity_id` column is `user_id` (it still holds the account id), and the Go names that said "identity" for the account are renamed (2026-11-30): `identity.Identity` -> `identity.Account`, `IdentityID` -> `AccountID`, `FindIdentityByID/ByEmail` -> `FindAccountByID/ByEmail`, `IdentityTenants` -> `AccountTenants`, `IdentityOf` -> `AccountOf` (the package stays `identity`, and `IdentityDB`/`IdentityConfig`/SAML `IdentityProvider` are unrelated names). The same address in two tenants is two accounts with independent passwords, second factors and sessions; 0062 gave each existing membership a copy of the credential. In `pkg/auth/identity` an "identity id" IS the account id (`users.id`): `mfa_*`, `sessions`, `invitations` and `password_resets` reference `users(id)` through `user_id`. `Authenticate(ctx, db, email, password, tenant, now)` takes the tenant (login passes the request's, an invitation its own): with it only that tenant's account is tried, without it the accounts of that address are tried most recently used first and the one whose password fits wins. `Memberships` is the account itself; the "shared identity" guards on resetting a password or MFA and `User.sharedIdentity` are removed. Uniqueness is `(tenant_id, lower(email))` among live rows, `lower(email)` alone once `tenant_id` goes.
- **What a tenancy service uses from metap (2026-11-30, roadmap 128 step 4).** `workspace.CreateFirstAdmin(ctx, db, tenant, identity.NewMember{...})` (`pkg/auth/workspace`) is the one definition of "first account of a workspace" (member, built-in roles, admin role, owner): a tenancy service provisioning a tenant's own database calls it (pass a transaction to make it atomic). `tenancy.NewRouterForRegistry(shared, registry, secrets)` builds a `Router` over any `TenantRegistry`. `/auth/login` takes the tenant from the body's `tenantId`, else from an `X-Tenant-ID` header a front proxy set after resolving the host; the header grants nothing the body could not.
- **One HTTP router and a layered HTTP side (roadmap 118, 2026-11-23, done).** `pkg/kit/httpx/router` is a thin layer over the standard `http.ServeMux` (`"GET /items/{id}"`, `r.PathValue`) adding only middleware groups (`Group`, `Labelled`), `Mount` under a prefix, the standard error envelope for 404/405, `Err` for handlers that return an error, and `Routes()`. Standard-library-only, so the edge and the analytics API use it too. **Never `chi`, never a bare `ServeMux`** (depguard `one-router`). Three layers, one direction (depguard `application-below-transport`, `transport-no-driver`): **transport** (`pkg/web`: decode, cookies, redirects, status, JSON; holds the pgx pool only as a handle) → **application services** (`internal/admin` users/roles/policies/config/preferences/credentials/SSO config…, `internal/signin` password sign-in, second factor, tenant switch, password change, invitation, reset, signup, finishing an SSO sign-in, `action`, `identity`; plain Go, failures are `*action.Error`) → domain/store. **Access is declared once per route group**: `web.AccessGroups(r, state)` returns `Public`, `Authenticated`, `Admin` (middleware resolve the caller once; read it with `web.RC(r)`) and `SelfAuth` (typed huma operations and SCIM, which authenticate per operation, and the OAuth2 client endpoints). Every route must sit in exactly one such group — `TestRouteInventory` fails otherwise, and `pkg/web/testdata/routes.golden` records each route's rule (`UPDATE_GOLDEN=1 go test -tags integration -run TestRouteInventory ./pkg/web` regenerates it, with `api.golden.json`, the typed-operation OpenAPI). New JSON endpoints are typed operations over an `admin` service (`adminOp` in `ops_admin.go`); a handler is hand-written only for cookies, redirects, streams, uploads or a public Host-header read. A new sign-in path ends in `signin.Service.Issue` (never build a session by hand). The OIDC/SAML start/callback exchange (`signin.OIDCStart/OIDCCallback/SAMLStart/SAMLACS`), session renewal (`signin.Renew`) and `/auth/token` are in `internal/signin` too; the SCIM handler is `pkg/web/scim.go` (a REST skin over `admin.UserAdminService`), so `internal/admin` holds no HTTP handler.
- **`pkg/kit/*` — standard-library-only utilities** (`env`, `shutdown`, `httpx`) for any Go code,
  including downstream code deliberately *not* built on this platform (`../waap`'s edge-plane may
  import only these). depguard (`.golangci.yml`, `golangci-lint run ./...`, in CI) rejects any
  non-stdlib import there. Since 2026-11-14 `pkg/kit/httpx` also holds everything stdlib-only that
  `pkg/runtime` used to (CORS, security headers, cookie/CSRF constants, the error body, request ids, W3C trace
  context, access-log `Trace`, `RequestContext`, `ServiceTokenSource`; ids come from `crypto/rand`, not `uuid`);
  `pkg/runtime` keeps only what needs a third-party dependency — `MetricsRegistry` (prometheus) and `RateLimit`
  (`x/time/rate`). Import `httpx`, never re-add a thin alias in `runtime`. Behavior change: `Serve` now returns a listener error (e.g. port in use)
  immediately — the old loop only checked it after a shutdown signal, so a bind failure idled
  until Ctrl-C.
- **`pkg/secrets` — the cloud secret stores** (AWS Secrets Manager, GCP Secret Manager, Vault)
  and the factory (`secrets.Build(ctx, secrets.ConfigFromAppConfig(cfg))`, was
  `control.BuildSecretStore`). `control` keeps only the `SecretStore` interface, `DbCreds` and the
  stdlib `EnvStore`, so `control`/`action`/`web` no longer link three cloud SDKs
  into every binary — only a binary that calls `secrets.Build` does.
  **`VaultStore` targets OpenBao (2026-11-08)**: client is `github.com/openbao/openbao/api/v2`
  (MPL-2.0; `hashicorp/vault/api` is gone from `go.mod`) and the compose `vault` service runs
  `openbao/openbao` in dev mode — same HTTP API, so a HashiCorp Vault server still works. The
  type name and the `VAULT_*` env vars were kept on purpose (OpenBao's CLI reads them too), so no
  caller or deployment config changed. `vaultstore_integration_test.go` (`-tags integration`,
  needs `VAULT_ADDR`/`VAULT_TOKEN`, run by `e2e-manual.yml`) covers KV round trips, AppRole
  renewal with a single-use secret_id, and the re-login fallback.
- **Optional HTTP route groups are their own packages**: `internal/{oauth2routes,
  cronroutes,dashboardroutes,attachmentroutes}`, each exposing `Mount` (an `web.Mount`).
  `web.BuildRouter(state, cors, mounts...)` serves only the core groups (health, metrics,
  metadata, auth, records, users, admin, preferences, platform/tenant config, workflow/audit
  events) plus whatever is passed; `pkg/app` passes `app.DefaultModules()` (all four — the
  previous behavior) unless `Options.Modules` says otherwise. Core `web` no longer imports
  `oauthserver`/`cron`/`dashboards`/`attachments`. Route modules outside the package use the
  exported helpers of `pkg/web` (`RequireAuth`, `WriteJSON`,
  `web.Error`, ...). `web`'s own tests are an external `web_test`
  package that mounts all four, so they exercise the composed server through exported API only.
- **`pkg/storage` is the `ObjectStore` interface only; S3 lives in `pkg/storage/s3store`.**
  Before this, the HTTP side imported `storage` and so linked the AWS SDK (69 packages) into every
  service, although nothing constructs an S3 store yet. `storage.ScopedKey` is the shared
  tenant-prefixing rule every `ObjectStore` implementation must use.
- **`peripherals.Reconcile` (the records-table index reconciler) is deleted** — it targeted the
  generic `records` table dropped in migration 0033, so every boot logged one
  `relation "records" does not exist` WARN per indexed field and built nothing. Indexes on
  dedicated tables come from `reconciler`. `peripherals.Check` (metadata drift) stays.
- **All tests use testify** — every `t.Fatal`/`t.Fatalf`/`t.Error`/`t.Errorf` was rewritten to
  `require`/`assert` (2026-11-07, by a type-aware AST rewrite: `error` → `NoError`/`Error`,
  untyped constants → `EqualValues`, pointers → `Same`, `a || b` → sequential `require`s; an
  `if` whose failure message has side effects, e.g. reads a response body, keeps its `if` with
  `require.FailNow` inside so the side effect still only runs on failure). Don't reintroduce
  bare `t.Fatal`.
- **Token auth: one JWKS issuer, everyone else verifies** (2026-11-08). `pkg/app`'s
  `BuildTokenAuth` resolves 3 modes from config: issuer (`JWKS_KEYS_DIR`: signs EdDSA with the
  key dir's `signing-kid`, publishes `/.well-known/jwks.json`, `jwks_uri` in OAuth2 discovery),
  verifier (`JWKS_URL`: never signs; `/auth/login` and `/auth/token` answer `501
  not_token_issuer` before checking credentials), legacy static RSA (neither set; unchanged).
  `AUTH_JWT_PUBLIC_KEY_PATH` alongside either JWKS mode keeps kid-less RS256 tokens verifying —
  `jwks.VerifierAuto` routes by the token's `kid` header — for a zero-downtime cutover. HTTP and
  gRPC use the same verifier. Both auth paths now set `RequestContext.ForwardedBearerToken`, so a
  service calling a sibling (`recordclient`) acts as the caller — never mint a token on a
  caller's behalf. Rotation needs no restart: `jwks.WatchKeyDir` re-reads the key dir,
  `jwks.SignerStore` always signs with the current signing key, `JwksClient` refetches on an
  unknown kid (at most every 5s — it used to refetch on every unknown kid, an amplification
  vector) and replaces its whole key snapshot on refresh (a retired key used to stay trusted until
  its cache entry expired). Key dir tooling: `dev-tools gen-jwks-key <dir> [kid]`;
  `JWKS_KEYS_DIR=<dir> dev-tools mint-token` mints an EdDSA token.
- **`pkg/app` — the service bootstrap** (`app.Main(app.Options{Name, Entities, WrapBackend,
  ExternalEntities, Actions, Routes, Configure})`): config → pool → router → permissions → JWT keys → metadata
  → reconcile `Entities` in order (`ScopeAllTenants`) → peripherals → CRUD+audit → wrapped backend +
  actions → HTTP (REST only since roadmap 116). This *is* the `metap-app` equivalent the paragraph above says was skipped — `../waap`'s
  three management-plane services needed it (each `main.go` was ~150 copied lines, now ~20).

**Entity fields are native typed columns, no `data jsonb` (2026-11-14, `docs/roadmap/106-native-entity-columns-no-data-jsonb.md`
in `../metap-docs`).** Project owner did not want entity values inside a `data` blob. Every field of an
`EntityDefinition` is now its own typed, nullable column (`FieldKindSQLType`: text, double precision,
numeric(18,4), boolean, date, timestamptz, uuid, jsonb for kind `json`); `code`/`status` stay framework columns.
`metadata.FieldHasRealColumn` is always true and `EntityField.Storage` no longer matters. The service boundary is
unchanged — `RecordDto.Data` is still a JSON object — and the JSON⇄column translation lives in `pkg/action/record_sql.go`
(reads build the object from columns, `jsonb_build` over non-NULL columns; writes spread the payload with
`jsonb_to_record` typed per field; `update`/`transition` skip `system` fields). `pkg/query` (planner, JQL, aggregate,
record-level policy via `ParamBuilder.SetEntity`) compares typed columns and casts bound text to the column's kind.
Read-back format differences: `datetime` comes back in Postgres's ISO form (`+00:00`, not `Z`), `money` with 4 decimals,
a NULL column is an absent key. A new table is created without a `data` column. **A table that still has `data`
is refused** (`reconciler.ErrLegacyDataColumn`) so a service never serves unfilled columns; move it with
`dev-tools migrate-to-native-columns <tenantId> <entity.json> <table> [--all-tenants] [--drop-data]`
(`reconciler.MigrateLegacy` -> `VerifyLegacy` -> `DropLegacyData`, drop only when verification is clean, run it before
deploying the new code and snapshot first). The old sync triggers are dropped by that migration — a leftover one would
overwrite native writes with NULL. Declarative migration ops (`pkg/reconciler/migration.go`) are now column DDL:
widening a type is `ALTER COLUMN TYPE ... USING` (table rewrite), drop-field is `DROP COLUMN`. Integration tests build
their tables through the reconciler (`reconcileEntities` in `pkg/action` tests), never by hand. `metap-lowcode` and the
demo repos still need their own pass (roadmap 106 slices S6, S7).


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

- **`metadata.MetadataRegistry`** owns entity definitions (fields, list views, workflow, actions, scopes); read-only after boot.
- **`action.Service`** is the only thing routes call for record operations: permission check, field-metadata validation, query planning,
  write, workflow status, outbox enqueue, audit enqueue, in one transaction.
- **`permission`**: entity-level is deny-by-default; field- and record-level are allow-by-default when no policy exists for that field or
  action. Read the roles live on every request, never from the token.
- **`query.PlanList`/`PlanAggregate`** are the only place a list or filter becomes SQL; filters, sort and fields must come from entity
  metadata, never from a client-supplied operator.
- **Workflow and events**: side effects go through the outbox in the business transaction (`events.Emit`, `audit.Enqueue`), never straight
  to RabbitMQ. `cmd/outbox-publisher` (or `app.Run`) drains it.
- Route code never imports pgx or an AMQP client; handlers write no SQL. No library package in `pkg/` knows a business entity: that is a
  product's code (`../waap`, `../tenant-manager`).
- Every business route assumes real authentication and a caller context (`web.RC(r)`); tenant is a routing key, not data.

## Frontend

metap has no frontend. `@metap/platform-ui` (`../platform-ui`) and `@metap/ui` (`../design-system`) are separate repos with their own
README/CLAUDE.md; a consumer app runs them (`../metap-demo-jira/web`). Facts the backend must keep true for them:

- The session is an `HttpOnly` cookie plus a readable CSRF cookie; a cookie-authenticated mutation needs the `X-CSRF-Token` header. Bearer
  and API-key requests are unaffected. The client derives "signed in" from `GET /auth/me`, which also renews the session while the user is
  active, up to the operator's absolute cap (`AUTH_SESSION_ABSOLUTE_MAX_SECONDS`).
- A 401 means the session ended: the client sends the user to `/login`. A missing or revoked session row is 401 `session_revoked`.
- `GET /metadata/openapi.json` is public (no tenant data, only the shape). platform-ui's `src/metadata/generated-types.ts` is generated
  from it and never edited by hand: after a change to `pkg/metadata/openapi*.go`, start a backend and run `pnpm generate:types` in
  `../platform-ui`. A property added to the schema gets a `description` there, or the generated type loses its comment.
- Do not browser-test frontend changes from here (policy above): typecheck, lint, hand over.
