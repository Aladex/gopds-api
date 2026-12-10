package database

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Review Focus 1: two moderators press at once. Every transition is one
// guarded statement, so of eight equal presses exactly one succeeds and
// writes the one decision event. Claim and LinkBook mixed: a link may follow
// a claim (free and catalog sources close from any open status), so there
// exactly one link wins and at most one claim before it.
func TestRequestTransitionsRace(t *testing.T) {
	w := newRequestWorld(t)
	mods := []int64{w.moderator("race-a"), w.moderator("race-b")}
	race := func(t *testing.T, claims, links int) (claimed, linked int, req *models.Request) {
		t.Helper()
		title := t.Name()
		req = w.file(w.user("race"), title, "Стругацкие", "ru")
		book := w.book(title, time.Now().Add(-time.Hour), true)
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, claims+links)
		for i := range claims + links {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if i < claims {
					errs[i] = Claim(w.ctx, w.db, req.PublicID, mods[i%2])
				} else {
					errs[i] = LinkBook(w.ctx, w.db, req.PublicID, mods[i%2], book, models.SourceCatalog)
				}
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			switch {
			case err == nil && i < claims:
				claimed++
			case err == nil:
				linked++
			case !errors.Is(err, ErrRequestConflict):
				t.Errorf("a losing transition: %v, want ErrRequestConflict", err)
			}
		}
		decisions := w.count(`SELECT count(*) FROM book_request_event WHERE request_id = ? AND action <> 'created'`,
			req.ID)
		if decisions != claimed+linked {
			t.Errorf("%d decision events for %d successes", decisions, claimed+linked)
		}
		return claimed, linked, req
	}
	t.Run("claims", func(t *testing.T) {
		if claimed, _, _ := race(t, 8, 0); claimed != 1 {
			t.Errorf("%d claims succeeded, want exactly 1", claimed)
		}
	})
	t.Run("links", func(t *testing.T) {
		if _, linked, _ := race(t, 0, 8); linked != 1 {
			t.Errorf("%d links succeeded, want exactly 1", linked)
		}
	})
	t.Run("mixed", func(t *testing.T) {
		claimed, linked, req := race(t, 4, 4)
		if linked != 1 || claimed > 1 {
			t.Errorf("%d claims and %d links succeeded, want one link and at most one claim", claimed, linked)
		}
		if got := w.reload(req); got.Status != models.RequestAppeared {
			t.Errorf("status %s, want appeared", got.Status)
		}
	})
}

// Review Focus 2: a voter withdraws while a moderator confirms. Every round
// ends appeared, with a mail for exactly the voters present at the commit,
// never for a voter whose vote is gone, and never abandoned.
func TestWithdrawRacesClose(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("withdraw-mod")
	for round := range 50 {
		filer, second, third := w.user("withdraw"), w.user("withdraw"), w.user("withdraw")
		req := w.file(filer, "Улитка на склоне", "Стругацкие", "ru")
		w.vote(req, second)
		w.vote(req, third)
		book := w.book("Улитка на склоне", time.Now().Add(-time.Hour), true)
		match := w.proposal(req, book)

		start := make(chan struct{})
		var wg sync.WaitGroup
		var unvoteErr, confirmErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			unvoteErr = Unvote(w.ctx, w.db, req.PublicID, third)
		}()
		go func() {
			defer wg.Done()
			<-start
			confirmErr = ConfirmMatch(w.ctx, w.db, match, mod)
		}()
		close(start)
		wg.Wait()
		if confirmErr != nil {
			t.Fatalf("round %d: confirm: %v", round, confirmErr)
		}
		if unvoteErr != nil && !errors.Is(unvoteErr, ErrRequestConflict) {
			t.Fatalf("round %d: unvote: %v", round, unvoteErr)
		}
		got := w.reload(req)
		if got.Status != models.RequestAppeared {
			t.Fatalf("round %d: %s, want appeared", round, got.Status)
		}
		mailed := w.mails(req, models.RequestMailAppeared)
		var voting []int64
		if _, err := w.db.Query(&voting, `SELECT user_id FROM book_request_vote WHERE request_id = ? ORDER BY user_id`,
			req.ID); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(mailed, voting) || got.VotersAtClose == nil || *got.VotersAtClose != len(mailed) {
			t.Fatalf("round %d: mailed %v, voting %v, voters at close %v", round, mailed, voting, got.VotersAtClose)
		}
		// The unvote won only if it committed first, and then its voter got no mail.
		if unvoteErr == nil && slices.Contains(mailed, third) {
			t.Fatalf("round %d: a withdrawn voter was mailed", round)
		}
	}
}

