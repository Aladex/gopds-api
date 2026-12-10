package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"gopds-api/internal/requestmatch"

	"github.com/google/uuid"
)

func TestEmitRequestsFromTheWindow(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	c := newCatalog()
	var inWindow []int64
	// Older books first and more of them, newer ones next, then the four in
	// the window: a window open at either end would sample the others.
	for i := range 13 {
		b := catBook{ID: int64(100 + i), Title: fmt.Sprintf("Книга номер %d", i), Lang: "ru",
			NameKeys: []string{"анна смирнова"}, Display: "Анна Смирнова"}
		switch {
		case i < 6:
			b.Registered = now.Add(-70 * day)
		case i < 9:
			b.Registered = now.Add(-10 * day)
		default:
			b.Registered = now.Add(-45 * day)
			inWindow = append(inWindow, b.ID)
		}
		c.add(&b)
	}
	// In the window but with no surname to ask by.
	c.add(&catBook{ID: 200, Title: "Без автора", Lang: "ru", Registered: now.Add(-40 * day)})

	entity := uuid.New()
	resolve := func(context.Context, []requestmatch.Person) ([]uuid.UUID, error) { return []uuid.UUID{entity}, nil }
	out, err := emitRequests(context.Background(), c, resolve, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 {
		t.Fatalf("%d requests, want one of each variant", len(out))
	}
	var gotVariants []string
	sources := map[int64]bool{}
	for _, e := range out {
		gotVariants = append(gotVariants, e.Variant)
		if !slices.Contains(inWindow, e.SourceBookID) {
			t.Errorf("source %d is outside the 60-30 day window", e.SourceBookID)
		}
		sources[e.SourceBookID] = true
		r := e.Request
		if r.TitleKey == "" || r.SearchText == "" || r.FilerID != 0 {
			t.Errorf("%s: %+v", e.Variant, r)
		}
		if (e.Variant == variantNoAuthor) != (r.Author == "") || (r.Author == "") != (len(r.EntityIDs) == 0) {
			t.Errorf("%s: author %q, entities %v", e.Variant, r.Author, r.EntityIDs)
		}
	}
	if !slices.Equal(gotVariants, variants) || len(sources) != 4 {
		t.Errorf("variants %v from %d books, want each once from four books", gotVariants, len(sources))
	}

	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var back []EmittedRequest
	if err := json.Unmarshal(body, &back); err != nil || len(back) != 4 ||
		!slices.Equal(back[0].Request.EntityIDs, []uuid.UUID{entity}) {
		t.Errorf("the JSON does not read back: %v %+v", err, back)
	}
}
