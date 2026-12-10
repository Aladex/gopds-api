package requestmatcher

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/authornorm"
	"gopds-api/internal/migrate"
	"gopds-api/internal/requestmatch"
	"gopds-api/internal/testdb"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// The matcher's tests run on databases of their own, copied from a template
// migrated from the files on disk: the configured test database may sit at
// an older migration, and every test needs an inbox nobody else writes.

var (
	admin    *pg.DB
	dbConfig testdb.Config
	template struct {
		once sync.Once
		name string
		err  error
	}
)

func TestMain(m *testing.M) {
	if cfg, ok := testdb.Configured(); ok {
		conn, err := testdb.Connect(cfg, database.DisableJIT)
		if err != nil {
			fmt.Fprintf(os.Stderr, "requestmatcher: %v\n", err)
			os.Exit(1)
		}
		admin, dbConfig = conn, cfg
	} else {
		fmt.Fprintf(os.Stderr, "requestmatcher: %s\n", testdb.SkipReason)
	}
	code := m.Run()
	if admin != nil {
		if template.name != "" {
			_, _ = admin.Exec("DROP DATABASE IF EXISTS " + template.name + " WITH (FORCE)")
		}
		_ = admin.Close()
	}
	os.Exit(code)
}

// testDB is a fresh database at the current migration, dropped at the end of
// the test.
func testDB(t *testing.T) *pg.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if admin == nil {
		t.Skip(testdb.SkipReason)
	}
	template.once.Do(func() {
		template.name = fmt.Sprintf("requestmatcher_tmpl_%d", time.Now().UnixNano())
		if _, err := admin.Exec("CREATE DATABASE " + template.name); err != nil {
			template.err = err
			return
		}
		conn := connect(template.name)
		defer func() { _ = conn.Close() }()
		_, template.err = migrate.Run(context.Background(), conn, os.DirFS("../.."), "database_migrations",
			migrate.AppBaseline())
	})
	if template.err != nil {
		t.Fatalf("preparing the template: %v", template.err)
	}
	name := fmt.Sprintf("requestmatcher_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE " + template.name); err != nil {
		t.Fatalf("copying the template: %v", err)
	}
	conn := connect(name)
	t.Cleanup(func() {
		_ = conn.Close()
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); err != nil {
			t.Errorf("dropping %s: %v", name, err)
		}
	})
	return conn
}

func connect(name string) *pg.DB {
	return pg.Connect(&pg.Options{Addr: dbConfig.Host, User: dbConfig.User, Password: dbConfig.Password,
		Database: name, PoolSize: 20, OnConnect: database.DisableJIT})
}

// world is one test's database, its matcher and what the matcher logged.
type world struct {
	t   *testing.T
	ctx context.Context
	db  *pg.DB
	m   *Matcher
	cfg config.RequestsConfig

	mu   sync.Mutex
	logs []string
	// offset moves the matcher's clock forward.
	offset time.Duration
	mod    int64
}

// testConfig is the requests section as shipped, switched on.
func testConfig() config.RequestsConfig {
	return config.RequestsConfig{
		Audience: config.RequestsAudienceEveryone, OpenPerUser: 10, NewPerDay: 3, MatchPoll: time.Minute,
		MatchGiveUp: 7 * 24 * time.Hour, MatchSweepEvery: 6 * time.Hour, AppearedWindow: 30 * 24 * time.Hour,
		MailPerUserPerDay: 5, TitleOnlyMatches: true,
	}
}

func newWorld(t *testing.T, opts ...func(*config.RequestsConfig)) *world {
	t.Helper()
	w := &world{t: t, ctx: context.Background(), db: testDB(t), cfg: testConfig()}
	for _, o := range opts {
		o(&w.cfg)
	}
	// The book writers (UpdateBook) use the package's pool.
	previous := database.GetDB()
	database.SetDB(w.db)
	t.Cleanup(func() { database.SetDB(previous) })
	w.m = w.matcher(w.db)
	return w
}

