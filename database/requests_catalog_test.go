package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gopds-api/internal/requestmatch"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The read queries of book requests (plans/2026-12-09-mom-buy-plan.md, Task
// 1.2) against a real PostgreSQL: resolving a free-text author to author
// entities, the fuzzy catalog check behind the request form, and the exact
// pass's candidates.

type requestCatalogFixture struct{ *authorSchemaFixture }

func requestCatalogSchema(t *testing.T) *requestCatalogFixture {
	return &requestCatalogFixture{withAuthorSchemaTx(t)}
}

// entity is a live author entity whose names are the search keys, each
// counted with books.
func (f *requestCatalogFixture) entity(display string, books int, names ...string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.exec(`INSERT INTO author_entity (id, kind, display_name, sort_name, search_key)
		VALUES (?, 'person', ?, ?, ?)`, id, display, display, names[0])
	for _, name := range names {
		f.exec(`INSERT INTO author_entity_name (entity_id, search_key, books) VALUES (?, ?, ?)`, id, name, books)
	}
	return id
}

// catalogBookSpec is what a fixture book differs by.
type catalogBookSpec struct {
	lang       string
	unapproved bool
	duplicate  bool
	entities   []uuid.UUID
}

// catalogBook is a book of the title, visible and Russian unless told
// otherwise, with one author line per name, every line linked to the given
// entities.
func (f *requestCatalogFixture) catalogBook(title string, names []string, opts ...func(*catalogBookSpec)) int64 {
	f.t.Helper()
	spec := catalogBookSpec{lang: "ru"}
	for _, o := range opts {
		o(&spec)
	}
	id := f.book()
	f.exec(`UPDATE opds_catalog_book SET title = ?, lang = ?, approved = ?, duplicate_hidden = ? WHERE id = ?`,
		title, spec.lang, !spec.unapproved, spec.duplicate, id)
	for pos, name := range names {
		var entities interface{}
		if len(spec.entities) > 0 {
			ids := make([]string, 0, len(spec.entities))
			for _, e := range spec.entities {
				ids = append(ids, e.String())
			}
			entities = pg.Array(ids)
		}
		f.exec(`INSERT INTO book_author_display
			(book_id, position, display, sort_key, search_key, source, credit_id, entity_ids)
			VALUES (?, ?, ?, ?, public.search_normalize(?), 'layer', ?, ?::uuid[])`,
			id, pos, name, name, name, id*10+int64(pos), entities)
	}
	return id
}

func inLang(lang string) func(*catalogBookSpec) { return func(s *catalogBookSpec) { s.lang = lang } }
func unapproved(s *catalogBookSpec)             { s.unapproved = true }
func hiddenDuplicate(s *catalogBookSpec)        { s.duplicate = true }
func linkedTo(ids ...uuid.UUID) func(*catalogBookSpec) {
	return func(s *catalogBookSpec) { s.entities = ids }
}

func hitIDs(hits []CatalogHit) []int64 {
	out := make([]int64, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.BookID)
	}
	return out
}

