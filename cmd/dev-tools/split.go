package main

import (
	"context"
	"fmt"
	"os"
	"sort"

	"github.com/metap-org/metap/pkg/tenancy/split"
)

// listTenants reports every tenant id found in the database DATABASE_URL points at, so an operator
// can see whether it is shared (migration 0064 needs one tenant per database).
func listTenants(args []string) error {
	ctx := context.Background()
	pool, err := connectShared(ctx, 1)
	if err != nil {
		return err
	}
	defer pool.Close()
	rows, err := split.List(ctx, pool)
	if err != nil {
		return err
	}
	for _, r := range rows {
		fmt.Printf("%s  %d rows\n", r.Tenant, r.Rows)
	}
	if len(rows) > 1 {
		fmt.Printf(
			"%d tenants: run keep-tenant on a copy of this database for each one before migration 0064\n",
			len(rows),
		)
	}
	return nil
}

// keepTenant deletes every other tenant's rows. Without --apply it only reports what it would delete.
func keepTenant(args []string) error {
	apply := false
	var rest []string
	for _, a := range args[2:] {
		if a == "--apply" {
			apply = true
		} else {
			rest = append(rest, a)
		}
	}
	if len(rest) != 1 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: dev-tools keep-tenant <tenantId> [--apply]   (DATABASE_URL: a COPY of the shared database)",
		)
		os.Exit(1)
	}
	tenant, err := parseUUID(rest[0])
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := connectShared(ctx, 1)
	if err != nil {
		return err
	}
	defer pool.Close()
	res, err := split.Keep(ctx, pool, tenant, apply)
	if err != nil {
		return err
	}
	tables := make([]string, 0, len(res.Deleted))
	for t := range res.Deleted {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	for _, t := range tables {
		if n := res.Deleted[t]; n > 0 {
			fmt.Printf("%-50s %d\n", t, n)
		}
	}
	if apply {
		fmt.Printf("deleted %d rows; the database now holds only tenant %s\n", res.Total, tenant)
	} else {
		fmt.Printf("would delete %d rows (nothing changed); add --apply to do it\n", res.Total)
	}
	return nil
}
