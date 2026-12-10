package database

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gopds-api/models"
)

// linkWorld is a request world whose database also drives uploads along
// their real transitions.
type linkWorld struct {
	*requestWorld
	up *uploadWorld
}

func newLinkWorld(t *testing.T) *linkWorld {
	t.Helper()
	w := newRequestWorld(t)
	return &linkWorld{requestWorld: w, up: &uploadWorld{t: t, ctx: w.ctx, db: w.db}}
}

// send takes the uploader's draft through the send stage to pending, with
// final as the metadata the moderators see.
func (w *linkWorld) send(up *models.Upload, uploader int64, final *models.UploadMetadata) *models.Upload {
	w.t.Helper()
	if err := RequestSend(w.ctx, w.db, up.ID, uploader, final, true); err != nil {
		w.t.Fatalf("requesting send: %v", err)
	}
	hold := w.up.claimOne(models.UploadStageSend, up.ID)
	body := "sent " + up.PublicID.String()
	obj := w.up.writeObject(hold, models.UploadObjectSentFB2, body)
	if err := CompleteSend(w.ctx, w.db, hold, &SendOutcome{SentGen: obj.Generation, SentSHA256: sum(body),
		ServedMD5: "served", Final: *final, Objects: []int64{obj.ID}}); err != nil {
		w.t.Fatalf("completing send: %v", err)
	}
	return w.up.get(up.ID)
}

// finish has the moderator approve a pending upload and publishing end as
// status (approved or duplicate) with the catalog book.
func (w *linkWorld) finish(up *models.Upload, mod int64, status models.UploadStatus, book int64) {
	w.t.Helper()
	if err := Decide(w.ctx, w.db, up.ID, mod, Verdict{Approve: true}); err != nil {
		w.t.Fatalf("approving: %v", err)
	}
	if err := FinishApproval(w.ctx, w.db, up.ID, ApprovalOutcome{Status: status, CatalogBookID: &book,
		ArchiveSHA256: sum("archive " + up.PublicID.String())}); err != nil {
		w.t.Fatalf("finishing the approval as %s: %v", status, err)
	}
}

func (w *linkWorld) link(req *models.Request, uploader int64, up *models.Upload) error {
	return LinkUpload(w.ctx, w.db, req.PublicID, uploader, up.PublicID)
}

func (w *linkWorld) mustLink(req *models.Request, uploader int64, up *models.Upload) {
	w.t.Helper()
	if err := w.link(req, uploader, up); err != nil {
		w.t.Fatalf("linking upload %d: %v", up.ID, err)
	}
}

func (w *linkWorld) resolve() int {
	w.t.Helper()
	n, err := ResolveUploadLinks(w.ctx, w.db, 100)
	if err != nil {
		w.t.Fatalf("resolving links: %v", err)
	}
	return n
}