func TestResolveAuthorEntitiesWordOrder(t *testing.T) {
	f := requestCatalogSchema(t)
	salnikov := f.entity("Алексей Сальников", 4, "алексей сальников", "сальников алексей борисович")
	other := f.entity("Алексей Сальцев", 9, "алексей сальцев")

	got, err := ResolveAuthorEntities(context.Background(), f.tx, requestmatch.Persons("Сальников Алексей"))
	require.NoError(t, err)
	assert.Contains(t, got, salnikov)
	assert.NotContains(t, got, other)

	got, err = ResolveAuthorEntities(context.Background(), f.tx, requestmatch.Persons("Алексей Борисович Сальников"))
	require.NoError(t, err)
	assert.Contains(t, got, salnikov, "three words in another order")

	got, err = ResolveAuthorEntities(context.Background(), f.tx, nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestResolveAuthorEntitiesFollowsMerge(t *testing.T) {
	f := requestCatalogSchema(t)
	live := f.entity("Квазимодо Нотрдамский", 3, "квазимодо нотрдамский")
	middle := f.entity("Квазимодо Н.", 2, "квазимодо н")
	old := f.entity("Квазимодо Нотрдамскiй", 1, "квазимодо нотрдамскiй")
	f.exec(`UPDATE author_entity SET merged_into = ? WHERE id = ?`, live, middle)
	f.exec(`UPDATE author_entity SET merged_into = ? WHERE id = ?`, middle, old)

	got, err := ResolveAuthorEntities(context.Background(), f.tx, requestmatch.Persons("Квазимодо Нотрдамскiй"))
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{live}, got, "a merged entity resolves to the live one, through a chain")
}

func TestResolveAuthorEntitiesCapsNamesakes(t *testing.T) {
	f := requestCatalogSchema(t)
	var byBooks []uuid.UUID
	for books := 7; books >= 1; books-- {
		byBooks = append(byBooks, f.entity(fmt.Sprintf("Квазиморданов %d", books), books, "квазиморданов"))
	}
	got, err := ResolveAuthorEntities(context.Background(), f.tx, requestmatch.Persons("Квазиморданов"))
	require.NoError(t, err)
	assert.Equal(t, byBooks[:5], got, "the five namesakes with the most books, most first")
}

func TestCatalogCandidatesTypo(t *testing.T) {
	f := requestCatalogSchema(t)
	berlin := f.catalogBook("Берлин, Аденауэрплатц", []string{"Владимир Сорокин"})
	other := f.catalogBook("Берлин, Аденауэрплатц", []string{"Пётр Иванов"})
	english := f.catalogBook("Берлин, Аденауэрплатц", []string{"Владимир Сорокин"}, inLang("en"))
	far := f.catalogBook("Берлинская лазурь", []string{"Владимир Сорокин"})
	// Similarity 0.35: past the trigram operator's 0.3, short of the floor.
	oneWord := f.catalogBook("Берлин", []string{"Владимир Сорокин"})

	hits, err := RequestCatalogCandidates(context.Background(), f.tx, "Берлин. Аденауэрплац",
		requestmatch.Persons("Владимир Сорокин"), "ru", 3)
	require.NoError(t, err)
	ids := hitIDs(hits)
	assert.Contains(t, ids, berlin)
	assert.NotContains(t, ids, other, "another author")
	assert.NotContains(t, ids, english, "another language")
	assert.NotContains(t, ids, far, "a title too far")
	assert.NotContains(t, ids, oneWord, "a title sharing one word stays under the floor")
	for _, h := range hits {
		if h.BookID == berlin {
			assert.Equal(t, "Берлин, Аденауэрплатц", h.Title)
			assert.Equal(t, "Владимир Сорокин", h.Authors)
			assert.Equal(t, "ru", h.Lang)
			assert.Greater(t, h.Similarity, 0.5)
		}
	}

	hits, err = RequestCatalogCandidates(context.Background(), f.tx, "Берлин. Аденауэрплац", nil, "", 3)
	require.NoError(t, err)
	assert.Subset(t, hitIDs(hits), []int64{berlin, other, english}, "no author and no language: every edition")
	assert.LessOrEqual(t, len(hits), 3)
}

func TestCatalogCandidatesVisibleOnly(t *testing.T) {
	f := requestCatalogSchema(t)
	visible := f.catalogBook("Оккульттрегер", []string{"Алексей Сальников"})
	hidden := f.catalogBook("Оккульттрегер", []string{"Алексей Сальников"}, hiddenDuplicate)
	waiting := f.catalogBook("Оккульттрегер", []string{"Алексей Сальников"}, unapproved)

	hits, err := RequestCatalogCandidates(context.Background(), f.tx, "Оккульттрегер",
		requestmatch.Persons("Сальников"), "", 10)
	require.NoError(t, err)
	ids := hitIDs(hits)
	assert.Contains(t, ids, visible)
	assert.NotContains(t, ids, hidden)
	assert.NotContains(t, ids, waiting)
}

func TestCatalogExactCandidates(t *testing.T) {
	f := requestCatalogSchema(t)
	bulgakov := f.entity("Михаил Булгаков", 3, "михаил булгаков")
	tagged := f.catalogBook("Мастер и Маргарита [litres]", //nolint:misspell // a catalog tag
		[]string{"Михаил Булгаков"}, linkedTo(bulgakov))
	longer := f.catalogBook("Мастер и Маргарита. Роман", []string{"Михаил Булгаков"})
	hidden := f.catalogBook("Мастер и Маргарита", []string{"Михаил Булгаков"}, hiddenDuplicate)
	unrelated := f.catalogBook("Маргарита и Мастер", []string{"Михаил Булгаков"})

	r := requestmatch.NewRequest("Мастер и Маргарита", "Булгаков", "ru", nil)
	books, err := RequestCatalogExact(context.Background(), f.tx, &r, 500)
	require.NoError(t, err)
	byID := map[int64]requestmatch.Book{}
	for _, b := range books {
		byID[b.ID] = b
	}
	require.Contains(t, byID, tagged)
	require.Contains(t, byID, longer, "a prefix candidate; the rule decides")
	assert.NotContains(t, byID, hidden)
	assert.NotContains(t, byID, unrelated)

	got := byID[tagged]
	assert.True(t, got.Visible)
	assert.Equal(t, "ru", got.Lang)
	assert.Equal(t, []uuid.UUID{bulgakov}, got.EntityIDs)
	assert.Equal(t, []string{"михаил булгаков"}, got.NameKeys)
	assert.Equal(t, requestmatch.VerdictName, requestmatch.Match(&r, &got))
	l := byID[longer]
	assert.Equal(t, requestmatch.VerdictNone, requestmatch.Match(&r, &l))

	empty := requestmatch.NewRequest("Без названия", "Булгаков", "ru", nil)
	books, err = RequestCatalogExact(context.Background(), f.tx, &empty, 500)
	require.NoError(t, err)
	assert.Empty(t, books, "a request whose title may not match reads nothing")
}

// planIndexes collects every index an EXPLAIN (FORMAT JSON) plan names.
func planIndexes(node map[string]any, out map[string]bool) {
	if name, ok := node["Index Name"].(string); ok {
		out[name] = true
	}
	if children, ok := node["Plans"].([]any); ok {
		for _, child := range children {
			if m, ok := child.(map[string]any); ok {
				planIndexes(m, out)
			}
		}
	}
}

// explainIndexes is the set of indexes the planner uses for the query when a
// sequential scan is priced out, as it is on the catalog: the fixture's few
// rows would otherwise make a scan the cheaper plan.
func explainIndexes(t *testing.T, tx *pg.Tx, query string, params ...any) map[string]bool {
	t.Helper()
	_, err := tx.Exec(`SET LOCAL enable_seqscan = off`)
	require.NoError(t, err)
	var raw string
	_, err = tx.QueryOne(pg.Scan(&raw), "EXPLAIN (FORMAT JSON) "+query, params...)
	require.NoError(t, err)
	var plans []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &plans))
	out := map[string]bool{}
	planIndexes(plans[0]["Plan"].(map[string]any), out)
	return out
}

