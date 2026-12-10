package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gopds-api/internal/requestmatch"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Upload links («У меня есть файл», plan 2026-12-09-mom-buy, Phase 5). A
// reader links one of their uploads to an open request while the upload is
// still receiving, processing or a draft; from the send on, the links are
// frozen (review 09.12, A2), so the moderator judging the upload sees every
// link it will ever have. Once the upload's verdict is final the matcher
// resolves the link: an approved upload closes the request with its book, a
// duplicate proposes the catalog book it duplicates, and a rejected,
// withdrawn or failed one only resolves.
//
// Locks, in order: the reader's account (FOR KEY SHARE, as creating an upload
// takes it, so an account deletion either waits for the link or the link for
// the deletion), the request (FOR UPDATE, first among the request's rows as
// everywhere), then the upload (FOR SHARE). RequestSend moves draft to
// sending with an UPDATE on that row, so a send and a link queue on it: the
// link commits before the send starts, or it reads the upload sent.

// ErrUploadSent is a link to an upload that is no longer receiving,
// processing or a draft: once sent for review, its links are frozen.
var ErrUploadSent = errors.New("database: the upload was sent for review")

// detailUploadID is the event detail key naming the upload.
const detailUploadID = "upload_id"

// Outcomes of a resolved link (book_request_upload.outcome).
const (
	// linkClosed: the approved upload closed the request as appeared.
	linkClosed = "closed"
	// linkProposed: the upload's book was proposed to the request.
	linkProposed = "proposed"
	// linkPairExists: the pair was already proposed, rejected or seen.
	linkPairExists = "pair_exists"
	// linkRequestClosed: the request was closed before the verdict.
	linkRequestClosed = "request_closed"
	// linkNoBook: an approval or duplicate without a visible catalog book.
	linkNoBook = "no_book"
)

// uploadTitleAuthorLimit is the catalog books under one title the upload
// detail reads for the title-only rule, as the matcher does.
const uploadTitleAuthorLimit = 500

// linkableStatuses are the upload statuses a link may still be made in.
func linkableStatuses() []models.UploadStatus {
	return []models.UploadStatus{models.UploadReceiving, models.UploadProcessing, models.UploadDraft}
}

// resolvableStatuses are the final upload statuses a link resolves on.
func resolvableStatuses() []string {
	return []string{string(models.UploadApproved), string(models.UploadDuplicate), string(models.UploadRejected),
		string(models.UploadWithdrawn), string(models.UploadFailed)}
}