// linkOf is the upload's link row, or nil.
func (w *linkWorld) linkOf(up *models.Upload) *models.RequestUploadLink {
	w.t.Helper()
	var rows []models.RequestUploadLink
	if err := w.db.ModelContext(w.ctx, &rows).Where("upload_id = ?", up.ID).Select(); err != nil {
		w.t.Fatal(err)
	}
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

func (w *linkWorld) outcome(up *models.Upload) string {
	w.t.Helper()
	l := w.linkOf(up)
	if l == nil || l.ResolvedAt == nil || l.Outcome == nil {
		w.t.Fatalf("upload %d's link is not resolved: %+v", up.ID, l)
	}
	return *l.Outcome
}

func (w *linkWorld) pendingProposals(req *models.Request, verdict models.MatchVerdict) []int64 {
	w.t.Helper()
	var books []int64
	if _, err := w.db.Query(&books, `SELECT book_id FROM book_request_match
		WHERE request_id = ? AND state = 'pending' AND verdict = ? ORDER BY book_id`, req.ID, verdict); err != nil {
		w.t.Fatal(err)
	}
	return books
}

// Only the uploader's own record links; anyone else's is not found. A
// record still receiving or processing links as a draft does, an upload
// links to one request only, and a closed request takes none.
func TestLinkOwnUploadOnly(t *testing.T) {
	w := newLinkWorld(t)
	owner, other := w.user("link-owner"), w.user("link-other")
	req := w.file(w.user("link-filer"), "Заявка со ссылкой", "", "ru")
	draft := w.up.draft(owner)

	if err := w.link(req, other, draft); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("another user's upload: %v, want not found", err)
	}
	if w.linkOf(draft) != nil {
		t.Fatal("a link row for another user's upload")
	}
	w.mustLink(req, owner, draft)
	if w.events(req, "upload_linked") != 1 {
		t.Error("no upload_linked event")
	}
	second := w.file(w.user("link-filer2"), "Другая заявка", "", "ru")
	if err := w.link(second, owner, draft); !errors.Is(err, ErrRequestConflict) {
		t.Errorf("the same upload to a second request: %v, want conflict", err)
	}
	if err := w.link(req, owner, draft); !errors.Is(err, ErrRequestConflict) {
		t.Errorf("the same upload again: %v, want conflict", err)
	}

	late := w.up.draft(owner)
	processing := w.up.receive(owner)
	if got := w.up.status(processing.ID); got != models.UploadProcessing {
		t.Fatalf("fixture: %s, want processing", got)
	}
	w.mustLink(second, owner, processing)

	mod := w.moderator("link-mod")
	if err := NotPossible(w.ctx, w.db, second.PublicID, mod, models.ReasonNoEbook, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.link(second, owner, late); !errors.Is(err, ErrRequestConflict) {
		t.Errorf("a closed request: %v, want conflict", err)
	}
}

// Review 09.12 (A2): from sending on, an upload's links are frozen.
func TestLinkRefusedOnceSent(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("frozen-owner"), w.moderator("frozen-mod")
	req := w.file(w.user("frozen-filer"), "Заявка после отправки", "", "ru")
	book := w.book(req.Title, time.Now(), true)

	pending := w.up.pending(owner)
	approving := w.up.pending(owner)
	if err := Decide(w.ctx, w.db, approving.ID, mod, Verdict{Approve: true}); err != nil {
		t.Fatal(err)
	}
	failedApproval := w.up.pending(owner)
	if err := Decide(w.ctx, w.db, failedApproval.ID, mod, Verdict{Approve: true}); err != nil {
		t.Fatal(err)
	}
	if err := FinishApproval(w.ctx, w.db, failedApproval.ID, ApprovalOutcome{Status: models.UploadApprovalFailed,
		ErrorClass: models.UploadErrorScanFailed}); err != nil {
		t.Fatal(err)
	}
	approved := w.up.pending(owner)
	w.finish(approved, mod, models.UploadApproved, book)
	// Last: the send stage's claims above would take it.
	sending := w.up.draft(owner)
	if err := RequestSend(w.ctx, w.db, sending.ID, owner, &models.UploadMetadata{Title: "Т"}, true); err != nil {
		t.Fatal(err)
	}

	want := map[*models.Upload]models.UploadStatus{sending: models.UploadSending, pending: models.UploadPending,
		approving: models.UploadApproving, failedApproval: models.UploadApprovalFailed, approved: models.UploadApproved}
	for up, status := range want {
		if got := w.up.status(up.ID); got != status {
			t.Fatalf("fixture: upload %d is %s, want %s", up.ID, got, status)
		}
		if err := w.link(req, owner, up); !errors.Is(err, ErrUploadSent) {
			t.Errorf("%s: %v, want upload sent", status, err)
		}
		if w.linkOf(up) != nil {
			t.Errorf("%s: a link row was written", status)
		}
	}
}

// Review 09.12 (A2): what the moderator loaded is what the approval acts
// on. A link wanted after the detail was opened is refused, and the
// approval closes nothing.
func TestLinkAfterDetailLoaded(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("detail-owner"), w.moderator("detail-mod")
	req := w.file(w.user("detail-filer"), "Заявка после просмотра", "", "ru")
	up := w.up.pending(owner)
	if _, err := GetUploadForModeration(w.ctx, w.db, up.PublicID); err != nil {
		t.Fatal(err)
	}
	if err := w.link(req, owner, up); !errors.Is(err, ErrUploadSent) {
		t.Fatalf("a link after the detail loaded: %v, want upload sent", err)
	}
	w.finish(up, mod, models.UploadApproved, w.book(req.Title, time.Now(), true))
	if n := w.resolve(); n != 0 {
		t.Errorf("%d links resolved, want none", n)
	}
	if got := w.reload(req); got.Status != models.RequestWaiting {
		t.Errorf("status %s, want waiting", got.Status)
	}
}

// linkInsertMarker is LinkUpload's insert, after its read of the upload.
const linkInsertMarker = "INSERT INTO book_request_upload"

// markSent stands in for CompleteSend, which always follows a successful
// RequestSend: sent_at becomes the moment the send was known to start.
func (w *linkWorld) markSent(up *models.Upload) {
	w.t.Helper()
	if _, err := w.db.Exec(`UPDATE book_upload SET sent_at = clock_timestamp() WHERE id = ?`, up.ID); err != nil {
		w.t.Fatal(err)
	}
}

// linkBeforeSent fails unless the upload has a link created before its
// sent_at, or no link at all with refused set.
func (w *linkWorld) linkBeforeSent(up *models.Upload, linkErr error) {
	w.t.Helper()
	l := w.linkOf(up)
	switch {
	case linkErr == nil && l != nil:
		sent := w.up.get(up.ID).SentAt
		if sent == nil || !l.CreatedAt.Before(*sent) {
			w.t.Errorf("upload %d: link created %v, not before sent_at %v", up.ID, l.CreatedAt, sent)
		}
	case errors.Is(linkErr, ErrUploadSent) && l == nil:
	default:
		w.t.Errorf("upload %d: link %v with row %+v; want a link before the send or a refusal", up.ID, linkErr, l)
	}
}

// Review 09.12 (A2): a link and the send race; the link either commits
// before the send starts or finds the upload sent. One round is forced into
// the window between the link's read of the upload and its insert; fifty run
// free. Then links race an approval of a pending upload and always lose.
func TestLinkRacesSendAndVerdict(t *testing.T) {
	w := newLinkWorld(t)
	mod := w.moderator("race-link-mod")
	req := w.file(w.user("race-link-filer"), "Гонка ссылки и отправки", "", "ru")
	// A fresh uploader per round: the daily upload quota is per account.
	round := 0
	uploader := func() int64 {
		round++
		return w.user(fmt.Sprintf("race-link-owner-%d", round))
	}
	// The pending uploads the verdict round needs, sent before the rounds
	// below leave uploads in sending, which the send stage's claim would take.
	type sentUpload struct {
		owner int64
		up    *models.Upload
	}
	pendings := make([]sentUpload, 10)
	for i := range pendings {
		owner := uploader()
		pendings[i] = sentUpload{owner, w.up.pending(owner)}
	}
	meta := &models.UploadMetadata{Title: "Гонка"}

	t.Run("forced", func(t *testing.T) {
		owner := uploader()
		up := w.up.draft(owner)
		p := newPauseBefore(linkInsertMarker)
		unpark := sync.OnceFunc(func() { close(p.release) })
		defer unpark()
		linked := make(chan error, 1)
		go func() { linked <- LinkUpload(w.ctx, w.hooked(p), req.PublicID, owner, up.PublicID) }()
		w.awaitParked(p)

		sent := make(chan error, 1)
		go func() {
			err := RequestSend(w.ctx, w.db, up.ID, owner, meta, true)
			if err == nil {
				w.markSent(up)
			}
			sent <- err
		}()
		// The send either waits on the link's lock or, if nothing stops it,
		// gets through first; the link goes on in both cases.
		w.awaitSendOrLockWait(sent)
		unpark()
		linkErr := <-linked
		if err := <-sent; err != nil {
			t.Fatalf("the send: %v", err)
		}
		w.linkBeforeSent(up, linkErr)
	})

	t.Run("free", func(t *testing.T) {
		for range 50 {
			owner := uploader()
			up := w.up.draft(owner)
			start := make(chan struct{})
			var wg sync.WaitGroup
			var linkErr, sendErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				linkErr = w.link(req, owner, up)
			}()
			go func() {
				defer wg.Done()
				<-start
				if sendErr = RequestSend(w.ctx, w.db, up.ID, owner, meta, true); sendErr == nil {
					w.markSent(up)
				}
			}()
			close(start)
			wg.Wait()
			if sendErr != nil {
				t.Fatalf("the send: %v", sendErr)
			}
			w.linkBeforeSent(up, linkErr)
		}
	})

	t.Run("verdict", func(t *testing.T) {
		for _, p := range pendings {
			owner, up := p.owner, p.up
			start := make(chan struct{})
			var wg sync.WaitGroup
			var linkErr, decideErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				linkErr = w.link(req, owner, up)
			}()
			go func() {
				defer wg.Done()
				<-start
				decideErr = Decide(w.ctx, w.db, up.ID, mod, Verdict{Approve: true})
			}()
			close(start)
			wg.Wait()
			if decideErr != nil {
				t.Fatalf("the approval: %v", decideErr)
			}
			if !errors.Is(linkErr, ErrUploadSent) || w.linkOf(up) != nil {
				t.Errorf("a link racing the approval: %v, row %+v; want upload sent and no row", linkErr, w.linkOf(up))
			}
		}
	})
}

