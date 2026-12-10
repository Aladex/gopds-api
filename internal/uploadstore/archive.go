package uploadstore

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/crc32"
	"time"

	"gopds-api/internal/objectstore"

	"github.com/google/uuid"
)

// ErrArchiveHash refuses to publish bytes whose SHA-256 is not the one the
// approval recorded for them.
var ErrArchiveHash = errors.New("uploadstore: archive bytes do not match their recorded hash")

// ErrArchiveConflict is an archive name that already holds other bytes. They
// are kept: an approval never replaces a library object.
var ErrArchiveConflict = errors.New("uploadstore: the archive name holds other bytes")

// archiveModified is the one timestamp every published archive carries. A
// constant, so that packing the same book again, on another pod or after a
// restart, yields the very bytes whose hash the approval recorded before its
// first PUT.
var archiveModified = time.Date(archiveYear, time.January, 1, 0, 0, 0, 0, time.UTC)

// The MS-DOS form of archiveModified, the only timestamp a stored entry
// written below carries: date (year-1980)<<9 | month<<5 | day, time 00:00:00.
const (
	archiveYear    = 2020
	dosEpochYear   = 1980
	archiveDOSDate = (archiveYear-dosEpochYear)<<9 | 1<<5 | 1
	archiveDOSTime = 0
	// zipVersion20 is the version a stored entry needs and is made with.
	zipVersion20 = 20
)

// ArchiveWritePrefix is the only prefix the archive publisher's key may
// write: one shape of name under the library's archives prefix.
func ArchiveWritePrefix(archivesPrefix string) string { return archivesPrefix + "upload-" }

// PackArchive packs one canonical FB2 as the catalog archive of an approved
// upload: a single entry ArchiveEntry(publicID), stored (deflate output may
// change between Go releases; stored bytes do not), with the constant
// timestamp, no extra fields and no comments. Every header field is set here
// and the entry is written raw, so the bytes depend on this function alone.
func PackArchive(publicID uuid.UUID, fb2 []byte) ([]byte, error) {
	if len(fb2) == 0 {
		return nil, errors.New("uploadstore: an empty book has no archive")
	}
	size := uint64(len(fb2))
	header := &zip.FileHeader{
		Name:               ArchiveEntry(publicID),
		CreatorVersion:     zipVersion20,
		ReaderVersion:      zipVersion20,
		Method:             zip.Store,
		CRC32:              crc32.ChecksumIEEE(fb2),
		CompressedSize64:   size,
		UncompressedSize64: size,
	}
	// The deprecated fields are the MS-DOS timestamp itself; Modified would
	// add an extended-timestamp extra field.
	//lint:ignore SA1019 the MS-DOS fields are the only timestamp written
	header.ModifiedDate, header.ModifiedTime = archiveDOSDate, archiveDOSTime //nolint:staticcheck // as above
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	entry, err := w.CreateRaw(header)
	if err != nil {
		return nil, fmt.Errorf("uploadstore: archive entry: %w", err)
	}
	if _, err := entry.Write(fb2); err != nil {
		return nil, fmt.Errorf("uploadstore: archive entry: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("uploadstore: archive: %w", err)
	}
	return buf.Bytes(), nil
}

// ArchivePublisher puts approved archives into the library. Its client is the
// library key restricted to ArchiveWritePrefix, and the key of what it writes
// is built here from the upload's public id alone.
type ArchivePublisher struct {
	store *Store
}

// NewArchivePublisher wraps the library client whose write prefix is
// ArchiveWritePrefix(archivesPrefix).
func NewArchivePublisher(c *objectstore.Client, archivesPrefix string) *ArchivePublisher {
	return &ArchivePublisher{store: New(c, archivesPrefix)}
}

// Key is the archive's key in the bucket.
func (p *ArchivePublisher) Key(publicID uuid.UUID) string { return p.store.Key(ArchiveName(publicID)) }

// Publish stores the archive of publicID, once. Bytes whose SHA-256 is not
// sha are refused before any request. Then the name is read: an archive
// with exactly these bytes is already published and nothing is written; one
// with other bytes is ErrArchiveConflict and is kept; no object is written
// and read back.
//
// B2 documents no conditional (If-None-Match) PUT, so the check and the PUT
// are two requests. The create-once rule rests on there being one writer of
// this name at a time: the caller runs Publish as the fenced catalog writer
// (database.CatalogWriter), and this key may write nothing but upload
// archives.
func (p *ArchivePublisher) Publish(ctx context.Context, publicID uuid.UUID, archive, sha []byte) error {
	sum := sha256.Sum256(archive)
	if len(sha) != sha256.Size || !bytes.Equal(sum[:], sha) {
		return fmt.Errorf("%w: %s", ErrArchiveHash, ArchiveName(publicID))
	}
	key := p.Key(publicID)
	size, stored, err := p.store.Digest(ctx, key)
	switch {
	case err == nil && size == int64(len(archive)) && bytes.Equal(stored, sha):
		return nil
	case err == nil:
		return fmt.Errorf("%w: %s", ErrArchiveConflict, key)
	case !errors.Is(err, objectstore.ErrNotFound):
		return err
	}
	return p.store.putChecked(ctx, key, bytes.NewReader(archive), int64(len(archive)), sha, "application/zip")
}

// Stored reports whether the library holds the archive of publicID with
// exactly the bytes whose SHA-256 is sha. No object is false.
func (p *ArchivePublisher) Stored(ctx context.Context, publicID uuid.UUID, sha []byte) (bool, error) {
	_, stored, err := p.store.Digest(ctx, p.Key(publicID))
	if errors.Is(err, objectstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bytes.Equal(stored, sha), nil
}