// LinkUpload links the user's upload to an open request. Another user's
// upload, or none, is ErrUploadNotFound; an upload past its draft is
// ErrUploadSent; a closed request, or an upload already linked, is
// ErrRequestConflict.
func LinkUpload(ctx context.Context, db *pg.DB, requestID uuid.UUID, userID int64, uploadID uuid.UUID) error {
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM auth_user WHERE id = ? FOR KEY SHARE`, userID); err != nil {
			return fmt.Errorf("holding the linking account: %w", err)
		}
		req, err := lockRequest(ctx, tx, requestID)
		if err != nil {
			return err
		}
		if !req.Status.IsOpen() {
			return ErrRequestConflict
		}
		var up struct {
			ID     int64               `pg:"id"`
			Status models.UploadStatus `pg:"status"`
		}
		_, err = tx.QueryOneContext(ctx, &up, `SELECT id, status FROM book_upload
			WHERE public_id = ? AND uploader_id = ? FOR SHARE`, uploadID, userID)
		if errors.Is(err, pg.ErrNoRows) {
			return ErrUploadNotFound
		}
		if err != nil {
			return fmt.Errorf("reading the upload to link: %w", err)
		}
		if !slices.Contains(linkableStatuses(), up.Status) {
			return ErrUploadSent
		}
		// created_at is the moment of the insert, after the share lock: what
		// the resolution compares with the upload's sent_at.
		var linked []int64
		if _, err := tx.QueryContext(ctx, &linked, `INSERT INTO book_request_upload
			(upload_id, request_id, user_id, created_at) VALUES (?, ?, ?, clock_timestamp())
			ON CONFLICT (upload_id) DO NOTHING RETURNING upload_id`, up.ID, req.ID, userID); err != nil {
			return fmt.Errorf("linking an upload: %w", err)
		}
		if len(linked) == 0 {
			return ErrRequestConflict
		}
		return requestEvent(ctx, tx, req.ID, userID, "upload_linked", map[string]any{detailUploadID: uploadID})
	})
}

// ResolveUploadLinks resolves up to limit links whose upload has a final
// verdict, each in its own transaction, and returns how many it resolved.
func ResolveUploadLinks(ctx context.Context, db *pg.DB, limit int) (int, error) {
	return resolveUploadLinks(ctx, db, func(fn func(*pg.Tx) error) error {
		return db.RunInTransaction(ctx, fn)
	}, limit)
}

// ResolveUploadLinks is the matcher's resolution: each link's transaction
// commits only while the session holds the matcher's lock.
func (s *MatcherSession) ResolveUploadLinks(ctx context.Context, limit int) (int, error) {
	return resolveUploadLinks(ctx, s.conn, func(fn func(*pg.Tx) error) error { return s.Write(ctx, fn) }, limit)
}

func resolveUploadLinks(ctx context.Context, read pg.DBI, write func(func(*pg.Tx) error) error,
	limit int) (int, error) {
	if limit <= 0 {
		return 0, fmt.Errorf("database: resolving upload links: limit %d", limit)
	}
	var due []int64
	if _, err := read.QueryContext(ctx, &due, `SELECT l.upload_id FROM book_request_upload l
		JOIN book_upload u ON u.id = l.upload_id
		WHERE l.resolved_at IS NULL AND u.status IN (?) ORDER BY l.upload_id LIMIT ?`,
		pg.In(resolvableStatuses()), limit); err != nil {
		return 0, fmt.Errorf("reading upload links to resolve: %w", err)
	}
	resolved := 0
	for _, uploadID := range due {
		done := false
		if err := write(func(tx *pg.Tx) error {
			var err error
			done, err = resolveUploadLink(ctx, tx, uploadID)
			return err
		}); err != nil {
			return resolved, err
		}
		if done {
			resolved++
		}
	}
	return resolved, nil
}

// linkToResolve is a link and what its resolution reads of the upload.
type linkToResolve struct {
	RequestID     int64               `pg:"request_id"`
	CreatedAt     time.Time           `pg:"created_at"`
	PublicID      uuid.UUID           `pg:"public_id,type:uuid"`
	Status        models.UploadStatus `pg:"status"`
	SentAt        *time.Time          `pg:"sent_at"`
	CatalogBookID *int64              `pg:"catalog_book_id"`
	DecidedBy     *int64              `pg:"decided_by"`
	DecidedByName *string             `pg:"decided_by_name"`
}

// resolveUploadLink resolves one link in tx: the request first, then the
// link. A link resolved or removed meanwhile is left alone (false).
func resolveUploadLink(ctx context.Context, tx *pg.Tx, uploadID int64) (bool, error) {
	var requestID []int64
	if _, err := tx.QueryContext(ctx, &requestID, `SELECT request_id FROM book_request_upload
		WHERE upload_id = ? AND resolved_at IS NULL`, uploadID); err != nil {
		return false, fmt.Errorf("reading an upload link: %w", err)
	}
	if len(requestID) == 0 {
		return false, nil
	}
	req, err := lockRequestByID(ctx, tx, requestID[0])
	if err != nil {
		return false, err
	}
	var links []linkToResolve
	if _, err = tx.QueryContext(ctx, &links, `SELECT l.request_id, l.created_at, u.public_id, u.status,
			u.sent_at, u.catalog_book_id, u.decided_by, u.decided_by_name
		FROM book_request_upload l JOIN book_upload u ON u.id = l.upload_id
		WHERE l.upload_id = ? AND l.resolved_at IS NULL AND u.status IN (?)
		FOR UPDATE OF l`, uploadID, pg.In(resolvableStatuses())); err != nil {
		return false, fmt.Errorf("locking an upload link: %w", err)
	}
	if len(links) == 0 || links[0].RequestID != req.ID {
		return false, nil
	}
	outcome, err := applyUploadVerdict(ctx, tx, req, &links[0])
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_request_upload SET resolved_at = now(), outcome = ?
		WHERE upload_id = ?`, outcome, uploadID); err != nil {
		return false, fmt.Errorf("resolving an upload link: %w", err)
	}
	return true, nil
}

// applyUploadVerdict does what the upload's verdict means for the request
// whose row tx holds, and returns the outcome.
func applyUploadVerdict(ctx context.Context, tx *pg.Tx, req *models.Request, l *linkToResolve) (string, error) {
	if l.Status != models.UploadApproved && l.Status != models.UploadDuplicate {
		return string(l.Status), nil
	}
	if !req.Status.IsOpen() {
		return linkRequestClosed, nil
	}
	if l.CatalogBookID == nil {
		return linkNoBook, nil
	}
	book := *l.CatalogBookID
	if _, _, err := visibleBook(ctx, tx, book); errors.Is(err, ErrBookNotVisible) {
		return linkNoBook, nil
	} else if err != nil {
		return "", err
	}
	// Only a link older than the send was in front of the moderator who
	// approved: that approval confirms the request (Q5, s10). A younger
	// one, which the freeze makes impossible, and a duplicate only propose.
	if l.Status == models.UploadApproved && l.SentAt != nil && l.CreatedAt.Before(*l.SentAt) {
		source := models.SourceUpload
		detail := map[string]any{detailBookID: book, detailSource: source, detailUploadID: l.PublicID}
		var actor int64
		if l.DecidedBy != nil {
			actor = *l.DecidedBy
		} else if l.DecidedByName != nil {
			// The approving moderator's account is gone: the event keeps
			// their login, as the request does.
			detail["decided_by_name"] = *l.DecidedByName
		}
		err := closeRequest(ctx, tx, req.ID, actor, &closing{
			to: models.RequestAppeared, from: models.OpenRequestStatuses(), bookID: &book, source: &source,
			mail: models.RequestMailAppeared, signer: l.DecidedByName, detail: detail,
		})
		if err != nil {
			return "", err
		}
		return linkClosed, nil
	}
	inserted, err := insertProposal(ctx, tx, req.ID, book, models.VerdictUploadDuplicate)
	if err != nil {
		return "", err
	}
	if !inserted {
		return linkPairExists, nil
	}
	return linkProposed, nil
}

