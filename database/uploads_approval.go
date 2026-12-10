package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"gopds-api/internal/uploadstore"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// publishUnlockTimeout bounds giving the catalog writer lock back.
const publishUnlockTimeout = 10 * time.Second

// RecordApprovalArchive records an approving upload's archive before any PUT:
// its SHA-256 on the record, and a ledger row for it (kind archive) whose one
// writer is admitted, so the row is writing from here on. A resumed approval
// records the same archive again and gets the same row; other bytes than those
// recorded are ErrUploadConflict, as is a record no longer approving. In a
// transaction it is part of that one.
func RecordApprovalArchive(ctx context.Context, db pg.DBI, id int64, sha []byte, size int64) (int64, error) {
	if len(sha) != sha256Len || size <= 0 {
		return 0, ErrInvalidUpload
	}
	var objectID int64
	err := inTx(ctx, db, func(tx pg.DBI) error {
		var publicIDs []string
		if _, err := tx.QueryContext(ctx, &publicIDs, `UPDATE book_upload
			SET archive_sha256 = ?1, updated_at = clock_timestamp()
			WHERE id = ?0 AND status = 'approving' AND (archive_sha256 IS NULL OR archive_sha256 = ?1)
			RETURNING public_id::text`, id, sha); err != nil {
			return fmt.Errorf("recording an upload archive: %w", err)
		}
		if len(publicIDs) == 0 {
			return ErrUploadConflict
		}
		publicID, err := uuid.Parse(publicIDs[0])
		if err != nil {
			return fmt.Errorf("recording an upload archive: %w", err)
		}
		key := uploadstore.ArchiveName(publicID)
		var ids []int64
		if _, err := tx.QueryContext(ctx, &ids, `INSERT INTO book_upload_object
			(upload_id, kind, object_key, reserved_bytes, state, write_started_at)
			VALUES (?0, 'archive', ?1, ?2, 'writing', clock_timestamp())
			ON CONFLICT ON CONSTRAINT book_upload_object_key_key DO NOTHING
			RETURNING id`, id, key, size); err != nil {
			return fmt.Errorf("recording an upload archive: %w", err)
		}
		if len(ids) == 1 {
			objectID = ids[0]
			return nil
		}
		existing := &models.UploadObject{}
		if _, err := tx.QueryOneContext(ctx, existing, `SELECT * FROM book_upload_object WHERE object_key = ?
			FOR UPDATE`, key); err != nil {
			return fmt.Errorf("reading an upload archive: %w", err)
		}
		if existing.UploadID != id || existing.Kind != models.UploadObjectArchive || existing.ReservedBytes != size ||
			(existing.SHA256 != nil && !bytes.Equal(existing.SHA256, sha)) {
			return ErrUploadConflict
		}
		objectID = existing.ID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return objectID, nil
}

// FindCatalogEntry finds the catalog book of one archive entry with exactly
// these bytes (by MD5): the archive name alone is not the book.
func FindCatalogEntry(ctx context.Context, db pg.DBI, archive, entry, md5 string) (bookID int64, ok bool, err error) {
	return optionalID(ctx, db, `SELECT id FROM opds_catalog_book WHERE path = ? AND filename = ? AND md5 = ?
		ORDER BY id LIMIT 1`, archive, entry, md5)
}

// FindVisibleBookByMD5 finds a book readers see (approved, not hidden as a
// duplicate) with these bytes.
func FindVisibleBookByMD5(ctx context.Context, db pg.DBI, md5 string) (bookID int64, ok bool, err error) {
	return optionalID(ctx, db, `SELECT id FROM opds_catalog_book b WHERE b.md5 = ? AND b.approved
		AND NOT b.duplicate_hidden ORDER BY b.id LIMIT 1`, md5)
}

func optionalID(ctx context.Context, db pg.DBI, query string, params ...interface{}) (id int64, ok bool, err error) {
	var ids []int64
	if _, err := db.QueryContext(ctx, &ids, query, params...); err != nil {
		return 0, false, fmt.Errorf("finding a catalog book: %w", err)
	}
	if len(ids) == 0 {
		return 0, false, nil
	}
	return ids[0], true, nil
}

// ResetArchiveScanned clears an archive's scanned mark, so the next approval
// of its upload scans it again. An archive never scanned is left alone.
func ResetArchiveScanned(ctx context.Context, db pg.DBI, archive string) error {
	if _, err := db.ExecContext(ctx, `UPDATE opds_catalog_catalog
		SET is_scanned = false, scanned_at = NULL, books_count = 0, errors_count = 0
		WHERE cat_name = ?`, archive); err != nil {
		return fmt.Errorf("resetting an archive's scan: %w", err)
	}
	return nil
}

// MissingGenres lists, sorted and once each, the genres not in the catalog.
func MissingGenres(ctx context.Context, db pg.DBI, genres []string) ([]string, error) {
	if len(genres) == 0 {
		return nil, nil
	}
	var missing []string
	if _, err := db.QueryContext(ctx, &missing, `SELECT DISTINCT g FROM unnest(?::text[]) AS g
		WHERE NOT EXISTS (SELECT 1 FROM opds_catalog_genre WHERE genre = g) ORDER BY g`, pg.Array(genres)); err != nil {
		return nil, fmt.Errorf("checking genres: %w", err)
	}
	return missing, nil
}

// errArchiveNotReconciled refuses an archive row to uploads reconciliation:
// the archive is in the library, which the uploads store does not see.
var errArchiveNotReconciled = errors.New("database: an upload archive is reconciled by its approval, not the uploads store")
