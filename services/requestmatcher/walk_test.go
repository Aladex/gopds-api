package requestmatcher

import (
	"slices"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/models"
)

// The backward pass and the sweep walk every candidate of a request (plan
// Task 3.0, re-review R-A1): the first 500 books under a title can all be by
// other authors and the only match the 501st.

// fiveHundredOthersThenAnna is the reviewer's catalog: 500 books «Сто лет»
// by «Иван Иванов», then the only one by «Анна Смирнова», with the highest
// id. None is marked.
func (w *world) fiveHundredOthersThenAnna() (anna int64) {
	w.bulkBooks(500, "Сто лет", "Иван Иванов")
	return w.bulkBooks(1, "Сто лет", "Анна Смирнова")[0]
}

func TestBackfillFindsTheMatchOnThe501stBook(t *testing.T) {
	w := newWorld(t)
	w.m.walkBudget = 1
	anna := w.fiveHundredOthersThenAnna()
	req := w.file("Сто лет", "Анна Смирнова")

	first := w.pass()
	if got := w.walk(req); got.Backfilled != nil || got.AfterID == nil {
		t.Fatalf("after one full page the walk is done or has no cursor: %+v", got)
	}
	if len(w.pending(req)) != 0 || first.WalkPages != 1 {
		t.Fatalf("first pass: %d pages, proposals %v", first.WalkPages, w.pending(req))
	}
	second := w.pass()
	if !slices.Equal(w.pending(req), []int64{anna}) {
		t.Errorf("proposals %v, want the 501st book %d", w.pending(req), anna)
	}
	if got := w.walk(req); got.Backfilled == nil || got.Kind != nil {
		t.Errorf("the pass that read the short page did not finish the backfill: %+v", got)
	}
	if second.Backfilled != 1 || second.Proposals != 1 {
		t.Errorf("second pass: %+v", second)
	}
}

func TestSweepFindsTheMatchOnThe501stBook(t *testing.T) {
	w := newWorld(t)
	req := w.file("Сто лет", "Анна Смирнова")
	w.pass()
	if w.walk(req).Backfilled == nil {
		t.Fatal("an empty range was not backfilled")
	}
	anna := w.fiveHundredOthersThenAnna()
	w.pass()
	if len(w.pending(req)) != 0 {
		t.Fatal("unmarked books were proposed before the sweep was due")
	}
	w.advance(w.cfg.MatchSweepEvery + time.Minute)
	r := w.pass()
	if !slices.Equal(w.pending(req), []int64{anna}) {
		t.Errorf("proposals %v, want the 501st book %d", w.pending(req), anna)
	}
	if r.Swept != 1 || w.walk(req).Swept == nil {
		t.Errorf("the sweep did not finish: %+v", r)
	}
}

func TestWalkResumesAcrossPasses(t *testing.T) {
	w := newWorld(t)
	w.m.walkBudget = 1
	w.bulkBooks(1202, "Сто лет", "Иван Иванов")
	anna := w.bulkBooks(1, "Сто лет", "Анна Смирнова")[0]
	req := w.file("Сто лет", "Анна Смирнова")

	var cursors []int64
	for pass := 1; pass <= 3; pass++ {
		r := w.pass()
		// Review S1: the walk's pages are summed across the passes it spans.
		if r.LargestWalkPages != pass {
			t.Errorf("pass %d: largest walk %d pages, want %d so far", pass, r.LargestWalkPages, pass)
		}
		got := w.walk(req)
		if pass < 3 {
			if got.Backfilled != nil || got.AfterID == nil || got.Pages == nil || *got.Pages != pass {
				t.Fatalf("pass %d: %+v, want a cursor, %d pages and no finish", pass, got, pass)
			}
			cursors = append(cursors, *got.AfterID)
			continue
		}
		if got.Backfilled == nil || got.Pages != nil {
			t.Fatalf("pass 3 did not finish: %+v", got)
		}
	}
	if cursors[0] == cursors[1] {
		t.Errorf("the cursor did not move: %v", cursors)
	}
	if !slices.Equal(w.pending(req), []int64{anna}) {
		t.Errorf("proposals %v, want the book on page 3", w.pending(req))
	}
}

func TestWalkEndsOnEmptyPage(t *testing.T) {
	w := newWorld(t)
	w.bulkBooks(999, "Сто лет", "Иван Иванов")
	anna := w.bulkBooks(1, "Сто лет", "Анна Смирнова")[0]
	req := w.file("Сто лет", "Анна Смирнова")
	r := w.pass()
	if r.WalkPages != 3 || r.WalkBooks != 1000 || r.Backfilled != 1 {
		t.Errorf("pass: %d pages, %d books, %d backfilled; want 3, 1000, 1", r.WalkPages, r.WalkBooks, r.Backfilled)
	}
	// Review S1: 1 000 candidates are three reads, the empty one included.
	if r.LargestWalkPages != 3 {
		t.Errorf("largest walk %d pages, want 3", r.LargestWalkPages)
	}
	if !slices.Equal(w.pending(req), []int64{anna}) {
		t.Errorf("proposals %v, want the last book of the last full page", w.pending(req))
	}
}

