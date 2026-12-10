package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gopds-api/internal/requestmatch"
	"gopds-api/internal/requesttext"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Book requests («Мам, купи», plan 2026-12-09-mom-buy, phase 2). Every status
// change is one UPDATE guarded by the statuses it may leave, and writes its
// event row and its outbox rows in the same transaction. A transaction that
// touches a request takes the request's row first, so a vote, a withdrawal
// and a decision on one request run one after another.

var (
	// ErrRequestConflict means the request was not in a status the transition
	// may leave: another decision came first.
	ErrRequestConflict = errors.New("database: request transition refused")
	// ErrRequestNotFound means no request has that public id.
	ErrRequestNotFound = errors.New("database: request not found")
	// ErrOpenLimit means the filer already has the most open requests allowed.
	ErrOpenLimit = errors.New("database: open request limit reached")
	// ErrInvalidRequest marks input the schema or the closed sets refuse.
	ErrInvalidRequest = errors.New("database: invalid request input")
	// ErrLooksPresent means the recheck before buying found the book in the
	// catalog; MarkBought returns the hits with it.
	ErrLooksPresent = errors.New("database: the book looks present in the catalog")
	// ErrBookNotVisible means the book is missing, unapproved or a hidden
	// duplicate.
	ErrBookNotVisible = errors.New("database: book not visible")
	// ErrNotClaimer means another moderator holds the claim.
	ErrNotClaimer = errors.New("database: only the claiming moderator may do that")
)

// The advisory lock classes of a create, taken in this order everywhere: the
// filer, then the title key. Their own classes, so neither collides with the
// matcher's or the publish lock.
const (
	requestUserLockClass  int32 = 0x72717375 // 'rqsu'
	requestTitleLockClass int32 = 0x72717374 // 'rqst'
	requestMailLockClass  int32 = 0x72716d6c // 'rqml'
)

// NewRequest is a create, already cleaned (requesttext) and keyed by the
// caller: TitleKey is requestmatch.TitleKey (” when the title may not be
// grouped), SearchText the lookup key. SawBookIDs are the catalog books the
// reader was shown by the form's check and sent the request anyway.
type NewRequest struct {
	FilerID    int64
	Title      string
	Author     string
	Lang       string
	Link       string
	Comment    string
	TitleKey   string
	SearchText string
	EntityIDs  []uuid.UUID
	SawBookIDs []int64
}

func (in *NewRequest) valid() bool {
	return in.FilerID > 0 && strings.TrimSpace(in.Title) != "" &&
		utf8.RuneCountInString(in.Title) <= requesttext.MaxTitle &&
		utf8.RuneCountInString(in.Author) <= requesttext.MaxAuthor &&
		utf8.RuneCountInString(in.Lang) <= 16 &&
		utf8.RuneCountInString(in.Link) <= requesttext.MaxLink &&
		utf8.RuneCountInString(in.Comment) <= requesttext.MaxComment &&
		len(in.SawBookIDs) <= 50
}

// openStatuses are the statuses a request is wanted in, as SQL parameters.
func openStatuses() []string { return statusStrings(models.OpenRequestStatuses()...) }

func statusStrings(ss ...models.RequestStatus) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, string(s))
	}
	return out
}

// CreateRequest files a request, or joins an open one as a vote. Under the
// filer's and then the title key's advisory lock: an open request with the
// same non-empty title key, the same language and agreeing persons
// (requestmatch.SamePersons) gets a vote, the oldest first, and joined is
// true (votes do not count toward the limit). Otherwise the filer's open
// requests are counted against openLimit, and the request, the filer's vote,
// an info pair per seen book and the event created are written together.
//
//nolint:gocritic // the plan's signature: the input is a value the caller builds once
func CreateRequest(ctx context.Context, db *pg.DB, in NewRequest, openLimit int) (*models.Request, bool, error) {
	if !in.valid() || openLimit <= 0 {
		return nil, false, ErrInvalidRequest
	}
	var req *models.Request
	var joined bool
	err := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		target, err := lockAndFindJoinable(ctx, tx, &in)
		if err != nil {
			return err
		}
		if target != nil {
			req, joined = target, true
			if verr := upsertVote(ctx, tx, target.ID, in.FilerID, in.Link, in.Comment); verr != nil {
				return verr
			}
			_, err = recountVoters(ctx, tx, target.ID)
			return err
		}
		req, err = insertRequest(ctx, tx, &in, openLimit)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if joined {
		req, err = GetRequestByPublicID(ctx, db, req.PublicID)
	}
	return req, joined, err
}