func TestMarkBoughtRechecks(t *testing.T) {
	w := newRequestWorld(t)
	req := w.file(w.user("bought"), "Трудно быть богом", "Стругацкие", "ru")
	mod := w.moderator("bought-mod")
	if err := Claim(w.ctx, w.db, req.PublicID, mod); err != nil {
		t.Fatal(err)
	}
	present := w.book("Трудно быть богом", time.Now().Add(-time.Hour), true)
	rejected := w.book("Трудно быть богом", time.Now().Add(-time.Hour), true)
	if err := RejectMatch(w.ctx, w.db, w.proposal(req, rejected), mod); err != nil {
		t.Fatal(err)
	}
	recheck := func(hits ...int64) func() ([]CatalogHit, error) {
		return func() ([]CatalogHit, error) {
			out := make([]CatalogHit, 0, len(hits))
			for _, id := range hits {
				out = append(out, CatalogHit{BookID: id, Title: "Трудно быть богом"})
			}
			return out, nil
		}
	}

	hits, err := MarkBought(w.ctx, w.db, req.PublicID, mod, false, recheck(present, rejected))
	if !errors.Is(err, ErrLooksPresent) || len(hits) != 1 || hits[0].BookID != present {
		t.Fatalf("a recheck hit: %v, %v; want ErrLooksPresent with the one not rejected", hits, err)
	}
	if got := w.reload(req); got.Status != models.RequestClaimed {
		t.Fatalf("status %s after a refused mark, want claimed", got.Status)
	}
	// A rejected pair alone does not stop it.
	if _, err := MarkBought(w.ctx, w.db, req.PublicID, mod, false, recheck(rejected)); err != nil {
		t.Fatalf("only a rejected pair found: %v", err)
	}
	if got := w.reload(req); got.Status != models.RequestBought || got.BoughtAt == nil {
		t.Fatalf("status %s, want bought", got.Status)
	}

	forced := w.file(w.user("bought"), "Обитаемый остров", "Стругацкие", "ru")
	if err := Claim(w.ctx, w.db, forced.PublicID, mod); err != nil {
		t.Fatal(err)
	}
	if _, err := MarkBought(w.ctx, w.db, forced.PublicID, mod, true, recheck(present)); err != nil {
		t.Fatalf("a forced mark: %v", err)
	}
	if got := w.reload(forced); got.Status != models.RequestBought {
		t.Fatalf("forced: %s", got.Status)
	}
	if w.events(forced, "bought") != 1 {
		t.Error("no bought event")
	}
}

func TestOnlyClaimerMarksBought(t *testing.T) {
	w := newRequestWorld(t)
	req := w.file(w.user("claimer"), "Жук в муравейнике", "Стругацкие", "ru")
	claimer, other := w.moderator("claimer-mod"), w.moderator("claimer-other")
	none := func() ([]CatalogHit, error) { return nil, nil }
	if _, err := MarkBought(w.ctx, w.db, req.PublicID, claimer, false, none); !errors.Is(err, ErrRequestConflict) {
		t.Fatalf("marking an unclaimed request: %v", err)
	}
	if err := Claim(w.ctx, w.db, req.PublicID, claimer); err != nil {
		t.Fatal(err)
	}
	if _, err := MarkBought(w.ctx, w.db, req.PublicID, other, true, none); !errors.Is(err, ErrNotClaimer) {
		t.Fatalf("another moderator marks: %v, want ErrNotClaimer", err)
	}
	// Release is any moderator's, and signed.
	if err := Release(w.ctx, w.db, req.PublicID, other); err != nil {
		t.Fatal(err)
	}
	got := w.reload(req)
	if got.Status != models.RequestWaiting || got.ClaimedBy != nil || got.ClaimedAt != nil {
		t.Fatalf("after release: %s, claimed by %v", got.Status, got.ClaimedBy)
	}
	var actor int64
	if _, err := w.db.QueryOne(pg.Scan(&actor), `SELECT actor_id FROM book_request_event
		WHERE request_id = ? AND action = 'released'`, req.ID); err != nil || actor != other {
		t.Errorf("release signed by %d (%v), want %d", actor, err, other)
	}
}

