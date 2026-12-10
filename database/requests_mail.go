package database

import (
	"context"
	"fmt"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// The request outbox (book_request_mail). A close inserts its rows in the
// transaction that decides, one per request, user and kind; the mailer claims
// due rows under a lease, sends after the decision committed and marks them
// sent. Before each send the mailer renews the lease past the longest send
// (RenewRequestMailLeases), so a row is sent twice only when its process
// stalls longer than that lease after the send began.
//
// No reader gets more than perUserDay request mails in 24 hours: mails sent in
// the window and mails leased and not yet sent count, and a row past the limit
// is pushed to when the window frees (its oldest sent mail plus a day, or a
// day from now while the counted mails are still in flight). Claims run one at
// a time under an advisory lock, so two mailers cannot both count a slot free.

// ClaimRequestMail leases due request mails, at most perUserDay per reader
// in any 24 hours.
func ClaimRequestMail(ctx context.Context, db *pg.DB, owner string, opts LeaseClaimOptions,
	perUserDay int) ([]models.RequestMail, error) {
	if err := validClaim(owner, opts); err != nil {
		return nil, err
	}
	if perUserDay <= 0 {
		return nil, ErrInvalidLeaseOptions
	}
	var out []models.RequestMail
	err := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?, 0)`, requestMailLockClass); err != nil {
			return fmt.Errorf("taking the request mail lock: %w", err)
		}
		_, err := tx.QueryContext(ctx, &out, `
			WITH clock AS MATERIALIZED (SELECT clock_timestamp() AS at),
			due AS (
				SELECT m.id, m.user_id, m.next_attempt_at FROM book_request_mail m, clock c
				WHERE m.sent_at IS NULL AND m.next_attempt_at <= c.at
					AND (m.lease_expires_at IS NULL OR m.lease_expires_at <= c.at) AND m.attempt_count < ?0
				ORDER BY m.next_attempt_at, m.id
				LIMIT ?1
				FOR UPDATE OF m SKIP LOCKED
			),
			used AS (
				SELECT x.user_id,
					count(*) FILTER (WHERE x.sent_at > c.at - interval '24 hours'
						OR (x.sent_at IS NULL AND x.lease_expires_at > c.at)) AS n,
					min(x.sent_at) FILTER (WHERE x.sent_at > c.at - interval '24 hours') AS oldest
				FROM book_request_mail x, clock c
				WHERE x.user_id IN (SELECT user_id FROM due)
				GROUP BY x.user_id
			),
			ranked AS (
				SELECT d.id, u.oldest,
					coalesce(u.n, 0) + row_number() OVER (PARTITION BY d.user_id ORDER BY d.next_attempt_at, d.id) AS nth
				FROM due d LEFT JOIN used u ON u.user_id = d.user_id
			),
			pushed AS (
				UPDATE book_request_mail m
				SET next_attempt_at = coalesce(r.oldest, c.at) + interval '24 hours'
				FROM ranked r, clock c
				WHERE m.id = r.id AND r.nth > ?4
			)
			UPDATE book_request_mail m
			SET lease_owner = ?2::uuid, lease_expires_at = c.at + ?3 * interval '1 microsecond',
				attempt_count = m.attempt_count + 1
			FROM ranked r, clock c
			WHERE m.id = r.id AND r.nth <= ?4
			RETURNING m.*`, opts.MaxAttempts, opts.Limit, owner, micros(opts.Lease), perUserDay)
		if err != nil {
			return fmt.Errorf("claiming request mail: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RenewRequestMailLeases extends the owner's leases on the unsent rows among
// ids to lease from now and returns the ids it still holds. A row another
// mailer claimed after this lease ran out is not renewed: a claim replaces
// the owner in the same row update, so the owner check alone decides.
func RenewRequestMailLeases(ctx context.Context, db pg.DBI, owner string, ids []int64,
	lease time.Duration) (map[int64]bool, error) {
	return renewMailLeases(ctx, db, renewRequestMailSQL, "request", owner, ids, lease)
}

// The lease renewal of each outbox; renewMailLeases runs either.
const (
	renewRequestMailSQL = `
		WITH clock AS MATERIALIZED (SELECT clock_timestamp() AS at)
		UPDATE book_request_mail m
		SET lease_expires_at = c.at + ?2 * interval '1 microsecond'
		FROM clock c
		WHERE m.id IN (?0) AND m.lease_owner = ?1::uuid AND m.sent_at IS NULL
		RETURNING m.id`
	renewUploadMailSQL = `
		WITH clock AS MATERIALIZED (SELECT clock_timestamp() AS at)
		UPDATE book_upload_mail m
		SET lease_expires_at = c.at + ?2 * interval '1 microsecond'
		FROM clock c
		WHERE m.id IN (?0) AND m.lease_owner = ?1::uuid AND m.sent_at IS NULL
		RETURNING m.id`
)

// renewMailLeases extends the owner's leases on the unsent rows among ids of
// one outbox (query) and returns the ids it still holds.
func renewMailLeases(ctx context.Context, db pg.DBI, query, outbox, owner string, ids []int64,
	lease time.Duration) (map[int64]bool, error) {
	if !validOwner(owner) {
		return nil, ErrInvalidLeaseOwner
	}
	if lease <= 0 {
		return nil, ErrInvalidLeaseOptions
	}
	held := map[int64]bool{}
	if len(ids) == 0 {
		return held, nil
	}
	var renewed []int64
	if _, err := db.QueryContext(ctx, &renewed, query, pg.In(ids), owner, micros(lease)); err != nil {
		return nil, fmt.Errorf("renewing %s mail leases: %w", outbox, err)
	}
	for _, id := range renewed {
		held[id] = true
	}
	return held, nil
}

// MarkRequestMailSent records a sent mail, only for the owner of its lease.
func MarkRequestMailSent(ctx context.Context, db pg.DBI, id int64, owner string) error {
	if !validOwner(owner) {
		return ErrInvalidLeaseOwner
	}
	res, err := db.ExecContext(ctx, `
		WITH clock AS MATERIALIZED (SELECT clock_timestamp() AS at)
		UPDATE book_request_mail m
		SET sent_at = c.at, lease_owner = NULL, lease_expires_at = NULL
		FROM clock c
		WHERE m.id = ?0 AND m.lease_owner = ?1::uuid AND m.lease_expires_at >= c.at AND m.sent_at IS NULL`,
		id, owner)
	if err != nil {
		return fmt.Errorf("marking request mail sent: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// FailRequestMail releases the owner's lease and schedules the retry; it
// reports whether that was the last attempt.
func FailRequestMail(ctx context.Context, db pg.DBI, id int64, owner string, f LeaseFailure) (bool, error) {
	if !ValidLeaseErrorClass(f.ErrorClass) || f.RetryAfter <= 0 || f.MaxAttempts <= 0 {
		return false, ErrInvalidLeaseFailure
	}
	if !validOwner(owner) {
		return false, ErrInvalidLeaseOwner
	}
	var exhausted []bool
	if _, err := db.QueryContext(ctx, &exhausted, `
		WITH clock AS MATERIALIZED (SELECT clock_timestamp() AS at)
		UPDATE book_request_mail m
		SET lease_owner = NULL, lease_expires_at = NULL, next_attempt_at = c.at + ?2 * interval '1 microsecond'
		FROM clock c
		WHERE m.id = ?0 AND m.lease_owner = ?1::uuid AND m.lease_expires_at >= c.at AND m.sent_at IS NULL
		RETURNING m.attempt_count >= ?3`, id, owner, micros(f.RetryAfter), f.MaxAttempts); err != nil {
		return false, fmt.Errorf("recording a failed request mail: %w", err)
	}
	if len(exhausted) == 0 {
		return false, ErrLeaseLost
	}
	return exhausted[0], nil
}
