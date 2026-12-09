package database

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Deleting an account that uploads or decisions refer to (round 4, F1). The
// open uploads are withdrawn first, approved and rejected ones stay with no
// uploader, an approval in flight finishes, a verdict keeps its moderator's
// name, and the storage ledger does not change.

// useWorldDB points the package's connection at the world's database for
// DeleteUser, which reads it.
func (w *uploadWorld) useWorldDB() {
	previous := db
	SetDB(w.db)
	w.t.Cleanup(func() { SetDB(previous) })
}

// The reviewer's reproduction, as found.
func TestReviewFindingAccountDeletionWithUploadReferences(t *testing.T) {
	for _, target := range []string{"uploader", "moderator"} {
		t.Run(target, func(t *testing.T) {
			w := newUploadWorld(t)
			previous := db
			SetDB(w.db)
			t.Cleanup(func() { SetDB(previous) })
			plain := w.user("delete-control")
			if err := DeleteUser(fmt.Sprint(plain)); err != nil {
				t.Fatalf("control account deletion failed: %v", err)
			}
			reader, moderator := w.user("delete-uploader"), w.user("delete-moderator")
			up := w.pending(reader)
			if err := Decide(w.ctx, w.db, up.ID, moderator, Verdict{Reason: "rejected"}); err != nil {
				t.Fatal(err)
			}
			id := reader
			if target == "moderator" {
				id = moderator
			}
			if err := DeleteUser(fmt.Sprint(id)); err != nil {
				t.Fatalf("account deletion regressed after an upload reference (%s): %v", target, err)
			}
		})
	}
}

func errorClassOf(up *models.Upload) string {
	if up.ErrorClass == nil {
		return ""
	}
	return *up.ErrorClass
}

