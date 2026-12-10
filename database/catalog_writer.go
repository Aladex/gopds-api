package database

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"gopds-api/logging"

	"github.com/go-pg/pg/v10"
)

// The catalog writer: one process at a time writes the catalog from archives,
// whether a scan (full, single archive, intake) or an upload's approval. The
// key pair is 'upld', 1.
const (
	catalogWriterLockClass = 0x75706c64
	catalogWriterLockID    = 1
	// pgLockNotAvailable is SQLSTATE lock_not_available.
	pgLockNotAvailable = "55P03"
)

// ErrCatalogOwnershipLost is a writer that is no longer the catalog writer:
// its lock session is gone, or another writer has taken over since. It must
// stop: nothing it does from here on is fenced.
var ErrCatalogOwnershipLost = errors.New("database: the catalog writer lost its ownership")

// CatalogWriter is this process's ownership of the catalog: a session-level
// advisory lock on a connection of its own, and the fence epoch it advanced
// when it took the lock (migration 89). Every side effect of the work it
// covers runs in a Fenced section.
type CatalogWriter struct {
	db    *pg.DB
	conn  *pg.Conn
	epoch int64

	mu       sync.Mutex
	released bool
}

// TryCatalogWriter takes the catalog writer without waiting. ok is false
// when another session holds the lock, or when a writer whose session was
// lost is still inside a fenced section: the fence is advanced with NOWAIT,
// so a takeover never waits for or interleaves with it.
func TryCatalogWriter(ctx context.Context, db *pg.DB) (w *CatalogWriter, ok bool, err error) {
	conn := db.Conn()
	if _, err = conn.QueryOneContext(ctx, pg.Scan(&ok), `SELECT pg_try_advisory_lock(?, ?)`,
		catalogWriterLockClass, catalogWriterLockID); err != nil {
		_ = conn.Close()
		return nil, false, fmt.Errorf("taking the catalog writer lock: %w", err)
	}
	if !ok {
		_ = conn.Close()
		return nil, false, nil
	}
	w = &CatalogWriter{db: db, conn: conn}
	err = conn.RunInTransaction(ctx, func(tx *pg.Tx) error {
		var current int64
		if _, lockErr := tx.QueryOneContext(ctx, pg.Scan(&current),
			`SELECT epoch FROM catalog_writer_fence WHERE id = 1 FOR UPDATE NOWAIT`); lockErr != nil {
			return lockErr
		}
		_, advanceErr := tx.QueryOneContext(ctx, pg.Scan(&w.epoch),
			`UPDATE catalog_writer_fence SET epoch = epoch + 1 WHERE id = 1 RETURNING epoch`)
		return advanceErr
	})
	if err != nil {
		w.Release()
		var pgErr pg.Error
		if errors.As(err, &pgErr) && pgErr.Field('C') == pgLockNotAvailable {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("advancing the catalog writer fence: %w", err)
	}
	return w, true, nil
}

// CatalogWriterBusy reports whether some session holds the catalog writer
// lock, without taking it.
func CatalogWriterBusy(ctx context.Context, db pg.DBI) (busy bool, err error) {
	if _, err = db.QueryOneContext(ctx, pg.Scan(&busy), `SELECT EXISTS (SELECT 1 FROM pg_locks
		WHERE locktype = 'advisory' AND classid = ? AND objid = ? AND objsubid = 2 AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`,
		catalogWriterLockClass, catalogWriterLockID); err != nil {
		return false, fmt.Errorf("checking the catalog writer: %w", err)
	}
	return busy, nil
}

// Fenced runs fn as the catalog writer, in one transaction on the pool that
// first checks this writer still owns the catalog: its lock session holds the
// lock, and the fence still has its epoch, read FOR SHARE. The share lock
// holds until the transaction ends, so no new writer can take over while fn
// runs: its writes through tx, and whatever it does outside the database
// (a PUT, a scan through other connections), happen inside this writer's
// tenure or not at all. A lost ownership is ErrCatalogOwnershipLost, and fn
// does not run.
func (w *CatalogWriter) Fenced(ctx context.Context, fn func(tx *pg.Tx) error) error {
	return w.fenced(ctx, fn, true)
}

// fenced is Fenced; checkSession false leaves the fence alone to refuse.
func (w *CatalogWriter) fenced(ctx context.Context, fn func(tx *pg.Tx) error, checkSession bool) error {
	return w.db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if err := w.checkFence(ctx, tx); err != nil {
			return err
		}
		// The fence is held from here on: the session checked now is the
		// one this section runs under.
		if err := w.holdsLock(ctx, checkSession); err != nil {
			return err
		}
		return fn(tx)
	})
}

