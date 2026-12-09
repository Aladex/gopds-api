package database

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Leases on uploads follow database/author_metadata_jobs.go: one operation
// clock per transaction, claims taken with SKIP LOCKED and committed before
// the work starts, and an attempt history.
//
// The fence is the attempt, not the owner. A worker keeps one owner UUID for
// its lifetime, so a reclaim after its lease ran out can give the record back
// to the same owner under a new attempt. Every call after a claim carries an
// UploadHold (record, owner, attempt number) and passes only while that
// attempt is the record's open one, its owner holds the lease and the lease
// has not run out: a call from a closed attempt fails whoever owns the record
// now, and objects reserved under an old attempt never become a new attempt's
// output.
//
// Two more differences, both from the upload's two leased stages:
//   - attempt_count counts the attempts of the current stage; entering
//     processing (FinishReceiving) or sending (RequestSend) resets it, so a
//     draft whose send ran out of attempts can be sent again;
//   - book_upload_attempt.attempt_no runs on across stages (max + 1), and the
//     open attempt is the one with finished_at NULL, of which the schema
//     allows one per upload.

// uploadStageSpec is the vetted description of one leased stage. Every field
// is a constant of this file; none comes from a caller.
type uploadStageSpec struct {
	stage  models.UploadStage
	status models.UploadStatus
}

var uploadStageSpecs = map[models.UploadStage]uploadStageSpec{
	models.UploadStageProcess: {stage: models.UploadStageProcess, status: models.UploadProcessing},
	models.UploadStageSend:    {stage: models.UploadStageSend, status: models.UploadSending},
}

// The end of a leased stage out of attempts, for the row and for its last
// attempt's outcome: processing fails, a send goes back to its draft. Both
// mark the record processing_failed for its owner.
const (
	uploadExhaustedStatus = `CASE %[1]s WHEN 'processing' THEN 'failed' ELSE 'draft' END`
	uploadExhaustedSet    = `status = ` + uploadExhaustedStatus + `, error_class = 'processing_failed',
		finished_at = CASE %[1]s WHEN 'processing' THEN %[2]s END,
		lease_owner = NULL, lease_expires_at = NULL, lease_attempt = NULL, updated_at = %[2]s`
)

// Where each upload statement takes its operation-clock parameter: after its
// own.
const (
	uploadHeartbeatClockParam = 4
	uploadFailClockParam      = 6
	mailClaimClockParam       = 4
	mailSentClockParam        = 2
	mailFailClockParam        = 4
)

// UploadHold is one claimed attempt: the fence every leased call carries.
type UploadHold struct {
	ID      int64
	Owner   string
	Attempt int
}

// NewUploadHold is the hold owner took with claim.
func NewUploadHold(owner string, claim LeaseClaim) UploadHold {
	return UploadHold{ID: claim.ID, Owner: owner, Attempt: claim.AttemptNo}
}

func (h UploadHold) valid() error {
	if !validOwner(h.Owner) {
		return ErrInvalidLeaseOwner
	}
	if h.ID <= 0 || h.Attempt <= 0 {
		return ErrLeaseLost
	}
	return nil
}

// uploadFence is the attempt fence on book_upload u: the record, its lease
// owner, the attempt holding the lease, and the operation instant the lease
// must not have run out before. Its arguments are SQL parameter references.
//
// It reads nothing but the row u, which every fenced statement locks (FOR
// UPDATE, FOR SHARE or its UPDATE). A statement that waits on that lock is
// re-checked by PostgreSQL against the row's new version only; any other
// table would still be read from the statement's first snapshot, so a check
// of the attempt table would pass for an attempt a reclaim closed while the
// statement waited.
func uploadFence(id, owner, attempt, at string) string {
	return fmt.Sprintf(`u.id = %[1]s AND u.lease_owner = %[2]s::uuid AND u.lease_attempt = %[3]s
		AND u.lease_expires_at >= %[4]s`, id, owner, attempt, at)
}

// operationInstant resolves the operation clock once for a transaction:
// the server's clock_timestamp(), or the instant a test passes.
func operationInstant(ctx context.Context, tx *pg.Tx, at *time.Time) (time.Time, error) {
	var now time.Time
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&now), `SELECT coalesce(?::timestamptz, clock_timestamp())`, at); err != nil {
		return time.Time{}, fmt.Errorf("reading the operation clock: %w", err)
	}
	return now, nil
}