// matcher is a matcher on pool with this world's clock and log.
func (w *world) matcher(pool *pg.DB) *Matcher {
	m := New(pool, &w.cfg)
	m.now = func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return time.Now().Add(w.offset)
	}
	m.logf = func(format string, args ...any) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.logs = append(w.logs, fmt.Sprintf(format, args...))
	}
	return m
}

// advance moves the matcher's clock forward.
func (w *world) advance(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.offset += d
}

func (w *world) logged(substr string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.logs, func(l string) bool { return strings.Contains(l, substr) })
}

func (w *world) pass() PassResult {
	w.t.Helper()
	r, err := w.m.RunOnce(w.ctx)
	if err != nil {
		w.t.Fatalf("pass: %v", err)
	}
	if r.Held {
		w.t.Fatal("the pass found the lock held")
	}
	return r
}

var logins atomic.Int64

func (w *world) user() int64 {
	w.t.Helper()
	login := fmt.Sprintf("reader-%d", logins.Add(1))
	var id int64
	if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', ?, '', '', ? || '@example.test', false, now(), now(), true) RETURNING id`, login, login); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *world) moderator() int64 {
	w.t.Helper()
	if w.mod == 0 {
		w.mod = w.user()
		w.exec(`UPDATE auth_user SET is_moderator = true WHERE id = ?`, w.mod)
	}
	return w.mod
}

func (w *world) exec(query string, params ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(query, params...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
}

func (w *world) count(query string, params ...any) int {
	w.t.Helper()
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), query, params...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
	return n
}

// file files a request in Russian as the form would, the reader having
// seen saw.
func (w *world) file(title, author string, saw ...int64) *models.Request {
	w.t.Helper()
	key, ok := requestmatch.TitleKey(title)
	if !ok {
		key = ""
	}
	req, joined, err := database.CreateRequest(w.ctx, w.db, database.NewRequest{
		FilerID: w.user(), Title: title, Author: author, Lang: "ru", TitleKey: key,
		SearchText: authornorm.SearchKey(title + " " + author), SawBookIDs: saw,
	}, 10)
	if err != nil || joined {
		w.t.Fatalf("filing %q: joined %v, %v", title, joined, err)
	}
	return req
}

var bookIDs atomic.Int64

// nextBookIDs reserves n ascending book ids.
func nextBookIDs(n int) []int64 {
	last := bookIDs.Add(int64(n))
	out := make([]int64, n)
	for i := range n {
		out[i] = 1_000_000_000 + last - int64(n) + int64(i) + 1
	}
	return out
}

// bookSpec is a catalog book as a test writes it.
type bookSpec struct {
	title, lang string
	authors     []string
	hidden      bool
	registered  time.Time
}

// insertBook writes the book and its author line in conn, with no mark.
func insertBook(t *testing.T, conn pg.DBI, id int64, spec *bookSpec) {
	t.Helper()
	b := *spec
	if b.lang == "" {
		b.lang = "ru"
	}
	if b.registered.IsZero() {
		b.registered = time.Now()
	}
	if _, err := conn.Exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		VALUES (?, ?, 'lib.zip', 'fb2', ?, '', ?, ?, '', true, ?)`,
		id, fmt.Sprintf("%d.fb2", id), b.registered, b.lang, b.title, b.hidden); err != nil {
		t.Fatalf("inserting book %d: %v", id, err)
	}
	for pos, name := range b.authors {
		if _, err := conn.Exec(`INSERT INTO book_author_display
			(book_id, position, display, sort_key, search_key, source, credit_id)
			VALUES (?, ?, ?, ?, public.search_normalize(?), 'layer', ?)`,
			id, pos, name, name, name, id*10+int64(pos)); err != nil {
			t.Fatalf("writing the author line of book %d: %v", id, err)
		}
	}
}

// rawBook is a book inserted behind the writers' back: no mark.
func (w *world) rawBook(b *bookSpec) int64 {
	w.t.Helper()
	id := nextBookIDs(1)[0]
	insertBook(w.t, w.db, id, b)
	return id
}

// scanBook is a book inserted as the scan inserts one: the book and its mark
// in one transaction.
func (w *world) scanBook(b *bookSpec) int64 {
	w.t.Helper()
	id := nextBookIDs(1)[0]
	if err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
		insertBook(w.t, tx, id, b)
		return database.MarkBookVariantsDirty(w.ctx, tx, id)
	}); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// bulkBooks inserts n visible books of one title, each with the author line
// author (none when empty), with no mark, and returns their ids.
func (w *world) bulkBooks(n int, title, author string) []int64 {
	w.t.Helper()
	ids := nextBookIDs(n)
	w.exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		SELECT i, i::text || '.fb2', 'lib.zip', 'fb2', now(), '', 'ru', ?, '', true, false
		FROM unnest(?::bigint[]) AS i`, title, pg.Array(ids))
	if author != "" {
		w.exec(`INSERT INTO book_author_display (book_id, position, display, sort_key, search_key, source, credit_id)
			SELECT i, 0, ?0, ?0, public.search_normalize(?0), 'layer', i * 10
			FROM unnest(?1::bigint[]) AS i`, author, pg.Array(ids))
	}
	return ids
}