// checkFence reads the fence row with this writer's epoch FOR SHARE in tx: no
// row is a writer that took over since. The share lock holds until tx ends,
// so no writer takes over before tx's writes commit or roll back.
func (w *CatalogWriter) checkFence(ctx context.Context, tx pg.DBI) error {
	w.mu.Lock()
	released := w.released
	w.mu.Unlock()
	if released {
		return fmt.Errorf("%w: released", ErrCatalogOwnershipLost)
	}
	var current []int64
	if _, err := tx.QueryContext(ctx, &current, `SELECT epoch FROM catalog_writer_fence
		WHERE id = 1 AND epoch = ? FOR SHARE`, w.epoch); err != nil {
		return fmt.Errorf("reading the catalog writer fence: %w", err)
	}
	if len(current) == 0 {
		return fmt.Errorf("%w: another writer took over", ErrCatalogOwnershipLost)
	}
	return nil
}

// Held reports, outside any transaction, whether this writer still owns the
// catalog as far as its own lock session can tell: it was not released and
// the session still holds the lock. A long piece of work checks it between
// its steps, so losing the session stops it even before anyone takes over.
func (w *CatalogWriter) Held(ctx context.Context) error {
	return w.holdsLock(ctx, true)
}

type catalogWriterKey struct{}

// Context returns ctx carrying this writer as the token of the work done
// under it. Every write of that work checks the token in its own transaction
// (CheckCatalogWriter), wherever the transaction runs: a scanner writing
// through other connections than the writer's is fenced where it writes.
func (w *CatalogWriter) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, catalogWriterKey{}, w)
}

// CheckCatalogWriter is the first statement of a transaction that writes
// catalog data or scan state: with a writer in ctx it holds that writer's
// fence epoch FOR SHARE until tx ends, or refuses with
// ErrCatalogOwnershipLost when another writer has taken over or the writer
// was released. Without a writer in ctx (a caller outside the site's scans
// and approvals, such as a tool or a test) it checks nothing.
func CheckCatalogWriter(ctx context.Context, tx pg.DBI) error {
	w, ok := ctx.Value(catalogWriterKey{}).(*CatalogWriter)
	if !ok || w == nil {
		return nil
	}
	return w.checkFence(ctx, tx)
}

// withCatalogWriter runs a write of scan state: on the pool as before when
// ctx carries no writer, in a transaction checked against the writer
// otherwise.
func withCatalogWriter(ctx context.Context, fn func(conn pg.DBI) error) error {
	if w, ok := ctx.Value(catalogWriterKey{}).(*CatalogWriter); !ok || w == nil {
		return fn(db)
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if err := CheckCatalogWriter(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// holdsLock checks that the writer was not released and, with checkSession,
// that its lock session still holds the lock.
func (w *CatalogWriter) holdsLock(ctx context.Context, checkSession bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return fmt.Errorf("%w: released", ErrCatalogOwnershipLost)
	}
	if !checkSession {
		return nil
	}
	var held bool
	_, err := w.conn.QueryOneContext(ctx, pg.Scan(&held), `SELECT EXISTS (SELECT 1 FROM pg_locks
		WHERE locktype = 'advisory' AND classid = ? AND objid = ? AND objsubid = 2 AND granted
			AND pid = pg_backend_pid())`, catalogWriterLockClass, catalogWriterLockID)
	if err != nil || !held {
		return fmt.Errorf("%w: the lock session (held %v, %v)", ErrCatalogOwnershipLost, held, err)
	}
	return nil
}

// Release gives the lock back and returns its connection; calling it again,
// or on nil, does nothing. A session that cannot unlock is ended rather than
// handed back to the pool holding the lock.
func (w *CatalogWriter) Release() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return
	}
	w.released = true
	releaseWriterLock(w.conn)
}

func releaseWriterLock(conn *pg.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), publishUnlockTimeout)
	defer cancel()
	var unlocked bool
	_, err := conn.QueryOneContext(ctx, pg.Scan(&unlocked), `SELECT pg_advisory_unlock(?, ?)`,
		catalogWriterLockClass, catalogWriterLockID)
	if err == nil && unlocked {
		_ = conn.Close()
		return
	}
	logging.Errorf("catalog writer: unlock failed (%v, unlocked %v); ending the session", err, unlocked)
	_, _ = conn.ExecContext(ctx, `SELECT pg_terminate_backend(pg_backend_pid())`)
	_ = conn.Close()
}
