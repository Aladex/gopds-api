package database

import (
	"fmt"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Deleting an account that requests refer to (adapted from the uploads
// round-4 finding F1: database.DeleteUser must keep working). The account's
// votes, complaints and mails go, its open claims are released, what it filed
// stays public with no filer, and its decisions stay signed by login.
func TestDeleteUserWithRequests(t *testing.T) {
	w := newRequestWorld(t)
	previous := db
	SetDB(w.db)
	t.Cleanup(func() { SetDB(previous) })

	reader, other := w.user("delete-reader"), w.user("delete-other")
	mod, buyer := w.moderator("delete-mod"), w.moderator("delete-buyer")

	filed := w.file(reader, "Заявка удаляемого", "", "ru")
	w.vote(filed, other)
	lonely := w.file(reader, "Одинокая заявка удаляемого", "", "ru")
	voted := w.file(other, "Чужая заявка", "", "ru")
	w.vote(voted, reader)
	if err := Complain(w.ctx, w.db, voted.PublicID, reader, "жалоба"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`INSERT INTO book_request_mail (request_id, user_id, kind) VALUES (?, ?, 'appeared')`,
		voted.ID, reader); err != nil {
		t.Fatal(err)
	}

	claimed := w.file(other, "Заявка в работе", "", "ru")
	if err := Claim(w.ctx, w.db, claimed.PublicID, mod); err != nil {
		t.Fatal(err)
	}
	bought := w.file(other, "Купленная заявка", "", "ru")
	if err := Claim(w.ctx, w.db, bought.PublicID, buyer); err != nil {
		t.Fatal(err)
	}
	if _, err := MarkBought(w.ctx, w.db, bought.PublicID, buyer, true, nil); err != nil {
		t.Fatal(err)
	}
	decided := w.file(other, "Решённая заявка", "", "ru")
	if err := NotPossible(w.ctx, w.db, decided.PublicID, mod, models.ReasonNoEbook, ""); err != nil {
		t.Fatal(err)
	}
	rejected := w.file(other, "Заявка с отказом", "", "ru")
	if err := RejectMatch(w.ctx, w.db, w.proposal(rejected, w.book("Заявка с отказом", time.Now(), true)),
		mod); err != nil {
		t.Fatal(err)
	}

	for _, id := range []int64{reader, mod, buyer} {
		if err := DeleteUser(fmt.Sprint(id)); err != nil {
			t.Fatalf("deleting account %d: %v", id, err)
		}
	}

	if got := w.reload(filed); got.FilerID != nil || got.Voters != 1 || got.Status != models.RequestWaiting {
		t.Errorf("a request the account filed: filer %v, %d voters, %s", got.FilerID, got.Voters, got.Status)
	}
	if got := w.reload(lonely); got.Status != models.RequestAbandoned || got.Voters != 0 {
		t.Errorf("its request nobody else wants: %s with %d voters, want abandoned", got.Status, got.Voters)
	}
	if got := w.reload(voted); got.Voters != 1 || got.OpenComplaints != 0 {
		t.Errorf("a request it voted on: %d voters, %d complaints", got.Voters, got.OpenComplaints)
	}
	if n := w.count(`SELECT count(*) FROM book_request_mail WHERE user_id = ?`, reader); n != 0 {
		t.Errorf("%d mails to a deleted account remain", n)
	}
	if got := w.reload(claimed); got.Status != models.RequestWaiting || got.ClaimedBy != nil {
		t.Errorf("a request its moderator claimed: %s, claimed by %v; want released", got.Status, got.ClaimedBy)
	}
	if got := w.reload(bought); got.Status != models.RequestBought || got.ClaimedBy != nil || got.ClaimedAt == nil {
		t.Errorf("a request its moderator bought: %s, claimed by %v", got.Status, got.ClaimedBy)
	}
	if got := w.reload(decided); got.DecidedBy != nil || got.DecidedByName == nil {
		t.Errorf("a decision of a deleted moderator: by %v, name %v; want unsigned id, kept name", got.DecidedBy,
			got.DecidedByName)
	}
	var unnamed int
	if _, err := w.db.QueryOne(pg.Scan(&unnamed), `SELECT count(*) FROM book_request_event
		WHERE actor_id IS NULL AND actor_name IS NULL AND action IN ('claimed', 'not_possible', 'match_rejected')`); err != nil {
		t.Fatal(err)
	}
	if unnamed != 0 {
		t.Errorf("%d decision events lost their signature", unnamed)
	}
}
