package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopds-api/internal/authornorm"
	"gopds-api/internal/requestmatch"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// The catalog reads of book requests (plans/2026-12-09-mom-buy-plan.md):
// resolving a request's free-text author to author entities, the fuzzy check
// behind the request form, and the candidates of the exact pass the matcher
// runs for a new request. They only read.

// Bounds of the reads.
const (
	// maxPermutedTokens is the most words of one person whose every order is
	// tried: four words make 24 keys. A longer name is tried as written.
	maxPermutedTokens = 4
	// namesakesPerPerson keeps a surname alone from pulling in every
	// namesake: the entities with the most books win.
	namesakesPerPerson = 5
	// mergeDepth bounds a walk along merged_into; a chain is a few links.
	mergeDepth = 16
	// catalogCandidateRows is how many titles the fuzzy check reads before
	// the author and the language filter them.
	catalogCandidateRows = 50
	// catalogCandidateSimilarity is the trigram similarity a title must
	// reach: a dropped or doubled letter keeps a title well above it, another
	// title sharing a word does not reach it.
	catalogCandidateSimilarity = 0.5
)

// The request form's check: which titles may take the trigram read, and how
// long it may run.
const (
	// fuzzyMinWord is the information floor: the trigram read needs a word of
	// at least this many letters or digits in the normalised title. A shorter
	// title shares its trigrams with a large part of the catalog (on the
	// 561 450-book copy «и» took 1.8 s warm, «Дом» 0.4 s), so it is looked up
	// by equality alone, which the pattern index answers in milliseconds.
	fuzzyMinWord = 4
	// catalogCheckSavepoint scopes the read's settings inside a caller's
	// transaction.
	catalogCheckSavepoint = "request_catalog_check"
)

// catalogCandidateDeadline is the statement deadline of the trigram read. A
// common word over the whole catalog can run near it; past it the check
// answers from the exact read. A variable so that a test can shorten it.
var catalogCandidateDeadline = time.Second

// resolveAuthorEntitiesSQL finds the live entities one person names: entities
// with a name equal to one of the keys (?0, the person's words in every
// order), followed along merged_into to the entity that is live now, ranked
// by the books of the matched name, at most ?1; the walk stops after ?2 links.
const resolveAuthorEntitiesSQL = `
WITH RECURSIVE named AS (
    SELECT n.entity_id, max(n.books) AS books
    FROM author_entity_name AS n
    WHERE n.search_key = ANY (?0::text[])
    GROUP BY n.entity_id
),
chain (start_id, id, depth) AS (
    SELECT named.entity_id, named.entity_id, 0 FROM named
    UNION ALL
    SELECT chain.start_id, e.merged_into, chain.depth + 1
    FROM chain
    JOIN author_entity AS e ON e.id = chain.id
    WHERE e.merged_into IS NOT NULL AND chain.depth < ?2
)
SELECT chain.id::text AS id, max(named.books) AS books
FROM chain
JOIN author_entity AS live ON live.id = chain.id AND live.merged_into IS NULL
JOIN named ON named.entity_id = chain.start_id
GROUP BY chain.id
ORDER BY books DESC, chain.id
LIMIT ?1`

type resolvedEntityRow struct {
	ID    string `pg:"id"`
	Books int    `pg:"books"`
}

