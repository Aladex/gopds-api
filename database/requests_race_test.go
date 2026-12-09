package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Races the phase 2 review found (plans/reports/mom-buy-phase2-review.md).
// Each one is made deterministic: a query hook parks one transaction at a
// chosen statement while the other is driven up to a database lock boundary,
// which pg_stat_activity confirms before the parked one goes on. The hooks
// change only scheduling.

// pauseBefore parks the first query whose text contains marker until
// release is closed; reached is closed when it parks.
type pauseBefore struct {
	marker           string
	reached, release chan struct{}
	once             sync.Once
}

func newPauseBefore(marker string) *pauseBefore {
	return &pauseBefore{marker: marker, reached: make(chan struct{}), release: make(chan struct{})}
}

func (p *pauseBefore) BeforeQuery(ctx context.Context, e *pg.QueryEvent) (context.Context, error) {
	q, err := e.FormattedQuery()
	if err == nil && strings.Contains(string(q), p.marker) {
		p.once.Do(func() {
			close(p.reached)
			select {
			case <-p.release:
			case <-ctx.Done():
			}
		})
	}
	return ctx, nil
}

func (*pauseBefore) AfterQuery(context.Context, *pg.QueryEvent) error { return nil }

// hooked is a handle on the world's database whose queries pass p.
func (w *requestWorld) hooked(p *pauseBefore) *pg.DB {
	h := w.db.WithParam("paused", true)
	h.AddQueryHook(p)
	return h
}

// awaitParked waits until the hook has parked its transaction.
func (w *requestWorld) awaitParked(p *pauseBefore) {
	w.t.Helper()
	select {
	case <-p.reached:
	case <-time.After(5 * time.Second):
		w.t.Fatal("the parked transaction never reached its statement")
	}
}

// awaitLockWaits waits until at least n backends of the test database wait
// for a lock of the given kind (” for any).
func (w *requestWorld) awaitLockWaits(n int, event string) {
	w.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock' AND (? = '' OR wait_event = ?)`, event, event) >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.t.Fatalf("fewer than %d backends reached a lock wait", n)
}

// closeMarker is the guarded close of closeRequest.
const closeMarker = "UPDATE book_request\n\t\tSET status ="

// Review B1: a proposal that raced a close must not land on the closed
// request. The close holds the request; the proposal arrives and waits; the
// close commits; the proposal then finds the request final and inserts
// nothing, with no event.
func TestProposalCannotCommitAfterClose(t *testing.T) {
	w := newRequestWorld(t)
	req := w.file(w.user("race-proposal"), "Гонка предложения", "Анна Смирнова", "ru")
	mod := w.moderator("race-proposal-mod")
	first := w.book(req.Title, time.Now(), true)
	second := w.book(req.Title, time.Now(), true)
	match := w.proposal(req, first)

	p := newPauseBefore(closeMarker)
	unpark := sync.OnceFunc(func() { close(p.release) })
	defer unpark()
	closed := make(chan error, 1)
	go func() { closed <- ConfirmMatch(w.ctx, w.hooked(p), match, mod) }()
	w.awaitParked(p)

	type result struct {
		inserted bool
		err      error
	}
	proposed := make(chan result, 1)
	go func() {
		ok, err := InsertMatchProposal(w.ctx, w.db, req.ID, second, models.VerdictName)
		proposed <- result{ok, err}
	}()
	w.awaitLockWaits(1, "")
	unpark()

	if err := <-closed; err != nil {
		t.Fatalf("confirm: %v", err)
	}
	late := <-proposed
	if late.err != nil || late.inserted {
		t.Errorf("a proposal after the close: inserted %v, %v; want nothing inserted", late.inserted, late.err)
	}
	if n := w.count(`SELECT count(*) FROM book_request_match WHERE request_id = ? AND state = 'pending'`,
		req.ID); n != 0 {
		t.Errorf("%d pending proposals on a closed request", n)
	}
	if n := w.count(`SELECT count(*) FROM book_request_event WHERE request_id = ? AND action = 'match_proposed'
		AND (detail->>'book_id')::bigint = ?`, req.ID, second); n != 0 {
		t.Errorf("%d match_proposed events for the late book", n)
	}
	if got := w.reload(req); got.Status != models.RequestAppeared {
		t.Errorf("status %s, want appeared", got.Status)
	}
}

