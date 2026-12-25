package audit

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metap-org/metap/pkg/storage"
)

// archivePiece is how many entries one object has. It is held in memory.
const archivePiece = 20_000

// ArchiveDB is a database with an audit trail: a pool, or one connection.
type ArchiveDB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// archivedEntry is a line of an archive: a row of meta_audit_trail_entries.
type archivedEntry struct {
	Seq              int64      `json:"seq"`
	ID               uuid.UUID  `json:"id"`
	Entity           string     `json:"entity"`
	RecordID         uuid.UUID  `json:"recordId"`
	Action           string     `json:"action"`
	TransitionAction *string    `json:"transitionAction,omitempty"`
	ActorUserID      *uuid.UUID `json:"actorUserId,omitempty"`
	Reason           *string    `json:"reason,omitempty"`
	// Diff is the text of the jsonb, as the hash is of that text.
	Diff         json.RawMessage `json:"diff"`
	VersionAfter *int32          `json:"versionAfter,omitempty"`
	OccurredAt   time.Time       `json:"occurredAt"`
	ParentEntity *string         `json:"parentEntity,omitempty"`
	ParentID     *uuid.UUID      `json:"parentId,omitempty"`
	PrevHash     []byte          `json:"prevHash"`
	Hash         []byte          `json:"hash"`
}

const archiveColumns = `seq, id, entity, record_id, action, transition_action, actor_user_id, reason, diff,
	version_after, occurred_at, parent_entity, parent_id, prev_hash, hash`

// piece is a row of meta_audit_archives.
type piece struct {
	FirstSeq, LastSeq  int64
	PrevHash, LastHash []byte
	FirstAt, LastAt    time.Time
	Key                string
	SHA256             []byte
	Size               int64
}

const pieceColumns = `first_seq, last_seq, prev_hash, last_hash, first_at, last_at, object_key, sha256, size`

// MonthsAgo is the start of the month that many months before the one of now. Archives and partitions go by months.
func MonthsAgo(now time.Time, months int) time.Time {
	now = now.UTC()
	return time.Date(now.Year(), now.Month()-time.Month(months), 1, 0, 0, 0, 0, time.UTC)
}

// Archive writes the entries of before a time into the storage, in pieces of the chain, and notes each piece in
// meta_audit_archives after it was read back and its chain was computed again. It removes nothing, see DropArchived. It can
// run again, and goes on where it stopped. It returns how many entries it wrote.
//
// Entries of before the chain (migration 0050) have no place in it. Their months stay in the database.
func Archive(
	ctx context.Context,
	db ArchiveDB,
	files storage.ObjectStore,
	tenant uuid.UUID,
	before time.Time,
) (int, error) {
	var until *int64
	if err := db.QueryRow(ctx,
		`SELECT max(seq) FROM meta_audit_trail_entries WHERE occurred_at < $1`, before,
	).Scan(&until); err != nil || until == nil {
		return 0, err
	}
	written := 0
	for {
		last, hash, err := archivedTo(ctx, db)
		if err != nil || last >= *until {
			return written, err
		}
		n, err := archiveNext(ctx, db, files, tenant, last, hash, *until)
		if written += n; err != nil {
			return written, err
		}
	}
}

// archivedTo is the end of the last piece.
func archivedTo(ctx context.Context, db ArchiveDB) (seq int64, hash []byte, err error) {
	err = db.QueryRow(
		ctx,
		`SELECT last_seq, last_hash FROM meta_audit_archives ORDER BY first_seq DESC LIMIT 1`,
	).Scan(&seq, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, []byte{0}, nil
	}
	return seq, hash, err
}