// ResolveAuthorEntities resolves a request's persons to the live author
// entities that carry one of their names, the words in any order. Each person
// brings at most five entities, those with the most books first; the result
// keeps that order across persons, without repeats.
func ResolveAuthorEntities(ctx context.Context, db pg.DBI, persons []requestmatch.Person) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, p := range persons {
		keys := personKeys(p.Tokens)
		if len(keys) == 0 {
			continue
		}
		var rows []resolvedEntityRow
		if _, err := db.QueryContext(ctx, &rows, resolveAuthorEntitiesSQL, pg.Array(keys), namesakesPerPerson, mergeDepth); err != nil {
			return nil, fmt.Errorf("resolving a request author: %w", err)
		}
		for _, r := range rows {
			id, err := uuid.Parse(r.ID)
			if err != nil {
				return nil, fmt.Errorf("resolving a request author: entity id %q: %w", r.ID, err)
			}
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out, nil
}

// personKeys is the person's words joined in every order, or as written when
// there are too many words to permute.
func personKeys(tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	if len(tokens) > maxPermutedTokens {
		return []string{strings.Join(tokens, " ")}
	}
	var keys []string
	var permute func(prefix, rest []string)
	permute = func(prefix, rest []string) {
		if len(rest) == 0 {
			key := strings.Join(prefix, " ")
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
			return
		}
		for i := range rest {
			next := slices.Concat(rest[:i:i], rest[i+1:])
			permute(append(slices.Clone(prefix), rest[i]), next)
		}
	}
	permute(nil, tokens)
	return keys
}

// CatalogHit is a catalog book the request form shows the reader before a
// request is sent: «похоже, она уже есть».
type CatalogHit struct {
	BookID       int64
	Title        string
	Authors      string
	Lang         string
	RegisterDate time.Time
	Similarity   float64
}

// requestCatalogCandidatesSQL reads the visible books whose normalised title
// is trigram-similar to ?0, closest first, at most ?1, with their language,
// author line and name keys. The % operator is what the trigram index
// (idx_book_title_search_norm_trgm) serves. It runs with
// pg_trgm.similarity_threshold at catalogCandidateSimilarity: the floor is
// applied by the index scan itself, which is also what keeps a common word
// cheap.
const requestCatalogCandidatesSQL = `
SELECT b.id AS book_id, b.title, coalesce(b.lang, '') AS lang, b.registerdate,
    similarity(public.search_normalize(b.title), public.search_normalize(?0::text)) AS similarity,
    coalesce((SELECT string_agg(d.display, ', ' ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.display <> ''), '') AS authors,
    (SELECT array_agg(d.search_key ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.search_key <> '') AS name_keys
FROM opds_catalog_book AS b
WHERE public.search_normalize(b.title) % public.search_normalize(?0::text)
    AND coalesce(b.approved, false)
    AND NOT coalesce(b.duplicate_hidden, false)
ORDER BY public.search_normalize(b.title) <-> public.search_normalize(?0::text), b.id
LIMIT ?1`

// requestCatalogShortSQL is the exact read of the request form's check: the
// visible books whose normalised title equals ?0's, by id, at most ?1, as
// requestCatalogCandidatesSQL returns them. The pattern index
// (idx_book_title_search_norm_pattern) serves the equality.
const requestCatalogShortSQL = `
SELECT b.id AS book_id, b.title, coalesce(b.lang, '') AS lang, b.registerdate,
    similarity(public.search_normalize(b.title), public.search_normalize(?0::text)) AS similarity,
    coalesce((SELECT string_agg(d.display, ', ' ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.display <> ''), '') AS authors,
    (SELECT array_agg(d.search_key ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.search_key <> '') AS name_keys
FROM opds_catalog_book AS b
WHERE public.search_normalize(b.title) = public.search_normalize(?0::text)
    AND coalesce(b.approved, false)
    AND NOT coalesce(b.duplicate_hidden, false)
ORDER BY b.id
LIMIT ?1`

type catalogCandidateRow struct {
	BookID       int64     `pg:"book_id"`
	Title        string    `pg:"title"`
	Lang         string    `pg:"lang"`
	RegisterDate time.Time `pg:"registerdate"`
	Similarity   float64   `pg:"similarity"`
	Authors      string    `pg:"authors"`
	NameKeys     []string  `pg:"name_keys,array"`
}

// RequestCatalogCandidates is the check behind the request form: the visible
// books whose title is close to the asked one (a dropped letter or another
// punctuation still finds it), by one of the asked persons when any are
// given, in the asked language when one is given, closest first, at most
// limit.
//
// A title under the information floor (fuzzyMinWord) is looked up by
// equality only. The trigram read runs under catalogCandidateDeadline; past
// it the exact read answers. Call it on the pool: go-pg drops a connection
// whose statement timed out, and inside a caller's transaction that ends the
// transaction.
func RequestCatalogCandidates(
	ctx context.Context, db pg.DBI, title string, persons []requestmatch.Person, lang string, limit int,
) ([]CatalogHit, error) {
	if limit <= 0 || longestWord(authornorm.SearchKey(title)) == 0 {
		return nil, nil
	}
	var rows []catalogCandidateRow
	var err error
	if longestWord(authornorm.SearchKey(title)) >= fuzzyMinWord {
		rows, err = fuzzyCandidates(ctx, db, title)
		if sqlState(err) == "57014" && ctx.Err() == nil {
			rows, err = exactCandidates(ctx, db, title)
		}
	} else {
		rows, err = exactCandidates(ctx, db, title)
	}
	if err != nil {
		return nil, fmt.Errorf("reading catalog candidates of a request: %w", err)
	}
	var hits []CatalogHit
	for _, r := range rows {
		if !requestmatch.SameLanguage(lang, r.Lang) || !personsNameAny(persons, r.NameKeys) {
			continue
		}
		hits = append(hits, CatalogHit{BookID: r.BookID, Title: r.Title, Authors: r.Authors, Lang: r.Lang,
			RegisterDate: r.RegisterDate, Similarity: r.Similarity})
		if len(hits) == limit {
			break
		}
	}
	return hits, nil
}

// longestWord is the most letters and digits in a row in s: what pg_trgm
// makes trigrams of. Any other character, an invisible one included, breaks
// a run.
func longestWord(s string) int {
	best, run := 0, 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			run++
			best = max(best, run)
			continue
		}
		run = 0
	}
	return best
}

