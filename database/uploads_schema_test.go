package database

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"gopds-api/internal/migrate"

	"github.com/go-pg/pg/v10"
)

// These tests pin migration 88, the upload tables and the moderator flag,
// against a real PostgreSQL: every invariant below is the database's own, so
// no code path of a later phase can write a row that breaks it.

// Migration 88 applies on an empty database and on the schema of 87, where a
// user who already exists comes out with is_moderator false.
func TestUploadsMigrationAppliesFromEmptyAndFrom87(t *testing.T) {
	ctx := context.Background()
	before, through := migrationsUpTo(t, "88-")

	empty := emptyScratch(t)
	if _, err := migrate.Run(ctx, empty, through, "database_migrations", migrate.AppBaseline()); err != nil {
		t.Fatalf("migrating an empty database through 88: %v", err)
	}

	at87 := emptyScratch(t)
	if _, err := migrate.Run(ctx, at87, before, "database_migrations", migrate.AppBaseline()); err != nil {
		t.Fatalf("migrating to 87: %v", err)
	}
	var userID int64
	if _, err := at87.QueryOne(pg.Scan(&userID), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', 'before88', '', '', 'before88@example.test', false, now(), now(), true) RETURNING id`); err != nil {
		t.Fatalf("seeding a user under 87: %v", err)
	}
	result, err := migrate.Run(ctx, at87, through, "database_migrations", migrate.AppBaseline())
	if err != nil {
		t.Fatalf("migrating 87 to 88: %v", err)
	}
	if len(result.Applied) != 1 || !strings.HasPrefix(result.Applied[0], "88-") {
		t.Fatalf("applied %v, want 88 alone", result.Applied)
	}
	var moderator bool
	if _, err := at87.QueryOne(pg.Scan(&moderator), `SELECT is_moderator FROM auth_user WHERE id = ?`, userID); err != nil {
		t.Fatal(err)
	}
	if moderator {
		t.Fatal("an existing user became a moderator")
	}
}

// uploadSchema is one upload database with a user, and a helper that runs a
// statement inside a savepoint so a refused one leaves the session usable.
type uploadSchema struct {
	t    *testing.T
	db   *pg.DB
	user int64
}

func newUploadSchema(t *testing.T) *uploadSchema {
	t.Helper()
	conn := uploadsTestDB(t)
	return &uploadSchema{t: t, db: conn, user: seedUser(t, conn, "schema-reader")}
}

// seedUser inserts an active plain user and returns its id.
func seedUser(t *testing.T, conn pg.DBI, login string) int64 {
	t.Helper()
	var id int64
	if _, err := conn.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', ?, '', '', ? || '@example.test', false, now(), now(), true) RETURNING id`, login, login); err != nil {
		t.Fatalf("seeding user %s: %v", login, err)
	}
	return id
}

// uploadRow is the columns a probe varies; everything else takes a valid
// value.
type uploadRow struct {
	status, kind, name string
	errorClass         *string
	sentGen            *int64
	decidedSHA         []byte
	leaseOwner         *string
	leaseUntil         *string
	leaseAttempt       *int
	noUploader         bool
	decidedAt          *string
	decidedName        *string
}

func validUpload() uploadRow {
	return uploadRow{status: "draft", kind: "fb2", name: "book.fb2"}
}

func (s *uploadSchema) insert(r *uploadRow) error {
	s.t.Helper()
	uploader := &s.user
	if r.noUploader {
		uploader = nil
	}
	_, err := s.db.Exec(`INSERT INTO book_upload
		(uploader_id, status, error_class, original_name, kind, original_size, original_sha256, original_md5,
		 sent_gen, decided_sha256, lease_owner, lease_expires_at, lease_attempt, decided_at, decided_by_name)
		VALUES (?, ?, ?, ?, ?, 10, ?, 'md5', ?, ?, ?::uuid, ?::timestamptz, ?, ?::timestamptz, ?)`,
		uploader, r.status, r.errorClass, r.name, r.kind, bytes.Repeat([]byte{1}, 32),
		r.sentGen, r.decidedSHA, r.leaseOwner, r.leaseUntil, r.leaseAttempt, r.decidedAt, r.decidedName)
	return err
}