// awaitSendOrLockWait returns once the send has finished or a backend of the
// test database waits for a lock.
func (w *linkWorld) awaitSendOrLockWait(sent chan error) {
	w.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-sent:
			sent <- err
			return
		default:
		}
		if w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock'`) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.t.Fatal("the send neither finished nor waited")
}

// Approving a linked upload closes the request (Q5): appeared, source
// upload, the approving moderator signs, and every voter is mailed.
func TestApprovedLinkCloses(t *testing.T) {
	w := newLinkWorld(t)
	filer, voter, owner := w.user("closes-filer"), w.user("closes-voter"), w.user("closes-owner")
	mod := w.moderator("closes-mod")
	req := w.file(filer, "Одобренная загрузка", "", "ru")
	w.vote(req, voter)
	up := w.up.draft(owner)
	w.mustLink(req, owner, up)
	up = w.send(up, owner, &models.UploadMetadata{Title: req.Title})
	book := w.book(req.Title, time.Now(), true)
	w.finish(up, mod, models.UploadApproved, book)

	if n := w.resolve(); n != 1 {
		t.Fatalf("%d links resolved, want 1", n)
	}
	got := w.reload(req)
	if got.Status != models.RequestAppeared || got.Source == nil || *got.Source != models.SourceUpload ||
		got.BookID == nil || *got.BookID != book {
		t.Fatalf("request %s, source %v, book %v; want appeared from the upload's book %d",
			got.Status, got.Source, got.BookID, book)
	}
	if got.DecidedBy == nil || *got.DecidedBy != mod {
		t.Errorf("decided by %v, want the approving moderator %d", got.DecidedBy, mod)
	}
	if n := w.count(`SELECT count(*) FROM book_request_event WHERE request_id = ? AND action = 'appeared'
		AND actor_id = ?`, req.ID, mod); n != 1 {
		t.Errorf("%d appeared events signed by the moderator, want 1", n)
	}
	if mails := w.mails(req, models.RequestMailAppeared); len(mails) != 2 {
		t.Errorf("appeared mails to %v, want the filer and the voter", mails)
	}
	if o := w.outcome(up); o != linkClosed {
		t.Errorf("outcome %q, want %q", o, linkClosed)
	}
	if n := w.resolve(); n != 0 {
		t.Errorf("a second resolution resolved %d", n)
	}
}