// exactCandidates is the equality read.
func exactCandidates(ctx context.Context, db pg.DBI, title string) ([]catalogCandidateRow, error) {
	var rows []catalogCandidateRow
	_, err := db.QueryContext(ctx, &rows, requestCatalogShortSQL, title, catalogCandidateRows)
	return rows, err
}

// fuzzyCandidates is the trigram read, with its threshold and its deadline
// set for it alone.
func fuzzyCandidates(ctx context.Context, db pg.DBI, title string) ([]catalogCandidateRow, error) {
	var rows []catalogCandidateRow
	err := withLocalSettings(ctx, db, func(tx pg.DBI) error {
		if _, err := tx.ExecContext(ctx, `SELECT set_config('pg_trgm.similarity_threshold', ?, true),
			set_config('statement_timeout', ?, true)`,
			strconv.FormatFloat(catalogCandidateSimilarity, 'f', -1, 64),
			strconv.FormatInt(max(1, catalogCandidateDeadline.Milliseconds()), 10)); err != nil {
			return err
		}
		_, err := tx.QueryContext(ctx, &rows, requestCatalogCandidatesSQL, title, catalogCandidateRows)
		return err
	})
	return rows, err
}

// withLocalSettings runs fn where settings made with set_config(…, true) end
// with it: in a transaction of its own on a pool, or in a savepoint rolled
// back afterwards inside a caller's transaction. fn only reads.
func withLocalSettings(ctx context.Context, db pg.DBI, fn func(pg.DBI) error) error {
	tx, inCaller := db.(*pg.Tx)
	if !inCaller {
		return db.RunInTransaction(ctx, func(tx *pg.Tx) error { return fn(tx) })
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT "+catalogCheckSavepoint); err != nil {
		return err
	}
	err := fn(tx)
	cleanup := context.WithoutCancel(ctx)
	if _, rbErr := tx.ExecContext(cleanup, "ROLLBACK TO SAVEPOINT "+catalogCheckSavepoint); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	_, relErr := tx.ExecContext(cleanup, "RELEASE SAVEPOINT "+catalogCheckSavepoint)
	return errors.Join(err, relErr)
}

// personsNameAny is true with no persons, or when one of them is one of the
// names.
func personsNameAny(persons []requestmatch.Person, names []string) bool {
	if len(persons) == 0 {
		return true
	}
	for _, p := range persons {
		if slices.ContainsFunc(names, p.MatchesName) {
			return true
		}
	}
	return false
}

// requestCatalogExactSQL reads the visible books whose normalised title
// starts with the pattern ?0 (a title key and '%'), which the pattern index
// (idx_book_title_search_norm_pattern) serves, at most ?1, with what the
// matching rule reads: language, the entities and the name keys of the
// author line.
const requestCatalogExactSQL = `
SELECT b.id, b.title, coalesce(b.lang, '') AS lang,
    (SELECT array_agg(DISTINCT x::text ORDER BY x::text)
        FROM book_author_display AS d, unnest(d.entity_ids) AS x WHERE d.book_id = b.id) AS entity_ids,
    (SELECT array_agg(d.search_key ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.search_key <> '') AS name_keys
FROM opds_catalog_book AS b
WHERE public.search_normalize(b.title) LIKE ?0::text
    AND coalesce(b.approved, false)
    AND NOT coalesce(b.duplicate_hidden, false)
ORDER BY b.id
LIMIT ?1`

type catalogExactRow struct {
	ID        int64    `pg:"id"`
	Title     string   `pg:"title"`
	Lang      string   `pg:"lang"`
	EntityIDs []string `pg:"entity_ids,array"`
	NameKeys  []string `pg:"name_keys,array"`
}