func archiveNext(
	ctx context.Context,
	db ArchiveDB,
	files storage.ObjectStore,
	tenant uuid.UUID,
	after int64,
	prev []byte,
	until int64,
) (int, error) {
	until = min(until, after+archivePiece)
	rows, err := db.Query(ctx, `SELECT `+archiveColumns+` FROM meta_audit_trail_entries
		WHERE seq > $1 AND seq <= $2 ORDER BY seq`, after, until)
	if err != nil {
		return 0, err
	}
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[archivedEntry])
	if err != nil {
		return 0, err
	}
	if int64(len(entries)) != until-after {
		return 0, fmt.Errorf("the audit chain has a gap between %d and %d", after, until)
	}
	body, err := pack(entries)
	if err != nil {
		return 0, err
	}
	sum := sha256.Sum256(body)
	p := piece{
		FirstSeq: after + 1, LastSeq: until, PrevHash: prev, LastHash: entries[len(entries)-1].Hash,
		FirstAt: entries[0].OccurredAt, LastAt: entries[0].OccurredAt,
		Key: fmt.Sprintf("audit/%012d.jsonl.gz", after+1), SHA256: sum[:], Size: int64(len(body)),
	}
	for _, e := range entries {
		if e.OccurredAt.Before(p.FirstAt) {
			p.FirstAt = e.OccurredAt
		}
		if e.OccurredAt.After(p.LastAt) {
			p.LastAt = e.OccurredAt
		}
	}
	if err := files.Put(ctx, tenant, p.Key, body, "application/gzip"); err != nil {
		return 0, err
	}
	// What the storage has now decides, and not what was sent.
	if _, err := readPiece(ctx, db, files, tenant, p); err != nil {
		return 0, err
	}
	_, err = db.Exec(ctx, `INSERT INTO meta_audit_archives (`+pieceColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (first_seq) DO NOTHING`,
		p.FirstSeq, p.LastSeq, p.PrevHash, p.LastHash, p.FirstAt, p.LastAt, p.Key, p.SHA256, p.Size)
	return len(entries), err
}

func pack(entries []archivedEntry) ([]byte, error) {
	var body bytes.Buffer
	zip := gzip.NewWriter(&body)
	lines := json.NewEncoder(zip)
	lines.SetEscapeHTML(false)
	for _, e := range entries {
		if err := lines.Encode(e); err != nil {
			return nil, err
		}
	}
	err := zip.Close()
	return body.Bytes(), err
}

// readPiece reads a piece and checks that it is the one of its row, and that its chain is whole.
func readPiece(
	ctx context.Context, db ArchiveDB, files storage.ObjectStore, tenant uuid.UUID, p piece,
) ([]archivedEntry, error) {
	body, found, err := files.Get(ctx, tenant, p.Key)
	switch {
	case err != nil:
		return nil, err
	case !found:
		return nil, fmt.Errorf("%s is not in the storage", p.Key)
	}
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], p.SHA256) {
		return nil, fmt.Errorf("%s was changed", p.Key)
	}
	zip, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	entries := make([]archivedEntry, 0, p.LastSeq-p.FirstSeq+1)
	for lines := json.NewDecoder(bufio.NewReader(zip)); ; {
		var e archivedEntry
		if err := lines.Decode(&e); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Key, err)
		}
		entries = append(entries, e)
	}
	if err := checkPiece(ctx, db, p, entries); err != nil {
		return nil, fmt.Errorf("%s: %w", p.Key, err)
	}
	return entries, nil
}

// checkPiece follows the chain through entries. The database computes the hashes, as it did when they were written.
func checkPiece(ctx context.Context, db ArchiveDB, p piece, entries []archivedEntry) error {
	prev := p.PrevHash
	for i, e := range entries {
		if e.Seq != p.FirstSeq+int64(i) || !bytes.Equal(e.PrevHash, prev) {
			return fmt.Errorf("the chain is broken at %d", e.Seq)
		}
		prev = e.Hash
	}
	if int64(len(entries)) != p.LastSeq-p.FirstSeq+1 || !bytes.Equal(prev, p.LastHash) {
		return errors.New("the chain does not end where it should")
	}
	var wrong *int64
	err := db.QueryRow(ctx, `SELECT min(seq) FROM `+givenEntries+` WHERE hash <> meta_audit_entry_hash(prev_hash, seq, id,
		entity, record_id, action, transition_action, actor_user_id, reason, diff, version_after, occurred_at,
		parent_entity, parent_id)`, entryLists(entries)...).
		Scan(&wrong)
	if err == nil && wrong != nil {
		err = fmt.Errorf("entry %d is not what its hash says", *wrong)
	}
	return err
}

const givenEntries = `(SELECT seq, id, entity::varchar, record_id, action::varchar, transition_action::varchar, actor_user_id,
		reason, diff::jsonb, version_after, occurred_at, parent_entity::varchar, parent_id, prev_hash, hash
	FROM unnest($1::bigint[], $2::uuid[], $3::text[], $4::uuid[], $5::text[], $6::text[], $7::uuid[], $8::text[], $9::text[],
		$10::integer[], $11::timestamptz[], $12::text[], $13::uuid[], $14::bytea[], $15::bytea[]) AS g(seq, id, entity,
		record_id, action, transition_action, actor_user_id, reason, diff, version_after, occurred_at, parent_entity,
		parent_id, prev_hash, hash)) AS given`

func entryLists(entries []archivedEntry) []any {
	seqs, prev, hashes := make(
		[]int64,
		0,
		len(entries),
	), make(
		[][]byte,
		0,
		len(entries),
	), make(
		[][]byte,
		0,
		len(entries),
	)
	c := newColumns(len(entries))
	for _, e := range entries {
		seqs, prev, hashes = append(seqs, e.Seq), append(prev, e.PrevHash), append(hashes, e.Hash)
		c.ids, c.entities, c.records = append(
			c.ids,
			e.ID,
		), append(
			c.entities,
			e.Entity,
		), append(
			c.records,
			e.RecordID,
		)
		c.actions, c.transitions = append(
			c.actions,
			e.Action,
		), append(
			c.transitions,
			e.TransitionAction,
		)
		c.actors, c.reasons = append(c.actors, e.ActorUserID), append(c.reasons, e.Reason)
		c.diffs, c.versions = append(c.diffs, string(e.Diff)), append(c.versions, e.VersionAfter)
		c.times, c.parents = append(c.times, e.OccurredAt), append(c.parents, e.ParentEntity)
		c.parentIDs = append(c.parentIDs, e.ParentID)
	}
	return append(append([]any{seqs}, c.args()...), prev, hashes)
}

// DropArchived removes months that ended before a time and are in the archive as a whole, and what RestoreArchived put back
// when its time is over. It returns how many months it removed. It needs the owner of the tables.
func DropArchived(ctx context.Context, db ArchiveDB, before time.Time) (int, error) {
	last, _, err := archivedTo(ctx, db)
	if err != nil || last == 0 {
		return 0, err
	}
	names, err := oldPartitions(ctx, db, before)
	if err != nil {
		return 0, err
	}
	dropped := 0
	for _, name := range names {
		gone, err := dropPartition(ctx, db, name, last)
		if err != nil {
			return dropped, fmt.Errorf("%s: %w", name, err)
		}
		if gone {
			dropped++
		}
	}
	_, err = db.Exec(
		ctx,
		`DELETE FROM meta_audit_trail_entries_default e USING meta_audit_archives a
		WHERE e.occurred_at < $1 AND e.seq BETWEEN a.first_seq AND a.last_seq AND a.restored_until < now()`,
		before,
	)
	if err != nil {
		return dropped, err
	}
	_, err = db.Exec(
		ctx,
		`UPDATE meta_audit_archives SET restored_until = NULL WHERE restored_until < now()`,
	)
	return dropped, err
}

// oldPartitions lists the partitions of whole months before a time, the oldest first.
func oldPartitions(ctx context.Context, db ArchiveDB, before time.Time) ([]string, error) {
	rows, err := db.Query(
		ctx,
		`SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = to_regclass('meta_audit_trail_entries') AND c.relname ~ '^meta_audit_trail_entries_[0-9]{6}$'
			AND right(c.relname, 6) < $1 ORDER BY 1`,
		before.UTC().Format("200601"),
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func dropPartition(ctx context.Context, db ArchiveDB, name string, archived int64) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	table := pgx.Identifier{name}.Sanitize()
	// Requests wait behind this lock, so it gives up soon and comes back another day.
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '1s'`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE `+table+` IN SHARE MODE`); err != nil {
		return false, err
	}
	var left bool
	if err := tx.QueryRow(
		ctx,
		`SELECT EXISTS (SELECT FROM `+table+` WHERE seq IS NULL OR seq > $1)`,
		archived,
	).Scan(&left); err != nil || left {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE meta_audit_archives SET dropped_at = now()
		WHERE dropped_at IS NULL AND first_seq <= (SELECT max(seq) FROM `+table+`)`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DROP TABLE `+table); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// RestoreArchived puts the entries of a time back from the storage, so that everybody finds them as before. They go again when
// DropArchived runs after until. It returns how many it put back.
func RestoreArchived(
	ctx context.Context,
	db ArchiveDB,
	files storage.ObjectStore,
	tenant uuid.UUID,
	from, to, until time.Time,
) (int64, error) {
	pieces, err := listPieces(ctx, db, `WHERE last_at >= $1 AND first_at < $2`, from, to)
	if err != nil {
		return 0, err
	}
	var restored int64
	for _, p := range pieces {
		entries, err := readPiece(ctx, db, files, tenant, p)
		if err != nil {
			return restored, err
		}
		tag, err := db.Exec(ctx, `WITH noted AS (UPDATE meta_audit_archives
				SET restored_until = greatest(restored_until, $18) WHERE first_seq = $19)
			INSERT INTO meta_audit_trail_entries (`+archiveColumns+`)
			SELECT `+archiveColumns+` FROM `+givenEntries+`
			WHERE occurred_at >= $16 AND occurred_at < $17 ON CONFLICT DO NOTHING`,
			append(entryLists(entries), from, to, until, p.FirstSeq)...)
		if err != nil {
			return restored, err
		}
		restored += tag.RowsAffected()
	}
	return restored, nil
}

// ArchivedBefore is the time up to which entries are missing here, as they are only in the storage. It is nil when all are here.
func ArchivedBefore(ctx context.Context, db ArchiveDB) (*time.Time, error) {
	var at *time.Time
	err := db.QueryRow(
		ctx,
		`SELECT max(last_at) FROM meta_audit_archives WHERE dropped_at IS NOT NULL AND restored_until IS NULL`,
	).Scan(&at)
	return at, err
}

// ArchivedBefore is the function of that name for the database of a tenant.
func (s *PostgresStore) ArchivedBefore(
	ctx context.Context,
	tenantID uuid.UUID,
) (*time.Time, error) {
	pool, err := s.poolFor(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return ArchivedBefore(ctx, pool)
}

// VerifyArchive reads all pieces from the storage and follows the chain through them. It returns how many entries they have.
func VerifyArchive(
	ctx context.Context,
	db ArchiveDB,
	files storage.ObjectStore,
	tenant uuid.UUID,
) (int64, error) {
	pieces, err := listPieces(ctx, db, "")
	if err != nil {
		return 0, err
	}
	var checked int64
	prev := []byte{0}
	for _, p := range pieces {
		if p.FirstSeq != checked+1 || !bytes.Equal(p.PrevHash, prev) {
			return checked, fmt.Errorf("the archive has a gap at %d", checked+1)
		}
		if _, err := readPiece(ctx, db, files, tenant, p); err != nil {
			return checked, err
		}
		checked, prev = p.LastSeq, p.LastHash
	}
	return checked, nil
}

func listPieces(ctx context.Context, db ArchiveDB, where string, args ...any) ([]piece, error) {
	rows, err := db.Query(
		ctx,
		strings.Join(
			[]string{
				`SELECT ` + pieceColumns + ` FROM meta_audit_archives`,
				where,
				`ORDER BY first_seq`,
			},
			" ",
		),
		args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[piece])
}
