package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// tryWriter takes the catalog writer on conn and fails the test on an error.
func tryWriter(t *testing.T, conn *pg.DB) (*CatalogWriter, bool) {
	t.Helper()
	w, ok, err := TryCatalogWriter(context.Background(), conn)
	if err != nil {
		t.Fatalf("TryCatalogWriter: %v", err)
	}
	return w, ok
}

// lockHolder is the backend holding the catalog writer lock in this database.
func lockHolder(t *testing.T, conn *pg.DB) int {
	t.Helper()
	var pid int
	if _, err := conn.QueryOne(pg.Scan(&pid), `SELECT pid FROM pg_locks WHERE locktype = 'advisory'
		AND classid = ? AND objid = ? AND granted
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		catalogWriterLockClass, catalogWriterLockID); err != nil {
		t.Fatalf("finding the lock holder: %v", err)
	}
	return pid
}

func terminate(t *testing.T, conn *pg.DB, pid int) {
	t.Helper()
	var ok bool
	if _, err := conn.QueryOne(pg.Scan(&ok), `SELECT pg_terminate_backend(?)`, pid); err != nil || !ok {
		t.Fatalf("terminating backend %d: %v, %v", pid, ok, err)
	}
	// The signal is asynchronous: wait for the backend, and its locks, to go.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var alive bool
		if _, err := conn.QueryOne(pg.Scan(&alive), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = ?)`,
			pid); err != nil {
			t.Fatal(err)
		}
		if !alive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("backend %d still alive", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The writer belongs to the session that took it: it holds across
// statements and transactions on any pool until released, and the release
// frees it for the next process.
func TestCatalogWriterHoldsUntilReleased(t *testing.T) {
	w := newUploadWorld(t)
	other := pg.Connect(w.db.Options())
	t.Cleanup(func() { _ = other.Close() })

	first, ok := tryWriter(t, w.db)
	if !ok {
		t.Fatal("the first TryCatalogWriter was refused")
	}
	for _, conn := range []*pg.DB{w.db, other} {
		if err := conn.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
			_, txErr := tx.ExecContext(w.ctx, `SELECT 1`)
			return txErr
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, conn := range []*pg.DB{w.db, other} {
		if again, busy := tryWriter(t, conn); busy {
			again.Release()
			t.Fatal("a second TryCatalogWriter succeeded while the first held it")
		}
	}
	if busy, err := CatalogWriterBusy(w.ctx, other); err != nil || !busy {
		t.Fatalf("CatalogWriterBusy while held = %v, %v", busy, err)
	}
	if err := first.Fenced(w.ctx, func(*pg.Tx) error { return nil }); err != nil {
		t.Fatalf("the holder's fenced section: %v", err)
	}
	first.Release()
	first.Release() // a second release is harmless
	if err := first.Fenced(w.ctx, func(*pg.Tx) error { return nil }); !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Fatalf("a fenced section after release: %v", err)
	}
	if busy, err := CatalogWriterBusy(w.ctx, other); err != nil || busy {
		t.Fatalf("CatalogWriterBusy after release = %v, %v", busy, err)
	}
	next, ok := tryWriter(t, other)
	if !ok {
		t.Fatal("TryCatalogWriter after release was refused")
	}
	next.Release()
	var held int
	if _, err := w.db.QueryOne(pg.Scan(&held), `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND classid = ? AND objid = ?`, catalogWriterLockClass, catalogWriterLockID); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatalf("%d catalog writer locks still held after every release", held)
	}
}

// Losing the session that holds the lock is losing the writer: every later
// fenced section refuses, though the holder's other connections are fine,
// and the next process takes over.
func TestCatalogWriterLostWithItsSession(t *testing.T) {
	w := newUploadWorld(t)
	other := pg.Connect(w.db.Options())
	t.Cleanup(func() { _ = other.Close() })
	old, ok := tryWriter(t, w.db)
	if !ok {
		t.Fatal("TryCatalogWriter was refused")
	}
	defer old.Release()
	terminate(t, other, lockHolder(t, other))

	ran := false
	err := old.Fenced(w.ctx, func(*pg.Tx) error { ran = true; return nil })
	if !errors.Is(err, ErrCatalogOwnershipLost) || ran {
		t.Fatalf("a fenced section after the session was lost: ran %v, %v", ran, err)
	}
	next, ok := tryWriter(t, other)
	if !ok {
		t.Fatal("the next process could not take the writer")
	}
	defer next.Release()
	if err := next.Fenced(w.ctx, func(*pg.Tx) error { return nil }); err != nil {
		t.Fatalf("the new writer's fenced section: %v", err)
	}
}

// A takeover waits for no one and interleaves with no one: while the old
// writer is inside a fenced section the new one is refused, and once it has
// taken over, the old writer's next section refuses, even if the check of
// the old session came before the takeover.
func TestCatalogWriterTakeoverIsFenced(t *testing.T) {
	w := newUploadWorld(t)
	other := pg.Connect(w.db.Options())
	t.Cleanup(func() { _ = other.Close() })
	old, ok := tryWriter(t, w.db)
	if !ok {
		t.Fatal("TryCatalogWriter was refused")
	}
	defer old.Release()
	pid := lockHolder(t, other)

	inside, leave := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- old.Fenced(w.ctx, func(tx *pg.Tx) error {
			close(inside)
			<-leave
			_, err := tx.ExecContext(w.ctx, `INSERT INTO opds_catalog_catalog (cat_name, is_scanned, books_count,
				errors_count) VALUES ('old-writer.zip', false, 0, 0)`)
			return err
		})
	}()
	<-inside
	terminate(t, other, pid)
	if next, took := tryWriter(t, other); took {
		next.Release()
		close(leave)
		<-done
		t.Fatal("a new writer took over while the old one was inside a fenced section")
	}
	close(leave)
	if err := <-done; err != nil {
		t.Fatalf("the section begun before the loss: %v", err)
	}

	next, ok := tryWriter(t, other)
	if !ok {
		t.Fatal("the next process could not take the writer once the section ended")
	}
	defer next.Release()
	// The old writer's session check would pass if it were alive; the epoch
	// alone refuses it.
	err := old.fenced(w.ctx, func(*pg.Tx) error { return nil }, false)
	if !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Fatalf("the old writer's section after a takeover: %v", err)
	}
}

