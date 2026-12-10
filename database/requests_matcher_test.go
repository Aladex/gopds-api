package database

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gopds-api/internal/authornorm"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Phase 3 review, B1: a matcher write runs only while the session it runs on
// holds the matcher's lock. A pool's replacement connection behind the same
// handle would hold no lock; giving the lock up on the session itself stands
// for it.
func TestMatcherWritesNeedTheLock(t *testing.T) {
	w := newRequestWorld(t)
	s, ok, err := TryRequestMatcherLock(w.ctx, w.db)
	if err != nil || !ok {
		t.Fatalf("taking the lock: %v, %v", ok, err)
	}
	defer s.Release()

	ran := false
	if werr := s.Write(w.ctx, func(*pg.Tx) error { ran = true; return nil }); werr != nil || !ran {
		t.Fatalf("a write under the lock: ran %v, %v", ran, werr)
	}
	if oerr := s.Owned(w.ctx); oerr != nil {
		t.Fatalf("the owner is not owned: %v", oerr)
	}

	if _, uerr := s.DB().Exec(`SELECT pg_advisory_unlock(?, 1)`, requestMatcherLockClass); uerr != nil {
		t.Fatal(uerr)
	}
	// Another session takes the lock meanwhile.
	other, ok, err := TryRequestMatcherLock(w.ctx, w.db)
	if err != nil || !ok {
		t.Fatalf("the next owner: %v, %v", ok, err)
	}
	defer other.Release()

	ran = false
	err = s.Write(w.ctx, func(*pg.Tx) error { ran = true; return nil })
	if !errors.Is(err, ErrMatcherLockLost) || ran {
		t.Errorf("a write after the lock went: ran %v, %v; want the ownership error before the write", ran, err)
	}
	if err := s.Owned(w.ctx); !errors.Is(err, ErrMatcherLockLost) {
		t.Errorf("Owned after the lock went: %v", err)
	}
	if err := other.Write(w.ctx, func(*pg.Tx) error { return nil }); err != nil {
		t.Errorf("the next owner cannot write: %v", err)
	}
}

// Phase 3 review, B2: the open requests are loaded with their live author
// entities. 300 requests, the dry run's size: half saved entities, some
// merged twice since, half saved none and resolved from their text. The
// cost is logged for the report.
func TestLoadOpenRequestsForMatchFollowsTheEntities(t *testing.T) {
	w := newRequestWorld(t)
	filer := w.user("loader")
	entity := func(key string, mergedInto *uuid.UUID) uuid.UUID {
		id := uuid.New()
		if _, err := w.db.Exec(`INSERT INTO author_entity (id, kind, display_name, sort_name, search_key, merged_into)
			VALUES (?0, 'person', ?1, ?1, ?1, ?2)`, id, key, mergedInto); err != nil {
			t.Fatal(err)
		}
		if _, err := w.db.Exec(`INSERT INTO author_entity_name (entity_id, search_key, books) VALUES (?, ?, 1)`,
			id, key); err != nil {
			t.Fatal(err)
		}
		return id
	}

	type want struct {
		id       int64
		entities []uuid.UUID
	}
	var wants []want
	for i := range 300 {
		author := fmt.Sprintf("Автор Номер%c%c", 'а'+rune(i%26), 'а'+rune(i/26))
		in := newRequest(filer, fmt.Sprintf("Книга номер %d", i), author, "ru")
		var live uuid.UUID
		switch i % 2 {
		case 0:
			// Saved E1, merged since into E2, merged into the live E3.
			live = entity(fmt.Sprintf("живой %d", i), nil)
			middle := entity(fmt.Sprintf("средний %d", i), &live)
			saved := entity(fmt.Sprintf("старый %d", i), &middle)
			in.EntityIDs = []uuid.UUID{saved}
		default:
			// Nothing saved at filing; the entity came later.
			live = entity(authornorm.SearchKey(author), nil)
		}
		req, _, err := CreateRequest(w.ctx, w.db, in, 1000)
		if err != nil {
			t.Fatal(err)
		}
		wants = append(wants, want{req.ID, []uuid.UUID{live}})
	}

	started := time.Now()
	loaded, stats, err := LoadOpenRequestsForMatch(w.ctx, w.db)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded %d open requests in %s, %d resolved from their text", len(loaded), elapsed, stats.Resolved)
	if len(loaded) != 300 || stats.Resolved != 150 {
		t.Fatalf("%d loaded, %d resolved; want 300, 150", len(loaded), stats.Resolved)
	}
	byID := map[int64][]uuid.UUID{}
	for _, r := range loaded {
		byID[r.ID] = r.R.EntityIDs
	}
	for _, wt := range wants {
		if got := byID[wt.id]; !slices.Contains(got, wt.entities[0]) {
			t.Errorf("request %d: entities %v, want the live %v among them", wt.id, got, wt.entities[0])
		}
	}
}
