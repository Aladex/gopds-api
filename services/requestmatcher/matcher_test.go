package requestmatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// The pass (plan Task 3.1): the book marks drained against the open
// requests, then the backward pass and the sweep.

const (
	occultTitle  = "Оккульттрегер"
	occultAuthor = "Алексей Сальников"
)

// buildDisplay gives the book a legacy author and runs the display drain,
// the production path that builds its author line and marks it.
func (w *world) buildDisplay(book int64, name string) {
	w.t.Helper()
	author := w.count(`INSERT INTO opds_catalog_author (full_name) VALUES (?) RETURNING id`, name)
	w.exec(`INSERT INTO opds_catalog_bauthor (book_id, author_id) VALUES (?, ?)`, book, author)
	if err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
		if err := database.MarkAuthorDisplayDirty(w.ctx, tx, book); err != nil {
			return err
		}
		_, err := database.DrainAuthorDisplayMarks(w.ctx, tx, 100)
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
}

func TestMatcherProposesNewBook(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	w.pass()
	book := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	r := w.pass()
	got := w.proposals(req)
	if len(got) != 1 || got[0].BookID != book || got[0].Verdict != "name" || got[0].State != "pending" {
		t.Fatalf("proposals %+v, want one pending by name", got)
	}
	if n := w.count(`SELECT count(*) FROM book_request_event WHERE request_id = ? AND action = 'match_proposed'
		AND actor_id IS NULL`, req.ID); n != 1 {
		t.Errorf("%d match_proposed events by the system, want 1", n)
	}
	if w.marked(book) || r.Books != 1 || r.Proposals != 1 {
		t.Errorf("mark left %v, pass %+v", w.marked(book), r)
	}
}

func TestMatcherSkipsRejectedPair(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	book := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	w.pass()
	match := int64(w.count(`SELECT id FROM book_request_match WHERE request_id = ?`, req.ID))
	if err := database.RejectMatch(w.ctx, w.db, match, w.moderator()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		w.markAll([]int64{book})
		w.advance(w.cfg.MatchSweepEvery + time.Minute)
		w.pass()
	}
	if got := w.proposals(req); len(got) != 1 || got[0].State != "rejected" {
		t.Errorf("proposals %+v, want the rejected pair alone", got)
	}
}

