package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/requestmatch"

	"github.com/go-pg/pg/v10"
)

// The candidate walk (plans/2026-12-09-mom-buy-plan.md, Task 3.0): keyset
// pages over a request's title range, the cursor the pair (normalised title,
// id) in the order of idx_book_title_search_norm_pattern.

// bulkBooks inserts the books with the given ids and titles, visible unless
// hidden, with no author line and no mark.
func (w *requestWorld) bulkBooks(ids []int64, titles []string, hidden bool) {
	w.t.Helper()
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		SELECT i, i::text || '.fb2', 'lib.zip', 'fb2', now(), '', 'ru', t, '', true, ?
		FROM unnest(?::bigint[], ?::text[]) AS x(i, t)`, hidden, pg.Array(ids), pg.Array(titles)); err != nil {
		w.t.Fatalf("inserting %d books: %v", len(ids), err)
	}
}

// walkRange reads the request's whole range page by page from the zero
// cursor and returns the books and the size of every page.
func (w *requestWorld) walkRange(r *requestmatch.Request, limit int) (books []int64, pages []int) {
	w.t.Helper()
	var after CatalogCursor
	for range 100 {
		page, next, done, err := RequestCatalogExactPage(w.ctx, w.db, r, after, limit)
		if err != nil {
			w.t.Fatal(err)
		}
		pages = append(pages, len(page))
		for _, b := range page {
			books = append(books, b.ID)
		}
		if len(page) == 0 && next != after {
			w.t.Fatalf("an empty page moved the cursor from %+v to %+v", after, next)
		}
		if done {
			return books, pages
		}
		after = next
	}
	w.t.Fatal("the walk never finished")
	return nil, nil
}

// rangeOrder is the visible books under the key in the walk's order, read
// without any cursor.
func (w *requestWorld) rangeOrder(key string) []int64 {
	w.t.Helper()
	var ids []int64
	if _, err := w.db.Query(&ids, `SELECT b.id FROM opds_catalog_book b
		WHERE public.search_normalize(b.title) LIKE ? || '%'
			AND coalesce(b.approved, false) AND NOT coalesce(b.duplicate_hidden, false)
		ORDER BY public.search_normalize(b.title) USING ~<~, b.id`, key); err != nil {
		w.t.Fatal(err)
	}
	return ids
}

func TestCatalogExactPageWalksTheRange(t *testing.T) {
	w := newRequestWorld(t)
	// Three normalised titles under one key; the middle one has 600 books
	// whose ids interleave with the other two, so a group straddles pages
	// and ids alone do not follow the index order.
	titles := []string{"Сто лет", "Сто лет. Сборник", "Сто лет [СИ]"}
	var ids []int64
	var names []string
	next := int64(2_000_000_000)
	for i := range 1203 {
		next++
		ids = append(ids, next)
		switch {
		case i%2 == 1 && i < 1200:
			names = append(names, titles[1])
		case i%4 == 0:
			names = append(names, titles[0])
		default:
			names = append(names, titles[2])
		}
	}
	w.bulkBooks(ids, names, false)
	// Invisible books in the range are never returned.
	w.bulkBooks([]int64{next + 1, next + 2}, []string{titles[0], titles[1]}, true)

	r := requestmatch.NewRequest("Сто лет", "Иван Иванов", "ru", nil)
	got, pages := w.walkRange(&r, 500)
	want := w.rangeOrder(r.TitleKey)
	if len(want) != 1203 {
		t.Fatalf("the fixture has %d visible books, want 1203", len(want))
	}
	if !slices.Equal(got, want) {
		t.Errorf("the walk returned %d books, want every one of 1203 once in index order", len(got))
	}
	if !slices.Equal(pages, []int{500, 500, 203}) {
		t.Errorf("pages %v, want [500 500 203]", pages)
	}
}

func TestCatalogExactPageEndsOnEmptyPage(t *testing.T) {
	for _, size := range []int{500, 1000} {
		w := newRequestWorld(t)
		var ids []int64
		var names []string
		for i := range size {
			ids = append(ids, 2_000_000_000+int64(i))
			names = append(names, "Полные страницы")
		}
		w.bulkBooks(ids, names, false)
		r := requestmatch.NewRequest("Полные страницы", "Иван Иванов", "ru", nil)
		got, pages := w.walkRange(&r, 500)
		wantPages := []int{500, 0}
		if size == 1000 {
			wantPages = []int{500, 500, 0}
		}
		if !slices.Equal(pages, wantPages) {
			t.Errorf("%d books: pages %v, want %v", size, pages, wantPages)
		}
		if !slices.Equal(got, ids) {
			t.Errorf("%d books: the walk returned %d, want each once", size, len(got))
		}
		// From the last cursor, the empty page is done and keeps the cursor.
		last := CatalogCursor{Title: "полные страницы", ID: ids[len(ids)-1]}
		page, next, done, err := RequestCatalogExactPage(w.ctx, w.db, &r, last, 500)
		if err != nil || len(page) != 0 || !done || next != last {
			t.Errorf("past the end: %d books, done %v, next %+v, %v; want none, done, the same cursor",
				len(page), done, next, err)
		}
	}
}

// planNode is a node of an EXPLAIN (FORMAT JSON) plan.
type planNode map[string]any

// indexConds collects every index a plan uses with its index condition.
func indexConds(node planNode, out map[string][]string) {
	if name, ok := node["Index Name"].(string); ok {
		cond, _ := node["Index Cond"].(string)
		out[name] = append(out[name], cond)
	}
	if children, ok := node["Plans"].([]any); ok {
		for _, c := range children {
			if m, ok := c.(map[string]any); ok {
				indexConds(m, out)
			}
		}
	}
}

func TestCatalogExactPageUsesIndex(t *testing.T) {
	w := newRequestWorld(t)
	w.bulkBooks([]int64{2_000_000_001, 2_000_000_002}, []string{"Рассказы о войне", "Рассказы о мире"}, false)
	rec := &queryRecorder{}
	hooked := w.db.WithParam("page_recorder", true)
	hooked.AddQueryHook(rec)
	r := requestmatch.NewRequest("Рассказы", "Иван Иванов", "ru", nil)
	// The cursor's title is longer than the key, so only the cursor can put
	// it into the index condition, not the LIKE prefix.
	cursor := CatalogCursor{Title: "рассказы о войне", ID: 300000}
	if _, _, _, err := RequestCatalogExactPage(context.Background(), hooked, &r, cursor, 500); err != nil {
		t.Fatal(err)
	}
	reads := rec.catalogReads()
	if len(reads) != 1 {
		t.Fatalf("%d reads, want 1", len(reads))
	}
	tx, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var raw string
	if _, err := tx.QueryOne(pg.Scan(&raw), "EXPLAIN (FORMAT JSON) "+reads[0]); err != nil {
		t.Fatal(err)
	}
	var plans []map[string]any
	if err := json.Unmarshal([]byte(raw), &plans); err != nil {
		t.Fatal(err)
	}
	conds := map[string][]string{}
	indexConds(plans[0]["Plan"].(map[string]any), conds)
	used, ok := conds["idx_book_title_search_norm_pattern"]
	if !ok {
		t.Fatalf("the page does not use the pattern index: %v", conds)
	}
	if !slices.ContainsFunc(used, func(c string) bool { return strings.Contains(c, "~>=~ 'рассказы о войне'") }) {
		t.Errorf("the cursor's title is not in the index condition: %v", used)
	}
}

// Every mark and every refresh of one takes a fresh generation, and a refresh
// makes a deferred mark due again with its attempts reset.
func TestInboxRefreshTakesAFreshGeneration(t *testing.T) {
	w := newRequestWorld(t)
	const book = 2_000_000_100
	generation := func() (gen int64, attempts int, due bool) {
		t.Helper()
		if _, err := w.db.QueryOne(pg.Scan(&gen, &attempts, &due), `SELECT generation, attempts,
			next_attempt_at <= now() FROM book_request_inbox WHERE book_id = ?`, book); err != nil {
			t.Fatal(err)
		}
		return gen, attempts, due
	}
	mark := func() {
		t.Helper()
		if err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
			return MarkRequestInbox(w.ctx, tx, book, book)
		}); err != nil {
			t.Fatal(err)
		}
	}
	mark()
	first, _, _ := generation()
	bound, err := InboxBoundAt(w.ctx, w.db, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	marks, err := DueInboxMarks(w.ctx, w.db, bound, InboxCursor{}, 10)
	if err != nil || len(marks) != 1 {
		t.Fatalf("due marks %v, %v", marks, err)
	}
	if ok, err := DeferInboxMark(w.ctx, w.db, marks[0], "no_display", time.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("defer: %v, %v", ok, err)
	}
	if _, attempts, due := generation(); attempts != 1 || due {
		t.Fatalf("after the defer: attempts %d, due %v", attempts, due)
	}
	mark()
	second, attempts, due := generation()
	if second == first || attempts != 0 || !due {
		t.Errorf("after a refresh: generation %d (was %d), attempts %d, due %v; want a new one, 0, due",
			second, first, attempts, due)
	}
	// The stale mark consumes nothing.
	if ok, err := RetireInboxMark(w.ctx, w.db, marks[0]); err != nil || ok {
		t.Errorf("a retire with the old generation: %v, %v", ok, err)
	}
	if ok, err := GiveUpInboxMark(w.ctx, w.db, marks[0], "no_display"); err != nil || ok {
		t.Errorf("a give-up with the old generation: %v, %v", ok, err)
	}
	if n := w.count(`SELECT gave_up_total FROM book_request_matcher`); n != 0 {
		t.Errorf("gave_up_total %d after a stale give-up", n)
	}
}

// errRollback rolls a test transaction back on purpose.
var errRollback = errors.New("rolled back on purpose")

// MarkBookVariantsDirty, the mark every book writer already sends in its own
// transaction, marks the request inbox in the same statement chain.
func TestBookVariantMarkAlsoMarksTheInbox(t *testing.T) {
	w := newRequestWorld(t)
	if err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
		return MarkBookVariantsDirty(w.ctx, tx, 2_000_000_200, 2_000_000_201, 2_000_000_200)
	}); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM book_request_inbox WHERE book_id IN (2000000200, 2000000201)`); n != 2 {
		t.Errorf("%d inbox marks, want 2", n)
	}
	// A rolled-back writer leaves no mark.
	_ = w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
		if err := MarkBookVariantsDirty(w.ctx, tx, 2_000_000_202); err != nil {
			return err
		}
		return errRollback
	})
	if n := w.count(`SELECT count(*) FROM book_request_inbox WHERE book_id = 2000000202`); n != 0 {
		t.Error("a rolled-back mark stayed")
	}
}