func TestRequestTitleAuthors(t *testing.T) {
	f := requestCatalogSchema(t)
	ctx := context.Background()
	// A title no real catalog holds: the shared test database has one.
	const title = "Квазиморданова ледяная королева"
	ivanova := f.catalogBook(title, []string{"Анна Квазимордова"})
	f.catalogBook(title+" [СИ]", []string{"Анна Квазимордова"})
	f.catalogBook(title+". Книга вторая", []string{"Мария Квазимордова"})
	f.catalogBook(title, []string{"Mary Kvazimordova"}, inLang("en"))
	f.catalogBook(title, []string{"Ольга Квазимордова"}, hiddenDuplicate)

	r := requestmatch.NewRequest(title, "", "ru", nil)
	sets, err := RequestTitleAuthors(ctx, f.tx, &r, 50)
	require.NoError(t, err)
	assert.Len(t, sets, 1, "two editions of one author; the sequel, the English and the hidden book do not count")
	r.TitleAuthors = sets
	books, err := RequestCatalogExact(ctx, f.tx, &r, 50)
	require.NoError(t, err)
	for _, b := range books {
		if b.ID == ivanova {
			assert.Equal(t, requestmatch.VerdictTitleOnly, requestmatch.Match(&r, &b))
		}
	}

	f.catalogBook(title, []string{"Мария Квазимордова"})
	sets, err = RequestTitleAuthors(ctx, f.tx, &r, 50)
	require.NoError(t, err)
	assert.Len(t, sets, 2, "a second author makes the title ambiguous")

	sets, err = RequestTitleAuthors(ctx, f.tx, &r, 3)
	require.NoError(t, err)
	assert.Nil(t, sets, "more books than read: unknown, not one author")
}

