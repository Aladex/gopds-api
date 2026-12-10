// Command request-match-report measures the book request matching rule
// (internal/requestmatch) on a whole catalog, before anything depends on it
// (plans/2026-12-09-mom-buy-plan.md, Task 1.3). It only reads: every
// connection is read-only.
//
// It loads every visible book, then builds synthetic requests from a sample of
// them, the way a reader would type the book, and reports:
//   - self recall per kind of request: whether the rule finds the book the
//     request was made from, and how many books it matches in all;
//   - how broad the title-only verdict is for requests without an author;
//   - the fuzzy check behind the request form: whether a title with one letter
//     dropped still finds its book among three, and how long it takes;
//   - how fast the rule runs over the catalog against open requests.
//
// The JSON on stdout carries counts only. With -samples, matched pairs with
// their titles and authors go to that directory for a person to judge; it is
// for a local copy of the data and is never committed.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopds-api/database"
	"gopds-api/internal/bookvariants"
	"gopds-api/internal/requestmatch"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

const (
	defaultTimeout = 2 * time.Hour
	// defaultChunk keeps each statement short on a database that serves
	// readers: the catalog is read 25,000 IDs at a time.
	defaultChunk = 25000
	// fuzzyLimit is how many books the request form shows.
	fuzzyLimit = 3
	// pairsPerVerdict is how many matched pairs of each verdict go to the
	// samples directory.
	pairsPerVerdict = 50
	// overFive counts requests that match more than this many books.
	overFive = 5
	// Defaults of the sizes: books requests are made from, books the fuzzy
	// check is measured on, open requests the forward pass is timed with.
	defaultSample  = 3000
	defaultFuzzy   = 300
	defaultForward = 1000
	// minTypoWord is the shortest word a typo is made in.
	minTypoWord = 5
	// samplesDirMode keeps the samples, which name books, to their owner's group.
	samplesDirMode = 0o750
)

// The percentiles a distribution reports, of a hundred.
const (
	percentMedian = 50
	percentHigh   = 95
	percentAll    = 100
)

// The kinds of synthetic request made from one book.
const (
	// variantAsStored is the title and the first author line as the catalog has them.
	variantAsStored = "a_as_stored"
	// variantSurname is the title without its trailing tags, lowercased, and the surname alone.
	variantSurname = "b_surname"
	// variantInitialYo is ё and е swapped in the title, and «И. Фамилия».
	variantInitialYo = "c_initial_yo"
	// variantNoAuthor is the title as stored and no author.
	variantNoAuthor = "d_no_author"
)

var variants = []string{variantAsStored, variantSurname, variantInitialYo, variantNoAuthor}

