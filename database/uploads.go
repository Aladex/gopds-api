package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gopds-api/internal/authornorm"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// User uploads (migration 88). Every transition is one guarded
// compare-and-set: it names the status it leaves, and the uploader or the
// lease owner where those matter, and moves nothing when the row has moved
// on. A refused transition is ErrUploadConflict; the API answers it as 404
// to anyone but the uploader, so it never says whether a record exists.

// uploadQuotaLockClass is the advisory lock class ('uplq') that serializes
// admission: per uploader (key uploader id) and globally (key 0), always in
// that order.
const uploadQuotaLockClass int32 = 0x75706c71

var (
	// ErrUploadConflict is a transition the record's current state does not
	// allow, or a caller who may not make it.
	ErrUploadConflict = errors.New("database: upload transition refused")
	// ErrUploadNotFound is a read of an upload the caller may not see.
	ErrUploadNotFound = errors.New("database: upload not found")
	// ErrNeedsOtherEdition refuses a send of a draft with similar catalog
	// books that the uploader has not confirmed as another edition.
	ErrNeedsOtherEdition = errors.New("database: similar books found, another edition not confirmed")
	// ErrQuotaDaily, ErrQuotaOutstanding and ErrQuotaBytes are the
	// uploader's own limits.
	ErrQuotaDaily       = errors.New("database: daily upload quota reached")
	ErrQuotaOutstanding = errors.New("database: too many uploads not final")
	ErrQuotaBytes       = errors.New("database: upload storage quota reached")
	// ErrIntakeClosed is a global threshold: stored bytes or records not final.
	ErrIntakeClosed = errors.New("database: upload intake closed")
	// ErrInvalidUpload is input no record may hold.
	ErrInvalidUpload = errors.New("database: invalid upload input")
	// ErrInvalidUploadOutcome is an outcome its transition does not take.
	ErrInvalidUploadOutcome = errors.New("database: invalid upload outcome")
	// ErrLeaseLost is the one lease-lost error of this package, for uploads
	// as for the author-metadata streams.
	ErrLeaseLost = authornorm.ErrLeaseLost
)

// Quotas are the admission limits (config uploads.*).
type Quotas struct {
	DailyPerUser         int
	OutstandingPerUser   int
	RetainedBytesPerUser int64
	GlobalStoredBytes    int64
	GlobalOutstanding    int
}

func (q Quotas) valid() bool {
	return q.DailyPerUser > 0 && q.OutstandingPerUser > 0 && q.RetainedBytesPerUser > 0 &&
		q.GlobalStoredBytes > 0 && q.GlobalOutstanding > 0
}

// NewUpload is what intake knows once the body is on local disk.
type NewUpload struct {
	UploaderID   int64
	OriginalName string
	Kind         models.UploadKind
	Size         int64
	SHA256       []byte
	MD5          string
	// SameFileUploadID is another user's earlier upload of the same bytes,
	// kept for moderators only.
	SameFileUploadID *int64
}

const (
	maxOriginalNameBytes = 255
	sha256Len            = 32
	maxMD5Len            = 64
	maxDecisionRunes     = 2000
	defaultUploadPage    = 20
	maxUploadPage        = 100
)

func (in *NewUpload) valid() bool {
	return in != nil && in.UploaderID > 0 && in.OriginalName != "" && len(in.OriginalName) <= maxOriginalNameBytes &&
		in.Kind.Valid() && in.Size > 0 && len(in.SHA256) == sha256Len && in.MD5 != "" && len(in.MD5) <= maxMD5Len
}

// ProcessOutcome is how a processing attempt ends.
type ProcessOutcome struct {
	// Status is draft, duplicate or failed.
	Status models.UploadStatus
	// ErrorClass is required for failed.
	ErrorClass models.UploadErrorClass
	// ConvertedGen is the generation of the converted FB2 the draft serves;
	// Objects are the ledger rows the attempt wrote and the draft keeps.
	ConvertedGen int64
	Objects      []int64
	Report       json.RawMessage
	Extracted    *models.UploadMetadata
	Similar      []models.SimilarBook
	// CatalogBookID is the visible catalog book a duplicate matches.
	CatalogBookID *int64
}