// queryRecorder keeps every statement a database handle sends, formatted
// with its parameters as the server receives it.
type queryRecorder struct {
	mu      sync.Mutex
	queries []string
}

func (r *queryRecorder) BeforeQuery(ctx context.Context, e *pg.QueryEvent) (context.Context, error) {
	if q, err := e.FormattedQuery(); err == nil {
		r.mu.Lock()
		r.queries = append(r.queries, string(q))
		r.mu.Unlock()
	}
	return ctx, nil
}

func (r *queryRecorder) AfterQuery(context.Context, *pg.QueryEvent) error { return nil }

// catalogReads takes the recorded SELECTs that read books (not a test's own
// EXPLAIN of them), and forgets everything recorded so far.
func (r *queryRecorder) catalogReads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, q := range r.queries {
		if strings.HasPrefix(strings.TrimSpace(q), "SELECT") && strings.Contains(q, "FROM opds_catalog_book") {
			out = append(out, q)
		}
	}
	r.queries = nil
	return out
}

// recordedCatalogSchema is requestCatalogSchema on a transaction whose
// statements are recorded. The hook sits on a copy of the handle, so other
// tests' statements are not recorded.
func recordedCatalogSchema(t *testing.T) (*requestCatalogFixture, *queryRecorder) {
	t.Helper()
	requireDatabase(t)
	hooked := db.WithParam("request_catalog_recorder", true)
	rec := &queryRecorder{}
	hooked.AddQueryHook(rec)
	tx, err := hooked.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	next := authorSchemaIDBase
	return &requestCatalogFixture{&authorSchemaFixture{t: t, tx: tx, next: &next}}, rec
}

// fuzzyPredicate and exactPredicate tell the two reads of the request form's
// check apart in a recorded statement.
const (
	fuzzyPredicate = "public.search_normalize(b.title) % public.search_normalize("
	exactPredicate = "public.search_normalize(b.title) = public.search_normalize("
)

// TestCatalogCandidatesShortInputSkipsFuzzy: a title whose normalised form
// has no word of fuzzyMinWord letters or digits is looked up by equality
// only; the trigram read is never sent. Punctuation and invisible characters
// do not make a short title long.
func TestCatalogCandidatesShortInputSkipsFuzzy(t *testing.T) {
	f, rec := recordedCatalogSchema(t)
	ctx := context.Background()
	short := f.catalogBook("Ыщ", []string{"Анна Квазимордова"})
	for _, title := range []string{"и", "а", "a", "1", "И!!!", "и\u200Bи\u200Bи\u200Bи", "Дом", "О.н.о", "ыщ!", "Ыщ"} {
		rec.catalogReads()
		hits, err := RequestCatalogCandidates(ctx, f.tx, title, nil, "", 3)
		require.NoError(t, err, title)
		reads := rec.catalogReads()
		require.Len(t, reads, 1, "%q: one read", title)
		assert.NotContains(t, reads[0], fuzzyPredicate, "%q must not reach the trigram read", title)
		assert.Contains(t, reads[0], exactPredicate, title)
		if strings.HasPrefix(strings.ToLower(title), "ыщ") {
			require.NotEmpty(t, hits, title)
			assert.Equal(t, short, hits[0].BookID)
			assert.Equal(t, 1.0, hits[0].Similarity)
		}
	}

	rec.catalogReads()
	_, err := RequestCatalogCandidates(ctx, f.tx, "Дом у озера", nil, "", 3)
	require.NoError(t, err)
	reads := rec.catalogReads()
	require.Len(t, reads, 1)
	assert.Contains(t, reads[0], fuzzyPredicate, "a word of five letters is enough for the trigram read")
}

