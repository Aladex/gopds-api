package database

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// pinnedQuotas are the values the design pins (config uploads.*).
var pinnedQuotas = Quotas{
	DailyPerUser:         20,
	OutstandingPerUser:   20,
	RetainedBytesPerUser: 1 << 30,
	GlobalStoredBytes:    50 << 30,
	GlobalOutstanding:    500,
}

const mib = int64(1) << 20

// uploadWorld is one upload database with helpers that drive records along
// the real transitions, so a fixture can only reach a state the code allows.
type uploadWorld struct {
	t   *testing.T
	ctx context.Context
	db  *pg.DB
}

func newUploadWorld(t *testing.T) *uploadWorld {
	t.Helper()
	return &uploadWorld{t: t, ctx: context.Background(), db: uploadsTestDB(t)}
}

func (w *uploadWorld) user(login string) int64 { return seedUser(w.t, w.db, login) }

func sum(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

var uploadSeq struct {
	sync.Mutex
	n int
}

func nextUploadName() string {
	uploadSeq.Lock()
	defer uploadSeq.Unlock()
	uploadSeq.n++
	return fmt.Sprintf("book-%d", uploadSeq.n)
}

func newUpload(uploader, size int64) *NewUpload {
	name := nextUploadName()
	return &NewUpload{
		UploaderID: uploader, OriginalName: name + ".fb2", Kind: models.UploadKindFB2,
		Size: size, SHA256: sum(name), MD5: fmt.Sprintf("%x", sum(name))[:32],
	}
}

// receive creates a record and finishes receiving it: it ends processing.
func (w *uploadWorld) receive(uploader int64) *models.Upload {
	w.t.Helper()
	in := newUpload(uploader, mib)
	up, obj, err := CreateUploadReceiving(w.ctx, w.db, in, pinnedQuotas)
	if err != nil {
		w.t.Fatalf("creating an upload: %v", err)
	}
	if err := BeginOriginalWrite(w.ctx, w.db, up.ID, obj.ID); err != nil {
		w.t.Fatalf("admitting the original's writer: %v", err)
	}
	if err := FinishReceiving(w.ctx, w.db, up.ID, obj.ID, in.SHA256, in.Size); err != nil {
		w.t.Fatalf("finishing receiving: %v", err)
	}
	return up
}

var testLease = LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 3}

// claimOne claims the one record ready for stage and returns the hold.
func (w *uploadWorld) claimOne(stage models.UploadStage, id int64) UploadHold {
	w.t.Helper()
	owner := NewLeaseOwner()
	claims, err := ClaimUploadWork(w.ctx, w.db, owner, stage, testLease)
	if err != nil {
		w.t.Fatalf("claiming %s work: %v", stage, err)
	}
	if len(claims) != 1 || claims[0].ID != id {
		w.t.Fatalf("claimed %+v, want upload %d", claims, id)
	}
	return NewUploadHold(owner, claims[0])
}

// writeObject reserves, admits and writes one object for the held attempt.
func (w *uploadWorld) writeObject(hold UploadHold, kind models.UploadObjectKind, body string) *models.UploadObject {
	w.t.Helper()
	obj, err := ReserveObject(w.ctx, w.db, hold, kind, int64(len(body)), pinnedQuotas)
	if err != nil {
		w.t.Fatalf("reserving %s: %v", kind, err)
	}
	if err := BeginObjectWrite(w.ctx, w.db, hold, obj.ID); err != nil {
		w.t.Fatalf("admitting the writer of %s: %v", kind, err)
	}
	if err := MarkObjectWritten(w.ctx, w.db, obj.ID, int64(len(body)), sum(body)); err != nil {
		w.t.Fatalf("marking %s written: %v", kind, err)
	}
	return obj
}

