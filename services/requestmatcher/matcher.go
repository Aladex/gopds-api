// Package requestmatcher is the job that pairs book requests with catalog
// books (plans/2026-12-09-mom-buy-plan.md, Phase 3).
//
// A pass drains the book marks every catalog writer leaves in its own
// transaction (book_request_inbox), matching each marked book against the
// open requests of its title; then it walks the candidates of requests not
// yet backfilled (the backward pass) and, every MatchSweepEvery, of every open
// request (the sweep), which catches a book whose writer left no mark. Only
// pending proposals are written; a pair that exists in any state, an
// information pair from the filing check or a rejected one, is never
// proposed again.
package requestmatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/requestmatch"
	"gopds-api/logging"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Defaults of the pass.
const (
	// pageSize is the books of one walk page: one transaction each.
	pageSize = 500
	// walkBudget is the pages one pass may walk, for the backward pass and
	// for the sweep each.
	walkBudget = 40
	// drainBatch is the marks one drain read takes.
	drainBatch = 2000
	// titleAuthorLimit is the books under one title the title-only rule
	// reads; past it the title's author sets are unknown.
	titleAuthorLimit = 500
	// sweepBatch is the requests one pass looks at for the sweep.
	sweepBatch = 1000

	percentile95 = 95
	percentAll   = 100

	firstBackoff = time.Minute
	maxBackoff   = time.Hour
)

// Reasons a mark is deferred.
const (
	reasonNoDisplay = "no_display"
	reasonError     = "error"
)

// hooks are the tests' seams inside a pass.
type hooks struct {
	// locked runs once the pass holds the lock, before it reads anything.
	locked func(*database.MatcherSession)
	// afterLoad runs once the pass holds the lock and has read the open
	// requests.
	afterLoad func()
	// afterRead runs for each mark after the mark and its book were read.
	afterRead func(database.InboxMark)
	// beforeMatch runs for each marked book before it is matched.
	beforeMatch func(bookID int64)
}