func TestLinkBookNeedsVisibleBookAndSource(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("link-mod")
	filer := w.user("link")
	req := w.file(filer, "Отель «У погибшего альпиниста»", "Стругацкие", "ru")
	hidden := w.book("Отель", time.Now(), false)
	if err := LinkBook(w.ctx, w.db, req.PublicID, mod, hidden, models.SourceCatalog); !errors.Is(err, ErrBookNotVisible) {
		t.Fatalf("a hidden book: %v, want ErrBookNotVisible", err)
	}
	if err := LinkBook(w.ctx, w.db, req.PublicID, mod, 999_999_999, models.SourceCatalog); !errors.Is(err,
		ErrBookNotVisible) {
		t.Fatalf("a missing book: %v, want ErrBookNotVisible", err)
	}
	visible := w.book("Отель", time.Now(), true)
	if err := LinkBook(w.ctx, w.db, req.PublicID, mod, visible, models.SourceBought); !errors.Is(err,
		ErrRequestConflict) {
		t.Fatalf("source bought from waiting: %v, want ErrRequestConflict", err)
	}
	for _, s := range []models.RequestSource{models.SourceUpload, models.SourceArchive, "gift"} {
		if err := LinkBook(w.ctx, w.db, req.PublicID, mod, visible, s); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("source %q by hand: %v, want ErrInvalidRequest", s, err)
		}
	}
	if err := LinkBook(w.ctx, w.db, req.PublicID, mod, visible, models.SourceFree); err != nil {
		t.Fatal(err)
	}
	got := w.reload(req)
	if got.Status != models.RequestAppeared || got.BookID == nil || *got.BookID != visible ||
		got.Source == nil || *got.Source != models.SourceFree {
		t.Fatalf("after link: %+v", got)
	}
	if mailed := w.mails(req, models.RequestMailAppeared); !slices.Equal(mailed, []int64{filer}) {
		t.Errorf("mailed %v, want the one voter", mailed)
	}
}

// Closing as appeared supersedes the pending proposals, resolves the
// complaints, signs the decision and mails each current voter once.
func TestClosingSupersedesResolvesAndMails(t *testing.T) {
	w := newRequestWorld(t)
	filer, reader := w.user("close"), w.user("close-reader")
	mod := w.moderator("close-mod")
	req := w.file(filer, "Хищные вещи века", "Стругацкие", "ru")
	w.vote(req, reader)
	if err := Complain(w.ctx, w.db, req.PublicID, reader, "дубль"); err != nil {
		t.Fatal(err)
	}
	other := w.proposal(req, w.book("Хищные вещи века", time.Now(), true))
	match := w.proposal(req, w.book("Хищные вещи века", time.Now(), true))
	if err := ConfirmMatch(w.ctx, w.db, match, mod); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmMatch(w.ctx, w.db, other, mod); !errors.Is(err, ErrRequestConflict) {
		t.Fatalf("confirming a second proposal: %v", err)
	}
	got := w.reload(req)
	if got.Status != models.RequestAppeared || got.DecidedBy == nil || *got.DecidedBy != mod ||
		got.DecidedByName == nil || got.OpenComplaints != 0 || got.VotersAtClose == nil || *got.VotersAtClose != 2 {
		t.Fatalf("after confirm: %+v", got)
	}
	if n := w.count(`SELECT count(*) FROM book_request_match WHERE id = ? AND state = 'superseded'`, other); n != 1 {
		t.Error("the other proposal is not superseded")
	}
	if n := w.count(`SELECT count(*) FROM book_request_complaint WHERE request_id = ? AND resolved_at IS NULL`,
		req.ID); n != 0 {
		t.Error("a complaint stayed open")
	}
	if mailed := w.mails(req, models.RequestMailAppeared); !slices.Equal(mailed, sorted(filer, reader)) {
		t.Errorf("mailed %v, want both voters", mailed)
	} // A closed request gets no new proposals.
	late := w.book("Хищные вещи века", time.Now(), true)
	if inserted, err := InsertMatchProposal(w.ctx, w.db, req.ID, late, models.VerdictName); err != nil || inserted {
		t.Errorf("proposing for a closed request: inserted %v, %v", inserted, err)
	}
}