// markAll marks the books in one committed transaction.
func (w *world) markAll(ids []int64) {
	w.t.Helper()
	if err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
		return database.MarkRequestInbox(w.ctx, tx, ids...)
	}); err != nil {
		w.t.Fatal(err)
	}
}

// proposal is a row of book_request_match.
type proposal struct {
	BookID  int64  `pg:"book_id"`
	Verdict string `pg:"verdict"`
	State   string `pg:"state"`
}

func (w *world) proposals(req *models.Request) []proposal {
	w.t.Helper()
	return w.proposalsOf(req.ID)
}

func (w *world) proposalsOf(requestID int64) []proposal {
	w.t.Helper()
	var out []proposal
	if _, err := w.db.Query(&out, `SELECT book_id, verdict, state FROM book_request_match
		WHERE request_id = ? ORDER BY book_id`, requestID); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// pending is the books proposed and not yet answered.
func (w *world) pending(req *models.Request) []int64 {
	var out []int64
	for _, p := range w.proposals(req) {
		if p.State == string(models.MatchPending) {
			out = append(out, p.BookID)
		}
	}
	return out
}

func (w *world) marked(book int64) bool {
	return w.count(`SELECT count(*) FROM book_request_inbox WHERE book_id = ?`, book) == 1
}

// walkState is the walk columns of a request.
type walkState struct {
	Kind       *string    `pg:"walk_kind"`
	AfterTitle *string    `pg:"walk_after_title"`
	AfterID    *int64     `pg:"walk_after_id"`
	Pages      *int       `pg:"walk_pages"`
	Backfilled *time.Time `pg:"backfilled_at"`
	Swept      *time.Time `pg:"swept_at"`
}

func (w *world) walk(req *models.Request) walkState {
	w.t.Helper()
	var s walkState
	if _, err := w.db.QueryOne(&s, `SELECT walk_kind, walk_after_title, walk_after_id, walk_pages, backfilled_at, swept_at
		FROM book_request WHERE id = ?`, req.ID); err != nil {
		w.t.Fatal(err)
	}
	return s
}

// catalogReads records the statements of a pool that read the catalog.
type catalogReads struct {
	mu    sync.Mutex
	reads []string
}

func (r *catalogReads) BeforeQuery(ctx context.Context, e *pg.QueryEvent) (context.Context, error) {
	if q, err := e.FormattedQuery(); err == nil && strings.Contains(string(q), "FROM opds_catalog_book AS b") &&
		strings.Contains(string(q), "LIKE") {
		r.mu.Lock()
		r.reads = append(r.reads, string(q))
		r.mu.Unlock()
	}
	return ctx, nil
}

func (*catalogReads) AfterQuery(context.Context, *pg.QueryEvent) error { return nil }

func (r *catalogReads) take() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.reads)
	r.reads = nil
	return n
}