// Review 09.12: a book whose transaction commits after thousands of later
// books were matched is still proposed: its mark commits with it.
func TestMatcherLateCommitBeyondAnyWindow(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	w.pass()

	late := nextBookIDs(1)[0]
	tx, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	insertBook(t, tx, late, &bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	if err := database.MarkBookVariantsDirty(w.ctx, tx, late); err != nil {
		t.Fatal(err)
	}

	others := w.bulkBooks(5001, "Другая книга", "Иван Иванов")
	w.markAll(others)
	r := w.pass()
	if r.Books != 5001 || len(w.proposals(req)) != 0 {
		t.Fatalf("the pass over the later books: %+v, proposals %v", r, w.proposals(req))
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if !slices.Equal(w.pending(req), []int64{late}) {
		t.Errorf("proposals %v, want the late book %d", w.pending(req), late)
	}
}

// Review 09.12: a visible book without an author line is deferred, then
// given up on; its line arriving later marks it again.
func TestMatcherDisplayAfterGiveUp(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	other := w.file("Тайна третьей планеты", "Кир Булычёв")
	w.pass()
	book := w.scanBook(&bookSpec{title: occultTitle})
	behind := w.scanBook(&bookSpec{title: "Тайна третьей планеты", authors: []string{"Кир Булычёв"}})

	r := w.pass()
	if r.Deferred != 1 || !slices.Equal(w.pending(other), []int64{behind}) {
		t.Fatalf("first pass: %+v, the mark behind proposed %v", r, w.pending(other))
	}
	var attempts int
	var future bool
	if _, err := w.db.QueryOne(pg.Scan(&attempts, &future), `SELECT attempts, next_attempt_at > now()
		FROM book_request_inbox WHERE book_id = ?`, book); err != nil || attempts != 1 || !future {
		t.Fatalf("the deferred mark: attempts %d, in the future %v, %v", attempts, future, err)
	}
	if again := w.pass(); again.Books != 0 {
		t.Errorf("a deferred mark was read again before it was due: %+v", again)
	}

	w.advance(w.cfg.MatchGiveUp + time.Minute)
	r = w.pass()
	if r.GaveUp != 1 || w.marked(book) || w.count(`SELECT gave_up_total FROM book_request_matcher`) != 1 {
		t.Fatalf("give-up: %+v, marked %v", r, w.marked(book))
	}
	if !w.logged("request matcher: gave up on book") {
		t.Error("the give-up was not logged")
	}

	w.buildDisplay(book, occultAuthor)
	if !w.marked(book) {
		t.Fatal("the display drain did not mark the book")
	}
	w.pass()
	if !slices.Equal(w.pending(req), []int64{book}) {
		t.Errorf("proposals %v, want the book once its line arrived", w.pending(req))
	}
}

// Review 09.12: one unmatchable mark at the head of the queue does not make
// the pass read its batch again.
func TestMatcherUnresolvedBookDoesNotPinTheBatch(t *testing.T) {
	w := newWorld(t)
	stuck := w.scanBook(&bookSpec{title: "Без автора"})
	rest := w.bulkBooks(2000, "Другая книга", "Иван Иванов")
	w.markAll(rest)
	r := w.pass()
	if r.Books != 2001 || r.Deferred != 1 || w.count(`SELECT count(*) FROM book_request_inbox`) != 1 {
		t.Fatalf("first pass: %+v, %d marks left", r, w.count(`SELECT count(*) FROM book_request_inbox`))
	}
	if !w.marked(stuck) {
		t.Fatal("the unmatchable mark was lost")
	}
	if r = w.pass(); r.Books != 0 {
		t.Errorf("second pass read %d marks, want none", r.Books)
	}
	w.advance(2 * time.Minute)
	if r = w.pass(); r.Books != 1 {
		t.Errorf("once due, the pass read %d marks, want the deferred one", r.Books)
	}
}

// Review 09.12: an old id whose eligibility changes is looked at again.
func TestMatcherEligibilityChangeOnOldID(t *testing.T) {
	yearAgo := time.Now().AddDate(-1, 0, 0)
	t.Run("unhidden", func(t *testing.T) {
		w := newWorld(t)
		book := w.rawBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}, hidden: true,
			registered: yearAgo})
		w.bulkBooks(10, "Новые книги", "Иван Иванов")
		req := w.file(occultTitle, occultAuthor)
		w.pass()
		if len(w.proposals(req)) != 0 || w.walk(req).Backfilled == nil {
			t.Fatal("a hidden book was proposed, or the backfill did not finish")
		}
		visible := false
		if _, err := database.UpdateBook(models.BookUpdateRequest{ID: book, DuplicateHidden: &visible}); err != nil {
			t.Fatal(err)
		}
		w.pass()
		if !slices.Equal(w.pending(req), []int64{book}) {
			t.Errorf("proposals %v, want the unhidden book", w.pending(req))
		}
	})
	t.Run("title edited", func(t *testing.T) {
		w := newWorld(t)
		book := w.rawBook(&bookSpec{title: "Окультрегер", authors: []string{occultAuthor}, registered: yearAgo})
		req := w.file(occultTitle, occultAuthor)
		w.pass()
		title := occultTitle
		if _, err := database.UpdateBook(models.BookUpdateRequest{ID: book, Title: &title}); err != nil {
			t.Fatal(err)
		}
		w.pass()
		if !slices.Equal(w.pending(req), []int64{book}) {
			t.Errorf("proposals %v, want the retitled book", w.pending(req))
		}
	})
}

func TestMatcherSweepCatchesUnmarkedBook(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	w.pass()
	book := w.rawBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	w.pass()
	if len(w.proposals(req)) != 0 {
		t.Fatal("the drain proposed an unmarked book")
	}
	w.advance(w.cfg.MatchSweepEvery + time.Minute)
	w.pass()
	if !slices.Equal(w.pending(req), []int64{book}) {
		t.Errorf("proposals %v, want the sweep's", w.pending(req))
	}
}