// A fenced section is one transaction: its writes commit with it, and an
// error rolls them back.
func TestCatalogWriterFencedIsATransaction(t *testing.T) {
	w := newUploadWorld(t)
	writer, ok := tryWriter(t, w.db)
	if !ok {
		t.Fatal("TryCatalogWriter was refused")
	}
	defer writer.Release()
	insert := func(name string, fail bool) error {
		return writer.Fenced(w.ctx, func(tx *pg.Tx) error {
			if _, err := tx.ExecContext(w.ctx, `INSERT INTO opds_catalog_catalog (cat_name, is_scanned, books_count,
				errors_count) VALUES (?, false, 0, 0)`, name); err != nil {
				return err
			}
			if fail {
				return errors.New("refused")
			}
			return nil
		})
	}
	if err := insert("kept.zip", false); err != nil {
		t.Fatal(err)
	}
	if err := insert("dropped.zip", true); err == nil {
		t.Fatal("a failing section reported success")
	}
	var names []string
	if _, err := w.db.Query(&names, `SELECT cat_name FROM opds_catalog_catalog WHERE cat_name LIKE '%.zip' ORDER BY 1`); err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "kept.zip" {
		t.Fatalf("catalog rows %v, want kept.zip alone", names)
	}
}

// Only RecordApprovalArchive makes archive rows: the generic reservation of
// a leased attempt refuses the kind, which would put uploads bytes beyond the
// quotas. (Phase 4 review, S1.)
func TestReserveObjectRefusesTheArchiveKind(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("archive-kind")
	up := w.receive(reader)
	hold := w.claimOne(models.UploadStageProcess, up.ID)
	before := w.stored()
	if _, err := ReserveObject(w.ctx, w.db, hold, models.UploadObjectArchive, 6, pinnedQuotas); !errors.Is(err, ErrInvalidUpload) {
		t.Fatalf("reserving an archive through the generic path: %v", err)
	}
	if after := w.stored(); after != before {
		t.Fatalf("stored bytes %d → %d", before, after)
	}
}

