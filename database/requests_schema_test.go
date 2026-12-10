package database

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"gopds-api/internal/migrate"

	"github.com/go-pg/pg/v10"
)

// These tests pin migration 90, the book request tables, against a real
// PostgreSQL: each invariant is the database's own, so no later code path can
// write a row that breaks it.

func TestRequestsMigrationAppliesFromEmptyAndFrom89(t *testing.T) {
	ctx := context.Background()
	before, through := migrationsUpTo(t, "90-")

	empty := emptyScratch(t)
	if _, err := migrate.Run(ctx, empty, through, "database_migrations", migrate.AppBaseline()); err != nil {
		t.Fatalf("migrating an empty database through 90: %v", err)
	}

	at89 := emptyScratch(t)
	if _, err := migrate.Run(ctx, at89, before, "database_migrations", migrate.AppBaseline()); err != nil {
		t.Fatalf("migrating to 89: %v", err)
	}
	seedUser(t, at89, "before90")
	result, err := migrate.Run(ctx, at89, through, "database_migrations", migrate.AppBaseline())
	if err != nil {
		t.Fatalf("migrating 89 to 90: %v", err)
	}
	if len(result.Applied) != 1 || !strings.HasPrefix(result.Applied[0], "90-") {
		t.Fatalf("applied %v, want 90 alone", result.Applied)
	}
}

// requestRow is one book_request row as raw columns, valid unless a case
// changes it.
type requestRow map[string]string

func waitingRow(filer int64) requestRow {
	return requestRow{
		"filer_id": pgInt(filer), "title": "'Белая гвардия'", "title_key": "'белая гвардия'",
		"search_text": "'белая гвардия'", "status": "'waiting'", "voters": "1",
	}
}

func pgInt(v int64) string { return strconv.FormatInt(v, 10) }

func (r requestRow) with(kv ...string) requestRow {
	out := requestRow{}
	for k, v := range r {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == "" {
			delete(out, kv[i])
			continue
		}
		out[kv[i]] = kv[i+1]
	}
	return out
}

func (r requestRow) insert() string {
	cols := make([]string, 0, len(r))
	vals := make([]string, 0, len(r))
	for k, v := range r {
		cols = append(cols, k)
		vals = append(vals, v)
	}
	return "INSERT INTO book_request (" + strings.Join(cols, ", ") + ") VALUES (" + strings.Join(vals, ", ") + ")"
}

// inSavepoint runs a statement in a savepoint of tx and returns its error,
// leaving the transaction usable.
func inSavepoint(t *testing.T, tx *pg.Tx, query string) error {
	t.Helper()
	if _, err := tx.Exec(`SAVEPOINT row_case`); err != nil {
		t.Fatal(err)
	}
	_, err := tx.Exec(query)
	if _, rbErr := tx.Exec(`ROLLBACK TO SAVEPOINT row_case`); rbErr != nil {
		t.Fatal(rbErr)
	}
	return err
}

