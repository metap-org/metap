# Metap

Metap is a metadata-driven platform core in Go. An entity's behaviour (fields, list views, validation, workflow, actions) is declared
once as metadata; CRUD, list, aggregate, workflow and action endpoints are generated from it. Each concern (metadata, permission, query
planning, workflow, outbox, audit) is an explicit service with a fixed boundary.

- **API:** HTTP/JSON only. Generic entity routes under `/api/{entity}`, typed operations for accounts and administration, OpenAPI at
  `/metadata/openapi.json` and `/metadata/api.json`.
- **Stack:** Go (`github.com/metap-org/metap`, one module at the root), pgx and PostgreSQL, RabbitMQ through a transactional outbox,
  Redis/Dragonfly for caches, Vault/OpenBao/AWS/GCP for secrets (optional).
- **Layout:** `pkg/` library packages, `cmd/` operations binaries (`db-migrate`, `outbox-publisher`, `cron-scheduler`, `dev-tools`),
  `internal/` private code, `migrations/` SQL embedded as `migrations.FS`.
- **Stability:** v1 follows SemVer for the REST API, entity metadata, the tier-1 Go packages, the database schema, configuration and
  inter-service contracts. See `docs/compatibility.md` in `../metap-docs`; changes are listed in `CHANGELOG.md`.

Products are built on it as separate repos: `../waap` (a WAAP product, single database) and `../tenant-manager` (a tenancy service).
`../platform-ui` and `../design-system` are the frontend packages. Building on metap: `docs/guides/01-xay-dung-tren-metap.md`.

## Commands

From the repo root:

```
go build ./...
go vet ./...
go test ./...                      # unit tests, no services needed
go test -tags integration ./...    # needs Postgres, and for some packages RabbitMQ, Redis and OpenBao
gofmt -l .
golangci-lint run ./...
```

For the integration tests: `docker compose up -d postgres dragonfly` (add `rabbitmq vault` for the full suite). `pkg/testkit` uses the
compose Postgres on `localhost:5433`; set `METAP_TEST_DATABASE_URL` to use another.

## Docs

Documentation lives in the sibling repo `../metap-docs` (Vietnamese): architecture (arc42), ADRs, guides, the roadmap, the migration
guide (`docs/migrations.md`) and the release process (`docs/release.md`). Conventions for working in this repo: `CLAUDE.md`.