// Review 09.12: only a link that existed when the upload became reviewable
// was in front of the moderator. A younger one, which the freeze makes
// impossible and is written here by hand, only proposes the book.
func TestYoungLinkProposesOnly(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("young-owner"), w.moderator("young-mod")
	req := w.file(w.user("young-filer"), "Молодая ссылка", "", "ru")
	up := w.up.pending(owner)
	if _, err := w.db.Exec(`INSERT INTO book_request_upload (upload_id, request_id, user_id, created_at)
		SELECT id, ?, uploader_id, sent_at + interval '1 second' FROM book_upload WHERE id = ?`,
		req.ID, up.ID); err != nil {
		t.Fatal(err)
	}
	book := w.book(req.Title, time.Now(), true)
	w.finish(up, mod, models.UploadApproved, book)

	if n := w.resolve(); n != 1 {
		t.Fatalf("%d links resolved, want 1", n)
	}
	if got := w.reload(req); got.Status != models.RequestWaiting {
		t.Errorf("status %s, want the request still waiting", got.Status)
	}
	if books := w.pendingProposals(req, models.VerdictUploadDuplicate); len(books) != 1 || books[0] != book {
		t.Errorf("pending upload proposals %v, want book %d", books, book)
	}
	if o := w.outcome(up); o != linkProposed {
		t.Errorf("outcome %q, want %q", o, linkProposed)
	}
}

