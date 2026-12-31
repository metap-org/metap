//go:build integration

package migrate_test

import (
	"context"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/migrations"
	"github.com/metap-org/metap/pkg/db/migrate"
	"github.com/metap-org/metap/pkg/testkit"
)

// undoLegacyDelta is what 0073, 0072 and 0071 did, undone: a database as v1.0.0 left it.
const undoLegacyDelta = `
ALTER TABLE meta_sessions DROP COLUMN sign_in_method;
DROP TABLE meta_webauthn_ceremonies;
DROP TABLE meta_webauthn_credentials;
ALTER TABLE meta_mfa_factors
    ADD COLUMN failed_attempts integer DEFAULT 0 NOT NULL,
    ADD COLUMN locked_until timestamp with time zone;
DROP TABLE meta_mfa_guard;
`

// undoAfterSquash takes back the migrations after 0103.
const undoAfterSquash = `DROP INDEX meta_outbox_events_waiting_idx; DROP TABLE meta_queue_schedules, meta_queue_jobs;
DROP FUNCTION meta_permission_changed() CASCADE; DROP TABLE meta_permission_version;
DROP TABLE meta_audit_archives;
ALTER TABLE meta_sso_states DROP COLUMN connection_id; ALTER TABLE meta_sso_domains DROP COLUMN connection_id;
DROP TABLE meta_user_identities, meta_sso_connections;
DROP TABLE meta_sms;
DROP TABLE meta_mail;
DROP TABLE meta_user_providers;
ALTER TABLE meta_oauth_authorization_codes DROP COLUMN nonce;`

// asLegacy turns a database built by the squashed migrations into one that looks migrated by the old
// files up to last: the tracking table holds their versions and checksums, nothing else.
func asLegacy(t *testing.T, pool *pgxpool.Pool, last int64, checksums map[int64]string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DELETE FROM metap_go_migrations`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, undoAfterSquash)
	require.NoError(t, err)
	for v := int64(0); v <= last; v++ {
		raw, err := hex.DecodeString(checksums[v])
		require.NoError(t, err)
		_, err = pool.Exec(ctx,
			`INSERT INTO metap_go_migrations (version, description, checksum) VALUES ($1, $2, $3)`,
			v, fmt.Sprintf("legacy %d", v), raw)
		require.NoError(t, err)
	}
}

func versions(t *testing.T, pool *pgxpool.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT version FROM metap_go_migrations ORDER BY version`)
	require.NoError(t, err)
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		require.NoError(t, rows.Scan(&v))
		out = append(out, v)
	}
	return out
}

func exists(t *testing.T, pool *pgxpool.Pool, sql string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, pool.QueryRow(context.Background(), sql).Scan(&ok))
	return ok
}

func TestADatabaseOfTheSquashedHistoryIsRefusedUntilItIsAdopted(t *testing.T) {
	pool := testkit.NewPostgres(t)
	asLegacy(t, pool, migrate.LegacyLast, migrate.LegacyChecksumsForTest())

	_, err := migrate.RunFS(context.Background(), pool, migrations.FS)
	require.ErrorIs(t, err, migrate.ErrLegacyHistory)
	require.ErrorIs(
		t,
		migrate.Require(context.Background(), pool, migrations.FS),
		migrate.ErrLegacyHistory,
	)
	_, err = migrate.Rollback(context.Background(), pool, migrations.FS, 0, nil)
	require.ErrorIs(t, err, migrate.ErrLegacyHistory)
}

func TestAdoptingADatabaseAt0073ReplacesTheLedgerAndTouchesNoSchema(t *testing.T) {
	pool := testkit.NewPostgres(t)
	asLegacy(t, pool, migrate.LegacyLast, migrate.LegacyChecksumsForTest())
	ctx := context.Background()

	result, err := migrate.Adopt(ctx, pool, migrations.FS)
	require.NoError(t, err)
	assert.True(t, result.Adopted)
	assert.False(t, result.Delta, "0071-0073 were already applied")
	assert.Equal(t, []int64{100, 101, 102, 103}, versions(t, pool))

	again, err := migrate.Adopt(ctx, pool, migrations.FS)
	require.NoError(t, err)
	assert.False(t, again.Adopted, "adopting twice does nothing")
	applied, err := migrate.RunFS(ctx, pool, migrations.FS)
	require.NoError(t, err)
	assert.Equal(
		t,
		[]int64{104, 105, 106, 107, 108, 109, 110, 111, 112, 113},
		applied.Applied,
		"only what came after the squash is pending",
	)
	assert.True(t, exists(t, pool, `SELECT to_regclass('meta_queue_jobs') IS NOT NULL`))
}

func TestAdoptingAReleasedV100DatabaseAppliesTheDeltaOnTheWay(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, undoLegacyDelta)
	require.NoError(t, err)
	asLegacy(t, pool, migrate.LegacyReleased, migrate.LegacyChecksumsForTest())
	require.False(t, exists(t, pool, `SELECT to_regclass('meta_webauthn_credentials') IS NOT NULL`))

	result, err := migrate.Adopt(ctx, pool, migrations.FS)
	require.NoError(t, err)
	assert.True(t, result.Adopted)
	assert.True(t, result.Delta)
	assert.Equal(t, []int64{100, 101, 102, 103}, versions(t, pool))
	assert.True(t, exists(t, pool, `SELECT to_regclass('meta_webauthn_credentials') IS NOT NULL`))
	assert.True(t, exists(t, pool, `SELECT to_regclass('meta_mfa_guard') IS NOT NULL`))
	assert.True(t, exists(t, pool, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'meta_sessions' AND column_name = 'sign_in_method')`))
	assert.False(t, exists(t, pool, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'meta_mfa_factors' AND column_name = 'failed_attempts')`))
}

func TestAdoptRefusesAHistoryThatIsNotTheSquashedOne(t *testing.T) {
	checks := migrate.LegacyChecksumsForTest()

	t.Run("an edited migration", func(t *testing.T) {
		pool := testkit.NewPostgres(t)
		asLegacy(t, pool, migrate.LegacyLast, checks)
		_, err := pool.Exec(context.Background(),
			`UPDATE metap_go_migrations SET checksum = '\x00' WHERE version = 12`)
		require.NoError(t, err)
		_, err = migrate.Adopt(context.Background(), pool, migrations.FS)
		require.ErrorContains(t, err, "migration 0012 was changed")
		assert.Contains(t, versions(t, pool), int64(12), "nothing was changed")
	})
	t.Run("a database older than v1.0.0", func(t *testing.T) {
		pool := testkit.NewPostgres(t)
		asLegacy(t, pool, 50, checks)
		_, err := migrate.Adopt(context.Background(), pool, migrations.FS)
		require.ErrorContains(t, err, "Upgrade it with v1.0.0 first")
	})
	t.Run("a hole in the history", func(t *testing.T) {
		pool := testkit.NewPostgres(t)
		asLegacy(t, pool, migrate.LegacyLast, checks)
		_, err := pool.Exec(context.Background(),
			`DELETE FROM metap_go_migrations WHERE version = 30`)
		require.NoError(t, err)
		_, err = migrate.Adopt(context.Background(), pool, migrations.FS)
		require.Error(t, err)
	})
}

func TestAdoptLeavesANewDatabaseAlone(t *testing.T) {
	pool := testkit.NewPostgres(t)
	result, err := migrate.Adopt(context.Background(), pool, migrations.FS)
	require.NoError(t, err)
	assert.False(t, result.Adopted)
	assert.Equal(
		t,
		[]int64{100, 101, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111, 112, 113},
		versions(t, pool),
	)
}
