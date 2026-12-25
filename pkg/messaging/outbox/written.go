package outbox

import (
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Which databases this process wrote outbox rows to, and when. The drains look at those often and at others
// rarely (Watch), so a database that nobody changes costs next to nothing.
var written = struct {
	mu   sync.Mutex
	last map[string]time.Time
}{last: map[string]time.Time{}}

// databaseKey is where a connection keeps its database's name for written, as pgx copies the whole
// configuration for each question.
const databaseKey = "metap.outbox.database"

// NoteWritten is for whoever wrote rows with Enqueue through something that is not the connection, such as a batch.
// Enqueue does it by itself otherwise.
func NoteWritten(tx pgx.Tx) { noteWritten(tx) }

// noteWritten remembers that executor's database has a new row. The transaction is still open: whoever looks
// has to go on for a while (writtenLately). An executor that does not tell its connection is
// left to the rare look.
func noteWritten(executor any) {
	tx, ok := executor.(interface{ Conn() *pgx.Conn })
	if !ok {
		return
	}
	conn := tx.Conn()
	if conn == nil {
		return
	}
	known := conn.PgConn().CustomData()
	name, ok := known[databaseKey].(string)
	if !ok {
		name = databaseName(conn.Config())
		known[databaseKey] = name
	}
	note(name)
}

func note(name string) {
	written.mu.Lock()
	defer written.mu.Unlock()
	written.last[name] = time.Now()
}

func databaseName(c *pgx.ConnConfig) string {
	return fmt.Sprintf("%s:%d/%s", c.Host, c.Port, c.Database)
}

// Watch tells a drain which databases to look at now. The zero value looks at every database each time. It is for
// one goroutine.
type Watch struct {
	// Idle is how often a database is looked at to which this process wrote nothing lately. Rows can be
	// there from another process, or from a transaction that took long. 0 = each time.
	Idle time.Duration

	seen map[*pgxpool.Pool]*watched
}

type watched struct {
	name string
	last time.Time
}

// writtenLately is how long a database is looked at each time after a row was written to it. The transaction
// that wrote it has to commit in this time, or the row waits for Idle.
const writtenLately = 5 * time.Second

// Due picks the pools to look at now.
func (w *Watch) Due(pools []*pgxpool.Pool) []*pgxpool.Pool {
	if w.Idle <= 0 {
		return pools
	}
	now := time.Now()
	// Built anew each time, so a pool that was closed is forgotten.
	seen := make(map[*pgxpool.Pool]*watched, len(pools))
	var due []*pgxpool.Pool
	written.mu.Lock()
	defer written.mu.Unlock()
	for _, pool := range pools {
		known, ok := w.seen[pool]
		if !ok {
			known = &watched{name: databaseName(pool.Config().ConnConfig)}
		}
		seen[pool] = known
		if now.Sub(known.last) >= w.Idle || now.Sub(written.last[known.name]) < writtenLately {
			known.last = now
			due = append(due, pool)
		}
	}
	w.seen = seen
	return due
}

// Found tells that a drain found rows in the pool's database, so there may be more and the next looks come soon.
func Found(pool *pgxpool.Pool) { note(databaseName(pool.Config().ConnConfig)) }
