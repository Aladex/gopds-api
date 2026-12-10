package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// The decision outbox (book_upload_mail). A verdict or an approval outcome
// inserts its row in the statement that makes the decision, once per upload
// and kind; the mailer claims rows under a lease, sends after the decision
// committed, and marks them sent. A mail out of attempts stays unsent and is
// never claimed again.
//
// Delivery is bounded at-least-once, by decision: a mailer that sends and
// dies before MarkUploadMailSent leaves the row claimable once its lease runs
// out, and the next mailer sends it again. A duplicate email after such a
// crash is accepted; nothing here makes delivery exactly-once. The bound is
// the attempt limit; the row per (upload, kind) and the one live claimant
// keep two mailers from sending one row at the same time.

// ClaimUploadMail leases unsent mails that are due.
func ClaimUploadMail(ctx context.Context, db pg.DBI, owner string, opts LeaseClaimOptions) ([]models.UploadMail, error) {
	if err := validClaim(owner, opts); err != nil {
		return nil, err
	}
	var out []models.UploadMail
	if _, err := db.QueryContext(ctx, &out, `
		WITH `+clockCTE(mailClaimClockParam)+`, ready AS (
			SELECT m.id FROM book_upload_mail m, clock c
			WHERE m.sent_at IS NULL AND m.next_attempt_at <= c.at
				AND (m.lease_expires_at IS NULL OR m.lease_expires_at <= c.at) AND m.attempt_count < ?0
			ORDER BY m.next_attempt_at, m.id
			LIMIT ?1
			FOR UPDATE OF m SKIP LOCKED
		)
		UPDATE book_upload_mail m
		SET lease_owner = ?2::uuid, lease_expires_at = c.at + ?3 * interval '1 microsecond',
			attempt_count = m.attempt_count + 1
		FROM ready r, clock c
		WHERE m.id = r.id
		RETURNING m.*`, opts.MaxAttempts, opts.Limit, owner, micros(opts.Lease), nil); err != nil {
		return nil, fmt.Errorf("claiming upload mail: %w", err)
	}
	return out, nil
}

// MarkUploadMailSent records a sent mail, only for the owner of its lease.
func MarkUploadMailSent(ctx context.Context, db pg.DBI, id int64, owner string) error {
	if !validOwner(owner) {
		return ErrInvalidLeaseOwner
	}
	res, err := db.ExecContext(ctx, `
		WITH `+clockCTE(mailSentClockParam)+`
		UPDATE book_upload_mail m
		SET sent_at = c.at, lease_owner = NULL, lease_expires_at = NULL
		FROM clock c
		WHERE m.id = ?0 AND m.lease_owner = ?1::uuid AND m.lease_expires_at >= c.at AND m.sent_at IS NULL`,
		id, owner, nil)
	if err != nil {
		return fmt.Errorf("marking upload mail sent: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// FailUploadMail releases the owner's lease and schedules the retry; it
// reports whether that was the last attempt.
func FailUploadMail(ctx context.Context, db pg.DBI, id int64, owner string, f LeaseFailure) (bool, error) {
	if !ValidLeaseErrorClass(f.ErrorClass) || f.RetryAfter <= 0 || f.MaxAttempts <= 0 {
		return false, ErrInvalidLeaseFailure
	}
	if !validOwner(owner) {
		return false, ErrInvalidLeaseOwner
	}
	var exhausted []bool
	if _, err := db.QueryContext(ctx, &exhausted, `
		WITH `+clockCTE(mailFailClockParam)+`
		UPDATE book_upload_mail m
		SET lease_owner = NULL, lease_expires_at = NULL, next_attempt_at = c.at + ?2 * interval '1 microsecond'
		FROM clock c
		WHERE m.id = ?0 AND m.lease_owner = ?1::uuid AND m.lease_expires_at >= c.at AND m.sent_at IS NULL
		RETURNING m.attempt_count >= ?3`, id, owner, micros(f.RetryAfter), f.MaxAttempts, nil); err != nil {
		return false, fmt.Errorf("recording a failed upload mail: %w", err)
	}
	if len(exhausted) == 0 {
		return false, ErrLeaseLost
	}
	return exhausted[0], nil
}

// RenewUploadMailLeases extends the owner's leases on the unsent rows among
// ids to lease from now and returns the ids it still holds, as
// RenewRequestMailLeases does for the request outbox: the mailer renews a
// row past the longest send right before sending it.
func RenewUploadMailLeases(ctx context.Context, db pg.DBI, owner string, ids []int64,
	lease time.Duration) (map[int64]bool, error) {
	return renewMailLeases(ctx, db, renewUploadMailSQL, "upload", owner, ids, lease)
}

// UploadMailContext is what the mailer re-reads before sending one row: the
// uploader, the upload as it is now, and whether the mail still applies.
type UploadMailContext struct {
	Email         string
	InterfaceLang string
	Upload        *models.Upload
	// Applies is false when the upload left the decided status, has no
	// uploader (the account was deleted), or the uploader is inactive.
	Applies bool
}

// uploadStatusOfMail is the status an upload mail kind reports.
var uploadStatusOfMail = map[models.UploadMailKind]models.UploadStatus{
	models.UploadMailApproved:  models.UploadApproved,
	models.UploadMailRejected:  models.UploadRejected,
	models.UploadMailDuplicate: models.UploadDuplicate,
}

// GetUploadMailContext reads one outbox row's upload and uploader. An
// upload without an uploader is a context that does not apply.
func GetUploadMailContext(ctx context.Context, db pg.DBI, m *models.UploadMail) (*UploadMailContext, error) {
	want, ok := uploadStatusOfMail[m.Kind]
	if !ok {
		return &UploadMailContext{}, nil
	}
	up := &models.Upload{}
	if err := db.ModelContext(ctx, up).Where("id = ?", m.UploadID).Select(); errors.Is(err, pg.ErrNoRows) {
		return &UploadMailContext{}, nil
	} else if err != nil {
		return nil, fmt.Errorf("reading an upload mail's upload: %w", err)
	}
	out := &UploadMailContext{Upload: up}
	if up.UploaderID == nil || up.Status != want {
		return out, nil
	}
	var user struct {
		Email         string `pg:"email"`
		InterfaceLang string `pg:"interface_lang"`
		Active        bool   `pg:"active"`
	}
	_, err := db.QueryOneContext(ctx, &user, `SELECT email, coalesce(interface_lang, '') AS interface_lang,
		coalesce(active, false) AS active FROM auth_user WHERE id = ?`, *up.UploaderID)
	if errors.Is(err, pg.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading an upload mail's uploader: %w", err)
	}
	out.Email, out.InterfaceLang = user.Email, user.InterfaceLang
	out.Applies = user.Active && (want == models.UploadRejected || up.CatalogBookID != nil)
	return out, nil
}