// draft brings a fresh record to draft; similar books make it need the
// other-edition confirmation.
func (w *uploadWorld) draft(uploader int64, similar ...models.SimilarBook) *models.Upload {
	w.t.Helper()
	up := w.receive(uploader)
	owner := w.claimOne(models.UploadStageProcess, up.ID)
	obj := w.writeObject(owner, models.UploadObjectConvertedFB2, "converted")
	err := CompleteProcessing(w.ctx, w.db, owner, &ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: obj.Generation, Objects: []int64{obj.ID},
		Extracted: &models.UploadMetadata{Title: "Книга"}, Report: []byte(`{"images":0}`), Similar: similar,
	})
	if err != nil {
		w.t.Fatalf("completing processing: %v", err)
	}
	return w.get(up.ID)
}

// pending brings a fresh record to pending.
func (w *uploadWorld) pending(uploader int64) *models.Upload {
	w.t.Helper()
	up := w.draft(uploader)
	if err := RequestSend(w.ctx, w.db, up.ID, uploader, &models.UploadMetadata{Title: "Правка"}, false); err != nil {
		w.t.Fatalf("requesting send: %v", err)
	}
	owner := w.claimOne(models.UploadStageSend, up.ID)
	obj := w.writeObject(owner, models.UploadObjectSentFB2, "sent "+up.PublicID.String())
	err := CompleteSend(w.ctx, w.db, owner, &SendOutcome{
		SentGen: obj.Generation, SentSHA256: sum("sent " + up.PublicID.String()), ServedMD5: "served",
		Final: models.UploadMetadata{Title: "Правка"}, Objects: []int64{obj.ID},
	})
	if err != nil {
		w.t.Fatalf("completing send: %v", err)
	}
	return w.get(up.ID)
}

func (w *uploadWorld) get(id int64) *models.Upload {
	w.t.Helper()
	up := &models.Upload{}
	if err := w.db.ModelContext(w.ctx, up).Where("id = ?", id).Select(); err != nil {
		w.t.Fatalf("reading upload %d: %v", id, err)
	}
	return up
}

func (w *uploadWorld) status(id int64) models.UploadStatus { return w.get(id).Status }

// The whole way through, along the real transitions, and what each leaves.
func TestUploadLifecycle(t *testing.T) {
	w := newUploadWorld(t)
	reader, moderator := w.user("reader"), w.user("moderator")
	up := w.pending(reader)
	if up.SentGen == nil || len(up.SentSHA256) == 0 || up.ServedMD5 == nil || up.SentAt == nil || up.FinalMeta == nil {
		t.Fatalf("pending upload lacks its sent artifact: %+v", up)
	}
	if up.LeaseOwner != nil || up.LeaseExpiresAt != nil {
		t.Fatal("pending upload kept a lease")
	}
	if err := Decide(w.ctx, w.db, up.ID, moderator, Verdict{Approve: true}); err != nil {
		t.Fatal(err)
	}
	claimed, err := ClaimApproving(w.ctx, w.db)
	if err != nil || claimed == nil || claimed.ID != up.ID {
		t.Fatalf("ClaimApproving = %+v, %v", claimed, err)
	}
	book := int64(77)
	if err := FinishApproval(w.ctx, w.db, up.ID, ApprovalOutcome{
		Status: models.UploadApproved, CatalogBookID: &book, ArchiveSHA256: sum("zip"),
	}); err != nil {
		t.Fatal(err)
	}
	done := w.get(up.ID)
	if done.Status != models.UploadApproved || done.CatalogBookID == nil || *done.CatalogBookID != book ||
		done.FinishedAt == nil || *done.DecidedBy != moderator {
		t.Fatalf("approved upload: %+v", done)
	}
	var mails []models.UploadMail
	if err := w.db.Model(&mails).Where("upload_id = ?", up.ID).Select(); err != nil {
		t.Fatal(err)
	}
	if len(mails) != 1 || mails[0].Kind != models.UploadMailApproved {
		t.Fatalf("outbox %+v, want one approved mail", mails)
	}
	if next, err := ClaimApproving(w.ctx, w.db); err != nil || next != nil {
		t.Fatalf("an approved upload was handed out again: %+v, %v", next, err)
	}
}