func refusedByCheck(t *testing.T, err error, what string) {
	t.Helper()
	var pgErr pg.Error
	if !errors.As(err, &pgErr) || pgErr.Field('C') != sqlstateCheck {
		t.Errorf("%s: err = %v, want a CHECK violation", what, err)
	}
}

func TestUploadSchemaRefusesBadRows(t *testing.T) {
	s := newUploadSchema(t)
	if err := s.insert(ptr(validUpload())); err != nil {
		t.Fatalf("a valid draft was refused: %v", err)
	}
	gen := ptr(int64(1))
	sha := bytes.Repeat([]byte{2}, 32)
	owner := ptr("0193b7e0-0000-7000-8000-000000000088")
	expiry := ptr("infinity")
	decidedAt, signer := ptr("now"), ptr("moderator")

	for _, probe := range []struct {
		what string
		row  func(r *uploadRow)
	}{
		{"status outside the set", func(r *uploadRow) { r.status = "lost" }},
		{"error class outside the set", func(r *uploadRow) { r.errorClass = ptr("rm -rf") }},
		{"kind outside the set", func(r *uploadRow) { r.kind = "pdf" }},
		{"name over 255 bytes", func(r *uploadRow) { r.name = strings.Repeat("я", 128) }},
		{"approved without decided_sha256", func(r *uploadRow) { r.status, r.sentGen = "approved", gen }},
		{"approving without decided_sha256", func(r *uploadRow) { r.status, r.sentGen = "approving", gen }},
		{"pending without sent_gen", func(r *uploadRow) { r.status = "pending" }},
		{"rejected without sent_gen", func(r *uploadRow) { r.status = "rejected" }},
		{"a lease owner without an expiry", func(r *uploadRow) {
			r.status, r.leaseOwner, r.leaseAttempt = "processing", owner, ptr(1)
		}},
		{"an expiry without a lease owner", func(r *uploadRow) { r.status, r.leaseUntil = "processing", expiry }},
		{"a lease on a draft", func(r *uploadRow) { r.leaseOwner, r.leaseUntil, r.leaseAttempt = owner, expiry, ptr(1) }},
		{"a lease without its attempt", func(r *uploadRow) { r.status, r.leaseOwner, r.leaseUntil = "processing", owner, expiry }},
		{"an attempt without a lease", func(r *uploadRow) { r.status, r.leaseAttempt = "processing", ptr(1) }},
		{"a lease of attempt 0", func(r *uploadRow) {
			r.status, r.leaseOwner, r.leaseUntil, r.leaseAttempt = "processing", owner, expiry, ptr(0)
		}},
		{"a draft without an uploader", func(r *uploadRow) { r.noUploader = true }},
		{"a pending upload without an uploader", func(r *uploadRow) { r.status, r.sentGen, r.noUploader = "pending", gen, true }},
		{"a verdict without its moderator's name", func(r *uploadRow) {
			r.status, r.sentGen, r.decidedAt = "rejected", gen, decidedAt
		}},
		{"a moderator's name without a verdict", func(r *uploadRow) { r.decidedName = signer }},
	} {
		r := validUpload()
		probe.row(&r)
		refusedByCheck(t, s.insert(&r), probe.what)
	}

	for _, ok := range []struct {
		what string
		row  func(r *uploadRow)
	}{
		{"approved with both", func(r *uploadRow) { r.status, r.sentGen, r.decidedSHA = "approved", gen, sha }},
		{"a leased processing row", func(r *uploadRow) {
			r.status, r.leaseOwner, r.leaseUntil, r.leaseAttempt = "processing", owner, expiry, ptr(1)
		}},
		{"a failed row with a class", func(r *uploadRow) { r.status, r.errorClass = "failed", ptr("drm") }},
		{"a name of 255 bytes", func(r *uploadRow) { r.name = strings.Repeat("я", 127) + "x" }},
		{"a signed verdict whose uploader left", func(r *uploadRow) {
			r.status, r.sentGen, r.decidedSHA, r.decidedAt, r.decidedName, r.noUploader = "approved", gen, sha, decidedAt, signer, true
		}},
		{"an approval in flight whose uploader left", func(r *uploadRow) {
			r.status, r.sentGen, r.decidedSHA, r.decidedAt, r.decidedName, r.noUploader = "approving", gen, sha, decidedAt, signer, true
		}},
		{"a withdrawn upload whose uploader left", func(r *uploadRow) {
			r.status, r.errorClass, r.noUploader = "withdrawn", ptr("account_deleted"), true
		}},
	} {
		r := validUpload()
		ok.row(&r)
		if err := s.insert(&r); err != nil {
			t.Errorf("%s was refused: %v", ok.what, err)
		}
	}
}