func TestWalkFortyFullPagesBoundary(t *testing.T) {
	w := newWorld(t)
	w.bulkBooks(19_999, "Сто лет", "Иван Иванов")
	anna := w.bulkBooks(1, "Сто лет", "Анна Смирнова")[0]
	req := w.file("Сто лет", "Анна Смирнова")

	first := w.pass()
	if first.WalkPages != 40 || first.WalkBooks != 20_000 || first.Backfilled != 0 {
		t.Errorf("first pass: %d pages, %d books, %d backfilled; want 40, 20000, 0",
			first.WalkPages, first.WalkBooks, first.Backfilled)
	}
	if got := w.walk(req); got.Backfilled != nil || got.AfterID == nil || *got.AfterID != anna {
		t.Errorf("after 40 pages: %+v, want the cursor on the last book", got)
	}
	if !slices.Equal(w.pending(req), []int64{anna}) {
		t.Errorf("proposals %v, want the 20 000th book from the first pass", w.pending(req))
	}
	second := w.pass()
	if second.WalkPages != 1 || second.WalkBooks != 0 || second.Backfilled != 1 {
		t.Errorf("second pass: %d pages, %d books, %d backfilled; want 1, 0, 1",
			second.WalkPages, second.WalkBooks, second.Backfilled)
	}
}

// A request without persons is not walked: its only verdict needs every
// author set of the title, and past 500 candidates those are unknown.
func TestTitleOnlyIsNotWalked(t *testing.T) {
	w := newWorld(t)
	reads := &catalogReads{}
	hooked := w.db.WithParam("catalog_reads", true)
	hooked.AddQueryHook(reads)
	w.m = w.matcher(hooked)
	w.bulkBooks(501, "Справочник садовода Сибири", "Анна Смирнова")
	req := w.file("Справочник садовода Сибири", "")
	r := w.pass()
	if n := reads.take(); n != 1 {
		t.Errorf("%d catalog reads, want one", n)
	}
	if len(w.proposals(req)) != 0 {
		t.Errorf("proposals %v for an unknown author set", w.proposals(req))
	}
	if w.walk(req).Backfilled == nil || r.Backfilled != 1 {
		t.Error("the authorless backfill did not finish in the first pass")
	}
	if r.LargestWalkPages != 1 {
		t.Errorf("largest walk %d pages, want the one read of the title", r.LargestWalkPages)
	}
}

// The authorless branch keeps the books it reads (plan check R4-A1).
func TestAuthorlessBackfillProposes(t *testing.T) {
	const title = "Справочник садовода Сибири"
	setup := func(t *testing.T, opts ...func(*config.RequestsConfig)) (*world, int64) {
		w := newWorld(t, opts...)
		book := w.rawBook(&bookSpec{title: title, authors: []string{"Анна Смирнова"}})
		return w, book
	}
	t.Run("proposed", func(t *testing.T) {
		w, book := setup(t)
		req := w.file(title, "")
		w.pass()
		got := w.proposals(req)
		if len(got) != 1 || got[0].BookID != book || got[0].Verdict != "title_only" || got[0].State != "pending" {
			t.Errorf("proposals %+v, want one pending title_only", got)
		}
		if w.walk(req).Backfilled == nil {
			t.Error("backfill not finished")
		}
	})
	t.Run("title only off", func(t *testing.T) {
		w, _ := setup(t, func(c *config.RequestsConfig) { c.TitleOnlyMatches = false })
		req := w.file(title, "")
		w.pass()
		if len(w.proposals(req)) != 0 || w.walk(req).Backfilled == nil {
			t.Errorf("proposals %+v, backfilled %v", w.proposals(req), w.walk(req).Backfilled)
		}
	})
	// The coordinator's note after the Phase 1 measurement: a book the
	// filing check showed (an info pair) is never proposed.
	t.Run("seen at filing", func(t *testing.T) {
		w, book := setup(t)
		req := w.file(title, "", book)
		w.pass()
		if got := w.proposals(req); len(got) != 1 || got[0].State != "info" {
			t.Errorf("proposals %+v, want the info pair alone", got)
		}
	})
	t.Run("rejected before", func(t *testing.T) {
		w, book := setup(t)
		req := w.file(title, "")
		if _, err := database.InsertMatchProposal(w.ctx, w.db, req.ID, book, models.VerdictTitleOnly); err != nil {
			t.Fatal(err)
		}
		match := int64(w.count(`SELECT id FROM book_request_match WHERE request_id = ?`, req.ID))
		if err := database.RejectMatch(w.ctx, w.db, match, w.moderator()); err != nil {
			t.Fatal(err)
		}
		w.pass()
		if got := w.proposals(req); len(got) != 1 || got[0].State != "rejected" {
			t.Errorf("proposals %+v, want the rejected pair alone", got)
		}
	})
}

func TestAuthorlessSweepProposesUnmarkedBook(t *testing.T) {
	const title = "Справочник садовода Сибири"
	w := newWorld(t)
	req := w.file(title, "")
	w.pass()
	book := w.rawBook(&bookSpec{title: title, authors: []string{"Анна Смирнова"}})
	w.pass()
	if len(w.proposals(req)) != 0 {
		t.Fatal("the drain proposed a book nobody marked")
	}
	w.advance(w.cfg.MatchSweepEvery + time.Minute)
	w.pass()
	got := w.proposals(req)
	if len(got) != 1 || got[0].BookID != book || got[0].Verdict != "title_only" {
		t.Errorf("proposals %+v, want the sweep's title_only", got)
	}
}
