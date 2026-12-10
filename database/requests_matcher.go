package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"gopds-api/internal/requestmatch"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// The matcher's state (plans/2026-12-09-mom-buy-plan.md, Phase 3).
//
// Book marks. Every writer that can change what a book is marks it in its
// own transaction (MarkBookVariantsDirty, which also marks the request
// inbox here): a mark is visible exactly when the book is, however late its
// transaction commits. The matcher consumes a mark only with the generation
// it read: a writer that refreshes the mark meanwhile gives it a new
// generation, and the stale retire, defer or give-up applies to nothing.
//
// Walks. The backward pass and the sweep read every candidate of a request,
// page by page; the cursor is kept on the request (walk_*), and
// backfilled_at or swept_at is set only when a page comes back short.
//
// Lock order: a matcher write that touches a request takes the request's row
// first, then its proposals (RunRequestStep, InsertMatchProposal), as every
// moderator transition does.

// requestMatcherLockClass is the session-level advisory lock class of the
// matcher ('rqmt'), apart from the create locks' classes.
const requestMatcherLockClass = 0x72716d74

// ErrMatcherLockLost ends a pass whose session no longer holds the matcher's
// lock: the session died, or the connection behind it is not the one that
// took the lock. The pass wrote nothing from that point on.
var ErrMatcherLockLost = errors.New("database: the request matcher lost its lock")

// MatcherSession is the connection a pass holds the matcher's lock on. The
// whole pass runs on it: reads through DB, writes through Write. A session
// that dies takes the lock and every later statement with it (go-pg keeps a
// reserved connection that failed in a bad state for good), and Write checks
// inside each write transaction that this backend still holds the lock, so a
// connection that took the old one's place writes nothing either.
type MatcherSession struct {
	conn *pg.Conn
}

// TryRequestMatcherLock takes the matcher's session-level lock on a
// connection reserved from db, or reports that another process holds it.
func TryRequestMatcherLock(ctx context.Context, db *pg.DB) (s *MatcherSession, ok bool, err error) {
	conn := db.Conn()
	if _, err := conn.QueryOneContext(ctx, pg.Scan(&ok), `SELECT pg_try_advisory_lock(?, 1)`,
		requestMatcherLockClass); err != nil {
		_ = conn.Close()
		return nil, false, fmt.Errorf("taking the request matcher lock: %w", err)
	}
	if !ok {
		_ = conn.Close()
		return nil, false, nil
	}
	return &MatcherSession{conn: conn}, true, nil
}

// DB is the session for the pass's reads.
func (s *MatcherSession) DB() *pg.Conn { return s.conn }