func TestNotPossibleMailsEveryVoter(t *testing.T) {
	w := newRequestWorld(t)
	filer, reader := w.user("np"), w.user("np-reader")
	req := w.file(filer, "Гадкие лебеди", "Стругацкие", "ru")
	w.vote(req, reader)
	mod := w.moderator("np-mod")
	if err := NotPossible(w.ctx, w.db, req.PublicID, mod, models.ReasonBanned, ""); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("a removed class for not_possible: %v", err)
	}
	if err := NotPossible(w.ctx, w.db, req.PublicID, mod, models.ReasonRegion, "не продают в регионе"); err != nil {
		t.Fatal(err)
	}
	if mailed := w.mails(req, models.RequestMailNotPossible); !slices.Equal(mailed, sorted(filer, reader)) {
		t.Errorf("mailed %v, want both voters", mailed)
	}
}

// Removal tells only the filer, and only while they still vote.
func TestRemovedMailsFilerOnly(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("rm-mod")
	filer, reader := w.user("rm"), w.user("rm-reader")
	req := w.file(filer, "Реклама казино", "", "ru")
	w.vote(req, reader)
	if err := Remove(w.ctx, w.db, req.PublicID, mod, models.ReasonRudeOrAd, ""); err != nil {
		t.Fatal(err)
	}
	if mailed := w.mails(req, models.RequestMailRemoved); !slices.Equal(mailed, []int64{filer}) {
		t.Errorf("mailed %v, want the filer alone", mailed)
	}

	gone := w.file(filer, "Ещё реклама", "", "ru")
	w.vote(gone, reader)
	if err := Unvote(w.ctx, w.db, gone.PublicID, filer); err != nil {
		t.Fatal(err)
	}
	if err := Remove(w.ctx, w.db, gone.PublicID, mod, models.ReasonNotABook, "не книга"); err != nil {
		t.Fatal(err)
	}
	if mailed := w.mails(gone, models.RequestMailRemoved); len(mailed) != 0 {
		t.Errorf("mailed %v after the filer left, want none", mailed)
	}
}

// A merge moves the voters, a reader on both sides counted once; the source
// is closed as merged without mail.
func TestMergeMovesVoters(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("merge-mod")
	a, b, both := w.user("merge"), w.user("merge"), w.user("merge")
	source := w.file(a, "Сказка о Тройке", "Стругацкие", "ru")
	w.vote(source, both)
	target := w.file(b, "Сказка о тройке", "Стругацкие", "uk")
	w.vote(target, both)
	if err := Merge(w.ctx, w.db, source.PublicID, mod, source.PublicID); !errors.Is(err, ErrRequestConflict) {
		t.Fatalf("a merge into itself: %v", err)
	}
	if err := Merge(w.ctx, w.db, source.PublicID, mod, target.PublicID); err != nil {
		t.Fatal(err)
	}
	src, dst := w.reload(source), w.reload(target)
	if src.Status != models.RequestMerged || src.MergedInto == nil || *src.MergedInto != target.ID || src.Voters != 0 {
		t.Fatalf("source after merge: %+v", src)
	}
	if dst.Voters != 3 {
		t.Errorf("target voters %d, want 3 (a, b, both once)", dst.Voters)
	}
	if n := w.count(`SELECT count(*) FROM book_request_mail WHERE request_id IN (?, ?)`, source.ID, target.ID); n != 0 {
		t.Errorf("%d mails after a merge, want none", n)
	}
	if err := Merge(w.ctx, w.db, target.PublicID, mod, source.PublicID); !errors.Is(err, ErrRequestConflict) {
		t.Errorf("a merge into a merged request: %v", err)
	}
}

// A «Нет» is remembered: the pair is never proposed again.
func TestRejectedPairRemembered(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("reject-mod")
	req := w.file(w.user("reject"), "Миллиард лет до конца света", "Стругацкие", "ru")
	book := w.book("Миллиард лет до конца света", time.Now(), true)
	if err := RejectMatch(w.ctx, w.db, w.proposal(req, book), mod); err != nil {
		t.Fatal(err)
	}
	if inserted, err := InsertMatchProposal(w.ctx, w.db, req.ID, book, models.VerdictEntity); err != nil || inserted {
		t.Fatalf("proposing a rejected pair: inserted %v, %v", inserted, err)
	}
	var state string
	if _, err := w.db.QueryOne(pg.Scan(&state), `SELECT state FROM book_request_match WHERE request_id = ? AND book_id = ?`,
		req.ID, book); err != nil || state != string(models.MatchRejected) {
		t.Fatalf("state %q (%v), want rejected", state, err)
	}
	if w.events(req, "match_rejected") != 1 || w.events(req, "match_proposed") != 1 {
		t.Error("want one proposed and one rejected event")
	}
	if got := w.reload(req); got.Status != models.RequestWaiting {
		t.Errorf("a rejection changed the request: %s", got.Status)
	}
}