// ClaimUploadWork claims records ready for stage: process claims processing
// records, send claims sending ones. Records out of attempts are ended first.
func ClaimUploadWork(ctx context.Context, db *pg.DB, owner string, stage models.UploadStage, opts LeaseClaimOptions) ([]LeaseClaim, error) {
	return claimUploadWork(ctx, db, owner, stage, opts, nil)
}

func claimUploadWork(ctx context.Context, db *pg.DB, owner string, stage models.UploadStage, opts LeaseClaimOptions,
	at *time.Time) ([]LeaseClaim, error) {
	if err := validClaim(owner, opts); err != nil {
		return nil, err
	}
	spec, ok := uploadStageSpecs[stage]
	if !ok {
		return nil, ErrUnknownLeaseStream
	}
	var claims []LeaseClaim
	txErr := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		now, err := operationInstant(ctx, tx, at)
		if err != nil {
			return err
		}
		err = endExhaustedUploads(ctx, tx, spec, opts.MaxAttempts, now)
		if err != nil {
			return err
		}
		claims, err = claimReadyUploads(ctx, tx, spec, owner, opts, now)
		return err
	})
	if txErr != nil {
		return nil, txErr
	}
	return claims, nil
}

// endExhaustedUploads ends the stage's records whose last attempt was
// abandoned (out of attempts, lease run out) and closes that attempt.
func endExhaustedUploads(ctx context.Context, tx *pg.Tx, spec uploadStageSpec, maxAttempts int, now time.Time) error {
	query := fmt.Sprintf(`
		WITH exhausted AS (
			UPDATE book_upload u
			SET %[1]s
			WHERE u.id IN (
				SELECT id FROM book_upload
				WHERE status = ?0 AND attempt_count >= ?1 AND (lease_expires_at IS NULL OR lease_expires_at <= ?2)
				FOR UPDATE SKIP LOCKED)
			RETURNING u.id, ?0::text AS stage_status
		)
		UPDATE book_upload_attempt a
		SET finished_at = ?2, outcome = %[2]s, error_class = '%[3]s'
		FROM exhausted e
		WHERE a.upload_id = e.id AND a.finished_at IS NULL`,
		fmt.Sprintf(uploadExhaustedSet, "u.status", "?2::timestamptz"),
		fmt.Sprintf(uploadExhaustedStatus, "e.stage_status"), LeaseErrorMaxAttemptsExceeded)
	if _, err := tx.ExecContext(ctx, query, string(spec.status), maxAttempts, now); err != nil {
		return fmt.Errorf("ending %s uploads out of attempts: %w", spec.stage, err)
	}
	return nil
}