func (w *uploadWorld) ledgerRows() int {
	w.t.Helper()
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM book_upload_object`); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// decided takes a fresh pending record through a moderator's verdict and,
// for an approval, through the approval outcome when one is given.
func (w *uploadWorld) decided(uploader, moderator int64, v Verdict, out *ApprovalOutcome) *models.Upload {
	w.t.Helper()
	up := w.pending(uploader)
	if err := Decide(w.ctx, w.db, up.ID, moderator, v); err != nil {
		w.t.Fatalf("deciding: %v", err)
	}
	if out != nil {
		if err := FinishApproval(w.ctx, w.db, up.ID, *out); err != nil {
			w.t.Fatalf("finishing the approval: %v", err)
		}
	}
	return w.get(up.ID)
}

func TestAccountDeletionWithdrawsOpenUploads(t *testing.T) {
	w := newUploadWorld(t)
	w.useWorldDB()
	reader, moderator, other := w.user("leaving-reader"), w.user("staying-moderator"), w.user("staying-reader")

	// Receiving, its original's PUT admitted and in flight.
	in := newUpload(reader, mib)
	receiving, original, err := CreateUploadReceiving(w.ctx, w.db, in, pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	if err = BeginOriginalWrite(w.ctx, w.db, receiving.ID, original.ID); err != nil {
		t.Fatal(err)
	}
	// Processing, leased, with an object reserved and not written yet.
	processing := w.receive(reader)
	processHold := w.claimOne(models.UploadStageProcess, processing.ID)
	reserved, err := ReserveObject(w.ctx, w.db, processHold, models.UploadObjectConvertedFB2, 5, pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	draft := w.draft(reader)
	sending := w.draft(reader)
	if err = RequestSend(w.ctx, w.db, sending.ID, reader, &models.UploadMetadata{Title: "Правка"}, false); err != nil {
		t.Fatal(err)
	}
	sendHold := w.claimOne(models.UploadStageSend, sending.ID)
	pending := w.pending(reader)
	approve := Verdict{Approve: true}
	approvalFailed := w.decided(reader, moderator, approve, &ApprovalOutcome{Status: models.UploadApprovalFailed,
		ErrorClass: models.UploadErrorGenreMissing})
	approving := w.decided(reader, moderator, approve, nil)
	approved := w.decided(reader, moderator, approve, &ApprovalOutcome{Status: models.UploadApproved,
		CatalogBookID: ptr(int64(7)), ArchiveSHA256: sum("archive")})
	rejected := w.decided(reader, moderator, Verdict{Reason: "нет"}, nil)
	withdrawn := w.draft(reader)
	if err = Withdraw(w.ctx, w.db, withdrawn.ID, reader); err != nil {
		t.Fatal(err)
	}
	failed := w.receive(reader)
	failHold := w.claimOne(models.UploadStageProcess, failed.ID)
	if err = CompleteProcessing(w.ctx, w.db, failHold, &ProcessOutcome{Status: models.UploadFailed,
		ErrorClass: models.UploadErrorDRM}); err != nil {
		t.Fatal(err)
	}
	failed = w.get(failed.ID)
	stranger := w.pending(other)

	rows, bytesBefore := w.ledgerRows(), w.stored()
	if err = DeleteUser(fmt.Sprint(reader)); err != nil {
		t.Fatalf("deleting an account with uploads in every state: %v", err)
	}

	open := map[string]*models.Upload{"receiving": receiving, "processing": processing, "draft": draft,
		"sending": sending, "pending": pending, "approval_failed": approvalFailed}
	for name, up := range open {
		got := w.get(up.ID)
		if got.Status != models.UploadWithdrawn || got.ErrorClass == nil ||
			*got.ErrorClass != string(models.UploadErrorAccountDeleted) || got.FinishedAt == nil {
			t.Errorf("the %s upload of a deleted account: status %s class %v finished %v; want withdrawn, %s",
				name, got.Status, got.ErrorClass, got.FinishedAt, models.UploadErrorAccountDeleted)
		}
		if got.LeaseOwner != nil || got.LeaseAttempt != nil || got.UploaderID != nil {
			t.Errorf("the %s upload kept a lease or its uploader: %+v", name, got)
		}
		for _, a := range w.attempts(up.ID) {
			if a.FinishedAt == nil {
				t.Errorf("the %s upload kept an open attempt: %+v", name, a)
			}
		}
	}
	for _, id := range []int64{processing.ID, sending.ID} {
		h := w.attempts(id)
		last := h[len(h)-1]
		if last.Outcome == nil || *last.Outcome != string(models.UploadWithdrawn) || last.ErrorClass == nil ||
			*last.ErrorClass != string(models.UploadErrorAccountDeleted) {
			t.Errorf("the leased attempt of upload %d closed as %+v; want withdrawn, account_deleted", id, last)
		}
	}
	kept := map[string]struct {
		up     *models.Upload
		status models.UploadStatus
	}{
		"approving": {approving, models.UploadApproving}, "approved": {approved, models.UploadApproved},
		"rejected": {rejected, models.UploadRejected}, "withdrawn": {withdrawn, models.UploadWithdrawn},
		"failed": {failed, models.UploadFailed},
	}
	for name, k := range kept {
		got := w.get(k.up.ID)
		if got.Status != k.status || got.UploaderID != nil || errorClassOf(got) != errorClassOf(k.up) {
			t.Errorf("the %s upload of a deleted account: %+v; want %s, its class kept, no uploader", name, got, k.status)
		}
	}
	if got := w.get(stranger.ID); got.Status != models.UploadPending || got.UploaderID == nil || *got.UploaderID != other {
		t.Errorf("another reader's upload changed: %+v", got)
	}
	if after := w.ledgerRows(); after != rows {
		t.Errorf("the ledger had %d rows, now %d", rows, after)
	}
	if after := w.stored(); after != bytesBefore {
		t.Errorf("the ledger counted %d bytes, now %d", bytesBefore, after)
	}

	// The workers of the withdrawn records lose their leases, and their
	// storage leaves the normal way: an unwritten reservation is released,
	// an admitted PUT keeps its charge for the write window.
	if err = HeartbeatUpload(w.ctx, w.db, processHold, testLease.Lease); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("processing heartbeat after the account went: %v", err)
	}
	if err = HeartbeatUpload(w.ctx, w.db, sendHold, testLease.Lease); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("send heartbeat after the account went: %v", err)
	}
	if err = BeginObjectWrite(w.ctx, w.db, processHold, reserved.ID); !errors.Is(err, ErrLeaseLost) {
		t.Errorf("write admission after the account went: %v", err)
	}
	if err = FinishReceiving(w.ctx, w.db, receiving.ID, original.ID, in.SHA256, in.Size); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("intake finished after the account went: %v", err)
	}
	if err = ReleaseObject(w.ctx, w.db, reserved.ID, writeWindow); err != nil {
		t.Errorf("releasing the withdrawn record's reservation: %v", err)
	}
	if err = ReleaseObject(w.ctx, w.db, original.ID, writeWindow); !errors.Is(err, ErrWriteMayLand) {
		t.Errorf("releasing an original whose PUT may still land: %v", err)
	}

	// The approval in flight finishes as normal; moderators read the records
	// without an uploader; nothing is left to decide on the withdrawn ones.
	if err = FinishApproval(w.ctx, w.db, approving.ID, ApprovalOutcome{Status: models.UploadApproved,
		CatalogBookID: ptr(int64(8)), ArchiveSHA256: sum("archive 2")}); err != nil {
		t.Errorf("the approval in flight: %v", err)
	}
	if got, readErr := GetUploadForModeration(w.ctx, w.db, approving.PublicID); readErr != nil ||
		got.Status != models.UploadApproved || got.UploaderID != nil {
		t.Errorf("a moderator read of an approved upload with no uploader: %+v, %v", got, readErr)
	}
	if list, listErr := ListModerationUploads(w.ctx, w.db, models.UploadWithdrawn, Page{Limit: 20}); listErr != nil ||
		len(list) != len(open)+1 {
		t.Errorf("moderator list of withdrawn uploads: %d rows, %v; want %d", len(list), listErr, len(open)+1)
	}
	if err = Decide(w.ctx, w.db, approvalFailed.ID, moderator, approve); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("a verdict on a withdrawn approval failure: %v", err)
	}
	if own, ownErr := ListOwnUploads(w.ctx, w.db, reader, Page{Limit: 20}); ownErr != nil || len(own) != 0 {
		t.Errorf("the deleted account's own list: %d rows, %v", len(own), ownErr)
	}
}

// A verdict keeps the moderator's login as it was when they decided, after
// their account is gone.
func TestDecisionSignatureOutlivesTheModerator(t *testing.T) {
	w := newUploadWorld(t)
	w.useWorldDB()
	reader, judge, second := w.user("signed-reader"), w.user("signing-moderator"), w.user("second-moderator")
	rejected := w.decided(reader, judge, Verdict{Reason: "нет"}, nil)
	approving := w.decided(reader, judge, Verdict{Approve: true}, nil)
	retried := w.decided(reader, judge, Verdict{Approve: true}, &ApprovalOutcome{Status: models.UploadApprovalFailed,
		ErrorClass: models.UploadErrorScanFailed})
	if err := Decide(w.ctx, w.db, retried.ID, second, Verdict{Approve: true}); err != nil {
		t.Fatal(err)
	}
	signatures := map[int64]string{rejected.ID: "signing-moderator", approving.ID: "signing-moderator",
		retried.ID: "second-moderator"}
	for id, name := range signatures {
		got := w.get(id)
		if got.DecidedByName == nil || *got.DecidedByName != name || got.DecidedBy == nil {
			t.Errorf("upload %d is signed %v by %v; want %s", id, got.DecidedByName, got.DecidedBy, name)
		}
	}
	if err := DeleteUser(fmt.Sprint(judge)); err != nil {
		t.Fatalf("deleting a moderator who decided: %v", err)
	}
	for id, name := range signatures {
		got := w.get(id)
		if got.DecidedByName == nil || *got.DecidedByName != name {
			t.Errorf("upload %d lost its signature: %v; want %s", id, got.DecidedByName, name)
		}
		if (got.DecidedBy == nil) != (name == "signing-moderator") {
			t.Errorf("upload %d decided by %v after %s left", id, got.DecidedBy, "signing-moderator")
		}
	}
	if got := w.get(approving.ID); got.Status != models.UploadApproving {
		t.Errorf("an approval in flight changed when its moderator left: %s", got.Status)
	}
}

// Work on the account's uploads that holds a lock when the deletion starts:
// the deletion waits for it and then withdraws what it left. An upload being
// created is withdrawn with the rest, not left open with no uploader; a
// reclaim's new attempt is closed with its record, not left open on a
// withdrawn one.
func TestAccountDeletionWaitsForWorkInFlight(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(w *uploadWorld, tx *pg.Tx, reader int64) int64
	}{
		{"a create", func(w *uploadWorld, tx *pg.Tx, reader int64) int64 {
			var id int64
			if _, err := tx.QueryOne(pg.Scan(&id), `INSERT INTO book_upload
				(uploader_id, status, original_name, kind, original_size, original_sha256, original_md5)
				VALUES (?, 'receiving', 'x.fb2', 'fb2', 1, ?, 'm') RETURNING id`, reader, sum(nextUploadName())); err != nil {
				w.t.Fatal(err)
			}
			return id
		}},
		{"a reclaim", func(w *uploadWorld, tx *pg.Tx, reader int64) int64 {
			up := w.receive(reader)
			now := w.serverInstant()
			owner := NewLeaseOwner()
			if claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, testLease, &now); err != nil ||
				len(claims) != 1 {
				w.t.Fatalf("claim %v: %v", claims, err)
			}
			later := now.Add(2 * time.Minute)
			reclaimed, err := claimReadyUploads(w.ctx, tx, uploadStageSpecs[models.UploadStageProcess], owner, testLease, later)
			if err != nil || len(reclaimed) != 1 || reclaimed[0].AttemptNo != 2 {
				w.t.Fatalf("reclaim in a transaction: %v %v", reclaimed, err)
			}
			return up.ID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newUploadWorld(t)
			w.useWorldDB()
			reader := w.user("racing-reader")
			tx, err := w.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Close() }()
			id := tc.start(w, tx, reader)
			done := make(chan error, 1)
			go func() { done <- DeleteUser(fmt.Sprint(reader)) }()
			w.waitForALockWait()
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err = <-done; err != nil {
				t.Fatalf("deleting an account with %s in flight: %v", tc.name, err)
			}
			got := w.get(id)
			if got.Status != models.UploadWithdrawn || got.ErrorClass == nil ||
				*got.ErrorClass != string(models.UploadErrorAccountDeleted) || got.UploaderID != nil || got.LeaseOwner != nil {
				t.Fatalf("the upload with %s in flight: %+v", tc.name, got)
			}
			for _, a := range w.attempts(id) {
				if a.FinishedAt == nil {
					t.Fatalf("a withdrawn upload kept an open attempt: %+v", w.attempts(id))
				}
			}
		})
	}
}