// Review B2: the claimer is checked again where the request turns bought. A
// marks bought; while A's recheck runs, B releases and claims the request; A's
// purchase then must not land on B's claim.
func TestBoughtRechecksTheCurrentClaimer(t *testing.T) {
	w := newRequestWorld(t)
	req := w.file(w.user("race-buyer"), "Гонка покупателя", "Анна Смирнова", "ru")
	a, b := w.moderator("race-buyer-a"), w.moderator("race-buyer-b")
	if err := Claim(w.ctx, w.db, req.PublicID, a); err != nil {
		t.Fatal(err)
	}
	checking, resume := make(chan struct{}), make(chan struct{})
	unpark := sync.OnceFunc(func() { close(resume) })
	defer unpark()
	done := make(chan error, 1)
	go func() {
		_, err := MarkBought(w.ctx, w.db, req.PublicID, a, false, func() ([]CatalogHit, error) {
			close(checking)
			<-resume
			return nil, nil
		})
		done <- err
	}()
	<-checking
	if err := Release(w.ctx, w.db, req.PublicID, b); err != nil {
		t.Fatal(err)
	}
	if err := Claim(w.ctx, w.db, req.PublicID, b); err != nil {
		t.Fatal(err)
	}
	unpark()
	if err := <-done; !errors.Is(err, ErrRequestConflict) {
		t.Errorf("the old claimer's purchase: %v, want ErrRequestConflict", err)
	}
	got := w.reload(req)
	if got.Status != models.RequestClaimed || got.ClaimedBy == nil || *got.ClaimedBy != b {
		t.Errorf("after the race: status %s, claimed by %v; want claimed by %d", got.Status, got.ClaimedBy, b)
	}
}

// Review B3: two mailers with separate batches of one reader's due rows share
// the reader's five daily slots. A trigger parks every lease write on an
// advisory lock this test holds, so without the claim's own serialization
// both reservations would count the day empty.
func TestMailClaimsReserveTheDayTogether(t *testing.T) {
	w := newRequestWorld(t)
	reader := w.user("race-mail")
	for range 10 {
		req := w.file(w.user("race-mail-filer"), "Почтовый лимит "+uuid.NewString(), "", "ru")
		if _, err := w.db.Exec(`INSERT INTO book_request_mail (request_id, user_id, kind) VALUES (?, ?, 'appeared')`,
			req.ID, reader); err != nil {
			t.Fatal(err)
		}
	}
	const gate = 192000699
	if _, err := w.db.Exec(`CREATE FUNCTION test_park_lease() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.lease_owner IS NOT NULL THEN PERFORM pg_advisory_xact_lock(192000699, 0); END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER test_park_lease BEFORE UPDATE ON book_request_mail
			FOR EACH ROW EXECUTE FUNCTION test_park_lease()`); err != nil {
		t.Fatal(err)
	}
	holder := w.db.Conn()
	defer holder.Close()
	if _, err := holder.Exec(`SELECT pg_advisory_lock(?, 0)`, gate); err != nil {
		t.Fatal(err)
	}
	unpark := sync.OnceFunc(func() {
		if _, err := holder.Exec(`SELECT pg_advisory_unlock(?, 0)`, gate); err != nil {
			t.Error(err)
		}
	})
	defer unpark()

	type result struct {
		mails []models.RequestMail
		err   error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() {
			m, err := ClaimRequestMail(w.ctx, w.db, uuid.NewString(),
				LeaseClaimOptions{Limit: 5, Lease: time.Minute, MaxAttempts: 5}, 5)
			done <- result{m, err}
		}()
	}
	// Both claims wait on an advisory lock: one on the gate inside its lease
	// write, the other on the claim's serialization (or, without it, on the
	// gate too).
	w.awaitLockWaits(2, "advisory")
	unpark()
	a, b := <-done, <-done
	if a.err != nil || b.err != nil {
		t.Fatalf("claims: %v, %v", a.err, b.err)
	}
	if n := len(a.mails) + len(b.mails); n != 5 {
		t.Errorf("two concurrent claims leased %d + %d mails for one reader, want 5 together",
			len(a.mails), len(b.mails))
	}
}