// Matcher is the request matching job.
type Matcher struct {
	db  *pg.DB
	cfg config.RequestsConfig

	now  func() time.Time
	logf func(format string, args ...any)

	pageSize, walkBudget, drainBatch, titleAuthorLimit int

	hooks hooks

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// New builds the job on the pool; Start runs it.
func New(db *pg.DB, cfg *config.RequestsConfig) *Matcher {
	return &Matcher{db: db, cfg: *cfg, now: time.Now, logf: logging.Warnf,
		pageSize: pageSize, walkBudget: walkBudget, drainBatch: drainBatch, titleAuthorLimit: titleAuthorLimit}
}

// PassResult is what one pass did.
type PassResult struct {
	// Books is the marks read; Proposals the pending proposals written.
	Books     int `json:"books"`
	Proposals int `json:"proposals"`
	// Backfilled and Swept are the walks that reached the end of their range.
	Backfilled int `json:"backfilled"`
	Swept      int `json:"swept"`
	// WalkPages and WalkBooks are the pages and books the walks read.
	WalkPages int `json:"walk_pages"`
	WalkBooks int `json:"walk_books"`
	// LinksResolved is the upload links the pass resolved (Phase 5).
	LinksResolved int `json:"links_resolved"`
	// Errors is the marked books that failed or panicked; their marks are
	// deferred.
	Errors   int `json:"errors"`
	Deferred int `json:"deferred"`
	GaveUp   int `json:"gave_up"`
	// Stale is the consumes that applied to nothing: the mark was refreshed
	// after the pass read it.
	Stale int `json:"stale"`
	// Held is a pass that did nothing because another process runs one.
	Held bool `json:"held"`

	// The rest is for the one-shot report.
	ProposalsByVerdict map[string]int `json:"proposals_by_verdict"`
	ErrorBooks         []int64        `json:"error_books,omitempty"`
	DrainTime          time.Duration  `json:"drain_ns"`
	BackfillTime       time.Duration  `json:"backfill_ns"`
	SweepTime          time.Duration  `json:"sweep_ns"`
	// TitleAuthorReads is the RequestTitleAuthors reads of the drain, and
	// TitleAuthorP95 their 95th percentile.
	TitleAuthorReads int           `json:"title_author_reads"`
	TitleAuthorP95   time.Duration `json:"title_author_p95_ns"`
	// LargestWalkPages is the most pages one walk has read, the page that
	// ended it included and the passes before this one summed, of the walks
	// the pass moved. An authorless request's walk is its one read.
	LargestWalkPages int `json:"largest_walk_pages"`
	// LoadResolved is the open requests whose author was resolved from its
	// text when the pass loaded them, no entity having been saved at filing.
	LoadResolved int `json:"load_resolved"`

	titleAuthorTimes []time.Duration
}

func (r *PassResult) proposed(v requestmatch.Verdict) {
	r.Proposals++
	if r.ProposalsByVerdict == nil {
		r.ProposalsByVerdict = map[string]int{}
	}
	r.ProposalsByVerdict[string(v)]++
}

// Start runs a pass every MatchPoll until Stop. It does nothing while the
// requests are off.
func (m *Matcher) Start(ctx context.Context) {
	if !m.cfg.Enabled() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return
	}
	ctx, m.cancel = context.WithCancel(ctx)
	m.done = make(chan struct{})
	poll := m.cfg.MatchPoll
	if poll <= 0 {
		poll = time.Minute
	}
	go func() {
		defer close(m.done)
		for {
			if _, err := m.RunOnce(ctx); err != nil && ctx.Err() == nil {
				logging.Errorf("request matcher: pass failed: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(poll):
			}
		}
	}()
}

// Stop ends the job and waits for the pass in progress.
func (m *Matcher) Stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel = nil
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// pass is one pass's work: everything it reads and writes goes through the
// session that holds the matcher's lock (Phase 3 review, B1). Its db field
// hides the Matcher's pool, so a pass cannot reach the pool by mistake.
type pass struct {
	*Matcher
	s *database.MatcherSession
	//lint:ignore U1000 never read: it only hides Matcher.db from the pass's methods
	db struct{}
}

// RunOnce runs one pass under the matcher's lock: the drain, the backward
// pass, the sweep, the upload links. Another process's pass makes it Held. A
// pass whose session lost the lock stops at its next statement with
// database.ErrMatcherLockLost, having written nothing since.
func (m *Matcher) RunOnce(ctx context.Context) (res PassResult, err error) {
	s, ok, err := database.TryRequestMatcherLock(ctx, m.db)
	if err != nil {
		return res, err
	}
	if !ok {
		res.Held = true
		return res, nil
	}
	defer s.Release()
	p := &pass{Matcher: m, s: s}
	if m.hooks.locked != nil {
		m.hooks.locked(s)
	}
	err = p.run(ctx, &res)
	return res, p.lost(ctx, err)
}

// lost marks err as the lock's loss when the session no longer holds the
// lock: whatever failed, the pass's next write could not commit either.
func (p *pass) lost(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, database.ErrMatcherLockLost) {
		return err
	}
	if owned := p.s.Owned(ctx); errors.Is(owned, database.ErrMatcherLockLost) {
		return fmt.Errorf("%w: %w", owned, err)
	}
	return err
}

func (p *pass) run(ctx context.Context, res *PassResult) error {
	start := p.now()
	bound, err := database.InboxBoundAt(ctx, p.s.DB(), start)
	if err != nil {
		return err
	}
	requests, stats, err := database.LoadOpenRequestsForMatch(ctx, p.s.DB())
	if err != nil {
		return err
	}
	res.LoadResolved = stats.Resolved
	if p.hooks.afterLoad != nil {
		p.hooks.afterLoad()
	}

	t := time.Now()
	if err := p.drain(ctx, bound, requests, res); err != nil {
		return err
	}
	res.DrainTime = time.Since(t)

	t = time.Now()
	if err := p.backfill(ctx, requests, res); err != nil {
		return err
	}
	res.BackfillTime = time.Since(t)

	t = time.Now()
	swept, sweepErr := p.sweep(ctx, requests, res)
	if sweepErr != nil {
		return sweepErr
	}
	res.SweepTime = time.Since(t)

	res.LinksResolved = p.resolveUploadLinks(ctx)
	res.TitleAuthorReads, res.TitleAuthorP95 = len(res.titleAuthorTimes), p95(res.titleAuthorTimes)

	return p.s.Write(ctx, func(tx *pg.Tx) error {
		return database.SetMatcherPass(ctx, tx, database.MatcherPass{
			Books: res.Books, Errors: res.Errors, GaveUp: res.GaveUp, Swept: swept})
	})
}

