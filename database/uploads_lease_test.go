package database

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// serverInstant reads the database's clock once. The lease tests pass it and
// offsets from it as the operation clock, so expiry is probed exactly, with
// no sleeping and no calendar.
func (w *uploadWorld) serverInstant() time.Time {
	w.t.Helper()
	var at time.Time
	if _, err := w.db.QueryOne(pg.Scan(&at), `SELECT clock_timestamp()`); err != nil {
		w.t.Fatal(err)
	}
	return at
}

// writeObjectAt writes a converted FB2 as writeObject does, at the operation
// instant at.
func (w *uploadWorld) writeObjectAt(hold UploadHold, body string, at *time.Time) *models.UploadObject {
	w.t.Helper()
	kind := models.UploadObjectConvertedFB2
	obj, err := reserveObject(w.ctx, w.db, hold, kind, int64(len(body)), pinnedQuotas, at)
	if err != nil {
		w.t.Fatalf("reserving %s: %v", kind, err)
	}
	if err := beginObjectWrite(w.ctx, w.db, hold, obj.ID, at); err != nil {
		w.t.Fatalf("admitting the writer of %s: %v", kind, err)
	}
	if err := MarkObjectWritten(w.ctx, w.db, obj.ID, int64(len(body)), sum(body)); err != nil {
		w.t.Fatalf("marking %s written: %v", kind, err)
	}
	return obj
}

type uploadAttemptRow struct {
	AttemptNo  int
	Stage      string
	Owner      string
	FinishedAt *time.Time
	Outcome    *string
	ErrorClass *string
}

func (w *uploadWorld) attempts(id int64) []uploadAttemptRow {
	w.t.Helper()
	var rows []uploadAttemptRow
	if _, err := w.db.Query(&rows, `SELECT attempt_no, stage, owner::text, finished_at, outcome, error_class
		FROM book_upload_attempt WHERE upload_id = ? ORDER BY attempt_no`, id); err != nil {
		w.t.Fatal(err)
	}
	return rows
}

func (w *uploadWorld) objectState(id int64) models.UploadObjectState {
	w.t.Helper()
	var state models.UploadObjectState
	if _, err := w.db.QueryOne(pg.Scan(&state), `SELECT state FROM book_upload_object WHERE id = ?`, id); err != nil {
		w.t.Fatal(err)
	}
	return state
}