// staleWriter is a writer that lost the catalog to a new one: its lock
// session was ended and the next writer took over, advancing the epoch.
func staleWriter(t *testing.T, w *uploadWorld, other *pg.DB) (stale, current *CatalogWriter) {
	t.Helper()
	stale, ok := tryWriter(t, w.db)
	if !ok {
		t.Fatal("TryCatalogWriter was refused")
	}
	t.Cleanup(stale.Release)
	terminate(t, other, lockHolder(t, other))
	current, ok = tryWriter(t, other)
	if !ok {
		t.Fatal("the next writer could not take over")
	}
	t.Cleanup(current.Release)
	return stale, current
}

type catalogRow struct {
	Scanned       bool
	Books, Errors int
}

func readCatalogRow(t *testing.T, db *pg.DB, name string) (catalogRow, bool) {
	t.Helper()
	var rows []catalogRow
	if _, err := db.Query(&rows, `SELECT is_scanned AS scanned, books_count AS books, errors_count AS errors
		FROM opds_catalog_catalog WHERE cat_name = ?`, name); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		return catalogRow{}, false
	}
	return rows[0], true
}

// The scan state a scan writes is checked against the token its context
// carries, in the transaction of the write: a stale writer's progress,
// completion mark and new catalog row are refused and change nothing; the
// current writer's, and a caller without a token, write as before.
// (Phase 4 re-review, B3.)
func TestScanStateWritesCarryTheToken(t *testing.T) {
	w := newUploadWorld(t)
	// The scan state functions write through the package pool, as the
	// scanner does.
	previous := GetDB()
	SetDB(w.db)
	t.Cleanup(func() { SetDB(previous) })
	other := pg.Connect(w.db.Options())
	t.Cleanup(func() { _ = other.Close() })
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_catalog (cat_name, is_scanned, books_count, errors_count)
		VALUES ('done.zip', true, 3, 0)`); err != nil {
		t.Fatal(err)
	}
	stale, current := staleWriter(t, w, other)
	old := stale.Context(w.ctx)

	for name, write := range map[string]func(context.Context) error{
		"progress": func(ctx context.Context) error { return UpdateScanProgressContext(ctx, "done.zip", 0, 7) },
		"scanned":  func(ctx context.Context) error { return MarkArchiveAsScannedContext(ctx, "done.zip", 0, 0) },
	} {
		if err := write(old); !errors.Is(err, ErrCatalogOwnershipLost) {
			t.Errorf("a stale writer's %s: %v", name, err)
		}
		if row, _ := readCatalogRow(t, w.db, "done.zip"); row != (catalogRow{true, 3, 0}) {
			t.Fatalf("a stale writer's %s changed the catalog row to %+v", name, row)
		}
	}
	if err := GetOrCreateCatalogContext(old, "new.zip"); !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Errorf("a stale writer's new catalog row: %v", err)
	}
	if _, ok := readCatalogRow(t, w.db, "new.zip"); ok {
		t.Fatal("a stale writer created a catalog row")
	}

	now := current.Context(w.ctx)
	if err := GetOrCreateCatalogContext(now, "new.zip"); err != nil {
		t.Fatal(err)
	}
	if err := UpdateScanProgressContext(now, "new.zip", 2, 1); err != nil {
		t.Fatal(err)
	}
	if row, _ := readCatalogRow(t, w.db, "new.zip"); row != (catalogRow{false, 2, 1}) {
		t.Fatalf("the current writer's progress: %+v", row)
	}
	if err := MarkArchiveAsScannedContext(context.Background(), "new.zip", 4, 0); err != nil {
		t.Fatal(err)
	}
	if row, _ := readCatalogRow(t, w.db, "new.zip"); row != (catalogRow{true, 4, 0}) {
		t.Fatalf("a write without a token: %+v", row)
	}
	current.Release()
	if err := CheckCatalogWriter(now, w.db); !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Fatalf("a released writer's token: %v", err)
	}
}

// A takeover waits for no in-flight write of the old writer but never runs
// beside one: while a token-checked transaction of the old writer is open,
// the new writer is refused, even with the old lock session gone; once it
// ends, the takeover goes ahead and the old token is refused from then on.
func TestATokenCheckedWriteHoldsOffATakeover(t *testing.T) {
	w := newUploadWorld(t)
	other := pg.Connect(w.db.Options())
	t.Cleanup(func() { _ = other.Close() })
	old, ok := tryWriter(t, w.db)
	if !ok {
		t.Fatal("TryCatalogWriter was refused")
	}
	defer old.Release()
	ctx := old.Context(w.ctx)
	pid := lockHolder(t, other)

	inside, leave := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
			if err := CheckCatalogWriter(ctx, tx); err != nil {
				return err
			}
			close(inside)
			<-leave
			_, err := tx.Exec(`INSERT INTO opds_catalog_catalog (cat_name, is_scanned, books_count, errors_count)
				VALUES ('in-flight.zip', false, 0, 0)`)
			return err
		})
	}()
	<-inside
	terminate(t, other, pid)
	if next, took := tryWriter(t, other); took {
		next.Release()
		close(leave)
		<-done
		t.Fatal("a new writer took over beside an in-flight write of the old one")
	}
	close(leave)
	if err := <-done; err != nil {
		t.Fatalf("the write begun before the loss: %v", err)
	}
	next, took := tryWriter(t, other)
	if !took {
		t.Fatal("the takeover was refused after the write ended")
	}
	defer next.Release()
	err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error { return CheckCatalogWriter(ctx, tx) })
	if !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Fatalf("the old token after the takeover: %v", err)
	}
}

// An archive reset's writes, the books' deletion and the unscanned mark,
// are checked against the token in their own transactions: a stale writer's
// reset changes nothing, the current writer's and a caller without a token
// reset as before. (Phase 4 re-review 2, B4.)
func TestArchiveResetWritesCarryTheToken(t *testing.T) {
	w := newUploadWorld(t)
	previous := GetDB()
	SetDB(w.db)
	t.Cleanup(func() { SetDB(previous) })
	other := pg.Connect(w.db.Options())
	t.Cleanup(func() { _ = other.Close() })
	for _, name := range []string{"stale.zip", "current.zip", "tool.zip"} {
		if _, err := w.db.Exec(`INSERT INTO opds_catalog_catalog (cat_name, is_scanned, books_count, errors_count)
			VALUES (?, true, 1, 0)`, name); err != nil {
			t.Fatal(err)
		}
		insertCatalogBook(t, w.db, name, "book.fb2", strings.Repeat("a", 32), true, false)
	}
	books := func(name string) int {
		var n int
		if _, err := w.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM opds_catalog_book WHERE path = ?`, name); err != nil {
			t.Fatal(err)
		}
		return n
	}
	stale, current := staleWriter(t, w, other)
	old := stale.Context(w.ctx)

	if _, err := DeleteBooksByArchiveContext(old, "stale.zip"); !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Errorf("a stale writer's deletion: %v", err)
	}
	if err := MarkArchiveAsUnscannedContext(old, "stale.zip"); !errors.Is(err, ErrCatalogOwnershipLost) {
		t.Errorf("a stale writer's unscanned mark: %v", err)
	}
	if row, _ := readCatalogRow(t, w.db, "stale.zip"); row != (catalogRow{true, 1, 0}) || books("stale.zip") != 1 {
		t.Fatalf("a stale writer's reset changed the archive: %+v, %d books", row, books("stale.zip"))
	}

	for name, ctx := range map[string]context.Context{"current.zip": current.Context(w.ctx),
		"tool.zip": context.Background()} {
		if deleted, err := DeleteBooksByArchiveContext(ctx, name); err != nil || deleted != 1 {
			t.Fatalf("resetting %s: %d deleted, %v", name, deleted, err)
		}
		if err := MarkArchiveAsUnscannedContext(ctx, name); err != nil {
			t.Fatal(err)
		}
		if row, _ := readCatalogRow(t, w.db, name); row != (catalogRow{false, 0, 0}) || books(name) != 0 {
			t.Fatalf("the reset of %s: %+v, %d books", name, row, books(name))
		}
	}
}
