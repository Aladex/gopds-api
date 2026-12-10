package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Reads the request routes need besides the transitions (plan
// 2026-12-09-mom-buy, Phase 4). None of them locks or writes: they run on the
// pool, outside any transaction.

// JoinableRequest is the open request a create with these fields would join
// now, or nil: the same title key, the same language and agreeing persons,
// the oldest first. The form's check asks it; CreateRequest decides again
// under its locks.
func JoinableRequest(ctx context.Context, db pg.DBI, titleKey, lang, author string) (*models.Request, error) {
	if titleKey == "" {
		return nil, nil
	}
	return findJoinable(ctx, db, titleKey, lang, author, false)
}

// VotedRequestIDs reports which of the requests the user votes on.
func VotedRequestIDs(ctx context.Context, db pg.DBI, userID int64, ids []int64) (map[int64]bool, error) {
	voted := map[int64]bool{}
	if userID <= 0 || len(ids) == 0 {
		return voted, nil
	}
	var mine []int64
	if _, err := db.QueryContext(ctx, &mine, `SELECT request_id FROM book_request_vote
		WHERE user_id = ? AND request_id IN (?)`, userID, pg.In(ids)); err != nil {
		return nil, fmt.Errorf("reading the reader's votes: %w", err)
	}
	for _, id := range mine {
		voted[id] = true
	}
	return voted, nil
}

// RequestPublicIDs maps request ids to their public ids.
func RequestPublicIDs(ctx context.Context, db pg.DBI, ids []int64) (map[int64]uuid.UUID, error) {
	out := map[int64]uuid.UUID{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		ID       int64     `pg:"id"`
		PublicID uuid.UUID `pg:"public_id,type:uuid"`
	}
	if _, err := db.QueryContext(ctx, &rows, `SELECT id, public_id FROM book_request WHERE id IN (?)`,
		pg.In(ids)); err != nil {
		return nil, fmt.Errorf("reading request public ids: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = r.PublicID
	}
	return out, nil
}

// ListOpenRequests reads every open request, the most wanted first: what the
// search card's lookup filters in memory.
func ListOpenRequests(ctx context.Context, db pg.DBI) ([]models.Request, error) {
	var out []models.Request
	if _, err := db.QueryContext(ctx, &out, `SELECT * FROM book_request WHERE status IN (?)
		ORDER BY voters DESC, id`, pg.In(openStatuses())); err != nil {
		return nil, fmt.Errorf("listing open requests: %w", err)
	}
	return out, nil
}

// UserLanguages is the user's books and interface languages, the ones a
// request they file without a language falls back to (Q4); each is empty
// when unset or when the user no longer exists, and the books language may be
// the catalog filter AllLanguages.
func UserLanguages(ctx context.Context, db pg.DBI, userID int64) (books, iface string, err error) {
	if _, err := db.QueryOneContext(ctx, pg.Scan(&books, &iface), `SELECT
		coalesce((SELECT books_lang FROM auth_user WHERE id = ?0), ''),
		coalesce((SELECT interface_lang FROM auth_user WHERE id = ?0), '')`, userID); err != nil {
		return "", "", fmt.Errorf("reading the user's languages: %w", err)
	}
	return books, iface, nil
}

// GetOwnRequest is one request as the user's own list shows it;
// ErrRequestNotFound when the user neither filed it nor votes on it.
func GetOwnRequest(ctx context.Context, db pg.DBI, userID int64, publicID uuid.UUID) (*OwnRequestItem, error) {
	var rows []ownRequestRow
	if _, err := db.QueryContext(ctx, &rows, ownRequestSelect+`
		WHERE r.public_id = ?1 AND (v.user_id IS NOT NULL OR r.filer_id = ?0)`, userID, publicID); err != nil {
		return nil, fmt.Errorf("reading an own request: %w", err)
	}
	if len(rows) == 0 {
		return nil, ErrRequestNotFound
	}
	item := rows[0].item()
	return &item, nil
}

// RequestOfMatch is the public id of a proposal's request.
func RequestOfMatch(ctx context.Context, db pg.DBI, matchID int64) (uuid.UUID, error) {
	var id uuid.UUID
	_, err := db.QueryOneContext(ctx, pg.Scan(&id), `SELECT r.public_id FROM book_request_match m
		JOIN book_request r ON r.id = m.request_id WHERE m.id = ?`, matchID)
	if errors.Is(err, pg.ErrNoRows) {
		return uuid.Nil, ErrRequestNotFound
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("reading a proposal's request: %w", err)
	}
	return id, nil
}

// ModerationCounts are the sizes of the moderation lists and of the queue.
type ModerationCounts struct {
	Open, Closed, Queue int
}

// CountModerationRequests counts the open and closed requests and the open
// ones that need a moderator.
func CountModerationRequests(ctx context.Context, db pg.DBI) (ModerationCounts, error) {
	var c ModerationCounts
	if _, err := db.QueryOneContext(ctx, pg.Scan(&c.Open, &c.Closed), `SELECT
		count(*) FILTER (WHERE status IN (?0)), count(*) FILTER (WHERE status NOT IN (?0))
		FROM book_request`, pg.In(openStatuses())); err != nil {
		return ModerationCounts{}, fmt.Errorf("counting requests for moderation: %w", err)
	}
	queue, err := ModerationQueueSize(ctx, db)
	if err != nil {
		return ModerationCounts{}, err
	}
	c.Queue = queue
	return c, nil
}

// PendingMatchCounts counts the pending proposals of each request.
func PendingMatchCounts(ctx context.Context, db pg.DBI, requestIDs []int64) (map[int64]int, error) {
	return idMap[int](ctx, db, requestIDs, "counting pending proposals", `SELECT request_id AS k, count(*) AS v
		FROM book_request_match WHERE request_id IN (?) AND state = 'pending' GROUP BY request_id`)
}

// Usernames maps user ids to logins; a deleted account is absent.
func Usernames(ctx context.Context, db pg.DBI, ids []int64) (map[int64]string, error) {
	return idMap[string](ctx, db, ids, "reading usernames",
		`SELECT id AS k, username AS v FROM auth_user WHERE id IN (?)`)
}

// idMap runs a query over the ids that selects pairs k, v, and maps each k
// to its v. No ids, no query.
func idMap[T any](ctx context.Context, db pg.DBI, ids []int64, what, query string) (map[int64]T, error) {
	out := map[int64]T{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		K int64 `pg:"k"`
		V T     `pg:"v"`
	}
	if _, err := db.QueryContext(ctx, &rows, query, pg.In(ids)); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	for _, r := range rows {
		out[r.K] = r.V
	}
	return out, nil
}

// ProposedBook is what a moderator sees of a proposed book, visible or not.
type ProposedBook struct {
	Title, Authors, Lang string
	Added                time.Time
}

// ProposedBooks reads the books of proposals, visible or not: a moderator
// judges a proposal whose book was hidden since.
func ProposedBooks(ctx context.Context, db pg.DBI, bookIDs []int64) (map[int64]ProposedBook, error) {
	out := map[int64]ProposedBook{}
	if len(bookIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID           int64     `pg:"id"`
		Title        string    `pg:"title"`
		Lang         string    `pg:"lang"`
		RegisterDate time.Time `pg:"registerdate"`
		Authors      string    `pg:"authors"`
	}
	if _, err := db.QueryContext(ctx, &rows, `SELECT b.id, b.title, coalesce(b.lang, '') AS lang, b.registerdate,
		coalesce((SELECT string_agg(d.display, ', ' ORDER BY d.position)
			FROM book_author_display AS d WHERE d.book_id = b.id AND d.display <> ''), '') AS authors
		FROM opds_catalog_book AS b WHERE b.id IN (?)`, pg.In(bookIDs)); err != nil {
		return nil, fmt.Errorf("reading proposed books: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = ProposedBook{Title: r.Title, Authors: r.Authors, Lang: r.Lang, Added: r.RegisterDate}
	}
	return out, nil
}

// UploadRef is an upload as a request's moderator sees it.
type UploadRef struct {
	PublicID uuid.UUID
	Status   string
}

// UploadRefs reads the public id and status of uploads.
func UploadRefs(ctx context.Context, db pg.DBI, uploadIDs []int64) (map[int64]UploadRef, error) {
	out := map[int64]UploadRef{}
	if len(uploadIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID       int64     `pg:"id"`
		PublicID uuid.UUID `pg:"public_id,type:uuid"`
		Status   string    `pg:"status"`
	}
	if _, err := db.QueryContext(ctx, &rows, `SELECT id, public_id, status FROM book_upload WHERE id IN (?)`,
		pg.In(uploadIDs)); err != nil {
		return nil, fmt.Errorf("reading linked uploads: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = UploadRef{PublicID: r.PublicID, Status: r.Status}
	}
	return out, nil
}

// RequestMailContext is what the mailer re-reads before sending one row:
// the recipient, the request as it is now, and whether the mail still
// applies.
type RequestMailContext struct {
	Email         string
	InterfaceLang string
	Status        models.RequestStatus
	Title         string
	Author        string
	BookID        *int64
	ReasonClass   *models.RequestReasonClass
	ReasonText    *string
	// Applies is false when the request left the mail's status, the user is
	// inactive, or no longer votes (for a removed request: is not the filer
	// or no longer votes).
	Applies bool
}

// statusOfMail is the status a mail kind reports.
func statusOfMail(kind models.RequestMailKind) (models.RequestStatus, bool) {
	switch kind {
	case models.RequestMailAppeared:
		return models.RequestAppeared, true
	case models.RequestMailNotPossible:
		return models.RequestNotPossible, true
	case models.RequestMailRemoved:
		return models.RequestRemoved, true
	}
	return "", false
}

// GetRequestMailContext reads one outbox row's recipient and request. A user
// or request that is gone is a context that does not apply.
func GetRequestMailContext(ctx context.Context, db pg.DBI, m *models.RequestMail) (*RequestMailContext, error) {
	want, ok := statusOfMail(m.Kind)
	if !ok {
		return &RequestMailContext{}, nil
	}
	var row struct {
		Email         string                     `pg:"email"`
		InterfaceLang string                     `pg:"interface_lang"`
		Active        bool                       `pg:"active"`
		Status        models.RequestStatus       `pg:"status"`
		Title         string                     `pg:"title"`
		Author        string                     `pg:"author"`
		BookID        *int64                     `pg:"book_id"`
		ReasonClass   *models.RequestReasonClass `pg:"reason_class"`
		ReasonText    *string                    `pg:"reason_text"`
		Votes         bool                       `pg:"votes"`
		Filed         bool                       `pg:"filed"`
	}
	_, err := db.QueryOneContext(ctx, &row, `SELECT u.email, coalesce(u.interface_lang, '') AS interface_lang,
			coalesce(u.active, false) AS active, r.status, r.title, r.author, r.book_id, r.reason_class, r.reason_text,
			EXISTS (SELECT 1 FROM book_request_vote v WHERE v.request_id = r.id AND v.user_id = u.id) AS votes,
			coalesce(r.filer_id = u.id, false) AS filed
		FROM book_request r, auth_user u WHERE r.id = ? AND u.id = ?`, m.RequestID, m.UserID)
	if errors.Is(err, pg.ErrNoRows) {
		return &RequestMailContext{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading a request mail's context: %w", err)
	}
	applies := row.Active && row.Status == want && row.Votes
	if m.Kind == models.RequestMailRemoved {
		applies = applies && row.Filed
	}
	return &RequestMailContext{Email: row.Email, InterfaceLang: row.InterfaceLang, Status: row.Status,
		Title: row.Title, Author: row.Author, BookID: row.BookID, ReasonClass: row.ReasonClass, ReasonText: row.ReasonText,
		Applies: applies}, nil
}