// claimReadyUploads locks the ready records, closes their abandoned attempts
// as lease_expired, then leases them and opens one attempt each. The close
// runs first, as its own statement: the schema allows one open attempt per
// upload.
func claimReadyUploads(ctx context.Context, tx *pg.Tx, spec uploadStageSpec, owner string, opts LeaseClaimOptions,
	now time.Time) ([]LeaseClaim, error) {
	var ids []int64
	if _, err := tx.QueryContext(ctx, &ids, `SELECT id FROM book_upload
		WHERE status = ?0 AND next_attempt_at <= ?1 AND (lease_expires_at IS NULL OR lease_expires_at <= ?1)
			AND attempt_count < ?2
		ORDER BY next_attempt_at, id LIMIT ?3
		FOR UPDATE SKIP LOCKED`, string(spec.status), now, opts.MaxAttempts, opts.Limit); err != nil {
		return nil, fmt.Errorf("finding ready %s uploads: %w", spec.stage, err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_upload_attempt SET finished_at = ?1, error_class = ?2
		WHERE upload_id IN (?0) AND finished_at IS NULL`, pg.In(ids), now, LeaseErrorLeaseExpired); err != nil {
		return nil, fmt.Errorf("closing abandoned %s attempts: %w", spec.stage, err)
	}
	var claims []LeaseClaim
	if _, err := tx.QueryContext(ctx, &claims, `
		WITH claimed AS (
			UPDATE book_upload u
			SET lease_owner = ?1::uuid, lease_expires_at = ?2::timestamptz + ?3 * interval '1 microsecond',
				lease_attempt = coalesce((SELECT max(a.attempt_no) FROM book_upload_attempt a WHERE a.upload_id = u.id), 0) + 1,
				attempt_count = attempt_count + 1, updated_at = ?2
			WHERE u.id IN (?0)
			RETURNING u.id, u.lease_attempt, u.lease_expires_at, u.next_attempt_at
		), opened AS (
			INSERT INTO book_upload_attempt (upload_id, attempt_no, stage, owner, started_at)
			SELECT c.id, c.lease_attempt, ?4, ?1::uuid, ?2
			FROM claimed c
			RETURNING upload_id, attempt_no
		)
		SELECT c.id, o.attempt_no, c.lease_expires_at
		FROM claimed c JOIN opened o ON o.upload_id = c.id
		ORDER BY c.next_attempt_at, c.id`,
		pg.In(ids), owner, now, micros(opts.Lease), string(spec.stage)); err != nil {
		return nil, fmt.Errorf("claiming %s uploads: %w", spec.stage, err)
	}
	return claims, nil
}

// HeartbeatUpload extends the lease of the held attempt, up to and
// including its expiry instant.
func HeartbeatUpload(ctx context.Context, db pg.DBI, hold UploadHold, lease time.Duration) error {
	return heartbeatUpload(ctx, db, hold, lease, nil)
}

func heartbeatUpload(ctx context.Context, db pg.DBI, hold UploadHold, lease time.Duration, at *time.Time) error {
	if lease <= 0 {
		return ErrInvalidLeaseOptions
	}
	if err := hold.valid(); err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `
		WITH `+clockCTE(uploadHeartbeatClockParam)+`
		UPDATE book_upload u
		SET lease_expires_at = c.at + ?0 * interval '1 microsecond'
		FROM clock c
		WHERE u.status IN ('processing', 'sending') AND `+uploadFence("?1", "?2", "?3", "c.at"),
		micros(lease), hold.ID, hold.Owner, hold.Attempt, at)
	if err != nil {
		return fmt.Errorf("extending an upload lease: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// uploadHold is the held attempt's record, fenced and locked. ?0 is the
// record, ?1 the owner, ?2 the attempt; the clock is c.
var uploadHold = `held AS (
			SELECT u.id, u.status, u.attempt_count, ?2::int AS attempt_no
			FROM book_upload u
			CROSS JOIN clock c
			WHERE u.status IN ('processing', 'sending') AND ` + uploadFence("?0", "?1", "?2", "c.at") + `
			FOR UPDATE OF u
		), moving AS (
			SELECT * FROM held
		)`

// FailUploadAttempt closes the owner's attempt with a closed error class and
// either schedules the retry or, after the stage's last attempt, ends it:
// processing fails, a send goes back to its draft.
func FailUploadAttempt(ctx context.Context, db pg.DBI, hold UploadHold, f LeaseFailure) (bool, error) {
	return failUploadAttempt(ctx, db, hold, f, nil)
}

func failUploadAttempt(ctx context.Context, db pg.DBI, hold UploadHold, f LeaseFailure, at *time.Time) (bool, error) {
	if !ValidLeaseErrorClass(f.ErrorClass) || f.RetryAfter <= 0 || f.MaxAttempts <= 0 {
		return false, ErrInvalidLeaseFailure
	}
	if err := hold.valid(); err != nil {
		return false, err
	}
	query := fmt.Sprintf(`
		WITH %[1]s, %[2]s, retried AS (
			UPDATE book_upload u
			SET lease_owner = NULL, lease_expires_at = NULL, lease_attempt = NULL,
				next_attempt_at = c.at + ?4 * interval '1 microsecond', updated_at = c.at
			FROM moving m, clock c
			WHERE u.id = m.id AND m.attempt_count < ?3
			RETURNING u.id
		), ended AS (
			UPDATE book_upload u
			SET %[3]s
			FROM moving m, clock c
			WHERE u.id = m.id AND m.attempt_count >= ?3
			RETURNING u.id
		), closed AS (
			UPDATE book_upload_attempt a
			SET finished_at = c.at,
				outcome = CASE WHEN m.attempt_count >= ?3 THEN %[4]s END,
				error_class = CASE WHEN m.attempt_count >= ?3 THEN '%[5]s' ELSE ?5 END
			FROM moving m, clock c
			WHERE a.upload_id = m.id AND a.attempt_no = m.attempt_no
			RETURNING a.upload_id
		)
		SELECT (SELECT count(*) FROM held) AS held, (SELECT count(*) FROM moving) AS attempted,
			coalesce((SELECT bool_or(attempt_count >= ?3) FROM moving), false) AS exhausted`,
		clockCTE(uploadFailClockParam), uploadHold, fmt.Sprintf(uploadExhaustedSet, "m.status", "c.at"),
		fmt.Sprintf(uploadExhaustedStatus, "m.status"), LeaseErrorMaxAttemptsExceeded)
	var out holdOutcome
	if _, err := db.QueryOneContext(ctx, &out, query, hold.ID, hold.Owner, hold.Attempt, f.MaxAttempts,
		micros(f.RetryAfter), f.ErrorClass, at); err != nil {
		return false, fmt.Errorf("recording a failed upload attempt: %w", err)
	}
	if err := out.err(); err != nil {
		return false, err
	}
	return out.Exhausted, nil
}

// heldUpload locks the held attempt's record of status inside tx, or
// returns ErrLeaseLost.
func heldUpload(ctx context.Context, tx *pg.Tx, hold UploadHold, status models.UploadStatus, now time.Time) error {
	var ids []int64
	if _, err := tx.QueryContext(ctx, &ids, `SELECT u.id FROM book_upload u
		WHERE u.status = ?4 AND `+uploadFence("?0", "?1", "?2", "?3")+`
		FOR UPDATE OF u`, hold.ID, hold.Owner, hold.Attempt, now, string(status)); err != nil {
		return fmt.Errorf("fencing an upload lease: %w", err)
	}
	if len(ids) == 0 {
		return ErrLeaseLost
	}
	return nil
}

// committedObject is one ledger row a completion committed.
type committedObject struct {
	Kind       models.UploadObjectKind
	Generation int64
	SHA256     []byte
}

// commitObjects commits written objects the held attempt reserved, all or
// none: an object of another attempt is never this one's output.
func commitObjects(ctx context.Context, tx *pg.Tx, hold UploadHold, ids []int64, now time.Time) ([]committedObject, error) {
	var rows []committedObject
	if _, err := tx.QueryContext(ctx, &rows, `UPDATE book_upload_object
		SET state = 'committed', updated_at = ?2
		WHERE id IN (?0) AND upload_id = ?1 AND attempt_no = ?3 AND state = 'written'
		RETURNING kind, generation, sha256`, pg.In(ids), hold.ID, now, hold.Attempt); err != nil {
		return nil, fmt.Errorf("committing upload objects: %w", err)
	}
	if len(rows) != len(ids) {
		return nil, ErrUploadConflict
	}
	return rows, nil
}

// hasObject reports a committed object of kind and generation, holding sha
// when sha is given.
func hasObject(rows []committedObject, kind models.UploadObjectKind, gen int64, sha []byte) bool {
	for _, r := range rows {
		if r.Kind == kind && r.Generation == gen && (sha == nil || bytes.Equal(r.SHA256, sha)) {
			return true
		}
	}
	return false
}

// closeAttempt closes the owner's open attempt with an outcome.
func closeAttempt(ctx context.Context, tx *pg.Tx, id int64, attemptNo int, outcome string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE book_upload_attempt SET finished_at = ?2, outcome = ?3
		WHERE upload_id = ?0 AND attempt_no = ?1`, id, attemptNo, now, outcome); err != nil {
		return fmt.Errorf("closing an upload attempt: %w", err)
	}
	return nil
}

// CompleteProcessing ends the owner's processing attempt: to draft, with the
// converted artifact it wrote committed, or to duplicate or failed. Objects
// the attempt wrote and did not commit stay written and keep counting.
func CompleteProcessing(ctx context.Context, db pg.DBI, hold UploadHold, out *ProcessOutcome) error {
	return completeProcessing(ctx, db, hold, out, nil)
}

func completeProcessing(ctx context.Context, db pg.DBI, hold UploadHold, out *ProcessOutcome, at *time.Time) error {
	if !out.valid() {
		return ErrInvalidUploadOutcome
	}
	if err := hold.valid(); err != nil {
		return err
	}
	id := hold.ID
	params, err := processParams(out)
	if err != nil {
		return err
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		now, err := operationInstant(ctx, tx, at)
		if err != nil {
			return err
		}
		if err := heldUpload(ctx, tx, hold, models.UploadProcessing, now); err != nil {
			return err
		}
		if out.Status == models.UploadDraft {
			rows, err := commitObjects(ctx, tx, hold, out.Objects, now)
			if err != nil {
				return err
			}
			if !hasObject(rows, models.UploadObjectConvertedFB2, out.ConvertedGen, nil) {
				return ErrUploadConflict
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE book_upload
			SET status = ?1, error_class = ?2, converted_gen = ?3, report = ?4::jsonb, extracted_meta = ?5::jsonb,
				similar_books = ?6::jsonb, catalog_book_id = ?7, lease_owner = NULL, lease_expires_at = NULL, lease_attempt = NULL,
				finished_at = CASE WHEN ?1 = 'draft' THEN NULL ELSE ?8::timestamptz END, updated_at = ?8
			WHERE id = ?0`, append(append([]interface{}{id}, params...), now)...); err != nil {
			return fmt.Errorf("completing processing: %w", err)
		}
		return closeAttempt(ctx, tx, id, hold.Attempt, string(out.Status), now)
	})
}

// processParams are ?1..?7 of the processing completion.
func processParams(out *ProcessOutcome) ([]interface{}, error) {
	report, err := jsonParam(out.Report)
	if err != nil {
		return nil, err
	}
	meta, err := jsonParam(out.Extracted)
	if err != nil {
		return nil, err
	}
	similar, err := jsonParam(out.Similar)
	if err != nil {
		return nil, err
	}
	var class, gen interface{}
	if out.Status == models.UploadFailed {
		class = string(out.ErrorClass)
	}
	if out.Status == models.UploadDraft {
		gen = out.ConvertedGen
	}
	return []interface{}{string(out.Status), class, gen, report, meta, similar, out.CatalogBookID}, nil
}

// CompleteSend ends the owner's send attempt: the record goes to pending
// with the sent artifact it wrote, which is what moderators judge.
func CompleteSend(ctx context.Context, db pg.DBI, hold UploadHold, out *SendOutcome) error {
	return completeSend(ctx, db, hold, out, nil)
}

func completeSend(ctx context.Context, db pg.DBI, hold UploadHold, out *SendOutcome, at *time.Time) error {
	if !out.valid() {
		return ErrInvalidUploadOutcome
	}
	if err := hold.valid(); err != nil {
		return err
	}
	id := hold.ID
	final, err := jsonParam(&out.Final)
	if err != nil {
		return err
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		now, err := operationInstant(ctx, tx, at)
		if err != nil {
			return err
		}
		if heldErr := heldUpload(ctx, tx, hold, models.UploadSending, now); heldErr != nil {
			return heldErr
		}
		rows, err := commitObjects(ctx, tx, hold, out.Objects, now)
		if err != nil {
			return err
		}
		if !hasObject(rows, models.UploadObjectSentFB2, out.SentGen, out.SentSHA256) {
			return ErrUploadConflict
		}
		if _, err := tx.ExecContext(ctx, `UPDATE book_upload
			SET status = 'pending', sent_gen = ?1, sent_sha256 = ?2, served_md5 = ?3, final_meta = ?4::jsonb,
				sent_at = ?5, lease_owner = NULL, lease_expires_at = NULL, lease_attempt = NULL, updated_at = ?5
			WHERE id = ?0`, id, out.SentGen, out.SentSHA256, out.ServedMD5, final, now); err != nil {
			return fmt.Errorf("completing a send: %w", err)
		}
		return closeAttempt(ctx, tx, id, hold.Attempt, string(models.UploadPending), now)
	})
}
