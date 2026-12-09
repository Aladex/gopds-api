package migrate

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-pg/pg/v10"
)

// Migration 90 runs on production at release, beside a live auth_user and
// book_upload. Its first statement takes both, the parents of its foreign
// keys, in SHARE ROW EXCLUSIVE mode with NOWAIT: a writer on either makes the
// file fail at once with lock_not_available, and startup tries again. A
// reader does not conflict with that mode and is not waited for.

// requestTables are the tables migration 90 creates.
var requestTables = []string{
	"book_request", "book_request_vote", "book_request_match", "book_request_event", "book_request_complaint",
	"book_request_upload", "book_request_inbox", "book_request_matcher", "book_request_mail",
}

func existingRequestTables(t *testing.T, db *pg.DB) []string {
	t.Helper()
	var names []string
	if _, err := db.Query(&names, `SELECT c.relname::text FROM pg_class c
		WHERE c.relkind = 'r' AND c.relname = ANY(?) ORDER BY 1`, pg.Array(requestTables)); err != nil {
		t.Fatal(err)
	}
	return names
}

func ledgerHas(t *testing.T, db *pg.DB, prefix string) bool {
	t.Helper()
	var n int
	if _, err := db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM schema_migrations WHERE version LIKE ?`,
		prefix+"%"); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestMigration90FailsFastBesideABusyParent(t *testing.T) {
	db, _, _ := scratchDatabase(t)
	ctx := context.Background()
	before, through := migrationsBefore(t, "90-")
	if _, err := Run(ctx, db, before, "database_migrations", AppBaseline()); err != nil {
		t.Fatalf("migrating to 89: %v", err)
	}
	var userID int64
	if _, err := db.QueryOne(pg.Scan(&userID), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', 'live-reader', 'Live', 'Reader', 'live@example.test', false, now(), now(), true) RETURNING id`); err != nil {
		t.Fatal(err)
	}

	for _, holder := range []struct {
		name, lock string
	}{
		{"a writer on auth_user", `UPDATE auth_user SET last_login = last_login WHERE id = ?`},
		{"a writer on book_upload", `UPDATE book_upload SET updated_at = updated_at WHERE uploader_id = ?`},
	} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(holder.lock, userID); err != nil {
			t.Fatal(err)
		}
		// A run that queues instead of failing is cut off here, so a lost
		// NOWAIT fails this test rather than hanging it.
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		started := time.Now()
		_, runErr := Run(runCtx, db, through, "database_migrations", AppBaseline())
		waited := time.Since(started)
		cancel()
		_ = tx.Rollback()
		if runErr == nil {
			t.Fatalf("migration 90 applied beside %s", holder.name)
		}
		if !strings.Contains(runErr.Error(), "55P03") {
			t.Errorf("beside %s: %v, want lock_not_available (55P03)", holder.name, runErr)
		}
		if waited > time.Second {
			t.Errorf("beside %s the migration waited %v instead of failing at once", holder.name, waited)
		}
		if left := existingRequestTables(t, db); len(left) != 0 {
			t.Errorf("beside %s the failed run left %v", holder.name, left)
		}
		if ledgerHas(t, db, "90-") {
			t.Errorf("beside %s the ledger recorded 90", holder.name)
		}
	}

	// A reader holds a lock this mode does not conflict with: not waited for.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`SELECT 1 FROM auth_user WHERE id = ?`, userID); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result, runErr := Run(ctx, db, through, "database_migrations", AppBaseline())
	took := time.Since(started)
	_ = tx.Rollback()
	if runErr != nil {
		t.Fatalf("migration 90 beside a reader: %v", runErr)
	}
	t.Logf("migration 90 took %v on a scratch database", took)
	if len(result.Applied) != 1 || !strings.HasPrefix(result.Applied[0], "90-") {
		t.Fatalf("applied %v, want 90 alone", result.Applied)
	}
	if got := existingRequestTables(t, db); len(got) != len(requestTables) {
		t.Errorf("tables after 90: %v, want all of %v", got, requestTables)
	}
	var matcherRows int
	if _, err := db.QueryOne(pg.Scan(&matcherRows), `SELECT count(*) FROM book_request_matcher`); err != nil {
		t.Fatal(err)
	}
	if matcherRows != 1 {
		t.Errorf("book_request_matcher has %d rows, want its one row", matcherRows)
	}
}

// A statement failing late rolls the whole file back: no table of it stays,
// the ledger does not record it, and its locks go with the transaction.
func TestMigration90LateErrorRollsBackEverything(t *testing.T) {
	db, _, _ := scratchDatabase(t)
	ctx := context.Background()
	before, through := migrationsBefore(t, "90-")
	if _, err := Run(ctx, db, before, "database_migrations", AppBaseline()); err != nil {
		t.Fatalf("migrating to 89: %v", err)
	}
	// The file's last table already exists: its CREATE fails after all the
	// others were created.
	if _, err := db.Exec(`CREATE TABLE public.book_request_mail (id int)`); err != nil {
		t.Fatal(err)
	}
	_, runErr := Run(ctx, db, through, "database_migrations", AppBaseline())
	if runErr == nil || !strings.Contains(runErr.Error(), "book_request_mail") {
		t.Fatalf("run beside a stray book_request_mail: %v, want its CREATE to fail", runErr)
	}
	if got := existingRequestTables(t, db); len(got) != 1 || got[0] != "book_request_mail" {
		t.Errorf("tables after the failed run: %v, want only the stray one", got)
	}
	var seqs int
	if _, err := db.QueryOne(pg.Scan(&seqs), `SELECT count(*) FROM pg_class
		WHERE relkind = 'S' AND relname LIKE 'book_request%'`); err != nil {
		t.Fatal(err)
	}
	if seqs != 0 {
		t.Errorf("the failed run left %d sequences", seqs)
	}
	if ledgerHas(t, db, "90-") {
		t.Error("the ledger recorded 90 after a failed run")
	}
	// The locks went with the rollback: a writer gets in at once.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SET LOCAL lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"auth_user", "book_upload"} {
		if _, err := tx.Exec(`LOCK TABLE ` + table + ` IN ROW EXCLUSIVE MODE`); err != nil {
			t.Errorf("a writer on %s after the failed run: %v", table, err)
		}
	}
}
