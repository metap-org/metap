package tenancy

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/migrations"
	"github.com/metap-org/metap/pkg/db/migrate"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// ProvisionSchema creates a tenant's own schema in the shared database and builds the platform tables in
// it from the baseline: a tenant per schema instead of a database per tenant. It runs in one transaction,
// so a failure leaves nothing behind, and it does nothing when the schema already holds the platform
// tables (calling it again is safe). Every table, index and function is created without a schema name,
// under search_path = the new schema alone: nothing it creates can land in, or later resolve to, another
// tenant's schema or public. The migrations are recorded as applied; ones added after the baseline run
// with RunFS on a connection whose search_path is the schema. Entity tables of a product are not part of
// this: they are built by the product's own migrations in the same schema (their names carry no schema).
func ProvisionSchema(ctx context.Context, pool *pgxpool.Pool, schemaName string) error {
	if err := ValidateSchemaName(schemaName); err != nil {
		return err
	}
	if schemaName == standard.SchemaPublic {
		return fmt.Errorf("public is not a tenant schema")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var present bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = 'meta_users')`, schemaName).
		Scan(&present); err != nil {
		return err
	}
	if present {
		return nil
	}
	quoted := pgx.Identifier{schemaName}.Sanitize()
	if _, err := tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+quoted); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+quoted); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, migrations.Baseline); err != nil {
		return fmt.Errorf("building the platform tables in %s: %w", schemaName, err)
	}
	if _, err := tx.Exec(ctx, "SELECT meta_ensure_audit_partitions(now()::date, 12)"); err != nil {
		return err
	}
	if err := migrate.RecordApplied(ctx, tx, migrations.FS); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
