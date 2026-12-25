//go:build integration

package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

// shelf is a storage in memory. broken changes what it takes.
type shelf struct {
	files  map[string][]byte
	broken func([]byte) []byte
}

func (s *shelf) Put(_ context.Context, tenant uuid.UUID, key string, data []byte, _ string) error {
	if s.broken != nil {
		data = s.broken(append([]byte(nil), data...))
	}
	s.files[tenant.String()+"/"+key] = data
	return nil
}

func (s *shelf) Get(_ context.Context, tenant uuid.UUID, key string) ([]byte, bool, error) {
	data, ok := s.files[tenant.String()+"/"+key]
	return data, ok, nil
}

func (s *shelf) Exists(ctx context.Context, tenant uuid.UUID, key string) (bool, error) {
	_, ok, err := s.Get(ctx, tenant, key)
	return ok, err
}

func (s *shelf) Delete(context.Context, uuid.UUID, string) error { return nil }

func TestOldHistoryGoesToTheStorageAndComesBack(t *testing.T) {
	ctx := t.Context()
	pool, tenant := testkit.NewPostgres(t), uuid.New()
	store, files := NewPostgresStore(pool), &shelf{files: map[string][]byte{}}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, `SELECT meta_ensure_audit_partitions('2026-01-01', 1)`)
	require.NoError(t, err)

	record, reason := uuid.New(), "dấu <&> \"nháy\"\u2028 and\nlines"
	var version int32 = 3
	write := func(at time.Time) {
		require.NoError(t, store.Record(ctx, tenant, Entry{
			TenantID:     tenant,
			Entity:       "test.orders",
			RecordID:     record,
			Action:       ActionUpdate,
			Reason:       &reason,
			ActorUserID:  &tenant,
			VersionAfter: &version,
			ParentEntity: &reason,
			ParentID:     &record,
			OccurredAt:   at,
			Diff: JsonObject{
				"b": json.RawMessage(`{"after": 1.50, "before": "<é>"}`),
				"a": json.RawMessage(`null`),
			},
		}))
	}
	for month := 1; month <= 6; month++ {
		for day := 1; day <= 3; day++ {
			write(time.Date(2026, time.Month(month), day, 1, 2, 3, 456789000, time.UTC))
		}
	}
	write(
		time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC),
	) // It came late, so its place in the chain is after June.
	history := func() []Row {
		rows, err := store.Query(ctx, tenant, Query{Entity: "test.orders", RecordID: record})
		require.NoError(t, err)
		return rows
	}
	all := history()
	require.Len(t, all, 19)
	good := func(archived int64) {
		t.Helper()
		report, err := store.VerifyChain(ctx, tenant)
		require.NoError(t, err)
		require.True(t, report.OK, "%+v", report)
		require.Equal(t, archived, report.Archived)
		require.EqualValues(t, 19, report.HeadSeq)
	}
	good(0)
	before := MonthsAgo(now, 3)
	require.Equal(t, "2026-03-01", before.Format(time.DateOnly))
	require.Equal(
		t,
		"2025-12-01",
		MonthsAgo(time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), 1).Format(time.DateOnly),
	)

	dropped, err := DropArchived(ctx, pool, before)
	require.NoError(t, err)
	require.Zero(t, dropped, "nothing is in the storage")

	// What does not come back as it was is no archive.
	files.broken = func(b []byte) []byte { b[len(b)/2]++; return b }
	_, err = Archive(ctx, pool, files, tenant, before)
	require.ErrorContains(t, err, "was changed")
	dropped, err = DropArchived(ctx, pool, before)
	require.NoError(t, err)
	require.Zero(t, dropped)

	files.broken = nil
	written, err := Archive(ctx, pool, files, tenant, before)
	require.NoError(t, err)
	require.Equal(t, 19, written, "the late entry of January is the last of the chain")
	written, err = Archive(ctx, pool, files, tenant, before)
	require.NoError(t, err)
	require.Zero(t, written)
	good(19)

	dropped, err = DropArchived(ctx, pool, before)
	require.NoError(t, err)
	require.Equal(t, 2, dropped, "January and February")
	require.Len(t, history(), 12)
	good(19)
	missing, err := ArchivedBefore(ctx, pool)
	require.NoError(t, err)
	require.NotNil(t, missing)

	// January comes back for a day.
	january, until := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Now().Add(24*time.Hour)
	for _, want := range []int64{4, 0} {
		restored, err := RestoreArchived(
			ctx,
			pool,
			files,
			tenant,
			january,
			january.AddDate(0, 1, 0),
			until,
		)
		require.NoError(t, err)
		require.Equal(t, want, restored)
	}
	require.Len(t, history(), 16)
	require.Subset(t, all, history(), "as they were")
	_, err = DropArchived(ctx, pool, before)
	require.NoError(t, err)
	require.Len(t, history(), 16, "the day is not over")
	_, err = pool.Exec(
		ctx,
		`UPDATE meta_audit_archives SET restored_until = now() - interval '1 minute'`,
	)
	require.NoError(t, err)
	_, err = DropArchived(ctx, pool, before)
	require.NoError(t, err)
	require.Len(t, history(), 12)

	// New entries go on after the archive, and the next one after the last.
	write(now)
	report, err := store.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	require.True(t, report.OK)
	require.EqualValues(t, 1, report.Checked)
	written, err = Archive(ctx, pool, files, tenant, now.AddDate(0, 1, 0))
	require.NoError(t, err)
	require.Equal(t, 1, written)
	checked, err := VerifyArchive(ctx, pool, files, tenant)
	require.NoError(t, err)
	require.EqualValues(t, 20, checked)
	require.Len(t, files.files, 2)

	// Somebody removes a piece.
	delete(files.files, tenant.String()+"/audit/000000000001.jsonl.gz")
	_, err = VerifyArchive(ctx, pool, files, tenant)
	require.ErrorContains(t, err, "is not in the storage")
}

func TestALongHistoryIsArchivedInPieces(t *testing.T) {
	ctx := t.Context()
	pool, tenant := testkit.NewPostgres(t), uuid.New()
	store, files := NewPostgresStore(pool), &shelf{files: map[string][]byte{}}
	require.NoError(t, fill(ctx, store, tenant, 2*archivePiece+1))
	written, err := Archive(ctx, pool, files, tenant, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 2*archivePiece+1, written)
	require.Len(t, files.files, 3)
	checked, err := VerifyArchive(ctx, pool, files, tenant)
	require.NoError(t, err)
	require.EqualValues(t, 2*archivePiece+1, checked)
	dropped, err := DropArchived(ctx, pool, MonthsAgo(time.Now(), 0))
	require.NoError(t, err)
	require.Zero(t, dropped, "this month is not over")
}

func fill(ctx context.Context, store *PostgresStore, tenant uuid.UUID, n int) error {
	for done := 0; done < n; {
		entries := make([]Pending, 0, 500)
		for ; len(entries) < 500 && done < n; done++ {
			entries = append(entries, Pending{ID: uuid.New(), Entry: Entry{
				TenantID:   tenant,
				Entity:     "test.orders",
				RecordID:   uuid.New(),
				OccurredAt: time.Now(),
				Diff:       JsonObject{"n": json.RawMessage(fmt.Sprintf(`{"after": %d}`, done))},
			}})
		}
		if err := store.RecordAllOnce(ctx, tenant, entries); err != nil {
			return err
		}
	}
	return nil
}

var _ ArchiveDB = (*pgxpool.Pool)(nil)