// Re-review 09.12: a mark refreshed while the pass works on it is never
// consumed by the pass's stale decision.
func TestMatcherRefreshedMarkSurvives(t *testing.T) {
	type mark struct {
		Generation int64 `pg:"generation"`
		Due        bool  `pg:"due"`
	}
	read := func(w *world, book int64) (m mark, ok bool) {
		_, err := w.db.QueryOne(&m, `SELECT generation, next_attempt_at <= now() AS due
			FROM book_request_inbox WHERE book_id = ?`, book)
		return m, err == nil
	}
	refreshOnce := func(w *world, book int64, refresh func()) *int64 {
		var before int64
		done := false
		w.m.hooks.afterRead = func(m database.InboxMark) {
			if m.BookID == book && !done {
				done, before = true, m.Generation
				refresh()
			}
		}
		return &before
	}
	t.Run("retire", func(t *testing.T) {
		w := newWorld(t)
		book := w.rawBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}, hidden: true})
		req := w.file(occultTitle, occultAuthor)
		w.pass()
		w.markAll([]int64{book})
		before := refreshOnce(w, book, func() {
			visible := false
			if _, err := database.UpdateBook(models.BookUpdateRequest{ID: book, DuplicateHidden: &visible}); err != nil {
				t.Error(err)
			}
		})
		r := w.pass()
		m, ok := read(w, book)
		if r.Stale != 1 || !ok || m.Generation == *before || !m.Due {
			t.Fatalf("after a stale retire: %+v, mark %+v present %v (read generation %d)", r, m, ok, *before)
		}
		w.m.hooks.afterRead = nil
		w.pass()
		if !slices.Equal(w.pending(req), []int64{book}) {
			t.Errorf("proposals %v, want the book on the next pass", w.pending(req))
		}
	})
	t.Run("defer", func(t *testing.T) {
		w := newWorld(t)
		req := w.file(occultTitle, occultAuthor)
		w.pass()
		book := w.scanBook(&bookSpec{title: occultTitle})
		before := refreshOnce(w, book, func() { w.buildDisplay(book, occultAuthor) })
		r := w.pass()
		m, ok := read(w, book)
		if r.Stale != 1 || !ok || m.Generation == *before || !m.Due {
			t.Fatalf("after a stale defer: %+v, mark %+v present %v", r, m, ok)
		}
		w.m.hooks.afterRead = nil
		w.pass()
		if !slices.Equal(w.pending(req), []int64{book}) {
			t.Errorf("proposals %v, want the book on the next pass", w.pending(req))
		}
	})
	t.Run("give up", func(t *testing.T) {
		w := newWorld(t)
		book := w.scanBook(&bookSpec{title: occultTitle})
		// A full page of one: the drain reads on past it, where the refreshed
		// mark would be due again within this pass but for the bound.
		w.m.drainBatch = 1
		w.advance(w.cfg.MatchGiveUp + time.Minute)
		refreshOnce(w, book, func() { w.markAll([]int64{book}) })
		r := w.pass()
		if _, ok := read(w, book); r.Stale != 1 || r.GaveUp != 0 || !ok {
			t.Fatalf("after a stale give-up: %+v, present %v", r, ok)
		}
		if n := w.count(`SELECT gave_up_total FROM book_request_matcher`); n != 0 {
			t.Errorf("gave_up_total %d after a stale give-up", n)
		}
	})
}

// Review Focus 4: wild catalog rows. PostgreSQL text holds no NUL, so the
// control character in a name key is U+0001.
func TestMatcherSurvivesWildRows(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	w.pass()
	good := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	wild := []int64{
		w.scanBook(&bookSpec{title: " ", authors: []string{"\u00A0"}}),
		w.scanBook(&bookSpec{title: strings.Repeat("я", 512), authors: []string{occultAuthor}}),
		w.scanBook(&bookSpec{title: occultTitle, authors: []string{"Ð¡Ð°Ð»ÑŒÐ½Ð¸ÐºÐ¾Ð²"}}),
	}
	control := w.scanBook(&bookSpec{title: occultTitle})
	w.exec(`INSERT INTO book_author_display (book_id, position, display, sort_key, search_key, source, credit_id)
		VALUES (?, 0, 'x', 'x', E'сальников\x01алексей', 'layer', ?)`, control, control*10)
	panicking := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	w.m.hooks.beforeMatch = func(book int64) {
		if book == panicking {
			panic("a wild row")
		}
	}

	r := w.pass()
	if r.Errors != 1 || !slices.Contains(r.ErrorBooks, panicking) {
		t.Errorf("errors %d %v, want the panicking book alone", r.Errors, r.ErrorBooks)
	}
	if !slices.Contains(w.pending(req), good) {
		t.Errorf("the good book was not proposed: %v", w.pending(req))
	}
	if !w.marked(panicking) {
		t.Error("the mark of the book that panicked was lost")
	}
	for _, b := range append(wild, control, good) {
		if w.marked(b) {
			t.Errorf("book %d: mark neither retired nor deferred", b)
		}
	}
}