// Review Focus 1: concurrent verdicts and withdrawals on one pending record
// end with exactly one winner, and an approval records the very hash it saw.
func TestUploadTransitionsRace(t *testing.T) {
	w := newUploadWorld(t)
	reader, moderator := w.user("racer"), w.user("racing-moderator")
	approvals, withdrawals := 0, 0
	for round := 0; round < 6; round++ {
		up := w.pending(reader)
		results := make(chan error, 8)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				if i%2 == 0 {
					results <- Withdraw(w.ctx, w.db, up.ID, reader)
				} else {
					results <- Decide(w.ctx, w.db, up.ID, moderator, Verdict{Approve: true})
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(results)
		won := 0
		for err := range results {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ErrUploadConflict):
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d transitions won, want exactly one", round, won)
		}
		after := w.get(up.ID)
		approved, withdrawn := after.Status == models.UploadApproving, after.Status == models.UploadWithdrawn
		if !approved && !withdrawn {
			t.Fatalf("round %d ended %s", round, after.Status)
		}
		if withdrawn {
			withdrawals++
			continue
		}
		approvals++
		if !bytes.Equal(after.DecidedSHA256, after.SentSHA256) {
			t.Fatalf("approval recorded %x, the sent file is %x", after.DecidedSHA256, after.SentSHA256)
		}
	}
	t.Logf("approvals %d, withdrawals %d", approvals, withdrawals)

	draft := w.draft(reader)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			results <- RequestSend(w.ctx, w.db, draft.ID, reader, &models.UploadMetadata{Title: "x"}, false)
		}()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatalf("two sends of one draft: %v, %v; want one winner", first, second)
	}
}

func TestEditsOnlyInDraft(t *testing.T) {
	w := newUploadWorld(t)
	reader, moderator := w.user("editor"), w.user("edit-moderator")
	send := func(id int64) error {
		return RequestSend(w.ctx, w.db, id, reader, &models.UploadMetadata{Title: "late edit"}, false)
	}

	pending := w.pending(reader)
	if err := send(pending.ID); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("send on pending: %v", err)
	}
	sending := w.draft(reader)
	if err := send(sending.ID); err != nil {
		t.Fatal(err)
	}
	if err := send(sending.ID); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("send on sending: %v", err)
	}
	if err := Decide(w.ctx, w.db, pending.ID, moderator, Verdict{Approve: true}); err != nil {
		t.Fatal(err)
	}
	if err := FinishApproval(w.ctx, w.db, pending.ID, ApprovalOutcome{Status: models.UploadApproved,
		CatalogBookID: ptr(int64(1)), ArchiveSHA256: sum("a")}); err != nil {
		t.Fatal(err)
	}
	if err := send(pending.ID); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("send on approved: %v", err)
	}
	if got := w.get(pending.ID).EditedMeta; got == nil || got.Title != "Правка" {
		t.Errorf("the approved upload's edits changed: %+v", got)
	}
}

func TestOnlyUploaderMutates(t *testing.T) {
	w := newUploadWorld(t)
	reader, stranger := w.user("owner"), w.user("stranger")
	draft := w.draft(reader)
	if err := RequestSend(w.ctx, w.db, draft.ID, stranger, &models.UploadMetadata{Title: "x"}, false); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("a stranger's send: %v", err)
	}
	if err := Withdraw(w.ctx, w.db, draft.ID, stranger); !errors.Is(err, ErrUploadConflict) {
		t.Errorf("a stranger's withdrawal: %v", err)
	}
	if w.status(draft.ID) != models.UploadDraft {
		t.Fatal("a stranger moved the draft")
	}
	if err := Withdraw(w.ctx, w.db, draft.ID, reader); err != nil {
		t.Fatalf("the uploader's withdrawal: %v", err)
	}
}

