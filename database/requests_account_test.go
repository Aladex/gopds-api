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

// Deleting a moderator while they act (coordinator notes after Phase 2): the
// deletion holds the account's row and then takes the rows of its requests;
// the moderator's claim holds a request's row and then needs a key-share
// lock on the account's row. The test forces that order so the deletion is
// the transaction PostgreSQL ends with 40P01: the claim waits on the account
// for longer than deadlock_timeout, so its own deadlock check has already
// passed, and only then does the deletion reach the request. DeleteUser
// retries the whole transaction once, after the claim committed.
func TestDeleteUserRetriesADeadlockWithAnAction(t *testing.T) {
	w := newRequestWorld(t)
	previous := db
	SetDB(w.db)
	t.Cleanup(func() { SetDB(previous) })

	filer, mod := w.user("deadlock-filer"), w.moderator("deadlock-mod")
	req := w.file(filer, "Заявка под удаляемым модератором", "", "ru")
	w.vote(req, mod)

	locked, proceed := make(chan struct{}), make(chan struct{})
	var attempts []int
	accountLocked = func(attempt int) {
		attempts = append(attempts, attempt)
		if attempt == 1 {
			close(locked)
			<-proceed
		}
	}
	t.Cleanup(func() { accountLocked = nil })

	deleted := make(chan error, 1)
	go func() { deleted <- DeleteUser(fmt.Sprint(mod)) }()
	<-locked

	claimed := make(chan error, 1)
	go func() { claimed <- Claim(w.ctx, w.db, req.PublicID, mod) }()

	// The claim waits on the account's row; wait out its deadlock check.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waited bool
		if _, err := w.db.QueryOne(pg.Scan(&waited), `SELECT coalesce(bool_or(clock_timestamp() - l.waitstart >
				current_setting('deadlock_timeout')::interval + interval '300 ms'), false)
			FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE NOT l.granted AND a.datname = current_database()`); err != nil {
			t.Fatal(err)
		}
		if waited {
			break
		}
		if time.Now().After(deadline) {
			close(proceed)
			t.Fatal("the claim never waited on the account's row")
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(proceed)

	if err := <-claimed; err != nil {
		t.Fatalf("the claim: %v", err)
	}
	if err := <-deleted; err != nil {
		t.Fatalf("deleting the acting moderator: %v (attempts %v)", err, attempts)
	}
	if len(attempts) != 2 {
		t.Errorf("attempts %v, want the deadlock and one retry", attempts)
	}
	if n := w.count(`SELECT count(*) FROM auth_user WHERE id = ?`, mod); n != 0 {
		t.Errorf("the moderator's account is still there")
	}
	if got := w.reload(req); got.Status != models.RequestWaiting || got.ClaimedBy != nil || got.Voters != 1 {
		t.Errorf("the request: %s, claimed by %v, %d voters; want released to waiting with the filer's vote",
			got.Status, got.ClaimedBy, got.Voters)
	}
	if n := w.count(`SELECT count(*) FROM book_request_event WHERE request_id = ? AND action = 'released'
		AND detail->>'reason' = 'account_deleted'`, req.ID); n != 1 {
		t.Errorf("%d release events for the deleted claimer, want 1", n)
	}
}