func TestRequestChecksRefuseBadRows(t *testing.T) {
	conn := uploadsTestDB(t)
	filer := seedUser(t, conn, "request-schema")
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	base := waitingRow(filer)
	var targetID int64
	if _, err := tx.QueryOne(pg.Scan(&targetID), base.insert()+" RETURNING id"); err != nil {
		t.Fatalf("a valid waiting request was refused: %v", err)
	}
	closed := "now()"
	appeared := base.with("status", "'appeared'", "book_id", "7", "source", "'catalog'", "closed_at", closed)
	claimed := base.with("status", "'claimed'", "claimed_by", pgInt(filer), "claimed_at", "now()")

	for _, ok := range []struct {
		name string
		row  requestRow
	}{
		{"appeared with book and source", appeared},
		{"claimed", claimed},
		{"bought with its time", claimed.with("status", "'bought'", "bought_at", "now()")},
		{"bought whose claimer's account is gone", claimed.with("status", "'bought'", "bought_at", "now()",
			"claimed_by", "")},
		{"not possible with its class", base.with("status", "'not_possible'", "reason_class", "'region'",
			"reason_text", "'не продают'", "closed_at", closed)},
		{"removed with its class", base.with("status", "'removed'", "reason_class", "'rude_or_ad'", "closed_at", closed)},
		{"merged into another", base.with("status", "'merged'", "merged_into", pgInt(targetID), "closed_at", closed)},
		{"abandoned", base.with("status", "'abandoned'", "closed_at", closed)},
		{"a walk in progress", base.with("walk_kind", "'sweep'", "walk_after_title", "''", "walk_after_id", "0",
			"walk_started_at", "now()", "walk_pages", "1")},
		{"filed by a deleted account", base.with("filer_id", "")},
	} {
		if err := inSavepoint(t, tx, ok.row.insert()); err != nil {
			t.Errorf("%s was refused: %v", ok.name, err)
		}
	}

	for _, bad := range []struct {
		name, constraint string
		row              requestRow
	}{
		{"appeared without a book", "book_request_appeared_check", appeared.with("book_id", "")},
		{"appeared without a source", "book_request_appeared_check", appeared.with("source", "")},
		{"a book on a waiting request", "book_request_appeared_check", base.with("book_id", "7")},
		{"an unknown source", "book_request_source_check", appeared.with("source", "'gift'")},
		{"removed with a not_possible class", "book_request_reason_check",
			base.with("status", "'removed'", "reason_class", "'region'", "closed_at", closed)},
		{"not possible without a class", "book_request_reason_check",
			base.with("status", "'not_possible'", "closed_at", closed)},
		{"a reason on a waiting request", "book_request_reason_check", base.with("reason_text", "'x'")},
		{"claimed without claimed_by", "book_request_claim_check", claimed.with("claimed_by", "")},
		{"claimed without claimed_at", "book_request_claim_check", claimed.with("claimed_at", "")},
		{"a claim on a waiting request", "book_request_claim_check", base.with("claimed_by", pgInt(filer))},
		{"bought without its time", "book_request_bought_check", claimed.with("status", "'bought'")},
		{"merged without a target", "book_request_merged_check",
			base.with("status", "'merged'", "closed_at", closed)},
		{"a target on a waiting request", "book_request_merged_check", base.with("merged_into", pgInt(targetID))},
		{"appeared without closed_at", "book_request_closed_check", appeared.with("closed_at", "")},
		{"abandoned without closed_at", "book_request_closed_check", base.with("status", "'abandoned'")},
		{"closed_at on a waiting request", "book_request_closed_check", base.with("closed_at", closed)},
		{"an unknown status", "book_request_status_check", base.with("status", "'lost'")},
		{"negative voters", "book_request_counts_check", base.with("voters", "-1")},
		{"an empty title", "book_request_text_check", base.with("title", "''")},
		{"a decider without a name", "book_request_decided_check", base.with("decided_by", pgInt(filer))},
		{"half a walk", "book_request_walk_check", base.with("walk_kind", "'sweep'")},
		{"an unknown walk", "book_request_walk_check", base.with("walk_kind", "'scan'", "walk_after_title", "''",
			"walk_after_id", "0", "walk_started_at", "now()", "walk_pages", "1")},
		{"a walk without its pages", "book_request_walk_check", base.with("walk_kind", "'sweep'",
			"walk_after_title", "''", "walk_after_id", "0", "walk_started_at", "now()")},
		{"a walk of no pages", "book_request_walk_check", base.with("walk_kind", "'sweep'",
			"walk_after_title", "''", "walk_after_id", "0", "walk_started_at", "now()", "walk_pages", "0")},
	} {
		err := inSavepoint(t, tx, bad.row.insert())
		if err == nil {
			t.Errorf("%s was accepted", bad.name)
			continue
		}
		if !strings.Contains(err.Error(), bad.constraint) {
			t.Errorf("%s: %v, want %s", bad.name, err, bad.constraint)
		}
	}

	// A merge into itself.
	if err := inSavepoint(t, tx, `UPDATE book_request SET status = 'merged', merged_into = id, closed_at = now()
		WHERE id = `+pgInt(targetID)); err == nil || !strings.Contains(err.Error(), "book_request_merged_check") {
		t.Errorf("a merge into itself: %v", err)
	}
}