// resolveUploadLinks pairs requests with books from readers' uploads; it
// arrives with the uploads link (Task 5.1).
func (*Matcher) resolveUploadLinks(context.Context) int { return 0 }

// drain matches every mark due at the pass's start against the open requests
// of its book's title.
func (m *pass) drain(ctx context.Context, bound database.InboxBound, requests []database.MatchRequest,
	res *PassResult) error {
	byTitle := map[string][]*database.MatchRequest{}
	for i := range requests {
		r := &requests[i]
		if r.R.TitleKey != "" {
			byTitle[r.R.TitleKey] = append(byTitle[r.R.TitleKey], r)
		}
	}
	var after database.InboxCursor
	for {
		marks, err := database.DueInboxMarks(ctx, m.s.DB(), bound, after, m.drainBatch)
		if err != nil {
			return err
		}
		if len(marks) == 0 {
			return nil
		}
		if err := m.drainPage(ctx, marks, byTitle, res); err != nil {
			return err
		}
		if len(marks) < m.drainBatch {
			return nil
		}
		after = marks[len(marks)-1].Cursor()
	}
}

// drainPage matches one page of marks and retires the settled ones.
func (m *pass) drainPage(ctx context.Context, marks []database.InboxMark,
	byTitle map[string][]*database.MatchRequest, res *PassResult) error {
	ids := make([]int64, len(marks))
	for i := range marks {
		ids[i] = marks[i].BookID
	}
	books, err := database.MarkedBooks(ctx, m.s.DB(), ids)
	if err != nil {
		return err
	}
	byID := make(map[int64]*database.MatchBook, len(books))
	for i := range books {
		byID[books[i].ID] = &books[i]
	}
	var settled []database.InboxMark
	for _, mark := range marks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res.Books++
		if m.hooks.afterRead != nil {
			m.hooks.afterRead(mark)
		}
		ok, stop := m.handleMark(ctx, mark, byID[mark.BookID], byTitle, res)
		if stop != nil {
			return stop
		}
		if ok {
			settled = append(settled, mark)
		}
	}
	// The page's settled marks go in one statement, after every proposal of
	// theirs committed: a crash before it leaves them to the next pass, which
	// proposes nothing twice.
	var retired int
	err = m.s.Write(ctx, func(tx *pg.Tx) error {
		var txErr error
		retired, txErr = database.RetireInboxMarks(ctx, tx, settled)
		return txErr
	})
	if err != nil {
		return err
	}
	res.Stale += len(settled) - retired
	return nil
}