func (o *ProcessOutcome) valid() bool {
	if o == nil {
		return false
	}
	if o.Status == models.UploadDraft {
		return o.ConvertedGen > 0 && len(o.Objects) > 0
	}
	if o.Status == models.UploadFailed {
		return o.ErrorClass.Valid()
	}
	return o.Status == models.UploadDuplicate
}

// SendOutcome is the artifact a send attempt wrote for the moderators.
type SendOutcome struct {
	SentGen    int64
	SentSHA256 []byte
	ServedMD5  string
	Final      models.UploadMetadata
	Objects    []int64
}

func (o *SendOutcome) valid() bool {
	return o != nil && o.SentGen > 0 && len(o.SentSHA256) == sha256Len && o.ServedMD5 != "" && len(o.ServedMD5) <= maxMD5Len &&
		len(o.Objects) > 0
}

// Verdict is a moderator's decision; a rejection carries its reason.
type Verdict struct {
	Approve bool
	Reason  string
}

// ApprovalOutcome is how publishing a decided upload ends.
type ApprovalOutcome struct {
	// Status is approved, duplicate or approval_failed.
	Status        models.UploadStatus
	CatalogBookID *int64
	ArchiveSHA256 []byte
	// ErrorClass is required for approval_failed.
	ErrorClass models.UploadErrorClass
}

func (o *ApprovalOutcome) valid() bool {
	if o.Status == models.UploadApproved {
		return o.CatalogBookID != nil && len(o.ArchiveSHA256) == sha256Len
	}
	if o.Status == models.UploadApprovalFailed {
		return o.ErrorClass.Valid()
	}
	return o.Status == models.UploadDuplicate
}

// approvalMail is the outbox mail an approval outcome sends, if any.
var approvalMail = map[models.UploadStatus]models.UploadMailKind{
	models.UploadApproved:  models.UploadMailApproved,
	models.UploadDuplicate: models.UploadMailDuplicate,
}

// Page is a window of a listing.
type Page struct {
	Limit  int
	Offset int
}

func (p Page) bounds() (limit, offset int) {
	limit = p.Limit
	if limit <= 0 {
		limit = defaultUploadPage
	}
	return min(limit, maxUploadPage), max(p.Offset, 0)
}

// finalStatuses are the statuses no transition leaves.
func finalStatuses() []string {
	var out []string
	for _, s := range models.UploadStatuses() {
		if s.IsFinal() {
			out = append(out, string(s))
		}
	}
	return out
}

// Bytes an object counts: its size once known, its reservation until then;
// a released reservation counts nothing. A written generation nothing points
// at keeps counting: nothing is ever deleted from the store. An approval's
// archive counts nothing here: it is in the library, not under the uploads
// prefix.
const (
	objectBytes = `coalesce(sum(coalesce(o.size, o.reserved_bytes)), 0)`
	userBytes   = `SELECT ` + objectBytes + ` FROM book_upload_object o JOIN book_upload u ON u.id = o.upload_id
		WHERE u.uploader_id = ?0 AND u.status <> 'approved' AND o.state <> 'released' AND o.kind <> 'archive'`
	globalBytes = `SELECT ` + objectBytes + ` FROM book_upload_object o
		WHERE o.state <> 'released' AND o.kind <> 'archive'`
)