func TestUploadSideTablesRefuseBadRows(t *testing.T) {
	s := newUploadSchema(t)
	if err := s.insert(ptr(validUpload())); err != nil {
		t.Fatal(err)
	}
	var upload int64
	if _, err := s.db.QueryOne(pg.Scan(&upload), `SELECT id FROM book_upload`); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...interface{}) error {
		_, err := s.db.Exec(query, append([]interface{}{upload}, args...)...)
		return err
	}
	refusedByCheck(t, exec(`INSERT INTO book_upload_attempt (upload_id, attempt_no, stage) VALUES (?, 1, 'scan')`), "attempt stage")
	refusedByCheck(t, exec(`INSERT INTO book_upload_object (upload_id, kind, object_key, reserved_bytes, state)
		VALUES (?, 'cover', 'k1', 1, 'reserved')`), "object kind")
	refusedByCheck(t, exec(`INSERT INTO book_upload_object (upload_id, kind, object_key, reserved_bytes, state)
		VALUES (?, 'original', 'k2', 1, 'gone')`), "object state")
	refusedByCheck(t, exec(`INSERT INTO book_upload_mail (upload_id, kind) VALUES (?, 'welcome')`), "mail kind")

	if err := exec(`INSERT INTO book_upload_mail (upload_id, kind) VALUES (?, 'rejected')`); err != nil {
		t.Fatal(err)
	}
	var pgErr pg.Error
	if err := exec(`INSERT INTO book_upload_mail (upload_id, kind) VALUES (?, 'rejected')`); !errors.As(err, &pgErr) ||
		pgErr.Field('C') != sqlstateUnique {
		t.Errorf("a second mail of one kind: err = %v, want a unique violation", err)
	}
	if err := exec(`INSERT INTO book_upload_attempt (upload_id, attempt_no, stage) VALUES (?, 1, 'process')`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO book_upload_attempt (upload_id, attempt_no, stage) VALUES (?, 2, 'process')`); !errors.As(err, &pgErr) ||
		pgErr.Field('C') != sqlstateUnique {
		t.Errorf("a second open attempt: err = %v, want a unique violation", err)
	}
}

// Generations come from one sequence: two reservations never share one, and
// a rolled-back insert burns its number instead of handing it out again.
func TestUploadGenerationsAreNeverReused(t *testing.T) {
	s := newUploadSchema(t)
	if err := s.insert(ptr(validUpload())); err != nil {
		t.Fatal(err)
	}
	insert := func(conn pg.DBI, key string) int64 {
		t.Helper()
		var gen int64
		if _, err := conn.QueryOne(pg.Scan(&gen), `INSERT INTO book_upload_object (upload_id, kind, object_key, reserved_bytes, state)
			SELECT id, 'original', ?, 1, 'reserved' FROM book_upload RETURNING generation`, key); err != nil {
			t.Fatal(err)
		}
		return gen
	}
	first := insert(s.db, "g1")
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	rolledBack := insert(tx, "g2")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	second := insert(s.db, "g3")
	if first == rolledBack || second == first || second == rolledBack {
		t.Fatalf("generations %d, %d (rolled back), %d", first, rolledBack, second)
	}
}