func TestSendNeedsOtherEditionWhenSimilar(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("similar")
	similar := w.draft(reader, models.SimilarBook{BookID: 5, Title: "Мастер и Маргарита", Authors: "Булгаков", Lang: "ru"})
	if err := RequestSend(w.ctx, w.db, similar.ID, reader, &models.UploadMetadata{Title: "x"}, false); !errors.Is(err, ErrNeedsOtherEdition) {
		t.Fatalf("send without the confirmation: %v", err)
	}
	if w.status(similar.ID) != models.UploadDraft {
		t.Fatal("the refused send moved the draft")
	}
	if err := RequestSend(w.ctx, w.db, similar.ID, reader, &models.UploadMetadata{Title: "x"}, true); err != nil {
		t.Fatalf("send with the confirmation: %v", err)
	}
	if up := w.get(similar.ID); !up.OtherEdition || len(up.SimilarBooks) != 1 {
		t.Fatalf("after send: other_edition=%v similar=%v", up.OtherEdition, up.SimilarBooks)
	}

	plain := w.draft(reader)
	if err := RequestSend(w.ctx, w.db, plain.ID, reader, &models.UploadMetadata{Title: "x"}, false); err != nil {
		t.Fatalf("a draft with no similar book needs no confirmation: %v", err)
	}
}