// lockAndFindJoinable takes the filer's lock, then the title's, and returns
// the oldest open request the create agrees with, locked, or nil.
func lockAndFindJoinable(ctx context.Context, tx *pg.Tx, in *NewRequest) (*models.Request, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?, ?::int)`,
		requestUserLockClass, in.FilerID); err != nil {
		return nil, fmt.Errorf("taking the filer's lock: %w", err)
	}
	if in.TitleKey == "" {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?, hashtext(?))`,
		requestTitleLockClass, in.TitleKey); err != nil {
		return nil, fmt.Errorf("taking the title's lock: %w", err)
	}
	return joinableRequest(ctx, tx, in)
}

// insertRequest counts the filer's open requests against openLimit, then
// writes the request, the filer's vote, an info pair per seen book and the
// event created.
func insertRequest(ctx context.Context, tx *pg.Tx, in *NewRequest, openLimit int) (*models.Request, error) {
	var open int
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&open), `SELECT count(*) FROM book_request
		WHERE filer_id = ? AND status IN (?)`, in.FilerID, pg.In(openStatuses())); err != nil {
		return nil, fmt.Errorf("counting open requests: %w", err)
	}
	if open >= openLimit {
		return nil, ErrOpenLimit
	}
	created := &models.Request{}
	if _, err := tx.QueryOneContext(ctx, created, `INSERT INTO book_request
		(filer_id, title, author, lang, title_key, search_text, author_entity_ids, status, voters)
		VALUES (?, ?, ?, ?, ?, ?, ?::uuid[], 'waiting', 1) RETURNING *`,
		in.FilerID, in.Title, in.Author, in.Lang, in.TitleKey, in.SearchText, pg.Array(uuidStrings(in.EntityIDs)),
	); err != nil {
		return nil, fmt.Errorf("inserting a request: %w", err)
	}
	if err := upsertVote(ctx, tx, created.ID, in.FilerID, in.Link, in.Comment); err != nil {
		return nil, err
	}
	for _, book := range in.SawBookIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_request_match (request_id, book_id, verdict, state)
			VALUES (?, ?, 'user_saw', 'info') ON CONFLICT (request_id, book_id) DO NOTHING`,
			created.ID, book); err != nil {
			return nil, fmt.Errorf("recording a seen book: %w", err)
		}
	}
	if err := requestEvent(ctx, tx, created.ID, in.FilerID, "created", nil); err != nil {
		return nil, err
	}
	return created, nil
}

// joinableRequest is the oldest open request a create agrees with, locked,
// or nil.
func joinableRequest(ctx context.Context, tx *pg.Tx, in *NewRequest) (*models.Request, error) {
	return findJoinable(ctx, tx, in.TitleKey, in.Lang, in.Author, true)
}

// findJoinable is the oldest open request with the title key and language
// whose persons agree with author's, or nil; locked when lock is set.
func findJoinable(ctx context.Context, db pg.DBI, titleKey, lang, author string, lock bool) (*models.Request, error) {
	query := `SELECT * FROM book_request WHERE title_key = ? AND lang = ? AND status IN (?) ORDER BY created_at, id`
	if lock {
		query += ` FOR UPDATE`
	}
	var open []models.Request
	if _, err := db.QueryContext(ctx, &open, query, titleKey, lang, pg.In(openStatuses())); err != nil {
		return nil, fmt.Errorf("finding a request to join: %w", err)
	}
	persons := requestmatch.Persons(author)
	for i := range open {
		if requestmatch.SamePersons(persons, requestmatch.Persons(open[i].Author)) {
			return &open[i], nil
		}
	}
	return nil, nil
}

func uuidStrings(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// upsertVote records a vote; on a repeated vote a given link or comment
// replaces the old one and an empty one keeps it.
func upsertVote(ctx context.Context, tx *pg.Tx, requestID, userID int64, link, comment string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO book_request_vote AS v (request_id, user_id, link, comment)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (request_id, user_id) DO UPDATE SET
			link = CASE WHEN EXCLUDED.link <> '' THEN EXCLUDED.link ELSE v.link END,
			comment = CASE WHEN EXCLUDED.comment <> '' THEN EXCLUDED.comment ELSE v.comment END`,
		requestID, userID, link, comment); err != nil {
		return fmt.Errorf("recording a vote: %w", err)
	}
	return nil
}