// A request filed for a book already in the catalog gets it from the
// backward pass; a book the reader saw at filing stays information.
func TestMatcherBackfill(t *testing.T) {
	w := newWorld(t)
	book := w.rawBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	req := w.file(occultTitle, occultAuthor)
	seen := w.file(occultTitle, occultAuthor+" и Анна Смирнова", book)
	w.pass()
	if !slices.Equal(w.pending(req), []int64{book}) {
		t.Errorf("proposals %v, want the catalog book", w.pending(req))
	}
	if got := w.proposals(seen); len(got) != 1 || got[0].State != "info" {
		t.Errorf("the seen book: %+v, want info alone", got)
	}
}

func TestMatcherClosedRequestIgnored(t *testing.T) {
	for _, during := range []bool{false, true} {
		w := newWorld(t)
		req := w.file(occultTitle, occultAuthor)
		w.pass()
		closeIt := func() {
			if err := database.NotPossible(w.ctx, w.db, req.PublicID, w.moderator(), models.ReasonNoEbook, ""); err != nil {
				t.Fatal(err)
			}
		}
		if during {
			// Closed after the pass read it as open: the step under the
			// request's lock sees the close.
			w.m.hooks.afterLoad = closeIt
		} else {
			closeIt()
		}
		book := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
		w.pass()
		if len(w.proposals(req)) != 0 || w.marked(book) {
			t.Errorf("closed during the pass %v: proposals %v, mark left %v", during, w.proposals(req), w.marked(book))
		}
	}
}

// While requests are off the job does not start.
func TestMatcherOffDoesNotStart(t *testing.T) {
	for _, audience := range []string{config.RequestsAudienceOff, ""} {
		cfg := testConfig()
		cfg.Audience = audience
		m := New(nil, &cfg)
		m.Start(context.Background())
		if m.done != nil {
			t.Errorf("audience %q: the job started", audience)
		}
		m.Stop()
	}
}

func TestMatcherTitleOnlySwitch(t *testing.T) {
	const title = "Справочник садовода Сибири"
	for _, on := range []bool{false, true} {
		w := newWorld(t, func(c *config.RequestsConfig) { c.TitleOnlyMatches = on })
		req := w.file(title, "")
		w.pass()
		book := w.scanBook(&bookSpec{title: title, authors: []string{"Анна Смирнова"}})
		w.pass()
		got := w.pending(req)
		if on && !slices.Equal(got, []int64{book}) || !on && len(got) != 0 {
			t.Errorf("title-only %v: proposals %v", on, got)
		}
	}
}

// The author sets of an authorless request's title are read when the rule
// runs, never ahead of the pass: a second author's book arriving after the
// pass loaded its requests makes the title ambiguous.
func TestMatcherAuthorlessReadsSetsAtMatchTime(t *testing.T) {
	const title = "Справочник садовода Сибири"
	w := newWorld(t)
	req := w.file(title, "")
	w.pass()
	w.scanBook(&bookSpec{title: title, authors: []string{"Анна Смирнова"}})
	w.m.hooks.afterLoad = func() {
		w.scanBook(&bookSpec{title: title, authors: []string{"Мария Петрова"}})
	}
	w.pass()
	if got := w.proposals(req); len(got) != 0 {
		t.Errorf("proposals %+v for a title two authors hold", got)
	}
}