// A linked upload that turned out a duplicate of a catalog book proposes
// that book; the request stays open.
func TestDuplicateLinkProposes(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("dup-owner"), w.moderator("dup-mod")
	req := w.file(w.user("dup-filer"), "Дубль загрузки", "", "ru")
	up := w.up.draft(owner)
	w.mustLink(req, owner, up)
	up = w.send(up, owner, &models.UploadMetadata{Title: req.Title})
	book := w.book(req.Title, time.Now(), true)
	w.finish(up, mod, models.UploadDuplicate, book)

	if n := w.resolve(); n != 1 {
		t.Fatalf("%d links resolved, want 1", n)
	}
	if got := w.reload(req); got.Status != models.RequestWaiting {
		t.Errorf("status %s, want waiting", got.Status)
	}
	if books := w.pendingProposals(req, models.VerdictUploadDuplicate); len(books) != 1 || books[0] != book {
		t.Errorf("pending upload proposals %v, want book %d", books, book)
	}
	if mails := w.mails(req, models.RequestMailAppeared); len(mails) != 0 {
		t.Errorf("appeared mails %v, want none", mails)
	}
	if o := w.outcome(up); o != linkProposed {
		t.Errorf("outcome %q, want %q", o, linkProposed)
	}
}

// Rejected, withdrawn and failed uploads only resolve their links.
func TestRejectedLinkResolvesOnly(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("ends-owner"), w.moderator("ends-mod")
	req := w.file(w.user("ends-filer"), "Заявка без исхода", "", "ru")

	rejected := w.up.draft(owner)
	w.mustLink(req, owner, rejected)
	rejected = w.send(rejected, owner, &models.UploadMetadata{Title: req.Title})
	if err := Decide(w.ctx, w.db, rejected.ID, mod, Verdict{Reason: "не та книга"}); err != nil {
		t.Fatal(err)
	}
	withdrawn := w.up.draft(owner)
	w.mustLink(req, owner, withdrawn)
	if err := Withdraw(w.ctx, w.db, withdrawn.ID, owner); err != nil {
		t.Fatal(err)
	}
	failed := w.up.receive(owner)
	w.mustLink(req, owner, failed)
	hold := w.up.claimOne(models.UploadStageProcess, failed.ID)
	if err := CompleteProcessing(w.ctx, w.db, hold, &ProcessOutcome{Status: models.UploadFailed,
		ErrorClass: models.UploadErrorNoText}); err != nil {
		t.Fatal(err)
	}

	if n := w.resolve(); n != 3 {
		t.Fatalf("%d links resolved, want 3", n)
	}
	for up, want := range map[*models.Upload]string{rejected: "rejected", withdrawn: "withdrawn", failed: "failed"} {
		if o := w.outcome(up); o != want {
			t.Errorf("upload %d: outcome %q, want %q", up.ID, o, want)
		}
	}
	if got := w.reload(req); got.Status != models.RequestWaiting {
		t.Errorf("status %s, want waiting", got.Status)
	}
	if n := w.count(`SELECT count(*) FROM book_request_match WHERE request_id = ?`, req.ID); n != 0 {
		t.Errorf("%d proposals, want none", n)
	}
}