// recountVoters sets voters to the count of the votes, never a delta: a
// repeated vote or a merge cannot drift it.
func recountVoters(ctx context.Context, tx *pg.Tx, requestID int64) (int, error) {
	var voters int
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&voters), `UPDATE book_request
		SET voters = (SELECT count(*) FROM book_request_vote WHERE request_id = ?0)
		WHERE id = ?0 RETURNING voters`, requestID); err != nil {
		return 0, fmt.Errorf("counting voters: %w", err)
	}
	return voters, nil
}

// requestEvent writes one signed event: actor 0 is the system, any other
// actor's login is kept beside the id.
func requestEvent(ctx context.Context, tx *pg.Tx, requestID, actor int64, action string, detail map[string]any) error {
	body := []byte("{}")
	if len(detail) > 0 {
		var err error
		if body, err = json.Marshal(detail); err != nil {
			return fmt.Errorf("encoding an event: %w", err)
		}
	}
	var actorID interface{}
	if actor > 0 {
		actorID = actor
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO book_request_event (request_id, actor_id, actor_name, action, detail)
		VALUES (?0, ?1, (SELECT username FROM auth_user WHERE id = ?1), ?2, ?3::jsonb)`,
		requestID, actorID, action, string(body)); err != nil {
		return fmt.Errorf("writing event %s: %w", action, err)
	}
	return nil
}

// lockRequest takes a request's row for the rest of the transaction.
func lockRequest(ctx context.Context, tx *pg.Tx, publicID uuid.UUID) (*models.Request, error) {
	req := &models.Request{}
	if _, err := tx.QueryOneContext(ctx, req, `SELECT * FROM book_request WHERE public_id = ? FOR UPDATE`,
		publicID); err != nil {
		if errors.Is(err, pg.ErrNoRows) {
			return nil, ErrRequestNotFound
		}
		return nil, fmt.Errorf("locking a request: %w", err)
	}
	return req, nil
}

// Vote adds the user's vote to an open request, or updates its link and
// comment when given.
func Vote(ctx context.Context, db *pg.DB, publicID uuid.UUID, userID int64, link, comment string) (*models.Request, error) {
	if userID <= 0 || utf8.RuneCountInString(link) > requesttext.MaxLink ||
		utf8.RuneCountInString(comment) > requesttext.MaxComment {
		return nil, ErrInvalidRequest
	}
	err := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		req, err := lockRequest(ctx, tx, publicID)
		if err != nil {
			return err
		}
		if !req.Status.IsOpen() {
			return ErrRequestConflict
		}
		if verr := upsertVote(ctx, tx, req.ID, userID, link, comment); verr != nil {
			return verr
		}
		_, err = recountVoters(ctx, tx, req.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return GetRequestByPublicID(ctx, db, publicID)
}

// Unvote withdraws the user's vote from an open request. The last voter
// leaving a waiting request abandons it, silently; a claimed or bought one
// stays (Q7).
func Unvote(ctx context.Context, db *pg.DB, publicID uuid.UUID, userID int64) error {
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		req, err := lockRequest(ctx, tx, publicID)
		if err != nil {
			return err
		}
		if !req.Status.IsOpen() {
			return ErrRequestConflict
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM book_request_vote WHERE request_id = ? AND user_id = ?`,
			req.ID, userID)
		if err != nil {
			return fmt.Errorf("withdrawing a vote: %w", err)
		}
		if res.RowsAffected() == 0 {
			return ErrRequestConflict
		}
		voters, err := recountVoters(ctx, tx, req.ID)
		if err != nil {
			return err
		}
		if voters == 0 && req.Status == models.RequestWaiting {
			return abandon(ctx, tx, req.ID, nil)
		}
		return nil
	})
}

