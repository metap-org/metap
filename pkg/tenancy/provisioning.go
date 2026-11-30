// Tenant provisioning — the two flows a CLI has always run inline, pulled out here so a future HTTP
// handler can call the exact same functions instead of a second, hand-copied implementation.
package tenancy

import (
	"context"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission/rolestore"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/db"
	"github.com/metap-org/metap/pkg/db/migrate"
	"github.com/metap-org/metap/pkg/permission"
)

type ProvisionedTenant struct {
	TenantID    uuid.UUID
	AdminUserID uuid.UUID
}

// seedLocalAuthConfig: every newly provisioned tenant gets local (password) auth enabled by
// default — the only provider that has ever existed. A tenant can have more than one provider
// enabled; this is just what every tenant starts with.
func seedLocalAuthConfig(ctx context.Context, db DBTX, tenantID uuid.UUID) error {
	_, err := db.Exec(ctx,
		"INSERT INTO tenant_auth_configs (provider_kind, enabled, config) VALUES ('local', true, '{}'::jsonb) ON CONFLICT (provider_kind) DO NOTHING")
	return err
}

// ProvisionDedicatedDbTenant is the paid tier — migrates dedicatedDatabaseURL (a fresh Postgres
// database) with the same migrations/*.sql the main database runs, so
// records/user_roles/... exist there too, then writes the control.tenants row, creates the admin
// member in the shared database and grants its role on the dedicated database. The caller is responsible for making dsnSecretRef resolvable
// (EnvStore reads it as an env var name) before this tenant is actually routed to — this
// function only writes the registry row, it doesn't touch the running process's environment.
func ProvisionDedicatedDbTenant(ctx context.Context, registry *PostgresTenantRegistry, tenantID uuid.UUID, dsnSecretRef, dedicatedDatabaseURL, migrationsDir, adminEmail, adminPassword string) (*ProvisionedTenant, error) {
	dedicatedPool, err := db.ConnectForMigrate(ctx, dedicatedDatabaseURL)
	if err != nil {
		return nil, err
	}
	defer dedicatedPool.Close()

	if _, err := migrate.Run(ctx, dedicatedPool, migrationsDir); err != nil {
		return nil, err
	}
	// control.tenants is genuinely global platform data — the one registry every tenant is
	// looked up through — never tenant-scoped data itself. There's no way to skip a migration
	// file, so drop the control schema right back out post-migrate — the dedicated DB's own
	// migration-tracking table still records it as applied, which is correct (it did run);
	// nothing here ever migrates that table again.
	if _, err := dedicatedPool.Exec(ctx, "DROP SCHEMA IF EXISTS control CASCADE"); err != nil {
		return nil, err
	}

	if err := registry.Provision(ctx, tenantID, "paid", "dedicated_db", nil, &dsnSecretRef, "active"); err != nil {
		return nil, err
	}
	if err := seedLocalAuthConfig(ctx, dedicatedPool, tenantID); err != nil {
		return nil, err
	}
	// Members live in the shared database for every tenant (pkg/identity); only the role goes
	// into the tenant's own database.
	user, err := identity.CreateUser(ctx, registry.db, tenantID, adminEmail, adminPassword)
	if err != nil {
		return nil, err
	}
	if err := rolestore.AssignRole(ctx, dedicatedPool, tenantID, user.ID, permission.RoleAdmin, nil); err != nil {
		return nil, err
	}

	return &ProvisionedTenant{TenantID: tenantID, AdminUserID: user.ID}, nil
}

// tenantSimpleHex is the 32-lowercase-hex-char form of a UUID (no dashes).
func tenantSimpleHex(id uuid.UUID) string {
	b := id[:]
	const hex = "0123456789abcdef"
	out := make([]byte, 32)
	for i, c := range b {
		out[i*2] = hex[c>>4]
		out[i*2+1] = hex[c&0xf]
	}
	return string(out)
}