// An approved link whose request closed in the meantime changes nothing
// but is resolved.
func TestApprovedLinkOnClosedRequest(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("late-owner"), w.moderator("late-mod")
	req := w.file(w.user("late-filer"), "Закрытая до одобрения", "", "ru")
	up := w.up.draft(owner)
	w.mustLink(req, owner, up)
	up = w.send(up, owner, &models.UploadMetadata{Title: req.Title})
	if err := NotPossible(w.ctx, w.db, req.PublicID, mod, models.ReasonNoEbook, ""); err != nil {
		t.Fatal(err)
	}
	w.finish(up, mod, models.UploadApproved, w.book(req.Title, time.Now(), true))

	if n := w.resolve(); n != 1 {
		t.Fatalf("%d links resolved, want 1", n)
	}
	if got := w.reload(req); got.Status != models.RequestNotPossible || got.BookID != nil {
		t.Errorf("status %s, book %v; want not_possible unchanged", got.Status, got.BookID)
	}
	if mails := w.mails(req, models.RequestMailAppeared); len(mails) != 0 {
		t.Errorf("appeared mails %v, want none", mails)
	}
	if o := w.outcome(up); o != linkRequestClosed {
		t.Errorf("outcome %q, want %q", o, linkRequestClosed)
	}
}

// The upload detail shows the request the uploader linked and, apart from
// it, the open requests the rule pairs with the upload's final metadata.
func TestRequestsForUploadSimilar(t *testing.T) {
	w := newLinkWorld(t)
	owner, mod := w.user("similar-owner"), w.moderator("similar-mod")
	title := "Оккульттрегер"
	// Filed first: an open request of the same author would take it as a vote.
	closed := w.file(w.user("similar-closed"), title, "Сальников", "ru")
	if err := NotPossible(w.ctx, w.db, closed.PublicID, mod, models.ReasonNoEbook, ""); err != nil {
		t.Fatal(err)
	}
	sameAuthor := w.file(w.user("similar-same"), title, "Алексей Сальников", "ru")
	// Title only: the catalog has no book of the title; with the upload
	// counted as one, its author set is the single one.
	authorless := w.file(w.user("similar-authorless"), title, "", "ru")
	linked := w.file(w.user("similar-linked"), title, "Виктор Пелевин", "ru")
	otherLang := w.file(w.user("similar-lang"), title, "Сальников", "uk")
	w.file(w.user("similar-title"), "Совсем другая книга", "Сальников", "ru")

	meta := models.UploadMetadata{Title: title, Lang: "ru",
		Authors: []models.UploadPerson{{First: "Алексей", Last: "Сальников"}}}
	up := w.up.draft(owner)
	w.mustLink(linked, owner, up)
	up = w.send(up, owner, &meta)

	got, similar, err := RequestsForUpload(w.ctx, w.db, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != linked.ID {
		t.Fatalf("linked %+v, want request %d", got, linked.ID)
	}
	ids := map[int64]bool{}
	for _, r := range similar {
		ids[r.ID] = true
	}
	if len(ids) != 2 || !ids[sameAuthor.ID] || !ids[authorless.ID] {
		t.Errorf("similar %v, want the same author's %d and the authorless %d (not %d, %d, %d)",
			ids, sameAuthor.ID, authorless.ID, linked.ID, otherLang.ID, closed.ID)
	}

	// The linked request is not repeated among the similar ones.
	second := w.up.draft(owner)
	w.mustLink(sameAuthor, owner, second)
	second = w.send(second, owner, &meta)
	got, similar, err = RequestsForUpload(w.ctx, w.db, second.ID)
	if err != nil || got == nil || got.ID != sameAuthor.ID {
		t.Fatalf("linked %+v, %v; want request %d", got, err, sameAuthor.ID)
	}
	if len(similar) != 1 || similar[0].ID != authorless.ID {
		t.Errorf("similar %+v, want only the authorless %d", similar, authorless.ID)
	}

	// No link, and a title no request asks for: nothing.
	bare := w.up.draft(owner)
	if got, similar, err := RequestsForUpload(w.ctx, w.db, bare.ID); err != nil || got != nil || len(similar) != 0 {
		t.Errorf("an unlinked draft: %+v, %v, %v", got, similar, err)
	}
}