func TestRequestSideTablesRefuseBadRows(t *testing.T) {
	conn := uploadsTestDB(t)
	user := seedUser(t, conn, "request-side")
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var reqID int64
	if _, err := tx.QueryOne(pg.Scan(&reqID), waitingRow(user).insert()+" RETURNING id"); err != nil {
		t.Fatal(err)
	}
	r, u := pgInt(reqID), pgInt(user)
	for _, bad := range []struct{ name, query, constraint string }{
		{"an unknown verdict", `INSERT INTO book_request_match (request_id, book_id, verdict, state)
			VALUES (` + r + `, 1, 'guess', 'pending')`, "book_request_match_verdict_check"},
		{"an unknown match state", `INSERT INTO book_request_match (request_id, book_id, verdict, state)
			VALUES (` + r + `, 1, 'name', 'maybe')`, "book_request_match_state_check"},
		{"a rejected pair without its time", `INSERT INTO book_request_match (request_id, book_id, verdict, state)
			VALUES (` + r + `, 1, 'name', 'rejected')`, "book_request_match_decided_check"},
		{"a second row of one pair", `INSERT INTO book_request_match (request_id, book_id, verdict, state)
			VALUES (` + r + `, 2, 'name', 'pending'), (` + r + `, 2, 'entity', 'pending')`,
			"book_request_match_pair_key"},
		{"an actor without a name", `INSERT INTO book_request_event (request_id, actor_id, action)
			VALUES (` + r + `, ` + u + `, 'claimed')`, "book_request_event_actor_check"},
		{"a free-form action", `INSERT INTO book_request_event (request_id, action)
			VALUES (` + r + `, 'Claimed; DROP')`, "book_request_event_action_check"},
		{"an unknown mail kind", `INSERT INTO book_request_mail (request_id, user_id, kind)
			VALUES (` + r + `, ` + u + `, 'reminder')`, "book_request_mail_kind_check"},
		{"a second mail of one kind", `INSERT INTO book_request_mail (request_id, user_id, kind)
			VALUES (` + r + `, ` + u + `, 'appeared'), (` + r + `, ` + u + `, 'appeared')`,
			"book_request_mail_kind_key"},
		{"half a mail lease", `INSERT INTO book_request_mail (request_id, user_id, kind, lease_expires_at)
			VALUES (` + r + `, ` + u + `, 'removed', now())`, "book_request_mail_lease_pair_check"},
		{"a second matcher row", `INSERT INTO book_request_matcher (only_row) VALUES (false)`,
			"book_request_matcher_only_row_check"},
		{"a vote of nobody", `INSERT INTO book_request_vote (request_id, user_id) VALUES (` + r + `, -5)`,
			"book_request_vote_user_id_fkey"},
	} {
		err := inSavepoint(t, tx, bad.query)
		if err == nil {
			t.Errorf("%s was accepted", bad.name)
			continue
		}
		if !strings.Contains(err.Error(), bad.constraint) {
			t.Errorf("%s: %v, want %s", bad.name, err, bad.constraint)
		}
	}

	// Every mark takes a fresh generation, and so does a refresh of it.
	var first, second, third int64
	if _, err := tx.QueryOne(pg.Scan(&first), `INSERT INTO book_request_inbox (book_id) VALUES (42) RETURNING generation`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.QueryOne(pg.Scan(&second), `INSERT INTO book_request_inbox (book_id) VALUES (43) RETURNING generation`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.QueryOne(pg.Scan(&third), `INSERT INTO book_request_inbox (book_id) VALUES (42)
		ON CONFLICT (book_id) DO UPDATE SET generation = EXCLUDED.generation RETURNING generation`); err != nil {
		t.Fatal(err)
	}
	if first == second || third == first || third == second {
		t.Errorf("generations %d, %d, refreshed %d: want each fresh", first, second, third)
	}
}