// handleMark settles one mark: a book that is gone or hidden is settled
// (the caller retires it), a book without an author line defers it (until
// MatchGiveUp), a matched one is settled after its proposals. A failure or a
// panic defers it. stop is the error that ends the pass: the lock is lost or
// the pass is canceled, and no other book can be written for either.
func (m *pass) handleMark(ctx context.Context, mark database.InboxMark, book *database.MatchBook,
	byTitle map[string][]*database.MatchRequest, res *PassResult) (settled bool, stop error) {
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		if book == nil || !book.Visible {
			settled = true
			return nil
		}
		if !book.HasDisplay {
			return m.postpone(ctx, mark, reasonNoDisplay, res)
		}
		if m.hooks.beforeMatch != nil {
			m.hooks.beforeMatch(book.ID)
		}
		if err := m.matchBook(ctx, &book.Book, byTitle, res); err != nil {
			return err
		}
		settled = true
		return nil
	}()
	if err == nil {
		return settled, nil
	}
	if stop := m.stopping(ctx, err); stop != nil {
		return false, stop
	}
	res.Errors++
	res.ErrorBooks = append(res.ErrorBooks, mark.BookID)
	m.logf("request matcher: book %d: %v", mark.BookID, err)
	if err := m.postpone(ctx, mark, reasonError, res); err != nil {
		if stop := m.stopping(ctx, err); stop != nil {
			return false, stop
		}
		m.logf("request matcher: deferring book %d: %v", mark.BookID, err)
	}
	return false, nil
}

// stopping is err as the end of the pass when it is not the book's own
// failure: the session lost the lock, or the pass was canceled.
func (m *pass) stopping(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = m.lost(ctx, err); errors.Is(err, database.ErrMatcherLockLost) {
		return err
	}
	return nil
}

// matchBook proposes the book to every open request of its title it answers.
func (m *pass) matchBook(ctx context.Context, book *requestmatch.Book, byTitle map[string][]*database.MatchRequest,
	res *PassResult) error {
	key, ok := requestmatch.TitleKey(book.Title)
	if !ok {
		return nil
	}
	for _, req := range byTitle[key] {
		r := req.R
		if len(r.Persons) == 0 {
			if !m.cfg.TitleOnlyMatches {
				continue
			}
			// The title's author sets are read now, with the book in the
			// catalog, never ahead of the pass.
			t := time.Now()
			sets, err := database.RequestTitleAuthors(ctx, m.s.DB(), &r, m.titleAuthorLimit)
			res.titleAuthorTimes = append(res.titleAuthorTimes, time.Since(t))
			if err != nil {
				return err
			}
			r.TitleAuthors = sets
		}
		v := requestmatch.Match(&r, book)
		if !m.proposable(v) {
			continue
		}
		if err := m.propose(ctx, req.ID, book.ID, v, res); err != nil {
			return err
		}
	}
	return nil
}

func (m *Matcher) proposable(v requestmatch.Verdict) bool {
	return v != requestmatch.VerdictNone && (v != requestmatch.VerdictTitleOnly || m.cfg.TitleOnlyMatches)
}

func (m *pass) propose(ctx context.Context, requestID, bookID int64, v requestmatch.Verdict, res *PassResult) error {
	var inserted bool
	_, err := database.RunRequestStep(ctx, m.s, requestID, func(tx *pg.Tx) error {
		var err error
		inserted, err = database.InsertMatchProposalLocked(ctx, tx, requestID, bookID, models.MatchVerdict(v))
		return err
	})
	if inserted && err == nil {
		res.proposed(v)
	}
	return err
}

// postpone defers a mark with a doubling backoff, or gives it up once it
// has waited MatchGiveUp since it was marked.
func (m *pass) postpone(ctx context.Context, mark database.InboxMark, reason string, res *PassResult) error {
	now := m.now()
	if m.cfg.MatchGiveUp > 0 && now.Sub(mark.MarkedAt) >= m.cfg.MatchGiveUp {
		var ok bool
		err := m.s.Write(ctx, func(tx *pg.Tx) error {
			var txErr error
			ok, txErr = database.GiveUpInboxMark(ctx, tx, mark, reason)
			return txErr
		})
		switch {
		case err != nil:
			return err
		case !ok:
			res.Stale++
		default:
			res.GaveUp++
			m.logf("request matcher: gave up on book %d after %d attempts: %s", mark.BookID, mark.Attempts, reason)
		}
		return nil
	}
	var ok bool
	err := m.s.Write(ctx, func(tx *pg.Tx) error {
		var txErr error
		ok, txErr = database.DeferInboxMark(ctx, tx, mark, reason, now.Add(backoff(mark.Attempts)))
		return txErr
	})
	switch {
	case err != nil:
		return err
	case !ok:
		res.Stale++
	default:
		res.Deferred++
	}
	return nil
}