// RequestCatalogExact reads the candidates of the exact pass for a request:
// the visible books whose normalised title begins with the request's title
// key, at most limit, as the matching rule reads them. The caller applies
// requestmatch.Match. A request whose title may not match reads nothing.
func RequestCatalogExact(ctx context.Context, db pg.DBI, r *requestmatch.Request, limit int) ([]requestmatch.Book, error) {
	// A title key holds only letters, digits and single spaces, so it needs
	// no escaping inside a LIKE pattern; anything else is refused rather than
	// trusted.
	if r.TitleKey == "" || limit <= 0 || strings.ContainsAny(r.TitleKey, `%_\`) {
		return nil, nil
	}
	var rows []catalogExactRow
	if _, err := db.QueryContext(ctx, &rows, requestCatalogExactSQL, r.TitleKey+"%", limit); err != nil {
		return nil, fmt.Errorf("reading exact catalog candidates of a request: %w", err)
	}
	books := make([]requestmatch.Book, 0, len(rows))
	for i := range rows {
		b, err := exactRowBook(&rows[i])
		if err != nil {
			return nil, err
		}
		books = append(books, b)
	}
	return books, nil
}

// RequestTitleAuthors reads, for a request without persons, what the
// title-only rule reads of the catalog: the distinct author sets of the
// visible books under its title key (requestmatch.TitleAuthorSets). Read it
// when the rule runs, after the new book is in the catalog. When more than
// limit books begin with the key, the sets are unknown: nil, which gives no
// title-only verdict.
func RequestTitleAuthors(ctx context.Context, db pg.DBI, r *requestmatch.Request, limit int) ([]requestmatch.AuthorSet, error) {
	_, sets, err := RequestTitleCandidates(ctx, db, r, limit)
	return sets, err
}

// RequestTitleCandidates is RequestTitleAuthors that keeps the books it read:
// the backfill and the sweep of a request without persons propose from them.
// One read of at most limit+1 books; more than limit is unknown (nil, nil).
func RequestTitleCandidates(ctx context.Context, db pg.DBI, r *requestmatch.Request, limit int) (
	books []requestmatch.Book, sets []requestmatch.AuthorSet, err error) {
	books, err = RequestCatalogExact(ctx, db, r, limit+1)
	if err != nil || len(books) > limit {
		return nil, nil, err
	}
	return books, requestmatch.TitleAuthorSets(r, books), nil
}

// CatalogCursor is where a walk over a request's title range stands: the
// last book read, as the pair the pattern index orders by. The zero value is
// the start of the range.
type CatalogCursor struct {
	Title string
	ID    int64
}

// requestCatalogPageSQL is requestCatalogExactSQL after a cursor, in the
// order of idx_book_title_search_norm_pattern (text_pattern_ops: ~<~), then
// by id. ?0 is the pattern, ?1 and ?2 the cursor's title and id, ?3 the
// page size. The redundant n ~>=~ ?1 is what puts the cursor into the index
// condition, so each page starts the index range at the cursor.
const requestCatalogPageSQL = `
SELECT b.id, b.title, coalesce(b.lang, '') AS lang,
    public.search_normalize(b.title) AS norm,
    (SELECT array_agg(DISTINCT x::text ORDER BY x::text)
        FROM book_author_display AS d, unnest(d.entity_ids) AS x WHERE d.book_id = b.id) AS entity_ids,
    (SELECT array_agg(d.search_key ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.search_key <> '') AS name_keys
FROM opds_catalog_book AS b
WHERE public.search_normalize(b.title) LIKE ?0::text
    AND public.search_normalize(b.title) ~>=~ ?1::text
    AND (public.search_normalize(b.title) ~>~ ?1::text OR b.id > ?2)
    AND coalesce(b.approved, false)
    AND NOT coalesce(b.duplicate_hidden, false)
ORDER BY public.search_normalize(b.title) USING ~<~, b.id
LIMIT ?3`

type catalogPageRow struct {
	catalogExactRow
	Norm string `pg:"norm"`
}

// RequestCatalogExactPage reads the next page of a request's candidates
// after the cursor, at most limit. done is a short page: the range is read to
// its end. An empty page is done and gives back the cursor it was given;
// a full page is never done, whatever its books are.
func RequestCatalogExactPage(ctx context.Context, db pg.DBI, r *requestmatch.Request, after CatalogCursor,
	limit int) (books []requestmatch.Book, next CatalogCursor, done bool, err error) {
	if r.TitleKey == "" || limit <= 0 || strings.ContainsAny(r.TitleKey, `%_\`) {
		return nil, after, true, nil
	}
	var rows []catalogPageRow
	if _, err := db.QueryContext(ctx, &rows, requestCatalogPageSQL, r.TitleKey+"%", after.Title, after.ID,
		limit); err != nil {
		return nil, after, false, fmt.Errorf("reading a page of catalog candidates of a request: %w", err)
	}
	books = make([]requestmatch.Book, 0, len(rows))
	for i := range rows {
		b, err := exactRowBook(&rows[i].catalogExactRow)
		if err != nil {
			return nil, after, false, err
		}
		books = append(books, b)
	}
	if len(rows) == 0 {
		return books, after, true, nil
	}
	last := rows[len(rows)-1]
	return books, CatalogCursor{Title: last.Norm, ID: last.ID}, len(rows) < limit, nil
}

// exactRowBook is a candidate row as the matching rule reads it.
func exactRowBook(row *catalogExactRow) (requestmatch.Book, error) {
	b := requestmatch.Book{ID: row.ID, Title: row.Title, Lang: row.Lang, Visible: true, NameKeys: row.NameKeys}
	for _, s := range row.EntityIDs {
		id, err := uuid.Parse(s)
		if err != nil {
			return b, fmt.Errorf("reading catalog candidates: book %d entity %q: %w", row.ID, s, err)
		}
		b.EntityIDs = append(b.EntityIDs, id)
	}
	return b, nil
}
