package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gopds-api/internal/objectstore"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// The storage ledger (book_upload_object). Every object a stage may write is
// reserved here first, under a fresh generation, and counts toward the quotas
// from that moment until it is released.
//
//   - reserved: no writer yet, so nothing can be in the store.
//   - writing: the ledger admitted the one writer of this key (a guarded
//     reserved → writing transition, before any request), whose PUT may land
//     at any time from then on, even after its lease ran out: storage does
//     not know about leases. B2 does not document a create-only PUT and
//     nothing relies on one, so this transition is what keeps a key from
//     being written twice.
//   - written: in the store, with its size and hash; counts for good, a
//     generation that lost included, since nothing deletes from the store.
//   - committed: the artifact a fenced completion made the record's.
//   - released: counts nothing. A reservation is released only when no PUT
//     can still be coming: a reserved one once its writer can no longer be
//     admitted, a writing one only after the write window has passed as well,
//     and then only on reconciliation finding no object. If an object turns
//     up under a released row all the same, marking or reconciling it makes
//     the row written again, so a late PUT is charged when it is found.

// ErrWriteMayLand refuses to release a reservation whose PUT may still land:
// its writer is alive, or its write window has not passed.
var ErrWriteMayLand = errors.New("database: an upload object's write may still land")

// ReserveObject reserves a derived object for the held attempt, while the
// uploader stays within q's retained bytes and the store within q's global
// bytes. It takes the uploader's and the global admission locks, in intake's
// order, so it is checked against the same totals as intake.
func ReserveObject(ctx context.Context, db pg.DBI, hold UploadHold, kind models.UploadObjectKind, reserved int64,
	q Quotas) (*models.UploadObject, error) {
	return reserveObject(ctx, db, hold, kind, reserved, q, nil)
}

func reserveObject(ctx context.Context, db pg.DBI, hold UploadHold, kind models.UploadObjectKind, reserved int64,
	q Quotas, at *time.Time) (*models.UploadObject, error) {
	// The original has its own path, and an archive is library content that
	// only RecordApprovalArchive records: here it would be an uploads object
	// the quotas leave out.
	if !kind.Valid() || kind == models.UploadObjectOriginal || kind == models.UploadObjectArchive || reserved < 0 ||
		!q.valid() {
		return nil, ErrInvalidUpload
	}
	if err := hold.valid(); err != nil {
		return nil, err
	}
	obj := &models.UploadObject{}
	err := db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		target, err := lockedForReservation(ctx, tx, hold, at)
		if err != nil {
			return err
		}
		var a admission
		if _, err := tx.QueryOneContext(ctx, &a, `SELECT (`+userBytes+`) AS user_bytes, (`+globalBytes+`) AS global_bytes`,
			target.uploader); err != nil {
			return fmt.Errorf("reading stored upload bytes: %w", err)
		}
		switch {
		case a.UserBytes+reserved > q.RetainedBytesPerUser:
			return ErrQuotaBytes
		case a.GlobalBytes+reserved > q.GlobalStoredBytes:
			return ErrIntakeClosed
		}
		return insertObject(ctx, tx, obj, hold.ID, target.id, kind, reserved, &hold.Attempt)
	})
	if err != nil {
		return nil, err
	}
	return obj, nil
}

type reservationTarget struct {
	id       uuid.UUID
	uploader int64
}

// lockedForReservation takes the uploader's and the global admission locks,
// then fences the held attempt's record (FOR SHARE).
func lockedForReservation(ctx context.Context, tx *pg.Tx, hold UploadHold, at *time.Time) (reservationTarget, error) {
	var t reservationTarget
	// The uploader of a record never changes, so it is read before the locks.
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&t.uploader), `SELECT uploader_id FROM book_upload WHERE id = ?`,
		hold.ID); err != nil {
		if errors.Is(err, pg.ErrNoRows) {
			return t, ErrLeaseLost
		}
		return t, fmt.Errorf("reading an upload's uploader: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?0, ?1::int4), pg_advisory_xact_lock(?0, 0)`,
		uploadQuotaLockClass, t.uploader); err != nil {
		return t, fmt.Errorf("taking the upload admission locks: %w", err)
	}
	now, err := operationInstant(ctx, tx, at)
	if err != nil {
		return t, err
	}
	_, err = tx.QueryOneContext(ctx, pg.Scan(&t.id), `SELECT u.public_id FROM book_upload u
		WHERE u.status IN ('processing', 'sending') AND `+uploadFence("?0", "?1", "?2", "?3")+`
		FOR SHARE OF u`, hold.ID, hold.Owner, hold.Attempt, now)
	if errors.Is(err, pg.ErrNoRows) {
		return t, ErrLeaseLost
	}
	if err != nil {
		return t, fmt.Errorf("fencing an upload reservation: %w", err)
	}
	return t, nil
}

// BeginObjectWrite admits the held attempt as the one writer of a derived
// object it reserved: reserved → writing. Call it before the PUT; a second
// writer of the same key is refused here, before any request.
func BeginObjectWrite(ctx context.Context, db pg.DBI, hold UploadHold, objectID int64) error {
	return beginObjectWrite(ctx, db, hold, objectID, nil)
}

