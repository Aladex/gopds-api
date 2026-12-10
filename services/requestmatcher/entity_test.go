package requestmatcher

import (
	"slices"
	"testing"
	"time"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Phase 3 review, B2: the matcher reads a request's author entities as they
// are now, not as they were at filing: a saved entity merged since is
// followed to its live root, and an author filed before any entity carried
// the name is resolved when the pass loads the request. The filing itself
// (text and saved array) is never rewritten.

const kingTitle = "Проверка смены сущности автора"

// entity writes a live author entity that carries name as its search key.
func (w *world) entity(display, key string) uuid.UUID {
	w.t.Helper()
	id := uuid.New()
	w.exec(`INSERT INTO author_entity (id, kind, display_name, sort_name, search_key)
		VALUES (?0, 'person', ?1, ?1, ?2)`, id, display, key)
	w.exec(`INSERT INTO author_entity_name (entity_id, search_key, books) VALUES (?, ?, 1)`, id, key)
	return id
}

// creditEntity puts the entity on the book's author line.
func (w *world) creditEntity(book int64, id uuid.UUID) {
	w.exec(`UPDATE book_author_display SET entity_ids = ?::uuid[] WHERE book_id = ?`,
		pg.Array([]string{id.String()}), book)
}

func (w *world) savedEntities(requestID int64) []string {
	w.t.Helper()
	var ids []string
	if _, err := w.db.QueryOne(pg.Scan(pg.Array(&ids)),
		`SELECT author_entity_ids::text[] FROM book_request WHERE id = ?`, requestID); err != nil {
		w.t.Fatal(err)
	}
	return ids
}

// The reviewer's case: the request holds E1, E1 is merged into E2, and the
// book, credited «Stephen King», carries E2. Names in two scripts never match;
// only the live entity does.
func TestMergedAuthorEntityStillMatches(t *testing.T) {
	setup := func(t *testing.T) (w *world, reqID int64, live uuid.UUID) {
		w = newWorld(t)
		old := w.entity("Стивен Кинг", "стивен кинг")
		live = w.entity("Stephen King", "stephen king")
		req := w.file(kingTitle, "Стивен Кинг")
		w.exec(`UPDATE book_request SET author_entity_ids = ?::uuid[] WHERE id = ?`,
			pg.Array([]string{old.String()}), req.ID)
		w.pass()
		if w.walk(req).Backfilled == nil {
			t.Fatal("the request was not backfilled")
		}
		w.exec(`UPDATE author_entity SET merged_into = ? WHERE id = ?`, live, old)
		return w, req.ID, live
	}
	t.Run("drain", func(t *testing.T) {
		w, reqID, live := setup(t)
		book := w.scanBook(&bookSpec{title: kingTitle, authors: []string{"Stephen King"}})
		w.creditEntity(book, live)
		saved := w.savedEntities(reqID)
		w.pass()
		got := w.proposalsOf(reqID)
		if len(got) != 1 || got[0].BookID != book || got[0].Verdict != "entity" {
			t.Errorf("proposals %+v, want the book by entity", got)
		}
		if after := w.savedEntities(reqID); !slices.Equal(after, saved) {
			t.Errorf("the filing's entities changed from %v to %v", saved, after)
		}
	})
	t.Run("sweep", func(t *testing.T) {
		w, reqID, live := setup(t)
		book := w.rawBook(&bookSpec{title: kingTitle, authors: []string{"Stephen King"}})
		w.creditEntity(book, live)
		w.pass()
		if len(w.proposalsOf(reqID)) != 0 {
			t.Fatal("an unmarked book was proposed before the sweep")
		}
		w.advance(w.cfg.MatchSweepEvery + time.Minute)
		w.pass()
		if got := w.proposalsOf(reqID); len(got) != 1 || got[0].BookID != book || got[0].Verdict != "entity" {
			t.Errorf("proposals %+v, want the sweep's by entity", got)
		}
	})
}

// A request filed while no entity carried its author's name saved none; the
// entity built later is found when the pass loads the request.
func TestRequestFiledBeforeItsAuthorEntity(t *testing.T) {
	w := newWorld(t)
	req := w.file(kingTitle, "Стивен Кинг")
	w.pass()
	if saved := w.savedEntities(req.ID); len(saved) != 0 {
		t.Fatalf("the filing saved %v", saved)
	}
	king := w.entity("Stephen King", "стивен кинг")
	book := w.scanBook(&bookSpec{title: kingTitle, authors: []string{"Stephen King"}})
	w.creditEntity(book, king)
	r := w.pass()
	if got := w.proposalsOf(req.ID); len(got) != 1 || got[0].BookID != book || got[0].Verdict != "entity" {
		t.Errorf("proposals %+v, want the book by the entity resolved at load", got)
	}
	if r.LoadResolved != 1 {
		t.Errorf("%d requests resolved at load, want 1", r.LoadResolved)
	}
	if saved := w.savedEntities(req.ID); len(saved) != 0 {
		t.Errorf("the filing's entities were rewritten: %v", saved)
	}
}
