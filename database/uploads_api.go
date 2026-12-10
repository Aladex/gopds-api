package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Reads and transitions the uploader and moderation routes need (plan Tasks
// 7.1–7.3) beside the state machine of uploads.go.

// UploadArtifact is the record's committed object of kind in the artifact
// set named by generation: the generation of the set's FB2 (converted_gen or
// sent_gen). Every object has a generation of its own; the EPUB and the MOBI
// belong to the FB2's set by being written by the same attempt. Anything
// else, a dead attempt's written object included, is ErrUploadNotFound.
func UploadArtifact(ctx context.Context, db pg.DBI, uploadID int64, kind models.UploadObjectKind,
	generation int64) (*models.UploadObject, error) {
	fb2 := models.UploadObjectConvertedFB2
	if strings.HasPrefix(string(kind), "sent_") {
		fb2 = models.UploadObjectSentFB2
	}
	obj := &models.UploadObject{}
	_, err := db.QueryOneContext(ctx, obj, `SELECT o.* FROM book_upload_object o
		JOIN book_upload_object f ON f.upload_id = o.upload_id AND f.attempt_no = o.attempt_no
		WHERE o.upload_id = ?0 AND o.kind = ?1 AND o.state = 'committed' AND o.size IS NOT NULL
			AND f.kind = ?2 AND f.generation = ?3 AND f.state = 'committed'`,
		uploadID, kind, fb2, generation)
	if errors.Is(err, pg.ErrNoRows) {
		return nil, ErrUploadNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading an upload artifact: %w", err)
	}
	return obj, nil
}

// UploadOriginal is the record's committed original.
func UploadOriginal(ctx context.Context, db pg.DBI, uploadID int64) (*models.UploadObject, error) {
	obj := &models.UploadObject{}
	_, err := db.QueryOneContext(ctx, obj, `SELECT * FROM book_upload_object
		WHERE upload_id = ? AND kind = 'original' AND state = 'committed' AND size IS NOT NULL
		ORDER BY generation DESC LIMIT 1`, uploadID)
	if errors.Is(err, pg.ErrNoRows) {
		return nil, ErrUploadNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading an upload original: %w", err)
	}
	return obj, nil
}

// UploadGenreSet is the catalog's genre codes, as edited metadata is checked
// against them.
func UploadGenreSet(ctx context.Context, db pg.DBI) (map[string]bool, error) {
	var genres []string
	if _, err := db.QueryContext(ctx, &genres, `SELECT genre FROM opds_catalog_genre`); err != nil {
		return nil, fmt.Errorf("reading the catalog genres: %w", err)
	}
	out := make(map[string]bool, len(genres))
	for _, g := range genres {
		out[g] = true
	}
	return out, nil
}

// RetryApproval hands an upload whose publishing failed back to approval,
// signed by the moderator who retries it. Only approval_failed moves.
func RetryApproval(ctx context.Context, db pg.DBI, id, moderatorID int64) error {
	return decideRow(ctx, db, `UPDATE book_upload
		SET status = 'approving', decided_by = ?1, decided_by_name = (`+moderatorLogin+`),
			decided_at = clock_timestamp(), decided_sha256 = sent_sha256,
			decision_reason = NULL, error_class = NULL, updated_at = clock_timestamp()
		WHERE id = ?0 AND status = 'approval_failed'`, id, moderatorID)
}