// insertUploadAt writes a record directly, for counting: status and age are
// what the quota sees.
func (w *uploadWorld) insertUploadAt(uploader int64, status models.UploadStatus, age time.Duration) int64 {
	w.t.Helper()
	var id int64
	var sentGen *int64
	var decided []byte
	if status == models.UploadPending || status == models.UploadRejected || status == models.UploadApproved ||
		status == models.UploadApproving {
		sentGen = ptr(int64(1))
	}
	if status == models.UploadApproved || status == models.UploadApproving {
		decided = sum("d")
	}
	if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO book_upload
		(uploader_id, status, original_name, kind, original_size, original_sha256, original_md5, sent_gen, decided_sha256, created_at)
		VALUES (?, ?, 'x.fb2', 'fb2', 1, ?, 'm', ?, ?, now() - ? * interval '1 microsecond') RETURNING id`,
		uploader, status, sum(nextUploadName()), sentGen, decided, age.Microseconds()); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// insertObject writes a ledger row of the given state and size.
func (w *uploadWorld) insertObject(upload int64, state models.UploadObjectState, size int64) {
	w.t.Helper()
	if _, err := w.db.Exec(`INSERT INTO book_upload_object
		(upload_id, kind, object_key, reserved_bytes, size, state, write_started_at)
		VALUES (?0, 'converted_fb2', ?1, ?2, ?3, ?4, CASE WHEN ?4 IN ('reserved', 'released') THEN NULL ELSE now() END)`,
		upload, nextUploadName(), size, size, state); err != nil {
		w.t.Fatal(err)
	}
}

func (w *uploadWorld) create(uploader, size int64) error {
	_, _, err := CreateUploadReceiving(w.ctx, w.db, newUpload(uploader, size), pinnedQuotas)
	return err
}

func TestQuotaRules(t *testing.T) {
	day := 24 * time.Hour

	t.Run("daily", func(t *testing.T) {
		w := newUploadWorld(t)
		u := w.user("daily")
		for i := 0; i < 20; i++ {
			w.insertUploadAt(u, models.UploadFailed, day-time.Duration(i+1)*time.Hour)
		}
		if err := w.create(u, mib); !errors.Is(err, ErrQuotaDaily) {
			t.Fatalf("21st upload of the day: %v", err)
		}
		old := w.user("yesterday")
		for i := 0; i < 20; i++ {
			w.insertUploadAt(old, models.UploadFailed, day+time.Duration(i+1)*time.Minute)
		}
		if err := w.create(old, mib); err != nil {
			t.Fatalf("uploads older than a day counted: %v", err)
		}
	})

	t.Run("outstanding", func(t *testing.T) {
		w := newUploadWorld(t)
		u := w.user("outstanding")
		for i, s := range []models.UploadStatus{models.UploadDraft, models.UploadPending, models.UploadProcessing} {
			for j := 0; j < 7 && i*7+j < 20; j++ {
				w.insertUploadAt(u, s, 2*day)
			}
		}
		if err := w.create(u, mib); !errors.Is(err, ErrQuotaOutstanding) {
			t.Fatalf("21st upload not final: %v", err)
		}
		done := w.user("finals")
		for i := 0; i < 25; i++ {
			w.insertUploadAt(done, []models.UploadStatus{models.UploadFailed, models.UploadRejected,
				models.UploadWithdrawn, models.UploadApproved, models.UploadDuplicate}[i%5], 2*day)
		}
		if err := w.create(done, mib); err != nil {
			t.Fatalf("final uploads counted as outstanding: %v", err)
		}
	})

	t.Run("bytes", func(t *testing.T) {
		w := newUploadWorld(t)
		rejected := w.user("rejected-bytes")
		w.insertObject(w.insertUploadAt(rejected, models.UploadRejected, 2*day), models.UploadObjectCommitted, 900*mib)
		if err := w.create(rejected, 200*mib); !errors.Is(err, ErrQuotaBytes) {
			t.Fatalf("a rejected upload's bytes plus a new one: %v", err)
		}
		approved := w.user("approved-bytes")
		w.insertObject(w.insertUploadAt(approved, models.UploadApproved, 2*day), models.UploadObjectCommitted, 900*mib)
		if err := w.create(approved, 200*mib); err != nil {
			t.Fatalf("an approved upload's bytes counted: %v", err)
		}
		released := w.user("released-bytes")
		w.insertObject(w.insertUploadAt(released, models.UploadFailed, 2*day), models.UploadObjectReleased, 900*mib)
		if err := w.create(released, 200*mib); err != nil {
			t.Fatalf("a released reservation counted: %v", err)
		}
	})

	t.Run("a written losing generation counts", func(t *testing.T) {
		w := newUploadWorld(t)
		u := w.user("losing")
		draft := w.insertUploadAt(u, models.UploadDraft, 2*day)
		w.insertObject(draft, models.UploadObjectWritten, 900*mib)
		retained, err := UserBytesRetained(w.ctx, w.db, u)
		if err != nil || retained != 900*mib {
			t.Fatalf("UserBytesRetained = %d, %v; want the losing generation's 900 MiB", retained, err)
		}
		if err = w.create(u, 200*mib); !errors.Is(err, ErrQuotaBytes) {
			t.Fatalf("user quota beside a losing generation: %v", err)
		}
		global, err := GlobalBytesStored(w.ctx, w.db)
		if err != nil || global != 900*mib {
			t.Fatalf("GlobalBytesStored = %d, %v; want 900 MiB", global, err)
		}
		w.insertObject(w.insertUploadAt(w.user("filler"), models.UploadApproved, 2*day), models.UploadObjectWritten,
			pinnedQuotas.GlobalStoredBytes-900*mib)
		if err := w.create(w.user("newcomer"), mib); !errors.Is(err, ErrIntakeClosed) {
			t.Fatalf("global total beside a losing generation: %v", err)
		}
	})

	t.Run("global not final", func(t *testing.T) {
		w := newUploadWorld(t)
		crowd := w.user("crowd")
		if _, err := w.db.Exec(`INSERT INTO book_upload
			(uploader_id, status, original_name, kind, original_size, original_sha256, original_md5, created_at)
			SELECT ?, 'draft', 'x.fb2', 'fb2', 1, sha256(g::text::bytea), 'm', now() - interval '3 days'
			FROM generate_series(1, 499) g`, crowd); err != nil {
			t.Fatal(err)
		}
		if err := w.create(w.user("the-500th"), mib); err != nil {
			t.Fatalf("the 500th record not final: %v", err)
		}
		if err := w.create(w.user("the-501st"), mib); !errors.Is(err, ErrIntakeClosed) {
			t.Fatalf("the 501st record not final: %v", err)
		}
	})

	t.Run("concurrent creates at the limit", func(t *testing.T) {
		w := newUploadWorld(t)
		for round := 0; round < 5; round++ {
			u := w.user(fmt.Sprintf("edge-%d", round))
			for i := 0; i < 19; i++ {
				w.insertUploadAt(u, models.UploadFailed, time.Hour)
			}
			results := make(chan error, 2)
			start := make(chan struct{})
			for i := 0; i < 2; i++ {
				go func() { <-start; results <- w.create(u, mib) }()
			}
			close(start)
			first, second := <-results, <-results
			admitted := 0
			for _, err := range []error{first, second} {
				switch {
				case err == nil:
					admitted++
				case !errors.Is(err, ErrQuotaDaily):
					t.Fatal(err)
				}
			}
			if admitted != 1 {
				t.Fatalf("round %d: %d of two creates at the limit admitted", round, admitted)
			}
		}
	})
}

func TestOutboxOncePerKind(t *testing.T) {
	w := newUploadWorld(t)
	reader, moderator := w.user("mailed"), w.user("mail-moderator")
	up := w.pending(reader)
	if err := Decide(w.ctx, w.db, up.ID, moderator, Verdict{Reason: "не книга"}); err != nil {
		t.Fatal(err)
	}
	if err := Decide(w.ctx, w.db, up.ID, moderator, Verdict{Reason: "ещё раз"}); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("a second rejection: %v", err)
	}
	rejected := w.get(up.ID)
	if rejected.Status != models.UploadRejected || rejected.DecisionReason == nil || *rejected.DecisionReason != "не книга" ||
		rejected.FinishedAt == nil {
		t.Fatalf("rejected upload: %+v", rejected)
	}

	owner := NewLeaseOwner()
	mails, err := ClaimUploadMail(w.ctx, w.db, owner, LeaseClaimOptions{Limit: 10, Lease: time.Minute, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(mails) != 1 || mails[0].UploadID != up.ID || mails[0].Kind != models.UploadMailRejected {
		t.Fatalf("outbox claim %+v, want one rejected mail", mails)
	}
	again, err := ClaimUploadMail(w.ctx, w.db, NewLeaseOwner(), LeaseClaimOptions{Limit: 10, Lease: time.Minute, MaxAttempts: 3})
	if err != nil || len(again) != 0 {
		t.Fatalf("a leased mail was claimed twice: %+v, %v", again, err)
	}
	if err := MarkUploadMailSent(w.ctx, w.db, mails[0].ID, NewLeaseOwner()); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("another owner marked the mail sent: %v", err)
	}
	if err := MarkUploadMailSent(w.ctx, w.db, mails[0].ID, owner); err != nil {
		t.Fatal(err)
	}
	if err := MarkUploadMailSent(w.ctx, w.db, mails[0].ID, owner); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("a sent mail was marked twice: %v", err)
	}
	var count int
	if _, err := w.db.QueryOne(pg.Scan(&count), `SELECT count(*) FROM book_upload_mail WHERE upload_id = ?`, up.ID); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("%d outbox rows for one rejection", count)
	}
}

func TestUploadMailRetriesThenStops(t *testing.T) {
	w := newUploadWorld(t)
	up := w.pending(w.user("bounced"))
	if err := Decide(w.ctx, w.db, up.ID, w.user("bounce-moderator"), Verdict{Reason: "нет"}); err != nil {
		t.Fatal(err)
	}
	opts := LeaseClaimOptions{Limit: 10, Lease: time.Minute, MaxAttempts: 2}
	failure := LeaseFailure{ErrorClass: "smtp_unavailable", RetryAfter: time.Microsecond, MaxAttempts: 2}
	for attempt := 1; attempt <= 2; attempt++ {
		owner := NewLeaseOwner()
		mails, err := ClaimUploadMail(w.ctx, w.db, owner, opts)
		if err != nil || len(mails) != 1 {
			t.Fatalf("attempt %d: claimed %+v, %v", attempt, mails, err)
		}
		exhausted, err := FailUploadMail(w.ctx, w.db, mails[0].ID, owner, failure)
		if err != nil || exhausted != (attempt == 2) {
			t.Fatalf("attempt %d: exhausted=%v, %v", attempt, exhausted, err)
		}
		time.Sleep(time.Millisecond)
	}
	if mails, err := ClaimUploadMail(w.ctx, w.db, NewLeaseOwner(), opts); err != nil || len(mails) != 0 {
		t.Fatalf("an exhausted mail was claimed again: %+v, %v", mails, err)
	}
}

func TestDecisionsAndApprovalOutcomes(t *testing.T) {
	w := newUploadWorld(t)
	reader, moderator := w.user("decided"), w.user("deciding")

	failed := w.pending(reader)
	if err := Decide(w.ctx, w.db, failed.ID, moderator, Verdict{Approve: true}); err != nil {
		t.Fatal(err)
	}
	if err := FinishApproval(w.ctx, w.db, failed.ID, ApprovalOutcome{Status: models.UploadApprovalFailed,
		ErrorClass: models.UploadErrorGenreMissing}); err != nil {
		t.Fatal(err)
	}
	if up := w.get(failed.ID); up.Status != models.UploadApprovalFailed || up.ErrorClass == nil ||
		*up.ErrorClass != string(models.UploadErrorGenreMissing) {
		t.Fatalf("approval_failed upload: %+v", up)
	}
	if err := Withdraw(w.ctx, w.db, failed.ID, reader); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("withdraw after approval owned the record: %v", err)
	}
	if err := Decide(w.ctx, w.db, failed.ID, moderator, Verdict{Approve: true}); err != nil {
		t.Fatalf("a retry of a failed approval: %v", err)
	}
	if up := w.get(failed.ID); up.Status != models.UploadApproving || up.ErrorClass != nil {
		t.Fatalf("retried upload: status %s class %v", up.Status, up.ErrorClass)
	}
	if err := FinishApproval(w.ctx, w.db, failed.ID, ApprovalOutcome{Status: models.UploadDuplicate,
		CatalogBookID: ptr(int64(9))}); err != nil {
		t.Fatal(err)
	}
	if up := w.get(failed.ID); up.Status != models.UploadDuplicate || up.FinishedAt == nil {
		t.Fatalf("duplicate at approval: %+v", up)
	}
	if err := FinishApproval(w.ctx, w.db, failed.ID, ApprovalOutcome{Status: models.UploadApproved,
		CatalogBookID: ptr(int64(9)), ArchiveSHA256: sum("z")}); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("a second approval outcome: %v", err)
	}
	pendingID := w.pending(reader).ID
	if err := FinishApproval(w.ctx, w.db, pendingID, ApprovalOutcome{Status: models.UploadPending}); !errors.Is(err, ErrInvalidUploadOutcome) {
		t.Fatalf("an approval outcome of pending: %v", err)
	}
}

func TestExpireDrafts(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("idle")
	stale, fresh := w.draft(reader), w.draft(reader)
	if _, err := w.db.Exec(`UPDATE book_upload SET updated_at = now() - interval '31 days' WHERE id = ?`, stale.ID); err != nil {
		t.Fatal(err)
	}
	n, err := ExpireDrafts(w.ctx, w.db, 30*24*time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("ExpireDrafts = %d, %v", n, err)
	}
	if up := w.get(stale.ID); up.Status != models.UploadWithdrawn || up.ErrorClass == nil ||
		*up.ErrorClass != string(models.UploadErrorExpired) {
		t.Fatalf("expired draft: %+v", up)
	}
	if w.status(fresh.ID) != models.UploadDraft {
		t.Fatal("a fresh draft expired")
	}
}

func TestUploadReads(t *testing.T) {
	w := newUploadWorld(t)
	reader, stranger, moderator := w.user("lister"), w.user("other-lister"), w.user("list-moderator")
	first, second := w.pending(reader), w.pending(reader)
	w.draft(stranger)

	own, err := ListOwnUploads(w.ctx, w.db, reader, Page{Limit: 10})
	if err != nil || len(own) != 2 || own[0].ID != second.ID {
		t.Fatalf("ListOwnUploads = %d rows (first %v), %v; want 2, newest first", len(own), own, err)
	}
	if got, getErr := GetOwnUpload(w.ctx, w.db, first.PublicID, reader); getErr != nil || got.ID != first.ID {
		t.Fatalf("GetOwnUpload = %+v, %v", got, getErr)
	}
	if _, err = GetOwnUpload(w.ctx, w.db, first.PublicID, stranger); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("a stranger read an upload: %v", err)
	}
	queue, err := ListModerationUploads(w.ctx, w.db, models.UploadPending, Page{Limit: 10})
	if err != nil || len(queue) != 2 || queue[0].ID != first.ID {
		t.Fatalf("ListModerationUploads = %d rows, %v; want 2, oldest first", len(queue), err)
	}
	if got, err := GetUploadForModeration(w.ctx, w.db, second.PublicID); err != nil || got.ID != second.ID {
		t.Fatalf("GetUploadForModeration = %+v, %v", got, err)
	}

	if got, err := FindOwnUploadBySHA(w.ctx, w.db, reader, first.OriginalSHA256); err != nil || got == nil || got.ID != first.ID {
		t.Fatalf("FindOwnUploadBySHA = %+v, %v", got, err)
	}
	if got, err := FindOwnUploadBySHA(w.ctx, w.db, stranger, first.OriginalSHA256); err != nil || got != nil {
		t.Fatalf("FindOwnUploadBySHA found another user's upload: %+v, %v", got, err)
	}
	if got, err := FindAnyUploadBySHA(w.ctx, w.db, first.OriginalSHA256); err != nil || got == nil || got.ID != first.ID {
		t.Fatalf("FindAnyUploadBySHA = %+v, %v", got, err)
	}
	if err := Decide(w.ctx, w.db, first.ID, moderator, Verdict{Reason: "нет"}); err != nil {
		t.Fatal(err)
	}
	if got, err := FindOwnUploadBySHA(w.ctx, w.db, reader, first.OriginalSHA256); err != nil || got == nil || got.ID != first.ID {
		t.Fatalf("a rejected upload no longer blocks its file: %+v, %v", got, err)
	}
	// Withdrawn, failed or expired: the same bytes may come again. Pending,
	// approving, approved and rejected block them.
	for status, blocks := range map[models.UploadStatus]bool{
		models.UploadWithdrawn: false, models.UploadFailed: false, models.UploadDraft: false,
		models.UploadPending: true, models.UploadApproving: true, models.UploadApproved: true, models.UploadRejected: true,
	} {
		id := w.insertUploadAt(stranger, status, 0)
		got, err := FindOwnUploadBySHA(w.ctx, w.db, stranger, w.get(id).OriginalSHA256)
		if err != nil || (got != nil) != blocks {
			t.Errorf("an earlier %s upload: found %v, %v; want blocking %v", status, got != nil, err, blocks)
		}
	}

	if _, err := w.db.Exec(`UPDATE auth_user SET is_moderator = true WHERE id = ?`, moderator); err != nil {
		t.Fatal(err)
	}
	super := w.user("super")
	if _, err := w.db.Exec(`UPDATE auth_user SET is_superuser = true WHERE id = ?`, super); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{reader: false, moderator: true, super: true, 1 << 40: false} {
		if got, err := IsModeratorByID(w.ctx, w.db, id); err != nil || got != want {
			t.Errorf("IsModeratorByID(%d) = %v, %v; want %v", id, got, err, want)
		}
	}
}
