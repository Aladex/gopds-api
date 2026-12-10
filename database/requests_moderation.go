package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Moderator transitions. The caller (the route, behind RequireModeratorNow)
// has checked that moderatorID moderates; this layer guards the statuses, the
// claimer and the closed sets.

// maxReasonRunes bounds a moderator's free-text reason.
const maxReasonRunes = 1000

// mergeRows are the two requests of a merge: the source and the target.
const mergeRows = 2

// Keys of the event details.
const (
	detailBookID  = "book_id"
	detailMatchID = "match_id"
	detailClass   = "class"
	detailSource  = "source"
)

// Claim takes a waiting request: the moderator will look for the book.
func Claim(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64) error {
	return guardedMove(ctx, db, moderatorID, "claimed", `UPDATE book_request
		SET status = 'claimed', claimed_by = ?1, claimed_at = now(), status_changed_at = now()
		WHERE public_id = ?0 AND status = ANY(?2) RETURNING id`,
		publicID, moderatorID, pg.Array([]string{string(models.RequestWaiting)}))
}

// Release gives a claimed request back to waiting. Any moderator may, and the
// event says who.
func Release(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64) error {
	return guardedMove(ctx, db, moderatorID, "released", `UPDATE book_request
		SET status = 'waiting', claimed_by = NULL, claimed_at = NULL, status_changed_at = now()
		WHERE public_id = ?0 AND status = ANY(?2) RETURNING id`,
		publicID, moderatorID, pg.Array([]string{string(models.RequestClaimed)}))
}

// guardedMove runs one guarded UPDATE returning the request's id and writes
// its event; no row is ErrRequestConflict.
func guardedMove(ctx context.Context, db *pg.DB, moderatorID int64, action, query string, params ...interface{}) error {
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		var ids []int64
		if _, err := tx.QueryContext(ctx, &ids, query, params...); err != nil {
			return fmt.Errorf("request transition %s: %w", action, err)
		}
		if len(ids) == 0 {
			return ErrRequestConflict
		}
		return requestEvent(ctx, tx, ids[0], moderatorID, action, nil)
	})
}

// MarkBought records that the claiming moderator bought the book. First the
// recheck runs (on the pool, outside any transaction: its fuzzy read has a
// deadline) and the pairs the request already answered (rejected, or seen by
// the filer) are dropped from its hits. Hits left and no force: they come
// back with ErrLooksPresent and nothing changes.
func MarkBought(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64, force bool,
	recheck func() ([]CatalogHit, error)) ([]CatalogHit, error) {
	req, err := GetRequestByPublicID(ctx, db, publicID)
	if err != nil {
		return nil, err
	}
	if req.Status != models.RequestClaimed {
		return nil, ErrRequestConflict
	}
	if req.ClaimedBy == nil || *req.ClaimedBy != moderatorID {
		return nil, ErrNotClaimer
	}
	var hits []CatalogHit
	if recheck != nil {
		if hits, err = recheck(); err != nil {
			return nil, fmt.Errorf("rechecking the catalog: %w", err)
		}
		if hits, err = withoutAnsweredPairs(ctx, db, req.ID, hits); err != nil {
			return nil, err
		}
	}
	if len(hits) > 0 && !force {
		return hits, ErrLooksPresent
	}
	err = guardedMove(ctx, db, moderatorID, "bought", `UPDATE book_request
		SET status = 'bought', bought_at = now(), status_changed_at = now()
		WHERE id = ?0 AND claimed_by = ?1 AND status = ANY(?2) RETURNING id`,
		req.ID, moderatorID, pg.Array([]string{string(models.RequestClaimed)}))
	return hits, err
}