// backoff is a minute, doubling with each attempt, at most an hour.
func backoff(attempts int) time.Duration {
	d := firstBackoff
	for range attempts {
		if d >= maxBackoff {
			break
		}
		d *= 2
	}
	return min(d, maxBackoff)
}

// backfill walks the requests not yet backfilled, those whose walk is in
// progress first, within the pass's page budget.
func (m *pass) backfill(ctx context.Context, requests []database.MatchRequest, res *PassResult) error {
	var todo []*database.MatchRequest
	for i := range requests {
		if requests[i].BackfilledAt == nil {
			todo = append(todo, &requests[i])
		}
	}
	slices.SortStableFunc(todo, func(a, b *database.MatchRequest) int {
		return boolOrder(a.Walk == nil, b.Walk == nil)
	})
	budget := m.walkBudget
	for _, req := range todo {
		if budget <= 0 {
			break
		}
		finished, err := m.walk(ctx, req, database.WalkBackfill, &budget, res)
		if err != nil {
			return err
		}
		if finished {
			res.Backfilled++
		}
	}
	return nil
}

// sweep walks the requests whose sweep is in progress or due.
func (m *pass) sweep(ctx context.Context, requests []database.MatchRequest, res *PassResult) (bool, error) {
	if m.cfg.MatchSweepEvery <= 0 {
		return false, nil
	}
	ids, err := database.RequestsToSweep(ctx, m.s.DB(), m.now().Add(-m.cfg.MatchSweepEvery), sweepBatch)
	if err != nil || len(ids) == 0 {
		return false, err
	}
	byID := make(map[int64]*database.MatchRequest, len(requests))
	for i := range requests {
		byID[requests[i].ID] = &requests[i]
	}
	budget := m.walkBudget
	for _, id := range ids {
		req := byID[id]
		if req == nil {
			continue
		}
		if budget <= 0 {
			break
		}
		finished, err := m.walk(ctx, req, database.WalkSweep, &budget, res)
		if err != nil {
			return true, err
		}
		if finished {
			res.Swept++
		}
	}
	return true, nil
}

// walk reads a request's candidates from its cursor, a page per
// transaction that holds the request's row, until the range ends or the
// budget does. A request without persons is not walked: one read of its
// title, which proposes only when every author set of it is known.
func (m *pass) walk(ctx context.Context, req *database.MatchRequest, kind string, budget *int,
	res *PassResult) (finished bool, err error) {
	if len(req.R.Persons) == 0 {
		*budget--
		return m.titleStep(ctx, req, kind, res)
	}
	for *budget > 0 {
		*budget--
		step, err := m.walkPage(ctx, req, kind)
		if err != nil {
			return false, fmt.Errorf("walking request %d: %w", req.ID, err)
		}
		if step.read {
			res.WalkPages++
			res.LargestWalkPages = max(res.LargestWalkPages, step.pages)
		}
		res.WalkBooks += step.books
		for _, v := range step.proposed {
			res.proposed(v)
		}
		if !step.open || step.done {
			return step.finished, nil
		}
	}
	return false, nil
}

// pageStep is what one page of a walk did.
type pageStep struct {
	open, read, done, finished bool
	// books is the page's; pages is the walk's so far, this page included.
	books, pages int
	proposed     []requestmatch.Verdict
}

