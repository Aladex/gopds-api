package uploadstore

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/objectstore"
	"gopds-api/internal/objectstore/s3test"

	"github.com/google/uuid"
)

// archivesPrefix is the library's archives prefix in these tests.
const archivesPrefix = "archives/"

var packedID = uuid.MustParse("0193b7e0-0000-7000-8000-000000000004")

func sha(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// The archive of one book is the same bytes whenever and wherever it is
// packed: a resumed approval on another pod, a newer build, compares them with
// the archive_sha256 recorded before the first PUT. The golden hash pins the
// bytes themselves; if a Go release changes how archive/zip writes a stored
// entry, this fails before an approval could.
func TestPackArchiveDeterministic(t *testing.T) {
	fb2 := []byte("<FictionBook>канон</FictionBook>")
	first, err := PackArchive(packedID, fb2)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // past the second a zip timestamp can tell apart
	second, err := PackArchive(packedID, fb2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("two packs of the same book differ")
	}
	const golden = "8ef6950483fd11b74ace1e67f681a909c85261b1743b659e70135cb9b2414980"
	if got := hex.EncodeToString(sha(first)); got != golden {
		t.Fatalf("archive sha256 = %s, want %s", got, golden)
	}
}

// One stored entry, named by the server, nothing else in the file.
func TestPackArchiveSingleSafeEntry(t *testing.T) {
	fb2 := []byte("<FictionBook>канон</FictionBook>")
	packed, err := PackArchive(packedID, fb2)
	if err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(packed), int64(len(packed)))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.File) != 1 || r.Comment != "" {
		t.Fatalf("%d entries, comment %q; want one entry and no comment", len(r.File), r.Comment)
	}
	f := r.File[0]
	name := f.Name
	if name != packedID.String()+".fb2" || name != ArchiveEntry(packedID) || strings.ContainsAny(name, `/\`) ||
		strings.Contains(name, "..") {
		t.Fatalf("entry name %q", name)
	}
	if f.Method != zip.Store || len(f.Extra) != 0 || f.Comment != "" || !f.Modified.Equal(archiveModified) {
		t.Fatalf("entry method %d, extra %x, comment %q, modified %v", f.Method, f.Extra, f.Comment, f.Modified)
	}
	body, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if _, err := got.ReadFrom(body); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), fb2) {
		t.Fatalf("entry holds %q", got.Bytes())
	}
	if _, err := PackArchive(packedID, nil); err == nil {
		t.Fatal("an empty book was packed")
	}
}

func newPublisher(t *testing.T) (*ArchivePublisher, *objectstore.Client, *s3test.Server) {
	t.Helper()
	server := s3test.New(t)
	client := server.WriterClient(timeout, ArchiveWritePrefix(archivesPrefix))
	return NewArchivePublisher(client, archivesPrefix), client, server
}

// The library key the site hands the publisher writes one shape of name and
// nothing else: not another archive, not an upload object.
func TestPublisherWritesOnlyItsName(t *testing.T) {
	pub, client, server := newPublisher(t)
	ctx := context.Background()
	packed, err := PackArchive(packedID, []byte("<FictionBook/>"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(ctx, packedID, packed, sha(packed)); err != nil {
		t.Fatal(err)
	}
	key := archivesPrefix + ArchiveName(packedID)
	if data, _, ok := server.Object(key); !ok || !bytes.Equal(data, packed) {
		t.Fatalf("published %d bytes at %s", len(data), key)
	}
	for _, other := range []string{"archives/vvvoyna.zip", "uploads/x", "archives/upload-", "archives/upload-x/../y.zip"} {
		if err := client.Put(ctx, other, []byte("x"), "application/zip"); !errors.Is(err, objectstore.ErrWriteRefused) {
			t.Errorf("the archive key wrote %s: %v", other, err)
		}
	}
	if writes := server.Writes(); len(writes) != 1 || writes[0] != key {
		t.Fatalf("writes %v", writes)
	}
}

// Bytes that are not the recorded archive never leave, a read-back of other
// bytes is not taken for published, and an ambiguous PUT that stored the
// archive is.
func TestPublisherRefusesWrongHash(t *testing.T) {
	pub, _, server := newPublisher(t)
	ctx := context.Background()
	pack := func(id uuid.UUID) []byte {
		packed, err := PackArchive(id, []byte("<FictionBook/>"))
		if err != nil {
			t.Fatal(err)
		}
		return packed
	}
	packed := pack(packedID)
	if err := pub.Publish(ctx, packedID, packed, sha([]byte("other"))); !errors.Is(err, ErrArchiveHash) {
		t.Fatalf("bytes with another hash: %v", err)
	}
	if writes := server.Writes(); len(writes) != 0 {
		t.Fatalf("a refused publish wrote %v", writes)
	}
	server.SetStoreOtherBytes(true)
	if err := pub.Publish(ctx, packedID, packed, sha(packed)); !errors.Is(err, ErrObjectMismatch) {
		t.Fatalf("a mismatched read-back: %v", err)
	}
	server.SetStoreOtherBytes(false)
	server.SetStoreThenFail(true)
	ambiguous := uuid.MustParse("0193b7e0-0000-7000-8000-000000000005")
	if err := pub.Publish(ctx, ambiguous, pack(ambiguous), sha(pack(ambiguous))); err != nil {
		t.Fatalf("an ambiguous PUT that stored the archive: %v", err)
	}
}

// Publishing is create-once: an absent archive is written, the same bytes
// already there are a verified no-op, and other bytes under the name are
// kept and refused. (Phase 4 review, B1.)
func TestPublisherNeverReplacesAnArchive(t *testing.T) {
	pub, _, server := newPublisher(t)
	ctx := context.Background()
	first, err := PackArchive(packedID, []byte("<FictionBook>first</FictionBook>"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := PackArchive(packedID, []byte("<FictionBook>second</FictionBook>"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(ctx, packedID, first, sha(first)); err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(ctx, packedID, first, sha(first)); err != nil {
		t.Fatalf("publishing the same archive again: %v", err)
	}
	if err := pub.Publish(ctx, packedID, second, sha(second)); !errors.Is(err, ErrArchiveConflict) {
		t.Fatalf("publishing other bytes over an archive: %v", err)
	}
	stored, _, _ := server.Object(pub.Key(packedID))
	if !bytes.Equal(stored, first) {
		t.Fatal("the archive was replaced")
	}
	if writes := server.Writes(); len(writes) != 1 {
		t.Fatalf("%d PUTs, want the first alone", len(writes))
	}
	// A same-sized archive with other bytes is a conflict too.
	server.Put(pub.Key(packedID), append([]byte{first[0] ^ 1}, first[1:]...))
	if err := pub.Publish(ctx, packedID, first, sha(first)); !errors.Is(err, ErrArchiveConflict) {
		t.Fatalf("publishing over a same-sized other archive: %v", err)
	}
}