func withoutAnsweredPairs(ctx context.Context, db pg.DBI, requestID int64, hits []CatalogHit) ([]CatalogHit, error) {
	if len(hits) == 0 {
		return hits, nil
	}
	var answered []int64
	if _, err := db.QueryContext(ctx, &answered, `SELECT book_id FROM book_request_match
		WHERE request_id = ? AND state IN ('rejected', 'info')`, requestID); err != nil {
		return nil, fmt.Errorf("reading answered pairs: %w", err)
	}
	return slices.DeleteFunc(slices.Clone(hits), func(h CatalogHit) bool {
		return slices.Contains(answered, h.BookID)
	}), nil
}

// closing is one close of a request.
type closing struct {
	to         models.RequestStatus
	from       []models.RequestStatus
	bookID     *int64
	source     *models.RequestSource
	class      *models.RequestReasonClass
	text       *string
	mergedInto *int64
	// mail is the outbox kind: every current voter gets one, or the filer
	// alone, while still voting, when filerOnly.
	mail      models.RequestMailKind
	filerOnly bool
	detail    map[string]any
	// signer is the login to sign with when the actor's account is gone
	// (actor 0): an approved upload whose moderator was deleted since.
	signer *string
}

// closeRequest closes a request in tx with one guarded UPDATE, then
// supersedes its pending proposals, resolves its complaints, writes the
// outbox rows from the votes as they are after the update took the row, and
// signs the event. No row is ErrRequestConflict. An actor of 0 signs with
// c.signer and leaves the actor columns NULL.
func closeRequest(ctx context.Context, tx *pg.Tx, requestID, moderatorID int64, c *closing) error {
	var closedID []int64
	if _, err := tx.QueryContext(ctx, &closedID, `UPDATE book_request
		SET status = ?2, closed_at = now(), status_changed_at = now(),
			decided_by = NULLIF(?1, 0), decided_by_name = coalesce((SELECT username FROM auth_user WHERE id = ?1), ?9),
			voters_at_close = voters, claimed_by = NULL, claimed_at = NULL, open_complaints = 0,
			book_id = ?4, source = ?5, reason_class = ?6, reason_text = ?7, merged_into = ?8
		WHERE id = ?0 AND status = ANY(?3) RETURNING id`,
		requestID, moderatorID, string(c.to), pg.Array(statusStrings(c.from...)),
		c.bookID, c.source, c.class, c.text, c.mergedInto, c.signer); err != nil {
		return fmt.Errorf("closing a request as %s: %w", c.to, err)
	}
	if len(closedID) == 0 {
		return ErrRequestConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_request_match SET state = 'superseded'
		WHERE request_id = ? AND state = 'pending'`, requestID); err != nil {
		return fmt.Errorf("superseding proposals: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_request_complaint SET resolved_at = now(), resolved_by = NULLIF(?, 0)
		WHERE request_id = ? AND resolved_at IS NULL`, moderatorID, requestID); err != nil {
		return fmt.Errorf("resolving complaints: %w", err)
	}
	if c.mail != "" {
		voters := `SELECT request_id, user_id, ?1 FROM book_request_vote WHERE request_id = ?0`
		if c.filerOnly {
			voters = `SELECT v.request_id, v.user_id, ?1 FROM book_request_vote v
				JOIN book_request r ON r.id = v.request_id AND r.filer_id = v.user_id WHERE v.request_id = ?0`
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_request_mail (request_id, user_id, kind) `+voters+`
			ON CONFLICT ON CONSTRAINT book_request_mail_kind_key DO NOTHING`, requestID, string(c.mail)); err != nil {
			return fmt.Errorf("queueing request mail: %w", err)
		}
	}
	return requestEvent(ctx, tx, requestID, moderatorID, string(c.to), c.detail)
}

// visibleBook reads what a close needs of a catalog book; a book that is
// missing, unapproved or a hidden duplicate is ErrBookNotVisible.
func visibleBook(ctx context.Context, db pg.DBI, bookID int64) (registered time.Time, path string, err error) {
	_, err = db.QueryOneContext(ctx, pg.Scan(&registered, &path), `SELECT registerdate, path FROM opds_catalog_book
		WHERE id = ? AND coalesce(approved, false) AND NOT coalesce(duplicate_hidden, false)`, bookID)
	if errors.Is(err, pg.ErrNoRows) {
		return time.Time{}, "", ErrBookNotVisible
	}
	if err != nil {
		return time.Time{}, "", fmt.Errorf("reading a catalog book: %w", err)
	}
	return registered, path, nil
}

// LinkBook closes an open request as appeared with a catalog book a moderator
// names. Source bought only from bought; free and catalog from any open
// status. Upload and archive come from a confirmed proposal, never by hand.
func LinkBook(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID, bookID int64,
	source models.RequestSource) error {
	from := models.OpenRequestStatuses()
	switch source {
	case models.SourceBought:
		from = []models.RequestStatus{models.RequestBought}
	case models.SourceFree, models.SourceCatalog:
	case models.SourceUpload, models.SourceArchive:
		return ErrInvalidRequest
	default:
		return ErrInvalidRequest
	}
	if _, _, err := visibleBook(ctx, db, bookID); err != nil {
		return err
	}
	req, err := GetRequestByPublicID(ctx, db, publicID)
	if err != nil {
		return err
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		return closeRequest(ctx, tx, req.ID, moderatorID, &closing{
			to: models.RequestAppeared, from: from, bookID: &bookID, source: &source,
			mail: models.RequestMailAppeared, detail: map[string]any{detailBookID: bookID, detailSource: source},
		})
	})
}

// SourceOfMatch is where the book of a confirmed proposal came from: bought
// when the request was bought, an upload when its archive is an upload's, the
// catalog when the book was there before the request, else a new archive.
//
//nolint:gocritic // the plan's signature; the match is reserved for a later rule
func SourceOfMatch(_ models.RequestMatch, req models.Request, bookRegistered time.Time, bookPath string) models.RequestSource {
	switch {
	case req.Status == models.RequestBought:
		return models.SourceBought
	case strings.HasPrefix(bookPath, "upload-"):
		return models.SourceUpload
	case bookRegistered.Before(req.CreatedAt):
		return models.SourceCatalog
	default:
		return models.SourceArchive
	}
}

// ConfirmMatch confirms a pending proposal: the request closes as appeared
// with the proposed book. The request's row is taken first, as in every
// transaction that touches a request, then the proposal.
func ConfirmMatch(ctx context.Context, db *pg.DB, matchID, moderatorID int64) error {
	m := &models.RequestMatch{}
	if _, err := db.QueryOneContext(ctx, m, `SELECT * FROM book_request_match WHERE id = ?`, matchID); err != nil {
		if errors.Is(err, pg.ErrNoRows) {
			return ErrRequestNotFound
		}
		return fmt.Errorf("reading a proposal: %w", err)
	}
	if m.State != models.MatchPending {
		return ErrRequestConflict
	}
	registered, path, err := visibleBook(ctx, db, m.BookID)
	if err != nil {
		return err
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		req, err := lockRequestByID(ctx, tx, m.RequestID)
		if err != nil {
			return err
		}
		source := SourceOfMatch(*m, *req, registered, path)
		bookID := m.BookID
		err = closeRequest(ctx, tx, req.ID, moderatorID, &closing{
			to: models.RequestAppeared, from: models.OpenRequestStatuses(), bookID: &bookID, source: &source,
			mail:   models.RequestMailAppeared,
			detail: map[string]any{detailBookID: bookID, detailSource: source, detailMatchID: matchID},
		})
		if err != nil {
			return err
		}
		// The close superseded every pending proposal; this one is confirmed
		// instead, and only if it was pending until the close.
		res, err := tx.ExecContext(ctx, `UPDATE book_request_match
			SET state = 'confirmed', decided_by = ?, decided_at = now()
			WHERE id = ? AND state = 'superseded'`, moderatorID, matchID)
		if err != nil {
			return fmt.Errorf("confirming a proposal: %w", err)
		}
		if res.RowsAffected() == 0 {
			return ErrRequestConflict
		}
		return nil
	})
}

// lockRequestByID takes a request's row: the first lock of every
// transaction that changes a request or its proposals, so they queue on the
// request instead of deadlocking on the proposal.
func lockRequestByID(ctx context.Context, tx *pg.Tx, requestID int64) (*models.Request, error) {
	req := &models.Request{}
	if _, err := tx.QueryOneContext(ctx, req, `SELECT * FROM book_request WHERE id = ? FOR UPDATE`,
		requestID); err != nil {
		if errors.Is(err, pg.ErrNoRows) {
			return nil, ErrRequestNotFound
		}
		return nil, fmt.Errorf("locking a request: %w", err)
	}
	return req, nil
}

// RejectMatch answers «Нет» to a pending proposal; the pair is remembered and
// never proposed again. The request does not change. As in ConfirmMatch, the
// request's row is taken before the proposal's.
func RejectMatch(ctx context.Context, db *pg.DB, matchID, moderatorID int64) error {
	var requestID int64
	if _, err := db.QueryOneContext(ctx, pg.Scan(&requestID), `SELECT request_id FROM book_request_match
		WHERE id = ?`, matchID); err != nil {
		if errors.Is(err, pg.ErrNoRows) {
			return ErrRequestNotFound
		}
		return fmt.Errorf("reading a proposal: %w", err)
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if _, err := lockRequestByID(ctx, tx, requestID); err != nil {
			return err
		}
		var books []int64
		if _, err := tx.QueryContext(ctx, &books, `UPDATE book_request_match
			SET state = 'rejected', decided_by = ?1, decided_at = now()
			WHERE id = ?0 AND state = 'pending' RETURNING book_id`, matchID, moderatorID); err != nil {
			return fmt.Errorf("rejecting a proposal: %w", err)
		}
		if len(books) == 0 {
			return ErrRequestConflict
		}
		return requestEvent(ctx, tx, requestID, moderatorID, "match_rejected",
			map[string]any{detailBookID: books[0], detailMatchID: matchID})
	})
}

// InsertMatchProposal proposes a catalog book for an open request, unless the
// pair already has a row: a rejected or seen pair stays as it is. The event
// match_proposed (by the system) is written only for a new proposal. The
// request's row is taken first and its status read under that lock, so a
// proposal that queued behind a close finds the request final and inserts
// nothing.
func InsertMatchProposal(ctx context.Context, db *pg.DB, requestID, bookID int64, verdict models.MatchVerdict) (bool, error) {
	inserted := false
	err := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		req, err := lockRequestByID(ctx, tx, requestID)
		if err != nil {
			return err
		}
		if !req.Status.IsOpen() {
			return nil
		}
		inserted, err = insertProposal(ctx, tx, requestID, bookID, verdict)
		return err
	})
	return inserted, err
}

// insertProposal proposes a book for a request whose row tx holds: no
// proposal over an existing pair (rejected, information or pending), and a
// match_proposed event by the system for a new one.
func insertProposal(ctx context.Context, tx *pg.Tx, requestID, bookID int64, verdict models.MatchVerdict) (bool, error) {
	var ids []int64
	if _, err := tx.QueryContext(ctx, &ids, `INSERT INTO book_request_match (request_id, book_id, verdict, state)
		VALUES (?, ?, ?, 'pending') ON CONFLICT (request_id, book_id) DO NOTHING RETURNING id`,
		requestID, bookID, string(verdict)); err != nil {
		return false, fmt.Errorf("proposing a book: %w", err)
	}
	if len(ids) == 0 {
		return false, nil
	}
	return true, requestEvent(ctx, tx, requestID, 0, "match_proposed",
		map[string]any{detailBookID: bookID, "verdict": verdict, detailMatchID: ids[0]})
}

// reason checks a moderator's closing reason against the status it closes to.
func reason(to models.RequestStatus, class models.RequestReasonClass, text string) (*string, error) {
	text = strings.TrimSpace(text)
	if !class.ValidFor(to) || utf8.RuneCountInString(text) > maxReasonRunes {
		return nil, ErrInvalidRequest
	}
	if text == "" {
		return nil, nil
	}
	return &text, nil
}

// NotPossible closes an open request that cannot be bought; every voter is
// told why.
func NotPossible(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64,
	class models.RequestReasonClass, text string) error {
	note, err := reason(models.RequestNotPossible, class, text)
	if err != nil {
		return err
	}
	return closeByPublicID(ctx, db, publicID, moderatorID, &closing{
		to: models.RequestNotPossible, from: models.OpenRequestStatuses(), class: &class, text: note,
		mail: models.RequestMailNotPossible, detail: map[string]any{detailClass: class},
	})
}

// Remove takes an open request down; only its filer is told, and only while
// they still vote.
func Remove(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64,
	class models.RequestReasonClass, text string) error {
	note, err := reason(models.RequestRemoved, class, text)
	if err != nil {
		return err
	}
	return closeByPublicID(ctx, db, publicID, moderatorID, &closing{
		to: models.RequestRemoved, from: models.OpenRequestStatuses(), class: &class, text: note,
		mail: models.RequestMailRemoved, filerOnly: true, detail: map[string]any{detailClass: class},
	})
}

func closeByPublicID(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64, c *closing) error {
	req, err := GetRequestByPublicID(ctx, db, publicID)
	if err != nil {
		return err
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		return closeRequest(ctx, tx, req.ID, moderatorID, c)
	})
}

// Merge closes an open request into another open one: its votes move (a
// reader on both sides counted once), both voter counts are recounted, and no
// mail goes out. Both rows are taken in id order.
func Merge(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64, intoPublicID uuid.UUID) error {
	if publicID == intoPublicID {
		return ErrRequestConflict
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		var both []models.Request
		if _, err := tx.QueryContext(ctx, &both, `SELECT * FROM book_request WHERE public_id IN (?, ?)
			ORDER BY id FOR UPDATE`, publicID, intoPublicID); err != nil {
			return fmt.Errorf("locking the requests of a merge: %w", err)
		}
		if len(both) != mergeRows {
			return ErrRequestNotFound
		}
		source, target := both[0], both[1]
		if source.PublicID != publicID {
			source, target = target, source
		}
		if !source.Status.IsOpen() || !target.Status.IsOpen() {
			return ErrRequestConflict
		}
		if err := closeRequest(ctx, tx, source.ID, moderatorID, &closing{
			to: models.RequestMerged, from: models.OpenRequestStatuses(), mergedInto: &target.ID,
			detail: map[string]any{"into": target.PublicID},
		}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_request_vote (request_id, user_id, link, comment, created_at, seen_at)
			SELECT ?1, user_id, link, comment, created_at, seen_at FROM book_request_vote WHERE request_id = ?0
			ON CONFLICT (request_id, user_id) DO NOTHING`, source.ID, target.ID); err != nil {
			return fmt.Errorf("moving votes: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM book_request_vote WHERE request_id = ?`, source.ID); err != nil {
			return fmt.Errorf("removing moved votes: %w", err)
		}
		for _, id := range []int64{source.ID, target.ID} {
			if _, err := recountVoters(ctx, tx, id); err != nil {
				return err
			}
		}
		return requestEvent(ctx, tx, target.ID, moderatorID, "merged_in", map[string]any{"from": source.PublicID})
	})
}

