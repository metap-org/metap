// db-migrate runs the platform's own migrations (migrations/*.sql, embedded). Nothing else applies
// them: no service migrates when it boots. A product's entity tables are migrated with the
// service's own `migrate` command, which applies these first (docs/migrations.md).
//
//	db-migrate [up]                 apply what is pending
//	db-migrate status               what is pending (reads only)
//	db-migrate down --to V          show the SQL that returns to version V, and what it destroys
//	db-migrate down --to V --yes    and run it (--allow-data-loss and --include-first when asked)
//	db-migrate adopt                once, for a database migrated before the 0000-0073 squash (back it up first)
//
// DATABASE_URL names the database; MIGRATIONS_DIR reads the files from disk instead.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/metap-org/metap/migrations"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/db"
	"github.com/metap-org/metap/pkg/db/migrate"
	"github.com/metap-org/metap/pkg/kit/standard"
)

func main() {
	config.InitLogging()
	if err := run(context.Background(), os.Args[1:]); err != nil {
		slog.Error("db-migrate failed", standard.LogError, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	command := "up"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet("db-migrate "+command, flag.ContinueOnError)
	to := flags.Int64("to", -1, "version to return to")
	allowDataLoss := flags.Bool("allow-data-loss", false, "needed when rows would be lost")
	includeFirst := flags.Bool("include-first", false, "needed to undo the first migration")
	yes := flags.Bool("yes", false, "run the rollback instead of only printing it")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if command != "up" && command != "status" && command != "down" && command != "adopt" {
		return fmt.Errorf("unknown command %q: use up, status, down or adopt", command)
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := db.ConnectForMigrate(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connecting to postgres: %w", err)
	}
	defer pool.Close()
	var files fs.FS = migrations.FS
	if dir := os.Getenv("MIGRATIONS_DIR"); dir != "" {
		files = os.DirFS(dir)
	}

	switch command {
	case "adopt":
		result, err := migrate.Adopt(ctx, pool, files)
		if err != nil {
			return err
		}
		slog.InfoContext(ctx, "adopt", "adopted", result.Adopted, "delta_applied", result.Delta)
	case "status":
		if err := migrate.Require(ctx, pool, files); err != nil {
			return err
		}
		fmt.Println("up to date")
	case "down":
		return rollback(ctx, pool, files, *to, migrate.Confirmation{
			Yes:           *yes,
			AllowDataLoss: *allowDataLoss,
			IncludeFirst:  *includeFirst,
		})
	default:
		result, err := migrate.RunFS(ctx, pool, files)
		if err != nil {
			return fmt.Errorf("migration failed: %w", err)
		}
		slog.InfoContext(ctx, "done", "applied", result.Applied)
	}
	return nil
}

func rollback(
	ctx context.Context,
	pool *pgxpool.Pool,
	files fs.FS,
	to int64,
	confirmation migrate.Confirmation,
) error {
	if to < 0 {
		return errors.New("name the version to return to: db-migrate down --to <version>")
	}
	target := pool.Config().ConnConfig
	fmt.Printf(
		"Database %q on %s:%d, platform migrations\n",
		target.Database,
		target.Host,
		target.Port,
	)
	done, err := migrate.Rollback(ctx, pool, files, to, func(plan migrate.RollbackPlan) error {
		plan.Describe(os.Stdout)
		return plan.Confirm(confirmation)
	})
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "rolled back", "versions", done)
	return nil
}
