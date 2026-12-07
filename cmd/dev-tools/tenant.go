package main

import (
	"context"
	"fmt"
	"os"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission/rolestore"

	"github.com/metap-org/metap/pkg/permission"
)

// seedAdmin mirrors seed-admin.mjs, via rolestore.AssignRole (the same function the
// peripherals package's own e2e tests already verify against the real dev Postgres) instead of
// a hand-rolled query.
func seedAdmin(args []string) error {
	if len(args) < 4 {
		fmt.Fprintln(os.Stderr, "Usage: dev-tools seed-admin <tenantId> <userId>")
		os.Exit(1)
	}
	ctx := context.Background()
	pool, err := connectShared(ctx, 1)
	if err != nil {
		return err
	}
	defer pool.Close()

	tenantID, err := parseUUID(args[2])
	if err != nil {
		return err
	}
	userID, err := parseUUID(args[3])
	if err != nil {
		return err
	}

	router := routerFor(pool)
	tx, err := router.Begin(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("failed to resolve tenant %s's database: %w", tenantID, err)
	}
	defer tx.Rollback(ctx)
	if err := rolestore.AssignRole(
		ctx,
		tx,
		tenantID,
		userID,
		permission.RoleAdmin,
		nil,
	); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	fmt.Printf("Granted 'admin' role to user %s in tenant %s.\n", userID, tenantID)
	return nil
}

// createUser is the dev-seeding counterpart to UserAdminService.CreateUser — both go through
// pkg/identity, so a seeded dev user and an admin-provisioned one get their password hashed
// identically. An email that already has an account joins this tenant with its password unchanged.
func createUser(args []string) error {
	if len(args) < 5 {
		fmt.Fprintln(os.Stderr, "Usage: dev-tools create-user <tenantId> <email> <password>")
		os.Exit(1)
	}
	ctx := context.Background()
	pool, err := connectShared(ctx, 1)
	if err != nil {
		return err
	}
	defer pool.Close()

	tenantID, err := parseUUID(args[2])
	if err != nil {
		return err
	}
	email, password := args[3], args[4]

	// Members live in the shared database for every tenant (pkg/identity), so no tenant routing.
	user, err := identity.CreateUser(ctx, pool, tenantID, email, password)
	if err != nil {
		return err
	}

	fmt.Printf("Created user %s (%s) in tenant %s.\n", user.ID, email, tenantID)
	return nil
}
