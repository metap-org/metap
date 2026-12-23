package migrate

import (
	"context"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The platform's migrations 0000-0073 were squashed into 0100-0103 before the first release that carried
// 0071 or later (ADR "gộp migration nền"). A database migrated by the old files has them in its tracking
// table; Adopt replaces those rows with the new files', without running the schema again.
const (
	// LegacyLast is the newest migration of the squashed history.
	LegacyLast = 73
	// LegacyReleased is the newest one a release (v1.0.0) shipped; a database at it is missing 0071-0073,
	// which Adopt applies from the embedded delta before it records anything.
	LegacyReleased = 70
	// SquashedLast is the newest migration that came out of the squash. A later one is new to every
	// database, so Adopt leaves it to the next run.
	SquashedLast = 103
)

// legacyDelta is what 0071-0073 did (the WebAuthn tables, the passkey columns, the session's sign-in method).
//
//go:embed legacy/delta_070_to_073.sql
var legacyDelta string

// ErrLegacyHistory: the database was migrated by the migrations that were squashed. Run `db-migrate adopt`
// (after a backup) once, then `db-migrate` for what came after the squash.
var ErrLegacyHistory = errors.New(
	"this database was migrated before the platform migrations were squashed (0000-0073 became 0100-0103): " +
		"back it up and run `db-migrate adopt` once, then `db-migrate`",
)

// legacyVersions are the tracking rows that belong to the squashed history, in order.
func legacyVersions(applied map[int64][]byte) []int64 {
	var out []int64
	for v := range applied {
		if v <= LegacyLast {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// refuseLegacy is ErrLegacyHistory when applied still holds the squashed history.
func refuseLegacy(applied map[int64][]byte) error {
	if len(legacyVersions(applied)) > 0 {
		return ErrLegacyHistory
	}
	return nil
}

// AdoptResult says what Adopt did.
type AdoptResult struct {
	// Adopted is false when the database had no squashed history (a new one, or already adopted).
	Adopted bool
	// Delta is true when 0071-0073 were applied on the way (the database was at the released 0070).
	Delta bool
}

// Adopt moves a database migrated by the squashed migrations 0000-0073 onto the new ones. It checks that
// the tracking table holds exactly 0000-0070 (a v1.0.0 database) or 0000-0073 with the checksums those files
// had, runs the 0071-0073 delta in the first case, then replaces the old rows with the rows of 0100-0103,
// all in one transaction and without running those files (the schema is already there). Migrations after
// them stay pending. A
// database that is not legacy is left alone.
func Adopt(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) (*AdoptResult, error) {
	migrations, err := LoadMigrationsFS(fsys)
	if err != nil {
		return nil, err
	}
	result := &AdoptResult{}
	err = withLock(ctx, pool, func(conn *pgxpool.Conn) error {
		if _, err := conn.Exec(ctx, trackingTableDDL); err != nil {
			return err
		}
		applied, err := platformApplied(ctx, conn)
		if err != nil {
			return err
		}
		legacy := legacyVersions(applied)
		if len(legacy) == 0 {
			return nil
		}
		last := legacy[len(legacy)-1]
		if last != LegacyReleased && last != LegacyLast || int64(len(legacy)) != last+1 {
			return fmt.Errorf(
				"adopt: the tracking table holds %d old migrations up to %d; only a database at %d (v1.0.0) "+
					"or at %d can be adopted. Upgrade it with v1.0.0 first",
				len(legacy),
				last,
				LegacyReleased,
				LegacyLast,
			)
		}
		for _, v := range legacy {
			if hex.EncodeToString(applied[v]) != legacyChecksums[v] {
				return fmt.Errorf(
					"adopt: migration %04d was changed after it was applied, so this is not the history that "+
						"was squashed",
					v,
				)
			}
		}
		for v := range applied {
			if v > LegacyLast {
				return fmt.Errorf("adopt: the tracking table already holds migration %04d", v)
			}
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
		if last == LegacyReleased {
			if _, err := tx.Exec(ctx, legacyDelta); err != nil {
				return fmt.Errorf("adopt: applying 0071-0073: %w", err)
			}
			result.Delta = true
		}
		if _, err := tx.Exec(
			ctx,
			"DELETE FROM metap_go_migrations WHERE version <= $1",
			int64(LegacyLast),
		); err != nil {
			return err
		}
		for _, m := range migrations {
			if m.Version > SquashedLast {
				continue
			}
			if _, err := tx.Exec(
				ctx,
				"INSERT INTO metap_go_migrations (version, description, checksum) VALUES ($1, $2, $3)",
				m.Version,
				m.Description,
				m.Checksum[:],
			); err != nil {
				return fmt.Errorf("adopt: recording %s: %w", m.Filename, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		result.Adopted = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