func main() {
	var (
		addr    = flag.String("host", envOr("GOPDS_POSTGRES_DBHOST", "127.0.0.1:5432"), "database host:port")
		user    = flag.String("user", envOr("GOPDS_POSTGRES_DBUSER", "gopds"), "database user")
		pass    = flag.String("password", os.Getenv("GOPDS_POSTGRES_DBPASS"), "database password")
		name    = flag.String("database", envOr("GOPDS_POSTGRES_DBNAME", "gopds"), "database name")
		chunk   = flag.Int64("chunk", defaultChunk, "book IDs read per statement")
		timeout = flag.Duration("timeout", defaultTimeout, "how long the whole run may take")
		sample  = flag.Int("sample", defaultSample, "books synthetic requests are made from")
		fuzzy   = flag.Int("fuzzy", defaultFuzzy, "books the fuzzy check is measured on")
		forward = flag.Int("forward", defaultForward, "open requests the forward pass is timed with")
		samples = flag.String("samples", "", "directory for matched pairs with titles (local only)")
		emit    = flag.String("emit-requests", "",
			"write synthetic requests (database.NewRequest JSON) from books registered 60 to 30 days ago to this file, and nothing else")
		perVariant = flag.Int("emit-per-variant", defaultEmitPerVariant, "synthetic requests of each variant -emit-requests writes")
	)
	flag.Parse()

	db := pg.Connect(&pg.Options{
		Addr: *addr, User: *user, Password: *pass, Database: *name,
		OnConnect: func(ctx context.Context, conn *pg.Conn) error {
			_, err := conn.ExecContext(ctx, "SET default_transaction_read_only = on")
			return err
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	var err error
	if *emit != "" {
		err = emitRun(ctx, db, *chunk, *emit, *perVariant, os.Stderr)
	} else {
		err = run(ctx, db, *chunk, options{sample: *sample, fuzzy: *fuzzy, forward: *forward}, *samples, os.Stdout, os.Stderr)
	}
	cancel()
	if closeErr := db.Close(); closeErr != nil {
		fmt.Fprintf(os.Stderr, "closing the database: %v\n", closeErr)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "request match report: %v\n", err)
		os.Exit(1)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// run loads the catalog, evaluates the rule and writes the report.
func run(ctx context.Context, db *pg.DB, chunk int64, opt options, samplesDir string, out, progress io.Writer) error {
	started := time.Now()
	c, err := loadCatalog(ctx, db, chunk, progress)
	if err != nil {
		return err
	}
	var pairs *pairWriter
	if samplesDir != "" {
		if pairs, err = newPairWriter(samplesDir); err != nil {
			return err
		}
	}
	d := deps{
		resolve: func(ctx context.Context, persons []requestmatch.Person) ([]uuid.UUID, error) {
			return database.ResolveAuthorEntities(ctx, db, persons)
		},
		check: func(ctx context.Context, title string, persons []requestmatch.Person, lang string, limit int) ([]database.CatalogHit, error) {
			return database.RequestCatalogCandidates(ctx, db, title, persons, lang, limit)
		},
	}
	report, err := evaluate(ctx, c, d, opt, pairs)
	if pairs != nil {
		err = errors.Join(err, pairs.Close())
	}
	if err != nil {
		return err
	}
	report.ElapsedSeconds = time.Since(started).Seconds()
	fmt.Fprintf(progress, "done in %s\n", time.Since(started).Round(time.Millisecond))
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

// catalogBooksSQL reads one chunk of visible books with what the rule reads,
// and the first author line as a reader would type it.
const catalogBooksSQL = `
SELECT b.id, coalesce(b.title, '') AS title, coalesce(b.lang, '') AS lang,
    (SELECT array_agg(DISTINCT x::text ORDER BY x::text)
        FROM book_author_display AS d, unnest(d.entity_ids) AS x WHERE d.book_id = b.id) AS entity_ids,
    (SELECT array_agg(d.search_key ORDER BY d.position)
        FROM book_author_display AS d WHERE d.book_id = b.id AND d.search_key <> '') AS name_keys,
    (SELECT d.display FROM book_author_display AS d
        WHERE d.book_id = b.id AND d.display <> '' ORDER BY d.position LIMIT 1) AS display,
    b.registerdate
FROM opds_catalog_book AS b
WHERE coalesce(b.approved, false) AND NOT coalesce(b.duplicate_hidden, false) AND b.id >= ? AND b.id < ?`

type catalogRow struct {
	ID        int64    `pg:"id"`
	Title     string   `pg:"title"`
	Lang      string   `pg:"lang"`
	EntityIDs []string `pg:"entity_ids,array"`
	NameKeys  []string `pg:"name_keys,array"`
	Display   string   `pg:"display"`
	// RegisterDate is when the scan added the book.
	RegisterDate time.Time `pg:"registerdate"`
}

func loadCatalog(ctx context.Context, db pg.DBI, chunk int64, progress io.Writer) (*catalog, error) {
	var maxID int64
	if _, err := db.QueryOneContext(ctx, pg.Scan(&maxID), `SELECT coalesce(max(id), 0) FROM opds_catalog_book`); err != nil {
		return nil, fmt.Errorf("reading the last book ID: %w", err)
	}
	c := newCatalog()
	for from := int64(0); from <= maxID; from += chunk {
		var rows []catalogRow
		if _, err := db.QueryContext(ctx, &rows, catalogBooksSQL, from, from+chunk); err != nil {
			return nil, fmt.Errorf("reading books %d..%d: %w", from, from+chunk, err)
		}
		for i := range rows {
			r := &rows[i]
			b := catBook{ID: r.ID, Title: r.Title, Lang: r.Lang, NameKeys: r.NameKeys, Display: r.Display,
				Registered: r.RegisterDate}
			for _, s := range r.EntityIDs {
				if id, err := uuid.Parse(s); err == nil {
					b.EntityIDs = append(b.EntityIDs, id)
				}
			}
			c.add(&b)
		}
		fmt.Fprintf(progress, "read to %d: %d books\n", from+chunk, len(c.books))
	}
	return c, nil
}

// catBook is one visible book as the report holds it.
type catBook struct {
	ID        int64
	Title     string
	Lang      string
	EntityIDs []uuid.UUID
	NameKeys  []string
	// Display is the first author line as the site shows it.
	Display string
	// Registered is when the scan added the book.
	Registered time.Time
}

func (b *catBook) rule() requestmatch.Book {
	return requestmatch.Book{ID: b.ID, Title: b.Title, Lang: b.Lang, Visible: true, EntityIDs: b.EntityIDs, NameKeys: b.NameKeys}
}

// catalog is every visible book, indexed by title key.
type catalog struct {
	books []catBook
	byKey map[string][]int
}

func newCatalog() *catalog { return &catalog{byKey: map[string][]int{}} }

func (c *catalog) add(b *catBook) {
	c.books = append(c.books, *b)
	if key, ok := requestmatch.TitleKey(b.Title); ok {
		c.byKey[key] = append(c.byKey[key], len(c.books)-1)
	}
}

// titleAuthorSets is what the title-only rule reads of the catalog for the
// request: the author sets of every book under its title key.
func (c *catalog) titleAuthorSets(r *requestmatch.Request) []requestmatch.AuthorSet {
	holders := c.byKey[r.TitleKey]
	books := make([]requestmatch.Book, 0, len(holders))
	for _, i := range holders {
		books = append(books, c.books[i].rule())
	}
	return requestmatch.TitleAuthorSets(r, books)
}

// withTitleAuthors is the request as the matcher hands it to the rule: one
// without persons carries the catalog's author sets of its title.
func (c *catalog) withTitleAuthors(r *requestmatch.Request) requestmatch.Request {
	out := *r
	if len(out.Persons) == 0 {
		out.TitleAuthors = c.titleAuthorSets(&out)
	}
	return out
}

// match is one book a request matched, by index into the catalog.
type match struct {
	book    int
	verdict requestmatch.Verdict
}

// matches applies the rule to every book of the request's title key. A book
// the rule panics on is counted and passed, never fatal: the catalog is wild.
func (c *catalog) matches(r *requestmatch.Request, panics *int) []match {
	var out []match
	for _, i := range c.byKey[r.TitleKey] {
		b := c.books[i].rule()
		if v := safeMatch(r, &b, panics); v != requestmatch.VerdictNone {
			out = append(out, match{book: i, verdict: v})
		}
	}
	return out
}

func safeMatch(r *requestmatch.Request, b *requestmatch.Book, panics *int) (v requestmatch.Verdict) {
	defer func() {
		if recover() != nil {
			*panics++
			v = requestmatch.VerdictNone
		}
	}()
	return requestmatch.Match(r, b)
}

// synthRequest is a request as a reader might type it for a book.
type synthRequest struct {
	Variant string
	Title   string
	Author  string
	Lang    string
}

var trailingBracket = regexp.MustCompile(`\s*\[[^\[\]]*\]\s*$`)

// perturb makes the four synthetic requests of a book.
func perturb(b *catBook) []synthRequest {
	words := strings.Fields(b.Display)
	surname, initial := "", ""
	if len(words) > 0 {
		surname = words[len(words)-1]
		first, _ := utf8.DecodeRuneInString(words[0])
		initial = string(first) + ". " + surname
	}
	return []synthRequest{
		{Variant: variantAsStored, Title: b.Title, Author: b.Display, Lang: b.Lang},
		{Variant: variantSurname, Title: strings.ToLower(bareTitle(b.Title)), Author: surname, Lang: b.Lang},
		{Variant: variantInitialYo, Title: swapYo(b.Title), Author: initial, Lang: b.Lang},
		{Variant: variantNoAuthor, Title: b.Title, Author: "", Lang: b.Lang},
	}
}

// bareTitle drops the trailing brackets the title key drops, and no others: a
// reader leaves a source tag out but writes «[Том 2]».
func bareTitle(title string) string {
	_, tags, _ := bookvariants.NormalizeTitle(title)
	t := strings.TrimSpace(title)
	for range tags {
		t = strings.TrimSpace(trailingBracket.ReplaceAllString(t, ""))
	}
	return t
}

// swapYo writes ё for е and е for ё, in either case.
func swapYo(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case 'е':
			return 'ё'
		case 'ё':
			return 'е'
		case 'Е':
			return 'Ё'
		case 'Ё':
			return 'Е'
		}
		return r
	}, s)
}

// eligible is whether a book can stand for a request: a title that may match
// and an author line with a surname in it.
func eligible(b *catBook) bool {
	_, ok := requestmatch.TitleKey(b.Title)
	return ok && len(requestmatch.Persons(b.Display)) > 0
}

// dropInnerLetter drops the middle letter of the title's longest word, a
// typo a reader makes; "" when no word has five letters.
func dropInnerLetter(title string) string {
	runes := []rune(title)
	bestStart, bestLen := -1, 0
	for i := 0; i < len(runes); {
		if !unicode.IsLetter(runes[i]) {
			i++
			continue
		}
		j := i
		for j < len(runes) && unicode.IsLetter(runes[j]) {
			j++
		}
		if j-i > bestLen {
			bestStart, bestLen = i, j-i
		}
		i = j
	}
	if bestLen < minTypoWord {
		return ""
	}
	cut := bestStart + bestLen>>1 // the middle letter
	return string(runes[:cut]) + string(runes[cut+1:])
}

// sampleIndexes picks at most want of n positions, spread over all of them:
// every k-th, k rounded up so the picks reach the end of the range.
func sampleIndexes(n, want int) []int {
	if n <= 0 || want <= 0 {
		return nil
	}
	step := (n + want - 1) / want
	var out []int
	for i := 0; i < n && len(out) < want; i += step {
		out = append(out, i)
	}
	return out
}

// dist is a distribution: the median, the 95th percentile and the maximum.
type dist struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	Max float64 `json:"max"`
}

// distOf is the nearest-rank distribution of the values, which it leaves as
// they were.
func distOf(values []float64) dist {
	if len(values) == 0 {
		return dist{}
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := func(p float64) float64 {
		i := int(math.Ceil(p/percentAll*float64(len(sorted)))) - 1
		return sorted[max(0, min(i, len(sorted)-1))]
	}
	return dist{P50: rank(percentMedian), P95: rank(percentHigh), Max: sorted[len(sorted)-1]}
}

// deps are the reads that need a database.
type deps struct {
	resolve func(ctx context.Context, persons []requestmatch.Person) ([]uuid.UUID, error)
	check   func(ctx context.Context, title string, persons []requestmatch.Person, lang string, limit int) ([]database.CatalogHit, error)
}

type options struct {
	sample  int
	fuzzy   int
	forward int
}

// Report is what the command prints: counts, shares and timings only.
type Report struct {
	Books    int                     `json:"books"`
	Eligible int                     `json:"eligible"`
	Sampled  int                     `json:"sampled"`
	Self     map[string]variantStats `json:"self"`
	// Precision is per verdict over every variant.
	Precision map[string]precisionStats `json:"precision"`
	TitleOnly titleOnlyStats            `json:"title_only"`
	Fuzzy     fuzzyStats                `json:"fuzzy"`
	// Forward is the rule alone over the in-memory catalog: no database
	// read, and among the open requests none without an author (every
	// sampled book has one). It is not the matcher's pass time; the plan's
	// Phase 3 dry run measures that.
	Forward        forwardStats `json:"forward_in_memory"`
	RulePanics     int          `json:"rule_panics"`
	ElapsedSeconds float64      `json:"elapsed_seconds"`
}

type variantStats struct {
	Requests int     `json:"requests"`
	Found    int     `json:"found"`
	Recall   float64 `json:"recall"`
	// Candidates is how many books a request matches in all.
	Candidates    dist           `json:"candidates"`
	OverFive      int            `json:"over_five"`
	OverFiveShare float64        `json:"over_five_share"`
	Verdicts      map[string]int `json:"verdicts"`
	// ResolveMS is the time to resolve the request's author to entities.
	ResolveMS dist `json:"resolve_ms"`
	// Precision is per verdict.
	Precision map[string]precisionStats `json:"precision"`
}

// precisionStats scores proposals: a proposal is right when the book has the
// author set of the book the request was made from (requestmatch.SameAuthors)
// or is that book.
type precisionStats struct {
	Proposals int     `json:"proposals"`
	Correct   int     `json:"correct"`
	Precision float64 `json:"precision"`
	// Others leave out the request's own book, which is always right.
	Others          int     `json:"others"`
	OthersCorrect   int     `json:"others_correct"`
	OthersPrecision float64 `json:"others_precision"`
}

// titleOnlyStats are the requests without an author (variant d).
type titleOnlyStats struct {
	Requests       int `json:"requests"`
	SpecificPassed int `json:"specific_passed"`
	// Unambiguous requests' titles the catalog holds under one author set.
	Unambiguous int `json:"unambiguous"`
	// Proposed requests got a title-only verdict.
	Proposed int `json:"proposed"`
	// AbsentWrong requests would get a title-only verdict for another
	// author's book if their own book were not in the catalog;
	// AbsentWrongWithoutSpecific counts the same without SpecificTitle.
	AbsentWrong                int `json:"absent_wrong"`
	AbsentWrongWithoutSpecific int `json:"absent_wrong_without_specific"`
	// Candidates is over the requests that got a title-only verdict.
	Candidates dist `json:"candidates"`
}

type fuzzyStats struct {
	Requests  int     `json:"requests"`
	Skipped   int     `json:"skipped_no_long_word"`
	FoundAt3  int     `json:"found_at_3"`
	Recall    float64 `json:"recall_at_3"`
	LatencyMS dist    `json:"latency_ms"`
}

type forwardStats struct {
	Requests       int     `json:"requests"`
	Books          int     `json:"books"`
	Proposals      int     `json:"proposals"`
	Seconds        float64 `json:"seconds"`
	BooksPerSecond float64 `json:"books_per_second"`
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// evaluate runs every measurement over the catalog. pairs may be nil.
func evaluate(ctx context.Context, c *catalog, d deps, opt options, pairs *pairWriter) (Report, error) {
	report := Report{Books: len(c.books), Self: map[string]variantStats{}}
	var pool []int
	for i := range c.books {
		if eligible(&c.books[i]) {
			pool = append(pool, i)
		}
	}
	report.Eligible = len(pool)
	var sample []int
	for _, i := range sampleIndexes(len(pool), opt.sample) {
		sample = append(sample, pool[i])
	}
	report.Sampled = len(sample)

	open, err := measureSelf(ctx, c, d, sample, &report, pairs)
	if err != nil {
		return report, err
	}
	if err := measureFuzzy(ctx, c, d, sample, opt.fuzzy, &report); err != nil {
		return report, err
	}
	measureForward(c, open, opt.forward, &report)
	return report, nil
}

// selfTally gathers the requests of one variant.
type selfTally struct {
	found      int
	candidates []float64
	resolve    []float64
	verdicts   map[string]int
	precision  map[string]*precisionStats
}

// add scores one proposal.
func (p *precisionStats) add(own, correct bool) {
	p.Proposals++
	if correct {
		p.Correct++
	}
	if !own {
		p.Others++
		if correct {
			p.OthersCorrect++
		}
	}
}

// merge adds another tally's counts.
func (p *precisionStats) merge(o *precisionStats) {
	p.Proposals += o.Proposals
	p.Correct += o.Correct
	p.Others += o.Others
	p.OthersCorrect += o.OthersCorrect
}

// finished is the tally with its shares.
func (p precisionStats) finished() precisionStats {
	if p.Proposals > 0 {
		p.Precision = float64(p.Correct) / float64(p.Proposals)
	}
	if p.Others > 0 {
		p.OthersPrecision = float64(p.OthersCorrect) / float64(p.Others)
	}
	return p
}

// selfRun is one pass of measureSelf.
type selfRun struct {
	c         *catalog
	d         deps
	report    *Report
	pairs     *pairWriter
	tallies   map[string]*selfTally
	open      []requestmatch.Request
	titleOnly []float64
}

// measureSelf runs the four requests of every sampled book against the
// catalog. It returns the as-stored requests, the open requests of the
// forward pass.
func measureSelf(ctx context.Context, c *catalog, d deps, sample []int, report *Report, pairs *pairWriter) ([]requestmatch.Request, error) {
	run := &selfRun{c: c, d: d, report: report, pairs: pairs, tallies: map[string]*selfTally{}}
	for _, v := range variants {
		run.tallies[v] = &selfTally{verdicts: map[string]int{}, precision: map[string]*precisionStats{}}
	}
	for _, i := range sample {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		source := &c.books[i]
		for _, s := range perturb(source) {
			if err := run.one(ctx, source, s); err != nil {
				return nil, err
			}
		}
	}
	overall := map[string]*precisionStats{}
	for _, v := range variants {
		report.Self[v] = run.tallies[v].stats()
		for verdict, p := range run.tallies[v].precision {
			if overall[verdict] == nil {
				overall[verdict] = &precisionStats{}
			}
			overall[verdict].merge(p)
		}
	}
	report.Precision = map[string]precisionStats{}
	for verdict, p := range overall {
		report.Precision[verdict] = p.finished()
	}
	report.TitleOnly.Candidates = distOf(run.titleOnly)
	return run.open, nil
}

// one resolves the request's author, matches it and counts what it found.
func (run *selfRun) one(ctx context.Context, source *catBook, s synthRequest) error {
	t := run.tallies[s.Variant]
	persons := requestmatch.Persons(s.Author)
	var entities []uuid.UUID
	if len(persons) > 0 {
		started := time.Now()
		ids, err := run.d.resolve(ctx, persons)
		if err != nil {
			return fmt.Errorf("resolving the author of a request from book %d: %w", source.ID, err)
		}
		t.resolve = append(t.resolve, ms(time.Since(started)))
		entities = ids
	}
	asked := requestmatch.NewRequest(s.Title, s.Author, s.Lang, entities)
	r := run.c.withTitleAuthors(&asked)
	found := run.c.matches(&r, &run.report.RulePanics)
	t.candidates = append(t.candidates, float64(len(found)))
	sourceBook := source.rule()
	titleOnly := false
	for _, m := range found {
		t.verdicts[string(m.verdict)]++
		titleOnly = titleOnly || m.verdict == requestmatch.VerdictTitleOnly
		book := run.c.books[m.book].rule()
		own := book.ID == source.ID
		if t.precision[string(m.verdict)] == nil {
			t.precision[string(m.verdict)] = &precisionStats{}
		}
		t.precision[string(m.verdict)].add(own, own || requestmatch.SameAuthors(&sourceBook, &book))
		if own {
			t.found++
		} else if run.pairs != nil {
			if err := run.pairs.write(s, source, &run.c.books[m.book], m.verdict); err != nil {
				return err
			}
		}
	}
	switch s.Variant {
	case variantAsStored:
		run.open = append(run.open, r)
	case variantNoAuthor:
		run.countTitleOnly(&r, &sourceBook, titleOnly, len(found))
	}
	return nil
}

// countTitleOnly counts a request without an author: whether the gates let
// it through, and what it would be offered if its book were not in the
// catalog yet, the case a reader asks for.
func (run *selfRun) countTitleOnly(r *requestmatch.Request, source *requestmatch.Book, proposed bool, found int) {
	stats := &run.report.TitleOnly
	stats.Requests++
	specific := requestmatch.SpecificTitle(r.TitleKey)
	if specific {
		stats.SpecificPassed++
	}
	if len(r.TitleAuthors) == 1 {
		stats.Unambiguous++
	}
	if proposed {
		stats.Proposed++
		run.titleOnly = append(run.titleOnly, float64(found))
	}
	// Without the source's author set the catalog holds only other authors'
	// books under the title: any title-only proposal now is a wrong one.
	var others []requestmatch.Book
	for _, i := range run.c.byKey[r.TitleKey] {
		if b := run.c.books[i].rule(); !requestmatch.SameAuthors(source, &b) {
			others = append(others, b)
		}
	}
	absent := *r
	absent.TitleAuthors = requestmatch.TitleAuthorSets(&absent, others)
	if len(absent.TitleAuthors) != 1 {
		return
	}
	if slices.ContainsFunc(others, func(b requestmatch.Book) bool {
		return requestmatch.Match(&absent, &b) == requestmatch.VerdictTitleOnly
	}) {
		stats.AbsentWrong++
	}
	// The same without SpecificTitle: a book of the one set, in the language.
	one := absent.TitleAuthors[0]
	if slices.ContainsFunc(others, func(b requestmatch.Book) bool {
		return requestmatch.SameLanguage(r.Lang, b.Lang) &&
			len(requestmatch.DistinctAuthorSets([]requestmatch.AuthorSet{one, requestmatch.AuthorSetOf(&b)})) == 1
	}) {
		stats.AbsentWrongWithoutSpecific++
	}
}

func (t *selfTally) stats() variantStats {
	stats := variantStats{Requests: len(t.candidates), Found: t.found, Candidates: distOf(t.candidates),
		Verdicts: t.verdicts, ResolveMS: distOf(t.resolve), Precision: map[string]precisionStats{}}
	for verdict, p := range t.precision {
		stats.Precision[verdict] = p.finished()
	}
	for _, n := range t.candidates {
		if n > overFive {
			stats.OverFive++
		}
	}
	if stats.Requests > 0 {
		stats.Recall = float64(stats.Found) / float64(stats.Requests)
		stats.OverFiveShare = float64(stats.OverFive) / float64(stats.Requests)
	}
	return stats
}

// measureFuzzy asks the form's check for sampled titles with a letter dropped.
func measureFuzzy(ctx context.Context, c *catalog, d deps, sample []int, want int, report *Report) error {
	var latency []float64
	for _, k := range sampleIndexes(len(sample), want) {
		if err := ctx.Err(); err != nil {
			return err
		}
		source := &c.books[sample[k]]
		title := dropInnerLetter(source.Title)
		if title == "" {
			report.Fuzzy.Skipped++
			continue
		}
		started := time.Now()
		hits, err := d.check(ctx, title, requestmatch.Persons(source.Display), source.Lang, fuzzyLimit)
		if err != nil {
			return fmt.Errorf("checking the catalog for book %d: %w", source.ID, err)
		}
		latency = append(latency, ms(time.Since(started)))
		report.Fuzzy.Requests++
		if slices.ContainsFunc(hits, func(h database.CatalogHit) bool { return h.BookID == source.ID }) {
			report.Fuzzy.FoundAt3++
		}
	}
	if report.Fuzzy.Requests > 0 {
		report.Fuzzy.Recall = float64(report.Fuzzy.FoundAt3) / float64(report.Fuzzy.Requests)
	}
	report.Fuzzy.LatencyMS = distOf(latency)
	return nil
}

// measureForward times the matcher's work over the whole catalog: every
// book's title key looked up among the open requests, the rule applied to
// those of the same key.
func measureForward(c *catalog, requests []requestmatch.Request, want int, report *Report) {
	byKey := map[string][]*requestmatch.Request{}
	for _, k := range sampleIndexes(len(requests), want) {
		r := &requests[k]
		byKey[r.TitleKey] = append(byKey[r.TitleKey], r)
		report.Forward.Requests++
	}
	started := time.Now()
	for i := range c.books {
		b := c.books[i].rule()
		key, ok := requestmatch.TitleKey(b.Title)
		if !ok {
			continue
		}
		for _, r := range byKey[key] {
			// The matcher reads the title's author sets when a book arrives,
			// for a request without persons only.
			if len(r.Persons) == 0 {
				fresh := c.withTitleAuthors(r)
				r = &fresh
			}
			if safeMatch(r, &b, &report.RulePanics) != requestmatch.VerdictNone {
				report.Forward.Proposals++
			}
		}
	}
	elapsed := time.Since(started)
	report.Forward.Books = len(c.books)
	report.Forward.Seconds = elapsed.Seconds()
	if elapsed > 0 {
		report.Forward.BooksPerSecond = float64(len(c.books)) / elapsed.Seconds()
	}
}

// pairHeader is the first line of every pairs file.
const pairHeader = "variant\tsource_id\trequest_title\trequest_author\tverdict\tbook_id\tbook_title\tbook_authors"

// pairWriter writes matched pairs, a request and a book other than the one it
// was made from, at most pairsPerVerdict per verdict, one file per verdict.
type pairWriter struct {
	dir     string
	files   map[requestmatch.Verdict]*os.File
	writers map[requestmatch.Verdict]*bufio.Writer
	counts  map[requestmatch.Verdict]int
}

func newPairWriter(dir string) (*pairWriter, error) {
	if err := os.MkdirAll(dir, samplesDirMode); err != nil {
		return nil, fmt.Errorf("creating the samples directory: %w", err)
	}
	return &pairWriter{dir: dir, files: map[requestmatch.Verdict]*os.File{},
		writers: map[requestmatch.Verdict]*bufio.Writer{}, counts: map[requestmatch.Verdict]int{}}, nil
}

func (p *pairWriter) write(s synthRequest, source, book *catBook, v requestmatch.Verdict) error {
	if p.counts[v] >= pairsPerVerdict {
		return nil
	}
	w, ok := p.writers[v]
	if !ok {
		f, err := os.Create(filepath.Join(p.dir, "pairs-"+string(v)+".tsv"))
		if err != nil {
			return fmt.Errorf("creating a samples file: %w", err)
		}
		p.files[v], w = f, bufio.NewWriter(f)
		p.writers[v] = w
		if _, err := fmt.Fprintln(w, pairHeader); err != nil {
			return err
		}
	}
	p.counts[v]++
	_, err := fmt.Fprintln(w, strings.Join([]string{
		s.Variant, strconv.FormatInt(source.ID, 10), cell(s.Title), cell(s.Author), string(v),
		strconv.FormatInt(book.ID, 10), cell(book.Title), cell(book.Display),
	}, "\t"))
	return err
}

// cell keeps a value on one line of one column.
func cell(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, s)
}

// Close flushes and closes every file.
func (p *pairWriter) Close() error {
	var errs []error
	for v, w := range p.writers {
		errs = append(errs, w.Flush(), p.files[v].Close())
	}
	return errors.Join(errs...)
}