// abandon closes a waiting request nobody wants any more. No mail.
func abandon(ctx context.Context, tx *pg.Tx, requestID int64, detail map[string]any) error {
	res, err := tx.ExecContext(ctx, `UPDATE book_request
		SET status = 'abandoned', closed_at = now(), status_changed_at = now(), voters_at_close = voters
		WHERE id = ? AND status = 'waiting' AND voters = 0`, requestID)
	if err != nil {
		return fmt.Errorf("abandoning a request: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrRequestConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_request_match SET state = 'superseded'
		WHERE request_id = ? AND state = 'pending'`, requestID); err != nil {
		return fmt.Errorf("superseding proposals: %w", err)
	}
	return requestEvent(ctx, tx, requestID, 0, "abandoned", detail)
}

// Complain records the user's complaint about an open request; a second one of the
// same user replaces the first and reopens it.
func Complain(ctx context.Context, db *pg.DB, publicID uuid.UUID, userID int64, note string) error {
	if userID <= 0 || utf8.RuneCountInString(note) > requesttext.MaxComment {
		return ErrInvalidRequest
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		req, err := lockRequest(ctx, tx, publicID)
		if err != nil {
			return err
		}
		// A complaint is about a request in the public list; a final one is
		// out of the moderation queue and takes none.
		if !req.Status.IsOpen() {
			return ErrRequestConflict
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_request_complaint AS c (request_id, user_id, note)
			VALUES (?, ?, ?)
			ON CONFLICT (request_id, user_id) DO UPDATE SET note = EXCLUDED.note,
				created_at = CASE WHEN c.resolved_at IS NULL THEN c.created_at ELSE now() END,
				resolved_at = NULL, resolved_by = NULL`, req.ID, userID, note); err != nil {
			return fmt.Errorf("recording a complaint: %w", err)
		}
		return recountComplaints(ctx, tx, req.ID)
	})
}