// DismissComplaints resolves a request's open complaints without changing it.
func DismissComplaints(ctx context.Context, db *pg.DB, publicID uuid.UUID, moderatorID int64) error {
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		req, err := lockRequest(ctx, tx, publicID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE book_request_complaint SET resolved_at = now(), resolved_by = ?
			WHERE request_id = ? AND resolved_at IS NULL`, moderatorID, req.ID); err != nil {
			return fmt.Errorf("dismissing complaints: %w", err)
		}
		if err := recountComplaints(ctx, tx, req.ID); err != nil {
			return err
		}
		return requestEvent(ctx, tx, req.ID, moderatorID, "complaints_dismissed", nil)
	})
}

// needsModerator is an open request with a pending proposal or an open
// complaint (Q9).
const needsModerator = `(EXISTS (SELECT 1 FROM book_request_match m WHERE m.request_id = r.id AND m.state = 'pending')
	OR r.open_complaints > 0)`

// ListModerationRequests lists the open requests, those that need a moderator
// first, then by voters; or the closed ones, the latest first.
func ListModerationRequests(ctx context.Context, db pg.DBI, open bool, page Page) ([]models.Request, error) {
	limit, offset := page.bounds()
	query := `SELECT r.* FROM book_request r WHERE r.status IN (?2)
		ORDER BY ` + needsModerator + ` DESC, r.voters DESC, r.id LIMIT ?0 OFFSET ?1`
	if !open {
		query = `SELECT r.* FROM book_request r WHERE r.status NOT IN (?2)
			ORDER BY r.closed_at DESC, r.id DESC LIMIT ?0 OFFSET ?1`
	}
	var out []models.Request
	if _, err := db.QueryContext(ctx, &out, query, limit, offset, pg.In(openStatuses())); err != nil {
		return nil, fmt.Errorf("listing requests for moderation: %w", err)
	}
	return out, nil
}

// ModerationQueueSize counts the open requests that need a moderator.
func ModerationQueueSize(ctx context.Context, db pg.DBI) (int, error) {
	var n int
	if _, err := db.QueryOneContext(ctx, pg.Scan(&n), `SELECT count(*) FROM book_request r
		WHERE r.status IN (?) AND `+needsModerator, pg.In(openStatuses())); err != nil {
		return 0, fmt.Errorf("counting the moderation queue: %w", err)
	}
	return n, nil
}

// ModerationVote is a vote as a moderator sees it, with the voter's login.
type ModerationVote struct {
	UserID    int64     `pg:"user_id"`
	Username  string    `pg:"username"`
	Link      string    `pg:"link"`
	Comment   string    `pg:"comment"`
	CreatedAt time.Time `pg:"created_at"`
}

// RequestModerationDetail is everything a moderator sees of one request.
type RequestModerationDetail struct {
	Request    models.Request
	Votes      []ModerationVote
	Events     []models.RequestEvent
	Matches    []models.RequestMatch
	Complaints []models.RequestComplaint
	Uploads    []models.RequestUploadLink
}

// GetRequestForModeration reads a request with its votes, events, proposals,
// complaints and upload links.
func GetRequestForModeration(ctx context.Context, db pg.DBI, publicID uuid.UUID) (*RequestModerationDetail, error) {
	req, err := GetRequestByPublicID(ctx, db, publicID)
	if err != nil {
		return nil, err
	}
	d := &RequestModerationDetail{Request: *req}
	for _, part := range []struct {
		dst   interface{}
		query string
	}{
		{&d.Votes, `SELECT v.user_id, u.username, v.link, v.comment, v.created_at
			FROM book_request_vote v JOIN auth_user u ON u.id = v.user_id
			WHERE v.request_id = ? ORDER BY v.created_at, v.user_id`},
		{&d.Events, `SELECT * FROM book_request_event WHERE request_id = ? ORDER BY at, id`},
		{&d.Matches, `SELECT * FROM book_request_match WHERE request_id = ? ORDER BY found_at, id`},
		{&d.Complaints, `SELECT * FROM book_request_complaint WHERE request_id = ? ORDER BY created_at, user_id`},
		{&d.Uploads, `SELECT * FROM book_request_upload WHERE request_id = ? ORDER BY created_at, upload_id`},
	} {
		if _, err := db.QueryContext(ctx, part.dst, part.query, req.ID); err != nil {
			return nil, fmt.Errorf("reading a request for moderation: %w", err)
		}
	}
	return d, nil
}