// RequestsForUpload is what the upload's moderation detail shows of the
// requests: the one its uploader linked, if any, and the open requests the
// rule pairs with the upload's metadata, as if the upload were in the
// catalog (informational, «Похоже на заявку»), most wanted first.
func RequestsForUpload(ctx context.Context, db pg.DBI, uploadID int64) (
	link *models.Request, similar []models.Request, err error) {
	var linked []models.Request
	if _, err = db.QueryContext(ctx, &linked, `SELECT r.* FROM book_request r
		JOIN book_request_upload l ON l.request_id = r.id WHERE l.upload_id = ?`, uploadID); err != nil {
		return nil, nil, fmt.Errorf("reading an upload's linked request: %w", err)
	}
	if len(linked) > 0 {
		link = &linked[0]
	}
	var row struct {
		Meta *models.UploadMetadata `pg:"meta,type:jsonb"`
	}
	_, err = db.QueryOneContext(ctx, &row, `SELECT coalesce(final_meta, edited_meta, extracted_meta) AS meta
		FROM book_upload WHERE id = ?`, uploadID)
	if errors.Is(err, pg.ErrNoRows) {
		return link, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading an upload's metadata: %w", err)
	}
	if row.Meta == nil {
		return link, nil, nil
	}
	similar, err = requestsLike(ctx, db, row.Meta, link)
	return link, similar, err
}

// requestsLike are the open requests, but the linked one, that the rule
// pairs with a book of this metadata.
func requestsLike(ctx context.Context, db pg.DBI, meta *models.UploadMetadata, linked *models.Request) (
	[]models.Request, error) {
	key, ok := requestmatch.TitleKey(meta.Title)
	if !ok {
		return nil, nil
	}
	candidates, _, err := loadMatchRequests(ctx, db, `title_key = ?`, key)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	book, err := uploadAsBook(ctx, db, meta)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for i := range candidates {
		c := &candidates[i]
		if linked != nil && c.ID == linked.ID {
			continue
		}
		if len(c.R.Persons) == 0 {
			if err := withUploadTitleAuthors(ctx, db, &c.R, book); err != nil {
				return nil, err
			}
		}
		if requestmatch.Match(&c.R, book) != requestmatch.VerdictNone {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var out []models.Request
	if _, err := db.QueryContext(ctx, &out, `SELECT * FROM book_request WHERE id IN (?)
		ORDER BY voters DESC, id`, pg.In(ids)); err != nil {
		return nil, fmt.Errorf("reading requests like an upload: %w", err)
	}
	return out, nil
}

// uploadAsBook is the upload's metadata as the rule reads a catalog book:
// visible, its authors' names and the author entities they resolve to.
func uploadAsBook(ctx context.Context, db pg.DBI, meta *models.UploadMetadata) (*requestmatch.Book, error) {
	book := &requestmatch.Book{Title: meta.Title, Lang: meta.Lang, Visible: true}
	var persons []requestmatch.Person
	for _, a := range meta.Authors {
		name := strings.Join(strings.Fields(strings.Join([]string{a.First, a.Middle, a.Last}, " ")), " ")
		for _, n := range []string{name, a.Nickname} {
			if n != "" {
				book.NameKeys = append(book.NameKeys, n)
				persons = append(persons, requestmatch.Persons(n)...)
			}
		}
	}
	ids, err := ResolveAuthorEntities(ctx, db, persons)
	if err != nil {
		return nil, err
	}
	book.EntityIDs = ids
	return book, nil
}

// withUploadTitleAuthors sets the author sets the title-only rule reads for
// a request without persons: the catalog's under its title, with the upload
// among them, as it would be once published. Past the limit the sets are
// unknown and the rule gives no title-only match.
func withUploadTitleAuthors(ctx context.Context, db pg.DBI, r *requestmatch.Request, book *requestmatch.Book) error {
	books, err := RequestCatalogExact(ctx, db, r, uploadTitleAuthorLimit+1)
	if err != nil {
		return err
	}
	if len(books) <= uploadTitleAuthorLimit {
		r.TitleAuthors = requestmatch.DistinctAuthorSets(
			append(requestmatch.TitleAuthorSets(r, books), requestmatch.AuthorSetOf(book)))
	}
	return nil
}