// TestCatalogCandidatesFallsBackOnDeadline: the trigram read runs under a
// statement deadline; past it the check answers from the exact read. It runs
// on the pool, as the form calls it (a timed-out statement costs go-pg its
// connection), over the shared catalog, reading only.
func TestCatalogCandidatesFallsBackOnDeadline(t *testing.T) {
	requireDatabase(t)
	ctx := context.Background()
	pool := db.WithParam("request_catalog_recorder", true)
	rec := &queryRecorder{}
	pool.AddQueryHook(rec)

	deadline := catalogCandidateDeadline
	catalogCandidateDeadline = time.Millisecond // a common title over the shared catalog takes far longer
	t.Cleanup(func() { catalogCandidateDeadline = deadline })
	hits, err := RequestCatalogCandidates(ctx, pool, "Война и мир", nil, "", 3)
	require.NoError(t, err)
	reads := rec.catalogReads()
	require.Len(t, reads, 2, "the trigram read, then the exact one")
	assert.Contains(t, reads[0], fuzzyPredicate)
	assert.Contains(t, reads[1], exactPredicate)
	for _, h := range hits {
		assert.Equal(t, 1.0, h.Similarity, "every hit comes from the exact read")
	}

	catalogCandidateDeadline = deadline
	var timeout string
	_, err = pool.QueryOne(pg.Scan(&timeout), `SHOW statement_timeout`)
	require.NoError(t, err, "the pool works after the dropped connection")
	assert.NotEqual(t, "1ms", timeout, "the deadline stays inside the check")
}

// TestCatalogCandidatesSettingsStayInside: inside a caller's transaction the
// check's threshold and deadline end with it, and the transaction goes on.
func TestCatalogCandidatesSettingsStayInside(t *testing.T) {
	f := requestCatalogSchema(t)
	read := func(q string) string {
		var v string
		_, err := f.tx.QueryOne(pg.Scan(&v), q)
		require.NoError(t, err, q)
		return v
	}
	// Load pg_trgm first: on a fresh connection its setting is not defined
	// until the extension's library is.
	read(`SELECT similarity('a', 'b')::text`)
	threshold := read(`SELECT coalesce(current_setting('pg_trgm.similarity_threshold', true), '')`)
	timeout := read(`SHOW statement_timeout`)
	_, err := RequestCatalogCandidates(context.Background(), f.tx, "Берлин. Аденауэрплац", nil, "", 3)
	require.NoError(t, err)
	assert.Equal(t, threshold, read(`SELECT coalesce(current_setting('pg_trgm.similarity_threshold', true), '')`))
	assert.Equal(t, timeout, read(`SHOW statement_timeout`))
}

// explainIssued explains each statement as it was sent, with sequential scans
// off, and returns the indexes the plans use.
func explainIssued(t *testing.T, tx *pg.Tx, queries []string) map[string]bool {
	t.Helper()
	require.NotEmpty(t, queries, "no statement was recorded")
	out := map[string]bool{}
	for _, q := range queries {
		for name := range explainIndexes(t, tx, q) {
			out[name] = true
		}
	}
	return out
}

// TestCatalogCandidatesUsesIndex explains what RequestCatalogCandidates sends,
// not a constant: a rewrite of the public call shows up here.
func TestCatalogCandidatesUsesIndex(t *testing.T) {
	f, rec := recordedCatalogSchema(t)
	ctx := context.Background()
	_, err := RequestCatalogCandidates(ctx, f.tx, "Берлин. Аденауэрплац", nil, "", 3)
	require.NoError(t, err)
	fuzzy := rec.catalogReads()
	used := explainIssued(t, f.tx, fuzzy)
	assert.True(t, used["idx_book_title_search_norm_trgm"], "indexes used: %v", used)

	_, err = RequestCatalogCandidates(ctx, f.tx, "Дом", nil, "", 3)
	require.NoError(t, err)
	used = explainIssued(t, f.tx, rec.catalogReads())
	assert.True(t, used["idx_book_title_search_norm_pattern"], "the exact read of a short title: %v", used)
}

// TestCatalogExactUsesIndex explains what RequestCatalogExact sends.
func TestCatalogExactUsesIndex(t *testing.T) {
	f, rec := recordedCatalogSchema(t)
	r := requestmatch.NewRequest("Мастер и Маргарита", "", "ru", nil)
	_, err := RequestCatalogExact(context.Background(), f.tx, &r, 500)
	require.NoError(t, err)
	used := explainIssued(t, f.tx, rec.catalogReads())
	assert.True(t, used["idx_book_title_search_norm_pattern"], "indexes used: %v", used)
}