// Release gives the lock back and the connection to its pool. The pool keeps
// the backend open, so the unlock is what frees the lock.
func (s *MatcherSession) Release() {
	_, _ = s.conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(?, 1)`, requestMatcherLockClass)
	_ = s.conn.Close()
}

// holdsMatcherLockSQL is whether the backend running it holds the lock.
const holdsMatcherLockSQL = `SELECT EXISTS (SELECT 1 FROM pg_locks
	WHERE locktype = 'advisory' AND granted AND pid = pg_backend_pid()
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND classid::bigint = ? AND objid = 1 AND objsubid = 2)`

// Owned reports ErrMatcherLockLost unless the session still holds the lock.
func (s *MatcherSession) Owned(ctx context.Context) error {
	return holdsMatcherLock(ctx, s.conn)
}

func holdsMatcherLock(ctx context.Context, db pg.DBI) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var held bool
	if _, err := db.QueryOneContext(ctx, pg.Scan(&held), holdsMatcherLockSQL, requestMatcherLockClass); err != nil {
		return fmt.Errorf("%w: %w", ErrMatcherLockLost, err)
	}
	if !held {
		return ErrMatcherLockLost
	}
	return nil
}

// Write runs fn in a transaction on the session that first checks the
// session holds the lock. The check and fn's writes share the backend, and a
// backend keeps its session lock until it ends, which would abort the
// transaction: nothing commits without the lock.
func (s *MatcherSession) Write(ctx context.Context, fn func(tx *pg.Tx) error) error {
	return s.conn.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if err := holdsMatcherLock(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// MarkRequestInbox marks books for the matcher in the caller's transaction.
// A refresh of an existing mark takes a fresh generation and restarts its
// clock, so a pass that read the old one consumes nothing.
func MarkRequestInbox(ctx context.Context, conn pg.DBI, bookIDs ...int64) error {
	if len(bookIDs) == 0 {
		return nil
	}
	_, err := conn.ExecContext(ctx, `INSERT INTO book_request_inbox (book_id)
		SELECT DISTINCT unnest(?::bigint[])
		ON CONFLICT (book_id) DO UPDATE
			SET generation = EXCLUDED.generation, marked_at = EXCLUDED.marked_at,
				attempts = 0, next_attempt_at = EXCLUDED.next_attempt_at, last_reason = NULL`, pg.Array(bookIDs))
	return err
}

// InboxCursor is where a drain stands in the due marks.
type InboxCursor struct {
	NextAttemptAt time.Time
	BookID        int64
}

// InboxMark is a mark as the drain read it, before the book.
type InboxMark struct {
	BookID        int64     `pg:"book_id"`
	Generation    int64     `pg:"generation"`
	MarkedAt      time.Time `pg:"marked_at"`
	Attempts      int       `pg:"attempts,use_zero"`
	NextAttemptAt time.Time `pg:"next_attempt_at"`
}

// Cursor is the drain's position after this mark.
func (m *InboxMark) Cursor() InboxCursor {
	return InboxCursor{NextAttemptAt: m.NextAttemptAt, BookID: m.BookID}
}

// InboxBound is what one pass drains: the marks due at its start, of a
// generation taken before it started. A mark refreshed while the pass runs
// takes a later generation and waits for the next pass, whatever the clocks.
type InboxBound struct {
	Now        time.Time
	Generation int64
}

// InboxBoundAt is the bound of a pass starting at now.
func InboxBoundAt(ctx context.Context, db pg.DBI, now time.Time) (InboxBound, error) {
	b := InboxBound{Now: now}
	if _, err := db.QueryOneContext(ctx, pg.Scan(&b.Generation),
		`SELECT coalesce(max(generation), 0) FROM book_request_inbox`); err != nil {
		return b, fmt.Errorf("reading the request inbox bound: %w", err)
	}
	return b, nil
}

// DueInboxMarks reads the marks within the bound, after the cursor, in keyset
// order (next_attempt_at, book_id), at most limit.
func DueInboxMarks(ctx context.Context, db pg.DBI, bound InboxBound, after InboxCursor, limit int) ([]InboxMark, error) {
	var out []InboxMark
	if _, err := db.QueryContext(ctx, &out, `SELECT book_id, generation, marked_at, attempts, next_attempt_at
		FROM book_request_inbox
		WHERE next_attempt_at <= ?0 AND generation <= ?1 AND (next_attempt_at, book_id) > (?2, ?3)
		ORDER BY next_attempt_at, book_id
		LIMIT ?4`, bound.Now, bound.Generation, after.NextAttemptAt, after.BookID, limit); err != nil {
		return nil, fmt.Errorf("reading due request inbox marks: %w", err)
	}
	return out, nil
}

// MatchBook is a marked book as the matcher reads it.
type MatchBook struct {
	requestmatch.Book
	Path         string
	RegisterDate time.Time
	// HasDisplay is whether the book has an author line yet.
	HasDisplay bool
}

type matchBookRow struct {
	catalogExactRow
	Visible      bool      `pg:"visible"`
	Path         string    `pg:"path"`
	RegisterDate time.Time `pg:"registerdate"`
	HasDisplay   bool      `pg:"has_display"`
}

// MarkedBooks reads the books of the marks; an id with no book is missing.
func MarkedBooks(ctx context.Context, db pg.DBI, ids []int64) ([]MatchBook, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []matchBookRow
	if _, err := db.QueryContext(ctx, &rows, `SELECT b.id, coalesce(b.title, '') AS title,
			coalesce(b.lang, '') AS lang, coalesce(b.path, '') AS path, b.registerdate,
			coalesce(b.approved, false) AND NOT coalesce(b.duplicate_hidden, false) AS visible,
			EXISTS (SELECT 1 FROM book_author_display d WHERE d.book_id = b.id) AS has_display,
			(SELECT array_agg(DISTINCT x::text ORDER BY x::text)
				FROM book_author_display AS d, unnest(d.entity_ids) AS x WHERE d.book_id = b.id) AS entity_ids,
			(SELECT array_agg(d.search_key ORDER BY d.position)
				FROM book_author_display AS d WHERE d.book_id = b.id AND d.search_key <> '') AS name_keys
		FROM opds_catalog_book b WHERE b.id = ANY (?::bigint[])`, pg.Array(ids)); err != nil {
		return nil, fmt.Errorf("reading marked books: %w", err)
	}
	out := make([]MatchBook, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		b, err := exactRowBook(&r.catalogExactRow)
		if err != nil {
			return nil, err
		}
		b.Visible = r.Visible
		out = append(out, MatchBook{Book: b, Path: r.Path, RegisterDate: r.RegisterDate, HasDisplay: r.HasDisplay})
	}
	return out, nil
}

// RetireInboxMark deletes a handled mark, only in the generation read.
func RetireInboxMark(ctx context.Context, db pg.DBI, m InboxMark) (bool, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM book_request_inbox WHERE book_id = ? AND generation = ?`,
		m.BookID, m.Generation)
	if err != nil {
		return false, fmt.Errorf("retiring a request inbox mark: %w", err)
	}
	return res.RowsAffected() == 1, nil
}