func beginObjectWrite(ctx context.Context, db pg.DBI, hold UploadHold, objectID int64, at *time.Time) error {
	if err := hold.valid(); err != nil {
		return err
	}
	return db.RunInTransaction(ctx, func(tx *pg.Tx) error {
		now, err := operationInstant(ctx, tx, at)
		if err != nil {
			return err
		}
		var ids []int64
		if _, err := tx.QueryContext(ctx, &ids, `SELECT u.id FROM book_upload u
			WHERE u.status IN ('processing', 'sending') AND `+uploadFence("?0", "?1", "?2", "?3")+`
			FOR SHARE OF u`, hold.ID, hold.Owner, hold.Attempt, now); err != nil {
			return fmt.Errorf("fencing an upload write: %w", err)
		}
		if len(ids) == 0 {
			return ErrLeaseLost
		}
		return moveObject(ctx, tx, `UPDATE book_upload_object
			SET state = 'writing', write_started_at = ?3, updated_at = ?3
			WHERE id = ?0 AND upload_id = ?1 AND attempt_no = ?2 AND state = 'reserved'`,
			objectID, hold.ID, hold.Attempt, now)
	})
}

// BeginOriginalWrite admits intake as the one writer of a record's original:
// reserved → writing, while the record is receiving.
func BeginOriginalWrite(ctx context.Context, db pg.DBI, uploadID, objectID int64) error {
	return moveObject(ctx, db, `UPDATE book_upload_object o
		SET state = 'writing', write_started_at = clock_timestamp(), updated_at = clock_timestamp()
		FROM book_upload u
		WHERE o.id = ?1 AND o.upload_id = ?0 AND o.kind = 'original' AND o.state = 'reserved'
			AND u.id = o.upload_id AND u.status = 'receiving'`, uploadID, objectID)
}

// MarkObjectWritten is the admitted writer reporting its PUT stored the
// object, with its size and hash. A row released meanwhile turns written
// again: its bytes are in the store, so they count. Reporting the same
// bytes again succeeds; other bytes are ErrUploadConflict.
func MarkObjectWritten(ctx context.Context, db pg.DBI, objectID, size int64, sha []byte) error {
	return objectWritten(ctx, db, objectID, size, sha, `state IN ('writing', 'released')`)
}

// ResolveObjectWritten is reconciliation finding an object in the store:
// whatever its row's state short of written, it becomes written and counts
// for good.
func ResolveObjectWritten(ctx context.Context, db pg.DBI, objectID, size int64, sha []byte) error {
	return objectWritten(ctx, db, objectID, size, sha, `state IN ('reserved', 'writing', 'released')`)
}

func objectWritten(ctx context.Context, db pg.DBI, objectID, size int64, sha []byte, from string) error {
	if size < 0 || len(sha) != sha256Len {
		return ErrInvalidUpload
	}
	err := moveObject(ctx, db, `UPDATE book_upload_object
		SET state = 'written', size = ?1, sha256 = ?2, write_started_at = coalesce(write_started_at, clock_timestamp()),
			updated_at = clock_timestamp()
		WHERE id = ?0 AND `+from, objectID, size, sha)
	if !errors.Is(err, ErrUploadConflict) {
		return err
	}
	var same bool
	if _, qErr := db.QueryOneContext(ctx, pg.Scan(&same), `SELECT EXISTS (SELECT 1 FROM book_upload_object
		WHERE id = ?0 AND state IN ('written', 'committed') AND size = ?1 AND sha256 = ?2)`,
		objectID, size, sha); qErr != nil {
		return fmt.Errorf("checking an upload object: %w", qErr)
	}
	if same {
		return nil
	}
	return ErrUploadConflict
}

// uploadWriterLive is true while o's writer may still be admitted or still
// be writing: for the original, while its record is receiving; for a derived
// object, while the attempt that reserved it holds the record's lease. The
// clock is c.
const uploadWriterLive = `CASE WHEN o.kind = 'original' THEN u.status = 'receiving'
	ELSE u.status IN ('processing', 'sending') AND u.lease_expires_at >= c.at AND u.lease_attempt = o.attempt_no END`

// ReleaseObject is reconciliation finding no object for a reservation whose
// PUT can no longer land: a reserved row whose writer can no longer be
// admitted, or a writing row whose writer is gone and whose write began more
// than writeWindow ago. Anything else is ErrWriteMayLand and keeps counting.
// writeWindow must exceed the longest PUT a writer makes.
func ReleaseObject(ctx context.Context, db pg.DBI, objectID int64, writeWindow time.Duration) error {
	return releaseObject(ctx, db, objectID, writeWindow, nil)
}