func TestSourceOfMatch(t *testing.T) {
	filed := time.Now().Add(-24 * time.Hour)
	waiting := models.Request{Status: models.RequestWaiting, CreatedAt: filed}
	bought := models.Request{Status: models.RequestBought, CreatedAt: filed}
	for _, c := range []struct {
		name       string
		req        models.Request
		registered time.Time
		path       string
		want       models.RequestSource
	}{
		{"bought by a moderator", bought, filed.Add(time.Hour), "upload-17.zip", models.SourceBought},
		{"an approved upload", waiting, filed.Add(time.Hour), "upload-17.zip", models.SourceUpload},
		{"already in the catalog", waiting, filed.Add(-time.Hour), "lib-1.zip", models.SourceCatalog},
		{"a new archive", waiting, filed.Add(time.Hour), "lib-2.zip", models.SourceArchive},
	} {
		if got := SourceOfMatch(models.RequestMatch{}, c.req, c.registered, c.path); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// Q9: the moderation queue shows first what needs a moderator: a pending
// proposal or an open complaint; then by voters.
func TestModerationQueueOrder(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("queue-mod")
	quiet := w.file(w.user("queue"), "Тихая", "", "ru")
	w.vote(quiet, w.user("queue"))
	w.vote(quiet, w.user("queue"))
	proposed := w.file(w.user("queue"), "С предложением", "", "ru")
	w.proposal(proposed, w.book("С предложением", time.Now(), true))
	complained := w.file(w.user("queue"), "С жалобой", "", "ru")
	if err := Complain(w.ctx, w.db, complained.PublicID, w.user("queue"), "спам"); err != nil {
		t.Fatal(err)
	}
	lone := w.file(w.user("queue"), "Одинокая", "", "ru")
	closed := w.file(w.user("queue"), "Закрытая", "", "ru")
	if err := NotPossible(w.ctx, w.db, closed.PublicID, mod, models.ReasonNoEbook, ""); err != nil {
		t.Fatal(err)
	}

	open, err := ListModerationRequests(w.ctx, w.db, true, Page{})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]int64, 0, len(open))
	for _, r := range open {
		got = append(got, r.ID)
	}
	want := []int64{proposed.ID, complained.ID, quiet.ID, lone.ID}
	if !slices.Equal(got, want) {
		t.Errorf("open queue %v, want %v", got, want)
	}
	if n, qerr := ModerationQueueSize(w.ctx, w.db); qerr != nil || n != 2 {
		t.Errorf("queue size %d (%v), want 2", n, qerr)
	}
	done, err := ListModerationRequests(w.ctx, w.db, false, Page{})
	if err != nil || len(done) != 1 || done[0].ID != closed.ID {
		t.Errorf("closed list: %v %v", done, err)
	}

	detail, err := GetRequestForModeration(w.ctx, w.db, proposed.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Votes) != 1 || detail.Votes[0].Username == "" || len(detail.Matches) != 1 ||
		len(detail.Events) < 2 {
		t.Errorf("moderation detail: %d votes, %d matches, %d events", len(detail.Votes), len(detail.Matches),
			len(detail.Events))
	}
}

