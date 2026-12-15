// Package migrations embeds this repo's SQL migrations, so binaries (cmd/db-migrate,
// cmd/dev-tools) and tests apply the real files without depending on the working directory.
// Set MIGRATIONS_DIR to override with an on-disk directory instead.
package migrations

import "embed"

// FS holds every *.sql migration file at its root, e.g. "0100_accounts_and_access.sql".
//
//go:embed *.sql
var FS embed.FS

// Baseline is the platform tables of the latest version with no schema in any name: what a tenant's own
// schema is created from (tenancy.ProvisionSchema). Regenerate it with `dev-tools gen-baseline` after a
// migration; a test fails while it is behind.
//
//go:embed baseline/baseline.sql
var Baseline string