func releaseObject(ctx context.Context, db pg.DBI, objectID int64, writeWindow time.Duration, at *time.Time) error {
	if writeWindow <= 0 {
		return ErrInvalidUpload
	}
	err := moveObject(ctx, db, `WITH `+clockCTE(releaseClockParam)+`
		UPDATE book_upload_object o SET state = 'released', updated_at = c.at
		FROM book_upload u, clock c
		WHERE o.id = ?0 AND u.id = o.upload_id AND NOT (`+uploadWriterLive+`)
			AND (o.state = 'reserved'
				OR (o.state = 'writing' AND o.write_started_at + ?1 * interval '1 microsecond' < c.at))`,
		objectID, micros(writeWindow), at)
	if !errors.Is(err, ErrUploadConflict) {
		return err
	}
	var open bool
	if _, qErr := db.QueryOneContext(ctx, pg.Scan(&open), `SELECT EXISTS (SELECT 1 FROM book_upload_object
		WHERE id = ? AND state IN ('reserved', 'writing'))`, objectID); qErr != nil {
		return fmt.Errorf("checking an upload object: %w", qErr)
	}
	if open {
		return ErrWriteMayLand
	}
	return ErrUploadConflict
}

// releaseClockParam is where ReleaseObject takes its clock parameter.
const releaseClockParam = 2

func moveObject(ctx context.Context, db pg.DBI, query string, params ...interface{}) error {
	res, err := db.ExecContext(ctx, query, params...)
	if err != nil {
		return fmt.Errorf("moving an upload object: %w", err)
	}
	if res.RowsAffected() == 0 {
		return ErrUploadConflict
	}
	return nil
}

// ObjectReconciliation is what ReconcileObject did.
type ObjectReconciliation string

const (
	// ObjectFoundWritten: the object is in the store; its row is written (or
	// already was).
	ObjectFoundWritten ObjectReconciliation = "written"
	// ObjectReleased: no object, and no PUT can still land; it stopped
	// counting.
	ObjectReleased ObjectReconciliation = "released"
	// ObjectKept: no object yet, but its PUT may still land; it keeps
	// counting.
	ObjectKept ObjectReconciliation = "kept"
	// ObjectAbsent: a released row whose object is still not in the store.
	ObjectAbsent ObjectReconciliation = "absent"
)

// ReconcileObject checks one ledger row against the store. An object that
// is there is resolved written, whatever the row said, so a late PUT is
// charged; one that is not is released only when ReleaseObject allows it.
func ReconcileObject(ctx context.Context, db pg.DBI, store *uploadstore.Store, objectID int64,
	writeWindow time.Duration) (ObjectReconciliation, error) {
	obj := &models.UploadObject{}
	if _, err := db.QueryOneContext(ctx, obj, `SELECT * FROM book_upload_object WHERE id = ?`, objectID); err != nil {
		return "", fmt.Errorf("reading an upload object: %w", err)
	}
	if obj.Kind == models.UploadObjectArchive {
		return "", fmt.Errorf("%w: object %d", errArchiveNotReconciled, objectID)
	}
	if obj.State == models.UploadObjectWritten || obj.State == models.UploadObjectCommitted {
		return ObjectFoundWritten, nil
	}
	size, sha, err := store.Digest(ctx, store.Key(obj.ObjectKey))
	switch {
	case err == nil:
		if resolveErr := ResolveObjectWritten(ctx, db, objectID, size, sha); resolveErr != nil {
			return "", resolveErr
		}
		return ObjectFoundWritten, nil
	case !errors.Is(err, objectstore.ErrNotFound):
		return "", err
	case obj.State == models.UploadObjectReleased:
		return ObjectAbsent, nil
	}
	err = ReleaseObject(ctx, db, objectID, writeWindow)
	switch {
	case err == nil:
		return ObjectReleased, nil
	case errors.Is(err, ErrWriteMayLand):
		return ObjectKept, nil
	}
	return "", err
}

// StaleReservations lists reserved and writing rows older than olderThan:
// reconciliation checks each against the store. Archive rows are not listed:
// the archive is in the library, and its approval settles its row.
func StaleReservations(ctx context.Context, db pg.DBI, olderThan time.Duration) ([]models.UploadObject, error) {
	var out []models.UploadObject
	if _, err := db.QueryContext(ctx, &out, `SELECT * FROM book_upload_object
		WHERE state IN ('reserved', 'writing') AND kind <> 'archive' AND created_at < clock_timestamp() - ? * interval '1 microsecond'
		ORDER BY id`, micros(olderThan)); err != nil {
		return nil, fmt.Errorf("listing stale upload reservations: %w", err)
	}
	return out, nil
}

// ReleasedObjectsByKey lists the released ledger rows among the object names
// keys: the daily pass reconciles them, so a PUT that landed after its row was
// released is charged again.
func ReleasedObjectsByKey(ctx context.Context, db pg.DBI, keys []string) ([]int64, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var ids []int64
	if _, err := db.QueryContext(ctx, &ids, `SELECT id FROM book_upload_object
		WHERE state = 'released' AND object_key = ANY (?) ORDER BY id`, pg.Array(keys)); err != nil {
		return nil, fmt.Errorf("finding released upload objects: %w", err)
	}
	return ids, nil
}