// RetireInboxMarks retires a page of handled marks in one statement, each
// only in the generation read, and returns how many it deleted.
func RetireInboxMarks(ctx context.Context, db pg.DBI, marks []InboxMark) (int, error) {
	if len(marks) == 0 {
		return 0, nil
	}
	books := make([]int64, 0, len(marks))
	generations := make([]int64, 0, len(marks))
	for _, m := range marks {
		books = append(books, m.BookID)
		generations = append(generations, m.Generation)
	}
	res, err := db.ExecContext(ctx, `DELETE FROM book_request_inbox i
		USING unnest(?::bigint[], ?::bigint[]) AS m(book_id, generation)
		WHERE i.book_id = m.book_id AND i.generation = m.generation`, pg.Array(books), pg.Array(generations))
	if err != nil {
		return 0, fmt.Errorf("retiring request inbox marks: %w", err)
	}
	return res.RowsAffected(), nil
}

// DeferInboxMark puts a mark the matcher cannot use yet off until next,
// only in the generation read.
func DeferInboxMark(ctx context.Context, db pg.DBI, m InboxMark, reason string, next time.Time) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE book_request_inbox
		SET attempts = attempts + 1, next_attempt_at = ?, last_reason = ?
		WHERE book_id = ? AND generation = ?`, next, reason, m.BookID, m.Generation)
	if err != nil {
		return false, fmt.Errorf("deferring a request inbox mark: %w", err)
	}
	return res.RowsAffected() == 1, nil
}

// GiveUpInboxMark deletes a mark that stayed unmatchable too long and counts
// it, in one statement and only in the generation read: a stale give-up
// neither deletes nor counts.
func GiveUpInboxMark(ctx context.Context, db pg.DBI, m InboxMark, reason string) (bool, error) {
	_ = reason
	res, err := db.ExecContext(ctx, `WITH d AS (
			DELETE FROM book_request_inbox WHERE book_id = ? AND generation = ? RETURNING 1)
		UPDATE book_request_matcher SET gave_up_total = gave_up_total + 1 WHERE EXISTS (SELECT 1 FROM d)`,
		m.BookID, m.Generation)
	if err != nil {
		return false, fmt.Errorf("giving up a request inbox mark: %w", err)
	}
	return res.RowsAffected() == 1, nil
}

// Walk kinds.
const (
	WalkBackfill = "backfill"
	WalkSweep    = "sweep"
)

// Walk is a walk in progress over a request's candidates.
type Walk struct {
	Kind      string
	After     CatalogCursor
	StartedAt time.Time
	// Pages is the pages read so far, over every pass the walk spans.
	Pages int
}

// MatchRequest is an open request as the matcher reads it.
type MatchRequest struct {
	ID        int64
	Status    models.RequestStatus
	CreatedAt time.Time
	R         requestmatch.Request
	// Walk is the walk in progress, if any.
	Walk                  *Walk
	BackfilledAt, SweptAt *time.Time
}

type matchRequestRow struct {
	ID             int64                `pg:"id"`
	Status         models.RequestStatus `pg:"status"`
	CreatedAt      time.Time            `pg:"created_at"`
	TitleKey       string               `pg:"title_key"`
	Lang           string               `pg:"lang"`
	Author         string               `pg:"author"`
	EntityIDs      []string             `pg:"author_entity_ids,array"`
	WalkKind       *string              `pg:"walk_kind"`
	WalkAfterTitle *string              `pg:"walk_after_title"`
	WalkAfterID    *int64               `pg:"walk_after_id"`
	WalkStartedAt  *time.Time           `pg:"walk_started_at"`
	WalkPages      *int                 `pg:"walk_pages"`
	BackfilledAt   *time.Time           `pg:"backfilled_at"`
	SweptAt        *time.Time           `pg:"swept_at"`
}

func (r *matchRequestRow) request() (MatchRequest, error) {
	out := MatchRequest{ID: r.ID, Status: r.Status, CreatedAt: r.CreatedAt,
		R:            requestmatch.Request{TitleKey: r.TitleKey, Lang: r.Lang, Persons: requestmatch.Persons(r.Author)},
		BackfilledAt: r.BackfilledAt, SweptAt: r.SweptAt}
	for _, s := range r.EntityIDs {
		id, err := uuid.Parse(s)
		if err != nil {
			return out, fmt.Errorf("request %d: author entity %q: %w", r.ID, s, err)
		}
		out.R.EntityIDs = append(out.R.EntityIDs, id)
	}
	if r.WalkKind != nil && r.WalkAfterTitle != nil && r.WalkAfterID != nil && r.WalkStartedAt != nil &&
		r.WalkPages != nil {
		out.Walk = &Walk{Kind: *r.WalkKind, After: CatalogCursor{Title: *r.WalkAfterTitle, ID: *r.WalkAfterID},
			StartedAt: *r.WalkStartedAt, Pages: *r.WalkPages}
	}
	return out, nil
}

const matchRequestColumns = `id, status, created_at, title_key, lang, coalesce(author, '') AS author,
	author_entity_ids, walk_kind, walk_after_title, walk_after_id, walk_started_at, walk_pages, backfilled_at,
	swept_at`

// LoadStats is what loading the open requests cost beyond the read.
type LoadStats struct {
	// Resolved is the requests whose author was resolved from its text.
	Resolved int
}

// LoadOpenRequestsForMatch reads every open request as the matcher reads it,
// with the author entities as they are now (Phase 3 review, B2): each saved
// entity is joined by the live root its merged_into chain leads to, and a
// request with persons but no saved entity, filed before any entity carried
// the name, is resolved from its text. The filing is not rewritten.
func LoadOpenRequestsForMatch(ctx context.Context, db pg.DBI) ([]MatchRequest, LoadStats, error) {
	return loadMatchRequests(ctx, db, "")
}

// loadMatchRequests is LoadOpenRequestsForMatch over the open requests that
// also meet where (none when empty), whose parameters follow.
func loadMatchRequests(ctx context.Context, db pg.DBI, where string, params ...interface{}) (
	[]MatchRequest, LoadStats, error) {
	var stats LoadStats
	var rows []matchRequestRow
	query := `SELECT ` + matchRequestColumns + ` FROM book_request WHERE status IN (?)`
	if where != "" {
		query += ` AND ` + where
	}
	if _, err := db.QueryContext(ctx, &rows, query+` ORDER BY id`,
		append([]interface{}{pg.In(openStatuses())}, params...)...); err != nil {
		return nil, stats, fmt.Errorf("loading open requests for the matcher: %w", err)
	}
	out := make([]MatchRequest, 0, len(rows))
	var saved []string
	for i := range rows {
		r, err := rows[i].request()
		if err != nil {
			return nil, stats, err
		}
		saved = append(saved, rows[i].EntityIDs...)
		out = append(out, r)
	}
	roots, err := liveEntityRoots(ctx, db, saved)
	if err != nil {
		return nil, stats, err
	}
	for i := range out {
		r := &out[i].R
		if len(r.EntityIDs) == 0 {
			if len(r.Persons) == 0 {
				continue
			}
			if r.EntityIDs, err = ResolveAuthorEntities(ctx, db, r.Persons); err != nil {
				return nil, stats, err
			}
			stats.Resolved++
			continue
		}
		for _, id := range slices.Clone(r.EntityIDs) {
			if root, ok := roots[id]; ok && !slices.Contains(r.EntityIDs, root) {
				r.EntityIDs = append(r.EntityIDs, root)
			}
		}
	}
	return out, stats, nil
}

// liveEntityRootsSQL follows each entity's merged_into chain to the live
// entity at its end. ?0 is the entities, ?1 the depth bound.
const liveEntityRootsSQL = `
WITH RECURSIVE chain (start_id, id, depth) AS (
    SELECT e.id, e.id, 0 FROM author_entity AS e WHERE e.id = ANY (?0::uuid[])
    UNION ALL
    SELECT chain.start_id, e.merged_into, chain.depth + 1
    FROM chain
    JOIN author_entity AS e ON e.id = chain.id
    WHERE e.merged_into IS NOT NULL AND chain.depth < ?1
)
SELECT chain.start_id::text AS start_id, chain.id::text AS root_id
FROM chain
JOIN author_entity AS live ON live.id = chain.id AND live.merged_into IS NULL`

type entityRootRow struct {
	StartID string `pg:"start_id"`
	RootID  string `pg:"root_id"`
}

// liveEntityRoots maps each entity to the live entity its merges lead to; an
// entity gone or past the depth bound has none.
func liveEntityRoots(ctx context.Context, db pg.DBI, ids []string) (map[uuid.UUID]uuid.UUID, error) {
	roots := map[uuid.UUID]uuid.UUID{}
	if len(ids) == 0 {
		return roots, nil
	}
	var rows []entityRootRow
	if _, err := db.QueryContext(ctx, &rows, liveEntityRootsSQL, pg.Array(ids), mergeDepth); err != nil {
		return nil, fmt.Errorf("following merged author entities: %w", err)
	}
	for _, row := range rows {
		start, err := uuid.Parse(row.StartID)
		if err != nil {
			return nil, err
		}
		root, err := uuid.Parse(row.RootID)
		if err != nil {
			return nil, err
		}
		roots[start] = root
	}
	return roots, nil
}

// RequestsToSweep is the ids of open, backfilled requests whose sweep is in
// progress or whose last sweep (or backfill) ended before olderThan, those in
// progress first, then the longest unswept, at most limit.
func RequestsToSweep(ctx context.Context, db pg.DBI, olderThan time.Time, limit int) ([]int64, error) {
	var ids []int64
	if _, err := db.QueryContext(ctx, &ids, `SELECT id FROM book_request
		WHERE status IN (?0) AND backfilled_at IS NOT NULL
			AND (walk_kind = ?1 OR coalesce(swept_at, backfilled_at) <= ?2)
		ORDER BY walk_kind IS NULL, coalesce(swept_at, backfilled_at), id
		LIMIT ?3`, pg.In(openStatuses()), WalkSweep, olderThan, limit); err != nil {
		return nil, fmt.Errorf("reading requests to sweep: %w", err)
	}
	return ids, nil
}

// RunRequestStep runs fn in a write transaction of the matcher's session
// (MatcherSession.Write) that took the request's row first. A request that is
// no longer open is skipped: open is false and fn does not run. fn's writes
// to proposals come after the request's row, in the order every request
// transition takes.
func RunRequestStep(ctx context.Context, s *MatcherSession, requestID int64, fn func(tx *pg.Tx) error) (
	open bool, err error) {
	err = s.Write(ctx, func(tx *pg.Tx) error {
		req, lockErr := lockRequestByID(ctx, tx, requestID)
		if errors.Is(lockErr, ErrRequestNotFound) {
			return nil
		}
		if lockErr != nil {
			return lockErr
		}
		if !req.Status.IsOpen() {
			return nil
		}
		open = true
		return fn(tx)
	})
	return open, err
}

// LoadWalk reads a request's walk in progress, or nil.
func LoadWalk(ctx context.Context, db pg.DBI, requestID int64) (*Walk, error) {
	var row matchRequestRow
	if _, err := db.QueryOneContext(ctx, &row, `SELECT `+matchRequestColumns+` FROM book_request WHERE id = ?`,
		requestID); err != nil {
		return nil, fmt.Errorf("reading a request walk: %w", err)
	}
	r, err := row.request()
	return r.Walk, err
}

// SaveWalk stores a walk's cursor after a page whose proposals were inserted
// in the same transaction.
func SaveWalk(ctx context.Context, db pg.DBI, requestID int64, w Walk) error {
	if _, err := db.ExecContext(ctx, `UPDATE book_request
		SET walk_kind = ?, walk_after_title = ?, walk_after_id = ?, walk_started_at = ?, walk_pages = ?
		WHERE id = ?`, w.Kind, w.After.Title, w.After.ID, w.StartedAt, w.Pages, requestID); err != nil {
		return fmt.Errorf("saving a request walk: %w", err)
	}
	return nil
}

// FinishWalk ends a walk whose range is read to its end: backfilled_at or
// swept_at is set and the cursor cleared. A walk of another kind in progress
// is left alone (false).
func FinishWalk(ctx context.Context, db pg.DBI, requestID int64, kind string) (bool, error) {
	column := "backfilled_at"
	if kind == WalkSweep {
		column = "swept_at"
	}
	res, err := db.ExecContext(ctx, `UPDATE book_request
		SET `+column+` = now(), walk_kind = NULL, walk_after_title = NULL, walk_after_id = NULL,
			walk_started_at = NULL, walk_pages = NULL
		WHERE id = ? AND (walk_kind IS NULL OR walk_kind = ?)`, requestID, kind)
	if err != nil {
		return false, fmt.Errorf("finishing a request walk: %w", err)
	}
	return res.RowsAffected() == 1, nil
}

// InsertMatchProposalLocked proposes a book for a request whose row the
// caller's transaction already holds (RunRequestStep), with the same
// conflict rule and event as InsertMatchProposal.
func InsertMatchProposalLocked(ctx context.Context, tx *pg.Tx, requestID, bookID int64,
	verdict models.MatchVerdict) (bool, error) {
	return insertProposal(ctx, tx, requestID, bookID, verdict)
}

// MatcherPass is what SetMatcherPass records of a pass.
type MatcherPass struct {
	Books, Errors, GaveUp int
	Swept                 bool
}

// SetMatcherPass records the last pass on the matcher's row.
func SetMatcherPass(ctx context.Context, db pg.DBI, p MatcherPass) error {
	if _, err := db.ExecContext(ctx, `UPDATE book_request_matcher
		SET last_pass_at = now(), last_pass_books = ?, last_pass_errors = ?, last_pass_gave_up = ?,
			last_sweep_at = CASE WHEN ? THEN now() ELSE last_sweep_at END`,
		p.Books, p.Errors, p.GaveUp, p.Swept); err != nil {
		return fmt.Errorf("recording the request matcher pass: %w", err)
	}
	return nil
}