// walkPage reads the next page of a request's candidates under the
// request's row, proposes what matches and moves the cursor, or ends the
// walk on a short page. A walk of the other kind in progress is left alone.
func (m *pass) walkPage(ctx context.Context, req *database.MatchRequest, kind string) (step pageStep, err error) {
	step.open, err = database.RunRequestStep(ctx, m.s, req.ID, func(tx *pg.Tx) error {
		step = pageStep{open: true}
		w, txErr := database.LoadWalk(ctx, tx, req.ID)
		if txErr != nil {
			return txErr
		}
		if w != nil && w.Kind != kind {
			// A backfill in progress is never replaced by a sweep.
			step.done = true
			return nil
		}
		if w == nil {
			w = &database.Walk{Kind: kind, StartedAt: m.now()}
		}
		page, next, done, txErr := database.RequestCatalogExactPage(ctx, tx, &req.R, w.After, m.pageSize)
		if txErr != nil {
			return txErr
		}
		w.Pages++
		step.read, step.done, step.books, step.pages = true, done, len(page), w.Pages
		if step.proposed, txErr = m.proposeAll(ctx, tx, req.ID, &req.R, page); txErr != nil {
			return txErr
		}
		if done {
			step.finished, txErr = database.FinishWalk(ctx, tx, req.ID, kind)
			return txErr
		}
		w.After = next
		return database.SaveWalk(ctx, tx, req.ID, *w)
	})
	return step, err
}

// proposeAll proposes, in the transaction that holds the request's row,
// every book the rule pairs with the request, and returns the verdicts of
// the proposals it wrote.
func (m *Matcher) proposeAll(ctx context.Context, tx *pg.Tx, requestID int64, r *requestmatch.Request,
	books []requestmatch.Book) ([]requestmatch.Verdict, error) {
	var proposed []requestmatch.Verdict
	for i := range books {
		v := requestmatch.Match(r, &books[i])
		if !m.proposable(v) {
			continue
		}
		ok, err := database.InsertMatchProposalLocked(ctx, tx, requestID, books[i].ID, models.MatchVerdict(v))
		if err != nil {
			return nil, err
		}
		if ok {
			proposed = append(proposed, v)
		}
	}
	return proposed, nil
}

// titleStep is the walk of a request without persons: the books under its
// title read once; when they are more than the limit their author sets are
// unknown and nothing is proposed.
func (m *pass) titleStep(ctx context.Context, req *database.MatchRequest, kind string,
	res *PassResult) (finished bool, err error) {
	var proposed []requestmatch.Verdict
	var read int
	_, err = database.RunRequestStep(ctx, m.s, req.ID, func(tx *pg.Tx) error {
		proposed, read = nil, 0
		w, txErr := database.LoadWalk(ctx, tx, req.ID)
		if txErr != nil {
			return txErr
		}
		if w != nil && w.Kind != kind {
			return nil
		}
		books, sets, txErr := database.RequestTitleCandidates(ctx, tx, &req.R, m.titleAuthorLimit)
		if txErr != nil {
			return txErr
		}
		read = len(books)
		r := req.R
		r.TitleAuthors = sets
		if proposed, txErr = m.proposeAll(ctx, tx, req.ID, &r, books); txErr != nil {
			return txErr
		}
		finished, txErr = database.FinishWalk(ctx, tx, req.ID, kind)
		return txErr
	})
	if err != nil {
		return false, fmt.Errorf("reading the title of request %d: %w", req.ID, err)
	}
	res.WalkPages++
	res.LargestWalkPages = max(res.LargestWalkPages, 1)
	res.WalkBooks += read
	for _, v := range proposed {
		res.proposed(v)
	}
	return finished, nil
}

func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

func p95(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	// Nearest rank: the smallest value at or above 95 % of them.
	return s[(len(s)*percentile95+percentAll-1)/percentAll-1]
}

// RunOnceReport runs one pass and writes its result as JSON: the report of
// `gopds request-matcher-once`.
func RunOnceReport(ctx context.Context, m *Matcher, out io.Writer) error {
	res, err := m.RunOnce(ctx)
	if err != nil {
		return err
	}
	if res.Held {
		return errors.New("request matcher: another process holds the matcher lock")
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(struct {
		Result PassResult `json:"result"`
		Drain  string     `json:"drain"`
		Back   string     `json:"backfill"`
		Sweep  string     `json:"sweep"`
		P95    string     `json:"title_author_p95"`
	}{res, res.DrainTime.String(), res.BackfillTime.String(), res.SweepTime.String(), res.TitleAuthorP95.String()})
}