// jsonParam is a value for a jsonb parameter: NULL for nil, else its JSON
// text (go-pg would send a []byte as bytea).
func jsonParam(v interface{}) (interface{}, error) {
	switch x := v.(type) {
	case json.RawMessage:
		if len(x) == 0 {
			return nil, nil
		}
		if !json.Valid(x) {
			return nil, ErrInvalidUploadOutcome
		}
		return string(x), nil
	case *models.UploadMetadata:
		if x == nil {
			return nil, nil
		}
	case []models.SimilarBook:
		if len(x) == 0 {
			return nil, nil
		}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(data), nil
}

type admission struct {
	Daily, Outstanding, GlobalOutstanding int
	UserBytes, GlobalBytes                int64
}

func (a admission) err(q Quotas, size int64) error {
	switch {
	case a.Daily >= q.DailyPerUser:
		return ErrQuotaDaily
	case a.Outstanding >= q.OutstandingPerUser:
		return ErrQuotaOutstanding
	case a.UserBytes+size > q.RetainedBytesPerUser:
		return ErrQuotaBytes
	case a.GlobalBytes+size > q.GlobalStoredBytes, a.GlobalOutstanding >= q.GlobalOutstanding:
		return ErrIntakeClosed
	}
	return nil
}

// CreateUploadReceiving admits an upload and reserves its original in the
// ledger, in one transaction under the uploader's and the global admission
// locks, so two creates at a limit cannot both pass.
func CreateUploadReceiving(ctx context.Context, db *pg.DB, in *NewUpload, q Quotas) (*models.Upload, *models.UploadObject, error) {
	if !in.valid() || !q.valid() {
		return nil, nil, ErrInvalidUpload
	}
	up, obj := &models.Upload{}, &models.UploadObject{}
	err := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?0, ?1::int4), pg_advisory_xact_lock(?0, 0)`,
			uploadQuotaLockClass, in.UploaderID); err != nil {
			return fmt.Errorf("taking the upload admission locks: %w", err)
		}
		a, err := readAdmission(ctx, tx, in.UploaderID)
		if err != nil {
			return err
		}
		if err := a.err(q, in.Size); err != nil {
			return err
		}
		if _, err := tx.QueryOneContext(ctx, up, `INSERT INTO book_upload
			(uploader_id, status, original_name, kind, original_size, original_sha256, original_md5, same_file_upload_id)
			VALUES (?, 'receiving', ?, ?, ?, ?, ?, ?) RETURNING *`,
			in.UploaderID, in.OriginalName, in.Kind, in.Size, in.SHA256, in.MD5, in.SameFileUploadID); err != nil {
			return fmt.Errorf("creating an upload: %w", err)
		}
		return insertObject(ctx, tx, obj, up.ID, up.PublicID, models.UploadObjectOriginal, in.Size, nil)
	})
	if err != nil {
		return nil, nil, err
	}
	return up, obj, nil
}

// insertObject reserves one ledger row under a fresh generation, for the
// attempt that will write it (nil for the original).
func insertObject(ctx context.Context, tx *pg.Tx, obj *models.UploadObject, uploadID int64, publicID uuid.UUID,
	kind models.UploadObjectKind, reserved int64, attempt *int) error {
	var gen int64
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&gen), `SELECT nextval('book_upload_generation_seq')`); err != nil {
		return fmt.Errorf("drawing an upload generation: %w", err)
	}
	if _, err := tx.QueryOneContext(ctx, obj, `INSERT INTO book_upload_object
		(upload_id, kind, generation, object_key, reserved_bytes, state, attempt_no)
		VALUES (?, ?, ?, ?, ?, 'reserved', ?) RETURNING *`,
		uploadID, kind, gen, uploadstore.ObjectName(publicID, gen, kind), reserved, attempt); err != nil {
		return fmt.Errorf("reserving an upload object: %w", err)
	}
	return nil
}

// FinishReceiving commits the stored original and hands the record to
// processing: only for its own original, admitted for writing
// (BeginOriginalWrite), holding exactly the bytes intake received.
func FinishReceiving(ctx context.Context, db pg.DBI, uploadID, objectID int64, sha []byte, size int64) error {
	var moved int
	_, err := db.QueryOneContext(ctx, pg.Scan(&moved), `
		WITH target AS (
			SELECT u.id AS upload_id, o.id AS object_id
			FROM book_upload u JOIN book_upload_object o ON o.upload_id = u.id
			WHERE u.id = ?0 AND u.status = 'receiving' AND u.original_sha256 = ?2 AND u.original_size = ?3
				AND o.id = ?1 AND o.kind = 'original' AND o.state IN ('writing', 'written')
			FOR UPDATE OF u, o
		), obj AS (
			UPDATE book_upload_object o SET state = 'committed', size = ?3, sha256 = ?2, updated_at = clock_timestamp()
			FROM target t WHERE o.id = t.object_id
			RETURNING o.id
		), up AS (
			UPDATE book_upload u SET status = 'processing', attempt_count = 0, next_attempt_at = clock_timestamp(),
				updated_at = clock_timestamp()
			FROM target t WHERE u.id = t.upload_id
			RETURNING u.id
		)
		SELECT count(*) FROM up`, uploadID, objectID, sha, size)
	if err != nil {
		return fmt.Errorf("finishing an upload's intake: %w", err)
	}
	if moved == 0 {
		return ErrUploadConflict
	}
	return nil
}

// RequestSend sends the uploader's draft, with their edits, to the send
// stage. A draft with similar catalog books needs otherEdition.
func RequestSend(ctx context.Context, db pg.DBI, id, ownerUserID int64, edited *models.UploadMetadata, otherEdition bool) error {
	if edited == nil {
		return ErrInvalidUpload
	}
	meta, err := jsonParam(edited)
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `UPDATE book_upload
		SET status = 'sending', edited_meta = ?2::jsonb, other_edition = ?3, attempt_count = 0, error_class = NULL,
			next_attempt_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE id = ?0 AND uploader_id = ?1 AND status = 'draft'
			AND (?3 OR coalesce(jsonb_array_length(
				CASE jsonb_typeof(similar_books) WHEN 'array' THEN similar_books END), 0) = 0)`,
		id, ownerUserID, meta, otherEdition)
	if err != nil {
		return fmt.Errorf("sending an upload: %w", err)
	}
	if res.RowsAffected() > 0 {
		return nil
	}
	var draft bool
	if _, err := db.QueryOneContext(ctx, pg.Scan(&draft), `SELECT EXISTS (
		SELECT 1 FROM book_upload WHERE id = ? AND uploader_id = ? AND status = 'draft')`, id, ownerUserID); err != nil {
		return fmt.Errorf("reading a refused send: %w", err)
	}
	if draft {
		return ErrNeedsOtherEdition
	}
	return ErrUploadConflict
}

// Withdraw takes the uploader's draft or pending upload back. Once approval
// owns the record, withdraw loses.
func Withdraw(ctx context.Context, db pg.DBI, id, ownerUserID int64) error {
	res, err := db.ExecContext(ctx, `UPDATE book_upload
		SET status = 'withdrawn', finished_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE id = ? AND uploader_id = ? AND status IN ('draft', 'pending')`, id, ownerUserID)
	if err != nil {
		return fmt.Errorf("withdrawing an upload: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrUploadConflict
	}
	return nil
}

// Decide records a moderator's verdict on a pending upload, or on one whose
// approval failed. An approval records the hash of the very file the
// moderator judged, and publishing takes only that file; a rejection queues
// its mail in the same statement. Both sign the verdict with the moderator's
// login as it is now (decided_by_name), which outlives their account.
func Decide(ctx context.Context, db pg.DBI, id, moderatorID int64, v Verdict) error {
	if v.Approve {
		return decideRow(ctx, db, `UPDATE book_upload
			SET status = 'approving', decided_by = ?1, decided_by_name = (`+moderatorLogin+`),
				decided_at = clock_timestamp(), decided_sha256 = sent_sha256,
				decision_reason = NULL, error_class = NULL, updated_at = clock_timestamp()
			WHERE id = ?0 AND status IN ('pending', 'approval_failed')`, id, moderatorID)
	}
	reason := strings.TrimSpace(v.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxDecisionRunes {
		return ErrInvalidUploadOutcome
	}
	return decideRow(ctx, db, `WITH r AS (
			UPDATE book_upload
			SET status = 'rejected', decided_by = ?1, decided_by_name = (`+moderatorLogin+`),
				decided_at = clock_timestamp(), decided_sha256 = sent_sha256,
				decision_reason = ?2, finished_at = clock_timestamp(), updated_at = clock_timestamp()
			WHERE id = ?0 AND status IN ('pending', 'approval_failed')
			RETURNING id
		), mail AS (
			INSERT INTO book_upload_mail (upload_id, kind) SELECT id, 'rejected' FROM r
			ON CONFLICT ON CONSTRAINT book_upload_mail_kind_key DO NOTHING
		)
		SELECT count(*) FROM r`, id, moderatorID, reason)
}

// moderatorLogin is the deciding moderator's login, ?1 of a verdict.
const moderatorLogin = `SELECT username FROM auth_user WHERE id = ?1`

// decideRow runs a verdict statement; a plain UPDATE reports rows affected,
// a CTE its count.
func decideRow(ctx context.Context, db pg.DBI, query string, params ...interface{}) error {
	if strings.HasPrefix(query, "WITH") {
		var moved int
		if _, err := db.QueryOneContext(ctx, pg.Scan(&moved), query, params...); err != nil {
			return fmt.Errorf("recording a verdict: %w", err)
		}
		if moved == 0 {
			return ErrUploadConflict
		}
		return nil
	}
	res, err := db.ExecContext(ctx, query, params...)
	if err != nil {
		return fmt.Errorf("recording a verdict: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrUploadConflict
	}
	return nil
}

// ClaimApproving returns the oldest decided upload waiting to be published,
// or nil. The caller is the catalog writer (CatalogWriter).
func ClaimApproving(ctx context.Context, db pg.DBI) (*models.Upload, error) {
	up := &models.Upload{}
	_, err := db.QueryOneContext(ctx, up, `SELECT * FROM book_upload WHERE status = 'approving'
		ORDER BY decided_at, id LIMIT 1`)
	if errors.Is(err, pg.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the next approval: %w", err)
	}
	return up, nil
}

// FinishApproval ends publishing; approved and duplicate queue their mail in
// the same statement.
func FinishApproval(ctx context.Context, db pg.DBI, id int64, out ApprovalOutcome) error {
	if !out.valid() {
		return ErrInvalidUploadOutcome
	}
	var class, mail interface{}
	if out.Status == models.UploadApprovalFailed {
		class = string(out.ErrorClass)
	}
	if kind, ok := approvalMail[out.Status]; ok {
		mail = string(kind)
	}
	var moved int
	_, err := db.QueryOneContext(ctx, pg.Scan(&moved), `WITH r AS (
			UPDATE book_upload
			SET status = ?1, catalog_book_id = ?2, archive_sha256 = ?3, error_class = ?4,
				finished_at = CASE WHEN ?1 = 'approval_failed' THEN NULL ELSE clock_timestamp() END,
				updated_at = clock_timestamp()
			WHERE id = ?0 AND status = 'approving'
			RETURNING id
		), mail AS (
			INSERT INTO book_upload_mail (upload_id, kind) SELECT id, ?5 FROM r WHERE ?5::text IS NOT NULL
			ON CONFLICT ON CONSTRAINT book_upload_mail_kind_key DO NOTHING
		)
		SELECT count(*) FROM r`, id, string(out.Status), out.CatalogBookID, out.ArchiveSHA256, class, mail)
	if err != nil {
		return fmt.Errorf("finishing an approval: %w", err)
	}
	if moved == 0 {
		return ErrUploadConflict
	}
	return nil
}

// openOnDeletion are the statuses an account deletion leaves as they are:
// the final ones, and approving, whose publishing the moderator's approval
// already owns and which finishes as normal.
func openOnDeletion() []string {
	return append(finalStatuses(), string(models.UploadApproving))
}

// withdrawDeletedAccount withdraws every open upload of an account about to
// be deleted, inside the deletion's transaction (DeleteUser), which holds
// the account's row: no upload of it is created or decided meanwhile.
//
// Anything not final but approving goes to withdrawn with account_deleted,
// as a withdrawal or an expiry would: a lease is dropped, so its holder's
// next fenced call is ErrLeaseLost, and the ledger is untouched, so every
// object keeps counting until the release rule lets it go. An approving
// record finishes publishing; if that fails it waits in approval_failed for
// the moderators, with no uploader.
//
// Two statements: the first locks and moves the records; the second, with a
// snapshot taken after those locks, closes their open attempts. In one
// statement a claim that opened an attempt while the update waited for its
// row would leave that attempt open, unseen by the statement's snapshot.
func withdrawDeletedAccount(ctx context.Context, tx *pg.Tx, uploaderID int64) error {
	var ids []int64
	if _, err := tx.QueryContext(ctx, &ids, `UPDATE book_upload
		SET status = 'withdrawn', error_class = ?2, lease_owner = NULL, lease_expires_at = NULL, lease_attempt = NULL,
			finished_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE uploader_id = ?0 AND status NOT IN (?1)
		RETURNING id`, uploaderID, pg.In(openOnDeletion()), string(models.UploadErrorAccountDeleted)); err != nil {
		return fmt.Errorf("withdrawing a deleted account's uploads: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_upload_attempt
		SET finished_at = clock_timestamp(), outcome = ?1, error_class = ?2
		WHERE upload_id IN (?0) AND finished_at IS NULL`,
		pg.In(ids), string(models.UploadWithdrawn), string(models.UploadErrorAccountDeleted)); err != nil {
		return fmt.Errorf("closing a deleted account's upload attempts: %w", err)
	}
	return nil
}