// One pass at a time: the lock is held for the whole pass, on its own
// connection.
func TestTwoMatchersOneOwner(t *testing.T) {
	w := newWorld(t)
	second := connect(w.db.Options().Database)
	defer func() { _ = second.Close() }()
	other := w.matcher(second)

	inside, release := make(chan struct{}), make(chan struct{})
	w.m.hooks.afterLoad = func() {
		close(inside)
		<-release
	}
	first := make(chan PassResult, 1)
	go func() {
		r, err := w.m.RunOnce(w.ctx)
		if err != nil {
			t.Error(err)
		}
		first <- r
	}()
	<-inside
	r, err := other.RunOnce(w.ctx)
	close(release)
	if err != nil || !r.Held {
		t.Errorf("the second matcher: %+v, %v; want Held", r, err)
	}
	if got := <-first; got.Held {
		t.Error("the first matcher was held")
	}
	// The first pass is over and its pool still open: the lock is the
	// other pool's now (review B3).
	if r, err := other.RunOnce(w.ctx); err != nil || r.Held {
		t.Errorf("the second matcher after the first pass: %+v, %v; want the lock", r, err)
	}
}

// The one-shot report the coordinator's dry run reads.
func TestRunOnceReport(t *testing.T) {
	w := newWorld(t)
	w.file(occultTitle, occultAuthor)
	w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	var out bytes.Buffer
	if err := RunOnceReport(w.ctx, w.m, &out); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Result PassResult `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if report.Result.Proposals != 1 || report.Result.ProposalsByVerdict["name"] != 1 {
		t.Errorf("report %s", out.String())
	}
}

// linkedUpload inserts an upload of uploader in status, linked to req, the
// link made a second before the upload was sent; approved and duplicate
// carry the catalog book and the deciding moderator.
func (w *world) linkedUpload(req *models.Request, uploader int64, status string, book int64) {
	w.t.Helper()
	mod := w.moderator()
	var id int64
	if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO book_upload
		(uploader_id, status, original_name, kind, original_size, original_sha256, original_md5, sent_gen,
		 sent_sha256, decided_sha256, decided_by, decided_by_name, decided_at, catalog_book_id, sent_at)
		VALUES (?0, ?1, 'book.fb2', 'fb2', 1, sha256(gen_random_uuid()::text::bytea), 'md5', 1,
			sha256('sent'::bytea), sha256('sent'::bytea), ?2, (SELECT username FROM auth_user WHERE id = ?2),
			now(), ?3, now())
		RETURNING id`, uploader, status, mod, book); err != nil {
		w.t.Fatal(err)
	}
	w.exec(`INSERT INTO book_request_upload (upload_id, request_id, user_id, created_at)
		VALUES (?, ?, ?, now() - interval '1 second')`, id, req.ID, uploader)
}

// The pass resolves upload links (Phase 5): an approved one closes its
// request with the upload's book, a duplicate one proposes its book.
func TestPassResolvesUploadLinks(t *testing.T) {
	w := newWorld(t)
	approved := w.file("Одобренная по ссылке", "")
	duplicate := w.file("Дубль по ссылке", "")
	approvedBook := w.rawBook(&bookSpec{title: approved.Title})
	duplicateBook := w.rawBook(&bookSpec{title: duplicate.Title})
	w.linkedUpload(approved, w.user(), "approved", approvedBook)
	w.linkedUpload(duplicate, w.user(), "duplicate", duplicateBook)

	res := w.pass()
	if res.LinksResolved != 2 {
		t.Errorf("links resolved %d, want 2", res.LinksResolved)
	}
	var status models.RequestStatus
	var book *int64
	if _, err := w.db.QueryOne(pg.Scan(&status, &book), `SELECT status, book_id FROM book_request WHERE id = ?`,
		approved.ID); err != nil {
		t.Fatal(err)
	}
	if status != models.RequestAppeared || book == nil || *book != approvedBook {
		t.Errorf("the approved link's request: %s, book %v; want appeared with %d", status, book, approvedBook)
	}
	if got := w.pending(duplicate); len(got) != 1 || got[0] != duplicateBook {
		t.Errorf("the duplicate link's proposals %v, want %d", got, duplicateBook)
	}
	if again := w.pass(); again.LinksResolved != 0 {
		t.Errorf("a second pass resolved %d links", again.LinksResolved)
	}
}