// Review deviation 8: a confirm and a reject of one proposal take the
// request first, then the proposal, so they queue instead of deadlocking. The
// confirm parks holding the request; the reject arrives and waits; the
// confirm wins and the reject is a conflict. Then the reverse, and then
// free-running rounds: one outcome, never a deadlock error.
func TestConfirmAndRejectQueueOnTheRequest(t *testing.T) {
	t.Run("confirm holds the request", func(t *testing.T) {
		w := newRequestWorld(t)
		req, match, confirmErr, rejectErr := raceConfirmReject(w, true)
		if confirmErr != nil || !errors.Is(rejectErr, ErrRequestConflict) {
			t.Fatalf("confirm %v, reject %v; want the confirm and a conflict", confirmErr, rejectErr)
		}
		if got := w.reload(req); got.Status != models.RequestAppeared {
			t.Errorf("status %s, want appeared", got.Status)
		}
		if n := w.count(`SELECT count(*) FROM book_request_match WHERE id = ? AND state = 'confirmed'`, match); n != 1 {
			t.Error("the proposal is not confirmed")
		}
	})
	t.Run("reject holds the request", func(t *testing.T) {
		w := newRequestWorld(t)
		req, match, confirmErr, rejectErr := raceConfirmReject(w, false)
		if rejectErr != nil || !errors.Is(confirmErr, ErrRequestConflict) {
			t.Fatalf("confirm %v, reject %v; want the reject and a conflict", confirmErr, rejectErr)
		}
		if got := w.reload(req); got.Status != models.RequestWaiting {
			t.Errorf("status %s, want waiting", got.Status)
		}
		if n := w.count(`SELECT count(*) FROM book_request_match WHERE id = ? AND state = 'rejected'`, match); n != 1 {
			t.Error("the proposal is not rejected")
		}
	})
	t.Run("free rounds", func(t *testing.T) {
		w := newRequestWorld(t)
		mod := w.moderator("race-match-mod")
		for round := range 20 {
			req, match := proposedRequest(w, "Свободный раунд "+uuid.NewString())
			start := make(chan struct{})
			errs := make([]error, 2)
			var wg sync.WaitGroup
			for i := range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if i == 0 {
						errs[i] = ConfirmMatch(w.ctx, w.db, match, mod)
					} else {
						errs[i] = RejectMatch(w.ctx, w.db, match, mod)
					}
				}()
			}
			close(start)
			wg.Wait()
			won := 0
			for _, err := range errs {
				switch {
				case err == nil:
					won++
				case !errors.Is(err, ErrRequestConflict):
					t.Fatalf("round %d: %v, want success or ErrRequestConflict", round, err)
				}
			}
			status := w.reload(req).Status
			if won != 1 || (errs[0] == nil) != (status == models.RequestAppeared) {
				t.Fatalf("round %d: confirm %v, reject %v, status %s", round, errs[0], errs[1], status)
			}
		}
	})
}

// proposedRequest files a request with one pending proposal.
func proposedRequest(w *requestWorld, title string) (req *models.Request, match int64) {
	req = w.file(w.user("race-match"), title, "Анна Смирнова", "ru")
	return req, w.proposal(req, w.book(title, time.Now(), true))
}

// raceConfirmReject parks the confirm (parkConfirm) or the reject at its
// first write, starts the other, waits until it queues on a lock, and lets
// both finish.
func raceConfirmReject(w *requestWorld, parkConfirm bool) (req *models.Request, match int64,
	confirmErr, rejectErr error) {
	w.t.Helper()
	mod := w.moderator("race-match-mod")
	req, match = proposedRequest(w, "Подтверждение и отказ")
	marker := "SET state = 'rejected'"
	if parkConfirm {
		marker = closeMarker
	}
	p := newPauseBefore(marker)
	unpark := sync.OnceFunc(func() { close(p.release) })
	defer unpark()
	confirmed, rejected := make(chan error, 1), make(chan error, 1)
	confirm := func(db *pg.DB) { confirmed <- ConfirmMatch(w.ctx, db, match, mod) }
	reject := func(db *pg.DB) { rejected <- RejectMatch(w.ctx, db, match, mod) }
	if parkConfirm {
		go confirm(w.hooked(p))
		w.awaitParked(p)
		go reject(w.db)
	} else {
		go reject(w.hooked(p))
		w.awaitParked(p)
		go confirm(w.db)
	}
	w.awaitLockWaits(1, "")
	unpark()
	return req, match, <-confirmed, <-rejected
}

// A complaint is about a request in the public list: a final request takes
// none, and its moderation queue stays empty.
func TestComplaintOnFinalRequestRefused(t *testing.T) {
	w := newRequestWorld(t)
	mod := w.moderator("final-complaint-mod")
	reader := w.user("final-complaint")
	for _, closeIt := range []func(*models.Request) error{
		func(r *models.Request) error {
			return NotPossible(w.ctx, w.db, r.PublicID, mod, models.ReasonNoEbook, "")
		},
		func(r *models.Request) error {
			return Remove(w.ctx, w.db, r.PublicID, mod, models.ReasonDuplicate, "")
		},
	} {
		req := w.file(w.user("final-complaint-filer"), "Жалоба на закрытую "+uuid.NewString(), "", "ru")
		if err := closeIt(req); err != nil {
			t.Fatal(err)
		}
		if err := Complain(w.ctx, w.db, req.PublicID, reader, "реклама"); !errors.Is(err, ErrRequestConflict) {
			t.Errorf("a complaint on a %s request: %v, want ErrRequestConflict", w.reload(req).Status, err)
		}
		if got := w.reload(req); got.OpenComplaints != 0 {
			t.Errorf("open complaints %d on a final request", got.OpenComplaints)
		}
	}
	if n, err := ModerationQueueSize(w.ctx, w.db); err != nil || n != 0 {
		t.Errorf("queue size %d (%v), want 0", n, err)
	}
}