// ExpireDrafts withdraws drafts untouched for olderThan.
func ExpireDrafts(ctx context.Context, db pg.DBI, olderThan time.Duration) (int, error) {
	res, err := db.ExecContext(ctx, `UPDATE book_upload
		SET status = 'withdrawn', error_class = 'expired', finished_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE status = 'draft' AND updated_at < clock_timestamp() - ? * interval '1 microsecond'`, micros(olderThan))
	if err != nil {
		return 0, fmt.Errorf("expiring drafts: %w", err)
	}
	return res.RowsAffected(), nil
}

// StaleReceiving lists records still receiving after olderThan: intake that
// died between reserving and finishing.
func StaleReceiving(ctx context.Context, db pg.DBI, olderThan time.Duration) ([]models.Upload, error) {
	var out []models.Upload
	if _, err := db.QueryContext(ctx, &out, `SELECT * FROM book_upload
		WHERE status = 'receiving' AND created_at < clock_timestamp() - ? * interval '1 microsecond'
		ORDER BY id`, micros(olderThan)); err != nil {
		return nil, fmt.Errorf("listing stale intake: %w", err)
	}
	return out, nil
}

// ListOwnUploads lists an uploader's records, newest first.
func ListOwnUploads(ctx context.Context, db pg.DBI, uploaderID int64, page Page) ([]models.Upload, error) {
	limit, offset := page.bounds()
	var out []models.Upload
	if _, err := db.QueryContext(ctx, &out, `SELECT * FROM book_upload WHERE uploader_id = ?
		ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, uploaderID, limit, offset); err != nil {
		return nil, fmt.Errorf("listing own uploads: %w", err)
	}
	return out, nil
}

// GetOwnUpload reads one of the uploader's records; anyone else's is not
// found.
func GetOwnUpload(ctx context.Context, db pg.DBI, publicID uuid.UUID, uploaderID int64) (*models.Upload, error) {
	return oneUpload(ctx, db, `SELECT * FROM book_upload WHERE public_id = ? AND uploader_id = ?`, publicID, uploaderID)
}

// ListModerationUploads lists records of a status, oldest first.
func ListModerationUploads(ctx context.Context, db pg.DBI, status models.UploadStatus, page Page) ([]models.Upload, error) {
	limit, offset := page.bounds()
	var out []models.Upload
	if _, err := db.QueryContext(ctx, &out, `SELECT * FROM book_upload WHERE status = ?
		ORDER BY created_at, id LIMIT ? OFFSET ?`, status, limit, offset); err != nil {
		return nil, fmt.Errorf("listing uploads for moderation: %w", err)
	}
	return out, nil
}

// GetUploadForModeration reads any record by its public id.
func GetUploadForModeration(ctx context.Context, db pg.DBI, publicID uuid.UUID) (*models.Upload, error) {
	return oneUpload(ctx, db, `SELECT * FROM book_upload WHERE public_id = ?`, publicID)
}

func oneUpload(ctx context.Context, db pg.DBI, query string, params ...interface{}) (*models.Upload, error) {
	up := &models.Upload{}
	_, err := db.QueryOneContext(ctx, up, query, params...)
	if errors.Is(err, pg.ErrNoRows) {
		return nil, ErrUploadNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading an upload: %w", err)
	}
	return up, nil
}

// FindOwnUploadBySHA is the uploader's latest record of these bytes that
// blocks sending them again, or nil: one pending, approving, approved or
// rejected. After a withdrawal, a failure or an expired draft the same bytes
// may come again.
func FindOwnUploadBySHA(ctx context.Context, db pg.DBI, uploaderID int64, sha []byte) (*models.Upload, error) {
	return optionalUpload(ctx, db, `SELECT * FROM book_upload
		WHERE uploader_id = ? AND original_sha256 = ? AND status IN ('pending', 'approving', 'approved', 'rejected')
		ORDER BY id DESC LIMIT 1`, uploaderID, sha)
}

// FindAnyUploadBySHA is the first record of these bytes by anyone, or nil:
// for the moderators' note, never shown to the uploader.
func FindAnyUploadBySHA(ctx context.Context, db pg.DBI, sha []byte) (*models.Upload, error) {
	return optionalUpload(ctx, db, `SELECT * FROM book_upload WHERE original_sha256 = ? ORDER BY id LIMIT 1`, sha)
}

func optionalUpload(ctx context.Context, db pg.DBI, query string, params ...interface{}) (*models.Upload, error) {
	up, err := oneUpload(ctx, db, query, params...)
	if errors.Is(err, ErrUploadNotFound) {
		return nil, nil
	}
	return up, err
}

// UserBytesRetained is what the uploader's non-approved uploads hold in the
// store, reservations included.
func UserBytesRetained(ctx context.Context, db pg.DBI, uploaderID int64) (int64, error) {
	var n int64
	if _, err := db.QueryOneContext(ctx, pg.Scan(&n), userBytes, uploaderID); err != nil {
		return 0, fmt.Errorf("reading an uploader's stored bytes: %w", err)
	}
	return n, nil
}

// GlobalBytesStored is everything under the uploads prefix, by the ledger.
func GlobalBytesStored(ctx context.Context, db pg.DBI) (int64, error) {
	var n int64
	if _, err := db.QueryOneContext(ctx, pg.Scan(&n), globalBytes); err != nil {
		return 0, fmt.Errorf("reading stored upload bytes: %w", err)
	}
	return n, nil
}

// IsModeratorByID reads the moderator right from the database, as it is now:
// a superuser is a moderator too. An unknown id is not.
func IsModeratorByID(ctx context.Context, db pg.DBI, id int64) (bool, error) {
	var ok bool
	if _, err := db.QueryOneContext(ctx, pg.Scan(&ok), `SELECT coalesce(
		(SELECT is_moderator OR is_superuser FROM auth_user WHERE id = ?), false)`, id); err != nil {
		return false, fmt.Errorf("reading the moderator flag: %w", err)
	}
	return ok, nil
}

// FailLostReceiving ends intake whose original never reached the store:
// receiving → failed, intake_lost. Only a record still receiving moves; any
// other is ErrUploadConflict.
func FailLostReceiving(ctx context.Context, db pg.DBI, uploadID int64) error {
	res, err := db.ExecContext(ctx, `UPDATE book_upload
		SET status = 'failed', error_class = 'intake_lost', finished_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE id = ? AND status = 'receiving'`, uploadID)
	if err != nil {
		return fmt.Errorf("failing a lost intake: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrUploadConflict
	}
	return nil
}

// CheckUploadAdmission answers whether an upload of size would be admitted
// now, without creating or locking anything: intake asks before it reads a
// body. CreateUploadReceiving checks again, under the admission locks.
func CheckUploadAdmission(ctx context.Context, db pg.DBI, uploaderID int64, q Quotas, size int64) error {
	if uploaderID <= 0 || size <= 0 || !q.valid() {
		return ErrInvalidUpload
	}
	a, err := readAdmission(ctx, db, uploaderID)
	if err != nil {
		return err
	}
	return a.err(q, size)
}

// readAdmission reads the totals admission is checked against.
func readAdmission(ctx context.Context, db pg.DBI, uploaderID int64) (admission, error) {
	var a admission
	if _, err := db.QueryOneContext(ctx, &a, `SELECT
		(SELECT count(*) FROM book_upload WHERE uploader_id = ?0
			AND created_at > clock_timestamp() - interval '24 hours') AS daily,
		(SELECT count(*) FROM book_upload WHERE uploader_id = ?0 AND status NOT IN (?1)) AS outstanding,
		(`+userBytes+`) AS user_bytes,
		(`+globalBytes+`) AS global_bytes,
		(SELECT count(*) FROM book_upload WHERE status NOT IN (?1)) AS global_outstanding`,
		uploaderID, pg.In(finalStatuses())); err != nil {
		return a, fmt.Errorf("reading upload admission: %w", err)
	}
	return a, nil
}