func TestMailPerUserDayLimit(t *testing.T) {
	w := newRequestWorld(t)
	reader := w.user("mail")
	var reqs []*models.Request
	for i := range 6 {
		req := w.file(w.user("mail-filer"), "Письмо "+string(rune('А'+i)), "", "ru")
		w.vote(req, reader)
		reqs = append(reqs, req)
	}
	for _, req := range reqs {
		if _, err := w.db.Exec(`INSERT INTO book_request_mail (request_id, user_id, kind) VALUES (?, ?, 'appeared')`,
			req.ID, reader); err != nil {
			t.Fatal(err)
		}
	}
	owner := "8d2f7a4e-6c0b-4b9e-9a51-3f7c2d1e0a11"
	opts := LeaseClaimOptions{Limit: 50, Lease: time.Minute, MaxAttempts: 5}
	claimed, err := ClaimRequestMail(w.ctx, w.db, owner, opts, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 5 {
		t.Fatalf("claimed %d, want 5 of 6", len(claimed))
	}
	if n := w.count(`SELECT count(*) FROM book_request_mail WHERE user_id = ? AND lease_owner IS NULL
		AND next_attempt_at > now() + interval '1 hour'`, reader); n != 1 {
		t.Fatalf("%d rows pushed into the future, want the 6th", n)
	}
	for _, m := range claimed {
		if err = MarkRequestMailSent(w.ctx, w.db, m.ID, owner); err != nil {
			t.Fatal(err)
		}
	}
	// The window is full: nothing more for this reader today, even when due.
	if _, err = w.db.Exec(`UPDATE book_request_mail SET next_attempt_at = now() WHERE sent_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	again, err := ClaimRequestMail(w.ctx, w.db, owner, opts, 5)
	if err != nil || len(again) != 0 {
		t.Fatalf("a claim with the day full: %d rows, %v", len(again), err)
	}
	// Another reader is not held back.
	other := w.user("mail-other")
	w.vote(reqs[0], other)
	if _, err = w.db.Exec(`INSERT INTO book_request_mail (request_id, user_id, kind) VALUES (?, ?, 'appeared')`,
		reqs[0].ID, other); err != nil {
		t.Fatal(err)
	}
	third, err := ClaimRequestMail(w.ctx, w.db, owner, opts, 5)
	if err != nil || len(third) != 1 || third[0].UserID != other {
		t.Fatalf("another reader's mail: %v, %v", third, err)
	}
	if exhausted, err := FailRequestMail(w.ctx, w.db, third[0].ID, owner, LeaseFailure{
		ErrorClass: "smtp", RetryAfter: time.Minute, MaxAttempts: 5}); err != nil || exhausted {
		t.Fatalf("a failed send: exhausted %v, %v", exhausted, err)
	}
}

// A renewal extends only the owner's own unsent rows, and a row another
// mailer claimed after the lease ran out stays theirs.
func TestRenewRequestMailLeases(t *testing.T) {
	w := newRequestWorld(t)
	reader := w.user("renew")
	var ids []int64
	for i := range 3 {
		req := w.file(w.user("renew-filer"), "Продление "+string(rune('А'+i)), "", "ru")
		w.vote(req, reader)
		var id int64
		if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO book_request_mail (request_id, user_id, kind)
			VALUES (?, ?, 'appeared') RETURNING id`, req.ID, reader); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	mine, theirs := "8d2f7a4e-6c0b-4b9e-9a51-3f7c2d1e0a12", "8d2f7a4e-6c0b-4b9e-9a51-3f7c2d1e0a13"
	opts := LeaseClaimOptions{Limit: 50, Lease: time.Minute, MaxAttempts: 5}
	if claimed, err := ClaimRequestMail(w.ctx, w.db, mine, opts, 5); err != nil || len(claimed) != 3 {
		t.Fatalf("claim: %d rows, %v", len(claimed), err)
	}
	// Row 0 was sent; row 1's lease ran out and another mailer claimed it.
	if err := MarkRequestMailSent(w.ctx, w.db, ids[0], mine); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE book_request_mail SET lease_expires_at = now() - interval '1 second'
		WHERE id = ?`, ids[1]); err != nil {
		t.Fatal(err)
	}
	if claimed, err := ClaimRequestMail(w.ctx, w.db, theirs, opts, 5); err != nil || len(claimed) != 1 {
		t.Fatalf("the other claim: %d rows, %v", len(claimed), err)
	}

	held, err := RenewRequestMailLeases(w.ctx, w.db, mine, ids, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || !held[ids[2]] {
		t.Fatalf("held %v, want only %d", held, ids[2])
	}
	if n := w.count(`SELECT count(*) FROM book_request_mail WHERE id = ? AND lease_owner = ?::uuid
		AND lease_expires_at > now() + interval '50 minutes'`, ids[2], mine); n != 1 {
		t.Error("the held row's lease was not extended")
	}
	if n := w.count(`SELECT count(*) FROM book_request_mail WHERE id = ? AND lease_owner = ?::uuid
		AND lease_expires_at < now() + interval '2 minutes'`, ids[1], theirs); n != 1 {
		t.Error("the other mailer's row was touched")
	}
	if _, err := RenewRequestMailLeases(w.ctx, w.db, mine, ids, 0); !errors.Is(err, ErrInvalidLeaseOptions) {
		t.Errorf("a zero lease: %v", err)
	}
}

func sorted(ids ...int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}
