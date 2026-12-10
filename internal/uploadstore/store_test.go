package uploadstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/objectstore"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/models"

	"github.com/google/uuid"
)

const timeout = 2 * time.Second

func digest(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

func newStore(t *testing.T) (*Store, *s3test.Server) {
	t.Helper()
	server := s3test.New(t)
	return New(server.WriterClient(timeout, Prefix), Prefix), server
}

// admitted is a ledger admission that lets the writer through; the real one,
// one writer per key, is tested with the ledger in package database.
func admitted(context.Context) error { return nil }

func TestStoreWriteAndRead(t *testing.T) {
	store, server := newStore(t)
	ctx := context.Background()
	key := "uploads/k/1/original"
	body := "книга"
	if err := store.Write(ctx, key, admitted, strings.NewReader(body), int64(len(body)), digest(body),
		"application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if data, _, ok := server.Object(key); !ok || string(data) != "книга" {
		t.Fatalf("stored %q", data)
	}
	got, err := store.Read(ctx, key, 1024)
	if err != nil || string(got) != "книга" {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if _, err := store.Read(ctx, key, 3); !errors.Is(err, ErrObjectTooLarge) {
		t.Fatalf("Read past its bound: %v", err)
	}
	var out bytes.Buffer
	if err := store.Stream(ctx, key, &out, 2, 4); err != nil || out.String() != "книга"[2:6] {
		t.Fatalf("Stream = %q, %v", out.String(), err)
	}
	if _, err := store.Read(ctx, "uploads/missing", 10); !errors.Is(err, objectstore.ErrNotFound) {
		t.Fatalf("Read of a missing object: %v", err)
	}
}

// A PUT whose answer is lost or a 500 may still have stored the object. The
// store reads it back: the same bytes are a success, other bytes are a
// mismatch, and nothing at all is the original failure.
func TestStoreWriteReconcilesAmbiguous(t *testing.T) {
	ctx := context.Background()
	body := "отправленный файл"

	t.Run("stored then 500", func(t *testing.T) {
		store, server := newStore(t)
		server.SetStoreThenFail(true)
		err := store.Write(ctx, "uploads/a/1/sent_fb2", admitted, strings.NewReader(body), int64(len(body)), digest(body), "application/xml")
		if err != nil {
			t.Fatalf("a stored write answered 500: %v", err)
		}
	})
	t.Run("other bytes", func(t *testing.T) {
		store, server := newStore(t)
		server.SetStoreOtherBytes(true)
		err := store.Write(ctx, "uploads/a/1/sent_fb2", admitted, strings.NewReader(body), int64(len(body)), digest(body), "application/xml")
		if !errors.Is(err, ErrObjectMismatch) {
			t.Fatalf("other bytes under the key: %v", err)
		}
	})
	t.Run("nothing stored", func(t *testing.T) {
		store, server := newStore(t)
		server.SetFailWrites(true)
		err := store.Write(ctx, "uploads/a/1/sent_fb2", admitted, strings.NewReader(body), int64(len(body)), digest(body), "application/xml")
		if err == nil || errors.Is(err, ErrObjectMismatch) || !errors.Is(err, objectstore.ErrUnavailable) {
			t.Fatalf("a failed write: %v", err)
		}
	})
	t.Run("a refusal is not reconciled", func(t *testing.T) {
		store, server := newStore(t)
		err := store.Write(ctx, "archives/upload-a.zip", admitted, strings.NewReader(body), int64(len(body)), digest(body), "application/zip")
		if !errors.Is(err, objectstore.ErrWriteRefused) || server.Requests() != 0 {
			t.Fatalf("a write outside the prefix: %v, %d requests", err, server.Requests())
		}
	})
}

// No request leaves without the ledger's admission: a key's one writer is
// decided there, before the PUT.
func TestStoreWriteNeedsTheLedgersAdmission(t *testing.T) {
	store, server := newStore(t)
	ctx := context.Background()
	key := ObjectKey(Prefix, uuid.New(), 1, models.UploadObjectSentFB2)
	body := "sent"
	refused := errors.New("another writer holds this key")
	for name, admit := range map[string]Admit{
		"no admission":      nil,
		"admission refused": func(context.Context) error { return refused },
	} {
		err := store.Write(ctx, key, admit, strings.NewReader(body), int64(len(body)), digest(body), "application/xml")
		if !errors.Is(err, ErrNotAdmitted) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := server.Requests() + len(server.Writes()); n != 0 {
		t.Fatalf("%d requests without an admission", n)
	}
}

// A PUT the store answered 200 is read back: bytes other than the ones sent
// are ErrObjectMismatch, never taken for the artifact.
func TestStoreWriteReadsBackASuccessfulPut(t *testing.T) {
	store, server := newStore(t)
	ctx := context.Background()
	body := "отправленный файл"
	server.SetCorruptWrites(true)
	err := store.Write(ctx, "uploads/a/1/sent_fb2", admitted, strings.NewReader(body), int64(len(body)), digest(body), "application/xml")
	if !errors.Is(err, ErrObjectMismatch) {
		t.Fatalf("a successful PUT that stored other bytes: %v", err)
	}
}

func TestStoreDigest(t *testing.T) {
	store, server := newStore(t)
	ctx := context.Background()
	server.Put("uploads/d/1/original", []byte("книга"))
	size, sha, err := store.Digest(ctx, "uploads/d/1/original")
	if err != nil || size != int64(len("книга")) || !bytes.Equal(sha, digest("книга")) {
		t.Fatalf("Digest = %d, %x, %v", size, sha, err)
	}
	if _, _, err := store.Digest(ctx, "uploads/d/1/missing"); !errors.Is(err, objectstore.ErrNotFound) {
		t.Fatalf("Digest of a missing object: %v", err)
	}
	if got := store.Key("x/1/original"); got != "uploads/x/1/original" {
		t.Fatalf("Key = %q", got)
	}
}

// Names lists the objects under the uploads prefix by their ledger names,
// and nothing outside it.
func TestStoreNames(t *testing.T) {
	store, server := newStore(t)
	server.Put(Prefix+"a/1/original", []byte("a"))
	server.Put(Prefix+"b/2/converted_fb2", []byte("b"))
	server.Put("library/archive.zip", []byte("c"))
	names, err := store.Names(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "a/1/original,b/2/converted_fb2" {
		t.Fatalf("names %v", names)
	}
}