// Owner A's lease runs out and owner B claims the record. Everything A still
// tries afterwards is refused, and what A already wrote stays counted as
// written: a dead generation, never the artifact of record.
func TestStaleAttemptCannotCommit(t *testing.T) {
	w := newUploadWorld(t)
	up := w.receive(w.user("stale"))
	t0 := w.serverInstant()
	ownerA, ownerB := NewLeaseOwner(), NewLeaseOwner()
	opts := LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 3}

	claims, err := claimUploadWork(w.ctx, w.db, ownerA, models.UploadStageProcess, opts, &t0)
	if err != nil || len(claims) != 1 || claims[0].AttemptNo != 1 {
		t.Fatalf("A's claim: %+v, %v", claims, err)
	}
	holdA := NewUploadHold(ownerA, claims[0])
	written := w.writeObjectAt(holdA, "A's bytes", &t0)

	atExpiry := t0.Add(time.Minute)
	if err = heartbeatUpload(w.ctx, w.db, holdA, time.Minute, &atExpiry); err != nil {
		t.Fatalf("a heartbeat at the expiry instant itself: %v", err)
	}
	if held, heldErr := claimUploadWork(w.ctx, w.db, ownerB, models.UploadStageProcess, opts, &atExpiry); heldErr != nil || len(held) != 0 {
		t.Fatalf("B claimed a held lease: %+v, %v", held, heldErr)
	}

	late := t0.Add(3 * time.Minute)
	claims, err = claimUploadWork(w.ctx, w.db, ownerB, models.UploadStageProcess, opts, &late)
	if err != nil || len(claims) != 1 || claims[0].AttemptNo != 2 {
		t.Fatalf("B's claim after A's lease ran out: %+v, %v", claims, err)
	}

	holdB := NewUploadHold(ownerB, claims[0])
	err = completeProcessing(w.ctx, w.db, holdA, &ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: written.Generation, Objects: []int64{written.ID},
	}, &late)
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("A's completion after B's claim: %v", err)
	}
	if err = heartbeatUpload(w.ctx, w.db, holdA, time.Minute, &late); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("A's heartbeat after B's claim: %v", err)
	}
	_, err = reserveObject(w.ctx, w.db, holdA, models.UploadObjectConvertedFB2, 9, pinnedQuotas, &late)
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("A reserved after B's claim: %v", err)
	}
	parserDown := LeaseFailure{ErrorClass: "parser_down", RetryAfter: time.Second, MaxAttempts: 3}
	if _, err = failUploadAttempt(w.ctx, w.db, holdA, parserDown, &late); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("A's failure after B's claim: %v", err)
	}
	after := w.get(up.ID)
	if after.Status != models.UploadProcessing || after.ConvertedGen != nil || after.LeaseOwner == nil || *after.LeaseOwner != ownerB {
		t.Fatalf("A changed the record: %+v", after)
	}
	if state := w.objectState(written.ID); state != models.UploadObjectWritten {
		t.Fatalf("A's object is %s, want written", state)
	}

	history := w.attempts(up.ID)
	if len(history) != 2 || history[0].Owner != ownerA || history[0].FinishedAt == nil ||
		history[0].ErrorClass == nil || *history[0].ErrorClass != LeaseErrorLeaseExpired ||
		history[1].Owner != ownerB || history[1].FinishedAt != nil || history[1].Stage != string(models.UploadStageProcess) {
		t.Fatalf("attempt history %+v", history)
	}

	mine := w.writeObjectAt(holdB, "B's bytes", &late)
	if mine.Generation == written.Generation || mine.ObjectKey == written.ObjectKey {
		t.Fatalf("B's generation %d reuses A's %d", mine.Generation, written.Generation)
	}
	if err := completeProcessing(w.ctx, w.db, holdB, &ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: mine.Generation, Objects: []int64{mine.ID},
	}, &late); err != nil {
		t.Fatalf("B's completion: %v", err)
	}
	done := w.get(up.ID)
	if done.Status != models.UploadDraft || *done.ConvertedGen != mine.Generation || done.LeaseOwner != nil {
		t.Fatalf("after B's completion: %+v", done)
	}
	if w.objectState(mine.ID) != models.UploadObjectCommitted || w.objectState(written.ID) != models.UploadObjectWritten {
		t.Fatal("the commit took the wrong generation")
	}
	if last := w.attempts(up.ID)[1]; last.FinishedAt == nil || last.Outcome == nil || *last.Outcome != string(models.UploadDraft) {
		t.Fatalf("B's attempt was not closed: %+v", last)
	}
}

