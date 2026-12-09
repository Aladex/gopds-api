package migrate

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-pg/pg/v10"
)

// Migration 88 runs on production at release, against a live auth_user. It
// takes auth_user ACCESS EXCLUSIVE, NOWAIT: any session using the table makes
// it fail at once, and startup tries again, so no reader ever queues behind
// it. With the table free it applies, adds is_moderator without rewriting the
// table (same relfilenode: PostgreSQL 15 stores the constant default in the
// catalog) and changes no existing row.
func TestMigration88FailsFastOnABusyUserTableAndRewritesNothing(t *testing.T) {
	db, _, _ := scratchDatabase(t)
	ctx := context.Background()
	before, through := migrationsBefore(t, "88-")
	if _, err := Run(ctx, db, before, "database_migrations", AppBaseline()); err != nil {
		t.Fatalf("migrating to 87: %v", err)
	}
	var userID int64
	if _, err := db.QueryOne(pg.Scan(&userID), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', 'live-reader', 'Live', 'Reader', 'live@example.test', true, now(), now(), true) RETURNING id`); err != nil {
		t.Fatal(err)
	}
	var fileBefore int64
	if _, err := db.QueryOne(pg.Scan(&fileBefore), `SELECT relfilenode FROM pg_class WHERE oid = 'auth_user'::regclass`); err != nil {
		t.Fatal(err)
	}

	for _, holder := range []struct {
		name, lock string
	}{
		{"a reader", `SELECT 1 FROM auth_user WHERE id = ?`},
		{"a writer", `UPDATE auth_user SET last_login = last_login WHERE id = ?`},
	} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(holder.lock, userID); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		_, runErr := Run(ctx, db, through, "database_migrations", AppBaseline())
		waited := time.Since(started)
		_ = tx.Rollback()
		if runErr == nil {
			t.Fatalf("migration 88 applied while %s held auth_user", holder.name)
		}
		if !strings.Contains(runErr.Error(), "55P03") && !strings.Contains(runErr.Error(), "lock") {
			t.Errorf("beside %s: %v, want lock_not_available", holder.name, runErr)
		}
		if waited > time.Second {
			t.Errorf("beside %s the migration waited %v instead of failing at once", holder.name, waited)
		}
	}

	started := time.Now()
	result, err := Run(ctx, db, through, "database_migrations", AppBaseline())
	if err != nil {
		t.Fatalf("migration 88 on a free table: %v", err)
	}
	t.Logf("migration 88 took %v on a scratch database", time.Since(started))
	if len(result.Applied) != 1 || !strings.HasPrefix(result.Applied[0], "88-") {
		t.Fatalf("applied %v, want 88 alone", result.Applied)
	}

	var fileAfter int64
	var login, first string
	var superuser, moderator bool
	if _, err := db.QueryOne(pg.Scan(&fileAfter, &login, &first, &superuser, &moderator), `
		SELECT c.relfilenode, u.username, u.first_name, u.is_superuser, u.is_moderator
		FROM pg_class c, auth_user u WHERE c.oid = 'auth_user'::regclass AND u.id = ?`, userID); err != nil {
		t.Fatal(err)
	}
	if fileAfter != fileBefore {
		t.Errorf("auth_user was rewritten: relfilenode %d -> %d", fileBefore, fileAfter)
	}
	if login != "live-reader" || first != "Live" || !superuser || moderator {
		t.Errorf("the user changed under 88: %q %q superuser=%v moderator=%v", login, first, superuser, moderator)
	}
}