func recountComplaints(ctx context.Context, tx *pg.Tx, requestID int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE book_request SET open_complaints =
		(SELECT count(*) FROM book_request_complaint WHERE request_id = ?0 AND resolved_at IS NULL)
		WHERE id = ?0`, requestID); err != nil {
		return fmt.Errorf("counting complaints: %w", err)
	}
	return nil
}

// GetRequestByPublicID reads one request.
func GetRequestByPublicID(ctx context.Context, db pg.DBI, publicID uuid.UUID) (*models.Request, error) {
	req := &models.Request{}
	if _, err := db.QueryOneContext(ctx, req, `SELECT * FROM book_request WHERE public_id = ?`, publicID); err != nil {
		if errors.Is(err, pg.ErrNoRows) {
			return nil, ErrRequestNotFound
		}
		return nil, fmt.Errorf("reading a request: %w", err)
	}
	return req, nil
}

// The public tabs.
const (
	RequestTabWaiting  = "waiting"
	RequestTabBuying   = "buying"
	RequestTabAppeared = "appeared"
)

// RequestListItem is a request in a public tab, and whether the reader votes
// on it.
type RequestListItem struct {
	Request models.Request
	Voted   bool
}

// ListPublicRequests lists a public tab: waiting by voters, the most first;
// buying (claimed or bought) by claim time; appeared within appearedWindow,
// the newest first. userID 0 is a reader who votes on nothing.
func ListPublicRequests(ctx context.Context, db pg.DBI, tab string, userID int64, page Page,
	appearedWindow time.Duration) ([]RequestListItem, error) {
	var where, order string
	switch tab {
	case RequestTabWaiting:
		where, order = `status = 'waiting'`, `voters DESC, id`
	case RequestTabBuying:
		where, order = `status IN ('claimed', 'bought')`, `claimed_at, id`
	case RequestTabAppeared:
		where, order = `status = 'appeared' AND closed_at > now() - ?2 * interval '1 microsecond'`, `closed_at DESC, id DESC`
	default:
		return nil, ErrInvalidRequest
	}
	limit, offset := page.bounds()
	var reqs []models.Request
	if _, err := db.QueryContext(ctx, &reqs, `SELECT * FROM book_request WHERE `+where+`
		ORDER BY `+order+` LIMIT ?0 OFFSET ?1`, limit, offset, micros(appearedWindow)); err != nil {
		return nil, fmt.Errorf("listing requests: %w", err)
	}
	ids := make([]int64, 0, len(reqs))
	for i := range reqs {
		ids = append(ids, reqs[i].ID)
	}
	voted, err := VotedRequestIDs(ctx, db, userID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]RequestListItem, 0, len(reqs))
	for i := range reqs {
		out = append(out, RequestListItem{Request: reqs[i], Voted: voted[reqs[i].ID]})
	}
	return out, nil
}

// TabCounts are the sizes of the public tabs.
type TabCounts struct {
	Waiting, Buying, Appeared int
}

// PublicTabCounts counts the public tabs.
func PublicTabCounts(ctx context.Context, db pg.DBI, appearedWindow time.Duration) (TabCounts, error) {
	var c TabCounts
	_, err := db.QueryOneContext(ctx, pg.Scan(&c.Waiting, &c.Buying, &c.Appeared), `SELECT
		count(*) FILTER (WHERE status = 'waiting'),
		count(*) FILTER (WHERE status IN ('claimed', 'bought')),
		count(*) FILTER (WHERE status = 'appeared' AND closed_at > now() - ? * interval '1 microsecond')
		FROM book_request WHERE status IN ('waiting', 'claimed', 'bought', 'appeared')`, micros(appearedWindow))
	if err != nil {
		return TabCounts{}, fmt.Errorf("counting the public tabs: %w", err)
	}
	return c, nil
}

// OwnRequestItem is a request in the reader's own list.
type OwnRequestItem struct {
	Request models.Request
	// Filed is the reader's own request; Voting, a vote of theirs on it.
	Filed  bool
	Voting bool
	// ChangedSince is a status change since the reader last looked.
	ChangedSince bool
	// VotedAt is when the reader's vote was cast; nil without one.
	VotedAt *time.Time
}

type ownRequestRow struct {
	models.Request
	Filed        bool       `pg:"filed"`
	Voting       bool       `pg:"voting"`
	ChangedSince bool       `pg:"changed_since"`
	VotedAt      *time.Time `pg:"voted_at"`
}

func (r *ownRequestRow) item() OwnRequestItem {
	return OwnRequestItem{Request: r.Request, Filed: r.Filed, Voting: r.Voting, ChangedSince: r.ChangedSince,
		VotedAt: r.VotedAt}
}

// ownRequestSelect reads requests as user ?0's own list shows them.
const ownRequestSelect = `SELECT r.*,
		coalesce(r.filer_id = ?0, false) AS filed, v.user_id IS NOT NULL AS voting,
		coalesce(r.status_changed_at > v.seen_at, false) AS changed_since, v.created_at AS voted_at
	FROM book_request r
	LEFT JOIN book_request_vote v ON v.request_id = r.id AND v.user_id = ?0`

// ListOwnRequests lists every request the user votes on or filed, the open
// ones first, then the latest change first.
func ListOwnRequests(ctx context.Context, db pg.DBI, userID int64) ([]OwnRequestItem, error) {
	var rows []ownRequestRow
	if _, err := db.QueryContext(ctx, &rows, ownRequestSelect+`
		WHERE v.user_id IS NOT NULL OR r.filer_id = ?0
		ORDER BY r.status IN (?1) DESC, r.status_changed_at DESC, r.id DESC`,
		userID, pg.In(openStatuses())); err != nil {
		return nil, fmt.Errorf("listing own requests: %w", err)
	}
	out := make([]OwnRequestItem, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].item())
	}
	return out, nil
}

// MarkOwnSeen records that the user looked at their own list now.
func MarkOwnSeen(ctx context.Context, db pg.DBI, userID int64) error {
	if _, err := db.ExecContext(ctx, `UPDATE book_request_vote SET seen_at = now() WHERE user_id = ?`,
		userID); err != nil {
		return fmt.Errorf("marking own requests seen: %w", err)
	}
	return nil
}

// OwnOpenCount counts the user's open filed requests, the ones the limit
// counts.
func OwnOpenCount(ctx context.Context, db pg.DBI, userID int64) (int, error) {
	var n int
	if _, err := db.QueryOneContext(ctx, pg.Scan(&n), `SELECT count(*) FROM book_request
		WHERE filer_id = ? AND status IN (?)`, userID, pg.In(openStatuses())); err != nil {
		return 0, fmt.Errorf("counting own open requests: %w", err)
	}
	return n, nil
}

// withdrawDeletedAccountRequests takes an account out of the requests before
// database.DeleteUser deletes its row: its votes, complaints, mails and
// unresolved upload links go, voters and complaints are recounted, a waiting
// request left without voters is abandoned, and a request it claimed is
// released. What it filed, bought or decided stays; the foreign keys null the
// ids and the logins kept beside them stay. The caller holds the account's
// row, so no new vote or claim of it can arrive.
func withdrawDeletedAccountRequests(ctx context.Context, tx *pg.Tx, userID int64) error {
	var touched []int64
	if _, err := tx.QueryContext(ctx, &touched, `SELECT id FROM book_request WHERE id IN (
			SELECT request_id FROM book_request_vote WHERE user_id = ?0
			UNION SELECT request_id FROM book_request_complaint WHERE user_id = ?0
			UNION SELECT id FROM book_request WHERE claimed_by = ?0 AND status = 'claimed')
		ORDER BY id FOR UPDATE`, userID); err != nil {
		return fmt.Errorf("locking a deleted account's requests: %w", err)
	}
	for _, q := range []string{
		`DELETE FROM book_request_vote WHERE user_id = ?`,
		`DELETE FROM book_request_complaint WHERE user_id = ?`,
		`DELETE FROM book_request_mail WHERE user_id = ?`,
		`DELETE FROM book_request_upload WHERE user_id = ? AND resolved_at IS NULL`,
	} {
		if _, err := tx.ExecContext(ctx, q, userID); err != nil {
			return fmt.Errorf("removing a deleted account's request rows: %w", err)
		}
	}
	var released []int64
	if _, err := tx.QueryContext(ctx, &released, `UPDATE book_request
		SET status = 'waiting', claimed_by = NULL, claimed_at = NULL, status_changed_at = now()
		WHERE claimed_by = ? AND status = 'claimed' RETURNING id`, userID); err != nil {
		return fmt.Errorf("releasing a deleted account's claims: %w", err)
	}
	reason := map[string]any{"reason": "account_deleted"}
	for _, id := range released {
		if err := requestEvent(ctx, tx, id, 0, "released", reason); err != nil {
			return err
		}
	}
	for _, id := range touched {
		voters, err := recountVoters(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := recountComplaints(ctx, tx, id); err != nil {
			return err
		}
		if voters > 0 {
			continue
		}
		if err := abandon(ctx, tx, id, reason); err != nil && !errors.Is(err, ErrRequestConflict) {
			return err
		}
	}
	return nil
}