// A completion may commit only objects its own upload wrote: anything else
// (another upload's, one never written) refuses the whole completion.
func TestCompletionCommitsOnlyItsWrittenObjects(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("committer")
	other := w.receive(reader)
	otherOwner := w.claimOne(models.UploadStageProcess, other.ID)
	foreign := w.writeObject(otherOwner, models.UploadObjectConvertedFB2, "foreign")

	up := w.receive(reader)
	owner := w.claimOne(models.UploadStageProcess, up.ID)
	reserved, err := ReserveObject(w.ctx, w.db, owner, models.UploadObjectConvertedFB2, 3, pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	for name, objects := range map[string][]int64{"another upload's": {foreign.ID}, "a reserved one": {reserved.ID}} {
		err := CompleteProcessing(w.ctx, w.db, owner, &ProcessOutcome{
			Status: models.UploadDraft, ConvertedGen: reserved.Generation, Objects: objects,
		})
		if !errors.Is(err, ErrUploadConflict) {
			t.Errorf("committing %s object: %v", name, err)
		}
	}
	if w.status(up.ID) != models.UploadProcessing || w.objectState(foreign.ID) != models.UploadObjectWritten {
		t.Fatal("a refused completion changed something")
	}
}

func TestProcessingOutcomesFailAndDuplicate(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("outcomes")

	failed := w.receive(reader)
	owner := w.claimOne(models.UploadStageProcess, failed.ID)
	left := w.writeObject(owner, models.UploadObjectConvertedFB2, "half")
	if err := CompleteProcessing(w.ctx, w.db, owner, &ProcessOutcome{
		Status: models.UploadFailed, ErrorClass: models.UploadErrorDRM, Report: []byte(`{"drm":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	if up := w.get(failed.ID); up.Status != models.UploadFailed || *up.ErrorClass != string(models.UploadErrorDRM) ||
		up.FinishedAt == nil || up.LeaseOwner != nil {
		t.Fatalf("failed upload: %+v", up)
	}
	if w.objectState(left.ID) != models.UploadObjectWritten {
		t.Fatal("a failed attempt's object stopped counting")
	}

	dup := w.receive(reader)
	owner = w.claimOne(models.UploadStageProcess, dup.ID)
	if err := CompleteProcessing(w.ctx, w.db, owner, &ProcessOutcome{
		Status: models.UploadDuplicate, CatalogBookID: ptr(int64(12)),
	}); err != nil {
		t.Fatal(err)
	}
	if up := w.get(dup.ID); up.Status != models.UploadDuplicate || *up.CatalogBookID != 12 || up.FinishedAt == nil {
		t.Fatalf("duplicate upload: %+v", up)
	}

	bad := w.receive(reader)
	owner = w.claimOne(models.UploadStageProcess, bad.ID)
	for _, out := range []ProcessOutcome{
		{Status: models.UploadPending},
		{Status: models.UploadFailed},
		{Status: models.UploadFailed, ErrorClass: "rm -rf"},
		{Status: models.UploadDraft},
	} {
		if err := CompleteProcessing(w.ctx, w.db, owner, &out); !errors.Is(err, ErrInvalidUploadOutcome) {
			t.Errorf("outcome %+v: %v", out, err)
		}
	}
}

// Processing out of attempts ends failed with processing_failed, whether the
// last attempt failed or was abandoned.
func TestExhaustedProcessingFails(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("exhausted")
	failure := LeaseFailure{ErrorClass: "parser_unavailable", RetryAfter: time.Second, MaxAttempts: 2}
	opts := LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 2}

	up := w.receive(reader)
	t0 := w.serverInstant()
	for attempt := 1; attempt <= 2; attempt++ {
		at := t0.Add(time.Duration(attempt) * time.Minute)
		owner := NewLeaseOwner()
		claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, opts, &at)
		if err != nil || len(claims) != 1 {
			t.Fatalf("attempt %d: claimed %+v, %v", attempt, claims, err)
		}
		exhausted, err := failUploadAttempt(w.ctx, w.db, NewUploadHold(owner, claims[0]), failure, &at)
		if err != nil || exhausted != (attempt == 2) {
			t.Fatalf("attempt %d: exhausted=%v, %v", attempt, exhausted, err)
		}
		if attempt == 1 {
			if next := w.get(up.ID); next.Status != models.UploadProcessing || next.LeaseOwner != nil ||
				!next.NextAttemptAt.Equal(at.Add(time.Second)) {
				t.Fatalf("after a retryable failure: %+v", next)
			}
		}
	}
	if got := w.get(up.ID); got.Status != models.UploadFailed || got.ErrorClass == nil ||
		*got.ErrorClass != string(models.UploadErrorProcessingFailed) || got.LeaseOwner != nil || got.FinishedAt == nil {
		t.Fatalf("after the last attempt: %+v", got)
	}
	history := w.attempts(up.ID)
	if len(history) != 2 || *history[0].ErrorClass != "parser_unavailable" ||
		*history[1].ErrorClass != LeaseErrorMaxAttemptsExceeded || history[1].FinishedAt == nil {
		t.Fatalf("attempt history %+v", history)
	}

	abandoned := w.receive(reader)
	t1 := w.serverInstant()
	one := LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 1}
	if claims, err := claimUploadWork(w.ctx, w.db, NewLeaseOwner(), models.UploadStageProcess, one, &t1); err != nil || len(claims) != 1 {
		t.Fatalf("claim: %+v, %v", claims, err)
	}
	later := t1.Add(2 * time.Minute)
	if claims, err := claimUploadWork(w.ctx, w.db, NewLeaseOwner(), models.UploadStageProcess, one, &later); err != nil || len(claims) != 0 {
		t.Fatalf("an exhausted upload was claimed: %+v, %v", claims, err)
	}
	if got := w.get(abandoned.ID); got.Status != models.UploadFailed || *got.ErrorClass != string(models.UploadErrorProcessingFailed) {
		t.Fatalf("abandoned last attempt: %+v", got)
	}
	if last := w.attempts(abandoned.ID); len(last) != 1 || last[0].FinishedAt == nil {
		t.Fatalf("abandoned attempt left open: %+v", last)
	}
}

// Sending out of attempts goes back to draft, marked, and a new send starts
// with a fresh count.
func TestExhaustedSendReturnsToDraft(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("unsent")
	up := w.draft(reader)
	if err := RequestSend(w.ctx, w.db, up.ID, reader, &models.UploadMetadata{Title: "x"}, false); err != nil {
		t.Fatal(err)
	}
	failure := LeaseFailure{ErrorClass: "storage_unavailable", RetryAfter: time.Second, MaxAttempts: 2}
	opts := LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 2}
	t0 := w.serverInstant()
	for attempt := 1; attempt <= 2; attempt++ {
		at := t0.Add(time.Duration(attempt) * time.Minute)
		owner := NewLeaseOwner()
		claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageSend, opts, &at)
		if err != nil || len(claims) != 1 {
			t.Fatalf("attempt %d: claimed %+v, %v", attempt, claims, err)
		}
		if _, err := failUploadAttempt(w.ctx, w.db, NewUploadHold(owner, claims[0]), failure, &at); err != nil {
			t.Fatal(err)
		}
	}
	got := w.get(up.ID)
	if got.Status != models.UploadDraft || got.ErrorClass == nil || *got.ErrorClass != string(models.UploadErrorProcessingFailed) ||
		got.FinishedAt != nil || got.LeaseOwner != nil {
		t.Fatalf("after the last send attempt: %+v", got)
	}
	if history := w.attempts(up.ID); len(history) != 3 || history[1].Stage != string(models.UploadStageSend) || history[2].AttemptNo != 3 {
		t.Fatalf("attempt history %+v: the process attempt then two sends", history)
	}

	if err := RequestSend(w.ctx, w.db, up.ID, reader, &models.UploadMetadata{Title: "again"}, false); err != nil {
		t.Fatalf("sending again after the draft came back: %v", err)
	}
	again := w.get(up.ID)
	if again.Status != models.UploadSending || again.ErrorClass != nil || again.AttemptCount != 0 {
		t.Fatalf("a new send: status %s class %v attempts %d", again.Status, again.ErrorClass, again.AttemptCount)
	}
	w.claimOne(models.UploadStageSend, up.ID)
}

func TestUploadClaimValidates(t *testing.T) {
	w := newUploadWorld(t)
	if _, err := ClaimUploadWork(w.ctx, w.db, "not-a-uuid", models.UploadStageProcess, testLease); !errors.Is(err, ErrInvalidLeaseOwner) {
		t.Errorf("bad owner: %v", err)
	}
	if _, err := ClaimUploadWork(w.ctx, w.db, NewLeaseOwner(), models.UploadStageApprove, testLease); !errors.Is(err, ErrUnknownLeaseStream) {
		t.Errorf("the approve stage is not leased: %v", err)
	}
	noLease := LeaseClaimOptions{Limit: 1}
	if _, err := ClaimUploadWork(w.ctx, w.db, NewLeaseOwner(), models.UploadStageProcess, noLease); !errors.Is(err, ErrInvalidLeaseOptions) {
		t.Errorf("no lease: %v", err)
	}
	badClass := LeaseFailure{ErrorClass: "Bad Class", RetryAfter: 1, MaxAttempts: 1}
	badHold := UploadHold{ID: 1, Owner: NewLeaseOwner(), Attempt: 1}
	if _, err := FailUploadAttempt(w.ctx, w.db, badHold, badClass); !errors.Is(err, ErrInvalidLeaseFailure) {
		t.Errorf("bad class: %v", err)
	}
}

// A worker keeps one owner UUID for its lifetime, so a reclaim after its
// lease ran out can hand the record back to the same owner under a new
// attempt. The old attempt's calls must stay refused: the fence is the
// attempt, not the owner. And what the old attempt wrote never becomes the
// new attempt's output. (Ported from the phase 3 review, B1.)
// The fence needs the caller's owner and an unexpired lease as well as the
// open attempt: a hold naming the open attempt with another owner, and the
// holder itself once its lease ran out (before anyone reclaimed the record),
// are both refused. (Phase 3 review round 2, B1.)
func TestFenceNeedsTheCallersOwnerAndALiveLease(t *testing.T) {
	w := newUploadWorld(t)
	up := w.receive(w.user("fence-reader"))
	now := w.serverInstant()
	owner := NewLeaseOwner()
	claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, testLease, &now)
	if err != nil || len(claims) != 1 {
		t.Fatalf("claim %v: %v", claims, err)
	}
	hold := NewUploadHold(owner, claims[0])
	out := w.writeObjectAt(hold, "fenced output", &now)
	pending, err := reserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedEPUB, 5, pinnedQuotas, &now)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name string, h UploadHold, at time.Time) {
		t.Helper()
		if err := heartbeatUpload(w.ctx, w.db, h, time.Minute, &at); !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s: heartbeat %v", name, err)
		}
		if _, err := reserveObject(w.ctx, w.db, h, models.UploadObjectConvertedFB2, 5, pinnedQuotas, &at); !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s: reservation %v", name, err)
		}
		if err := beginObjectWrite(w.ctx, w.db, h, pending.ID, &at); !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s: write admission %v", name, err)
		}
		err := completeProcessing(w.ctx, w.db, h, &ProcessOutcome{
			Status: models.UploadDraft, ConvertedGen: out.Generation, Objects: []int64{out.ID},
		}, &at)
		if !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s: completion %v", name, err)
		}
		if _, err := failUploadAttempt(w.ctx, w.db, h, LeaseFailure{ErrorClass: "parser_down", RetryAfter: time.Second,
			MaxAttempts: 3}, &at); !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s: failure %v", name, err)
		}
	}
	refused("another owner naming the open attempt", UploadHold{ID: hold.ID, Owner: NewLeaseOwner(), Attempt: hold.Attempt}, now)
	refused("the holder after its lease ran out", hold, now.Add(2*time.Minute))
	if got := w.get(up.ID); got.Status != models.UploadProcessing || w.objectState(out.ID) != models.UploadObjectWritten ||
		w.objectState(pending.ID) != models.UploadObjectReserved {
		t.Fatalf("a refused call changed the record: %s, objects %s %s", got.Status, w.objectState(out.ID), w.objectState(pending.ID))
	}
	if err := heartbeatUpload(w.ctx, w.db, hold, time.Minute, &now); err != nil {
		t.Fatalf("the holder within its lease: %v", err)
	}
}

func TestReusedOwnerCannotFinishOldAttempt(t *testing.T) {
	w := newUploadWorld(t)
	up := w.receive(w.user("aba-reader"))
	now := w.serverInstant()
	owner := NewLeaseOwner()
	claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, testLease, &now)
	if err != nil || len(claims) != 1 {
		t.Fatalf("first claim %v: %v", claims, err)
	}
	oldHold := NewUploadHold(owner, claims[0])
	old := w.writeObjectAt(oldHold, "old attempt output", &now)
	pending, err := reserveObject(w.ctx, w.db, oldHold, models.UploadObjectConvertedEPUB, 5, pinnedQuotas, &now)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(2 * time.Minute)
	claims, err = claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, testLease, &later)
	if err != nil || len(claims) != 1 || claims[0].AttemptNo != 2 {
		t.Fatalf("reclaim %v: %v", claims, err)
	}
	newHold := NewUploadHold(owner, claims[0])

	err = completeProcessing(w.ctx, w.db, oldHold, &ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: old.Generation, Objects: []int64{old.ID},
	}, &later)
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("the old attempt finished after a same-owner reclaim: err=%v status=%s attempts=%+v",
			err, w.status(up.ID), w.attempts(up.ID))
	}
	if err = heartbeatUpload(w.ctx, w.db, oldHold, time.Minute, &later); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("the old attempt's heartbeat: %v", err)
	}
	if _, err = failUploadAttempt(w.ctx, w.db, oldHold, LeaseFailure{ErrorClass: "parser_down", RetryAfter: time.Second,
		MaxAttempts: 3}, &later); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("the old attempt's failure: %v", err)
	}
	if _, err = reserveObject(w.ctx, w.db, oldHold, models.UploadObjectConvertedFB2, 5, pinnedQuotas, &later); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("the old attempt's reservation: %v", err)
	}
	if err = beginObjectWrite(w.ctx, w.db, oldHold, pending.ID, &later); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("the old attempt's write admission: %v", err)
	}
	if err = beginObjectWrite(w.ctx, w.db, newHold, pending.ID, &later); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("the new attempt admitted to write the old attempt's reservation: %v", err)
	}

	// The new attempt cannot take the old output as its own either.
	err = completeProcessing(w.ctx, w.db, newHold, &ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: old.Generation, Objects: []int64{old.ID},
	}, &later)
	if !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("the new attempt committed the old attempt's object: %v", err)
	}
	if got := w.get(up.ID); got.Status != models.UploadProcessing || w.objectState(old.ID) != models.UploadObjectWritten {
		t.Fatalf("a refused call changed the record: %s, object %s", got.Status, w.objectState(old.ID))
	}
	mine := w.writeObjectAt(newHold, "new attempt output", &later)
	if err := completeProcessing(w.ctx, w.db, newHold, &ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: mine.Generation, Objects: []int64{mine.ID},
	}, &later); err != nil {
		t.Fatalf("the new attempt's own completion: %v", err)
	}
	if h := w.attempts(up.ID); len(h) != 2 || h[1].Outcome == nil || *h[1].Outcome != string(models.UploadDraft) ||
		h[0].ErrorClass == nil || *h[0].ErrorClass != LeaseErrorLeaseExpired {
		t.Fatalf("attempt history %+v", h)
	}
}

// A fenced call of attempt 1 that waits on the record's row lock while the
// same owner reclaims the record (attempt 2) must still be refused once the
// lock is free. PostgreSQL re-checks only the locked row after such a wait:
// anything the fence read from another table comes from the statement's
// first snapshot, where attempt 1 was still open. (Phase 3 review round 3,
// the reviewer's TestReviewerCompletionFenceAfterBlockedRowLock and
// TestReviewerAttemptFenceAfterBlockedRowLock.)
func TestFenceHoldsAfterWaitingForAReclaim(t *testing.T) {
	type fenced func(w *uploadWorld, hold UploadHold, written, pending *models.UploadObject, at *time.Time) error
	calls := []struct {
		name string
		call fenced
	}{
		{"completion", func(w *uploadWorld, hold UploadHold, written, _ *models.UploadObject, at *time.Time) error {
			return completeProcessing(w.ctx, w.db, hold, &ProcessOutcome{
				Status: models.UploadDraft, ConvertedGen: written.Generation, Objects: []int64{written.ID},
			}, at)
		}},
		{"heartbeat", func(w *uploadWorld, hold UploadHold, _, _ *models.UploadObject, at *time.Time) error {
			return heartbeatUpload(w.ctx, w.db, hold, time.Hour, at)
		}},
		{"failure", func(w *uploadWorld, hold UploadHold, _, _ *models.UploadObject, at *time.Time) error {
			_, err := failUploadAttempt(w.ctx, w.db, hold, LeaseFailure{ErrorClass: "parser_down", RetryAfter: time.Second,
				MaxAttempts: 3}, at)
			return err
		}},
		{"reservation", func(w *uploadWorld, hold UploadHold, _, _ *models.UploadObject, at *time.Time) error {
			_, err := reserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedEPUB, 5, pinnedQuotas, at)
			return err
		}},
		{"write admission", func(w *uploadWorld, hold UploadHold, _, pending *models.UploadObject, at *time.Time) error {
			return beginObjectWrite(w.ctx, w.db, hold, pending.ID, at)
		}},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			w := newUploadWorld(t)
			up := w.receive(w.user("blocked-" + strings.ReplaceAll(tc.name, " ", "-")))
			now := w.serverInstant()
			owner := NewLeaseOwner()
			claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, testLease, &now)
			if err != nil || len(claims) != 1 {
				t.Fatalf("claim %v: %v", claims, err)
			}
			hold := NewUploadHold(owner, claims[0])
			written := w.writeObjectAt(hold, "attempt 1 output", &now)
			pending, err := reserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedEPUB, 5, pinnedQuotas, &now)
			if err != nil {
				t.Fatal(err)
			}

			// The same owner reclaims the record and holds its row lock while
			// attempt 1's call starts.
			later := now.Add(2 * time.Minute)
			tx, err := w.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Close() }()
			reclaimed, err := claimReadyUploads(w.ctx, tx, uploadStageSpecs[models.UploadStageProcess], owner, testLease, later)
			if err != nil || len(reclaimed) != 1 || reclaimed[0].AttemptNo != 2 {
				t.Fatalf("reclaim in a transaction: %v %v", reclaimed, err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.call(w, hold, written, pending, &now) }()
			w.waitForALockWait()
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if !errors.Is(err, ErrLeaseLost) {
				t.Fatalf("attempt 1's %s passed after waiting for the reclaim: err=%v status=%s objects=%s %s attempts=%+v",
					tc.name, err, w.status(up.ID), w.objectState(written.ID), w.objectState(pending.ID), w.attempts(up.ID))
			}
			got := w.get(up.ID)
			if got.Status != models.UploadProcessing || got.LeaseOwner == nil || *got.LeaseOwner != owner ||
				got.LeaseExpiresAt == nil || !got.LeaseExpiresAt.Equal(reclaimed[0].LeaseExpiresAt) ||
				w.objectState(written.ID) != models.UploadObjectWritten || w.objectState(pending.ID) != models.UploadObjectReserved {
				t.Fatalf("a refused call changed the reclaimed record: %+v, objects %s %s",
					got, w.objectState(written.ID), w.objectState(pending.ID))
			}
			if h := w.attempts(up.ID); len(h) != 2 || h[0].FinishedAt == nil || h[1].FinishedAt != nil {
				t.Fatalf("attempt 2 is not the open one: %+v", h)
			}
		})
	}
}

// waitForALockWait returns once some statement in this test's database waits
// on a lock.
func (w *uploadWorld) waitForALockWait() {
	w.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var n int
		if _, err := w.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`); err != nil {
			w.t.Fatal(err)
		}
		if n > 0 {
			return
		}
	}
	w.t.Fatal("the fenced call never waited on the reclaim's lock")
}
