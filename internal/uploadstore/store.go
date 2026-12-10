package uploadstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopds-api/internal/objectstore"
)

var (
	// ErrObjectMismatch is an object whose bytes are not the ones written:
	// the key holds something else, and it is never taken for the artifact.
	ErrObjectMismatch = errors.New("uploadstore: stored object differs from the bytes written")
	// ErrObjectTooLarge is an object past the bound its reader gave.
	ErrObjectTooLarge = errors.New("uploadstore: object larger than allowed")
	// ErrNotAdmitted is a write without the ledger's admission.
	ErrNotAdmitted = errors.New("uploadstore: write not admitted by the ledger")
)

// Store writes and reads upload objects through the uploads key.
//
// Backblaze B2 does not document a conditional (If-None-Match) PutObject, so
// nothing here relies on storage refusing a second write to a key. Write
// therefore takes an Admit, the ledger's guarded move of the key's
// reservation to writing, which lets one writer through per key and refuses
// every other before any request; after the PUT it reads the object back and
// checks its hash.
type Store struct {
	client *objectstore.Client
	prefix string
}

// Admit is the ledger's admission of one writer for one key: nil when this
// caller is that writer, an error for any other.
type Admit func(ctx context.Context) error

// New wraps a client whose write prefix is prefix, the uploads prefix.
func New(client *objectstore.Client, prefix string) *Store {
	return &Store{client: client, prefix: prefix}
}

// Key is the store key of a ledger name (an object_key below the prefix).
func (s *Store) Key(name string) string { return s.prefix + name }

// Write stores size bytes of body under key, hashing to sha, once admit has
// let this caller through; without the admission no request is made. The
// object is then read back: other bytes are ErrObjectMismatch. A PUT whose
// outcome is unclear (no answer, a 5xx) may still have stored the object, so
// it is read back the same way, and no object leaves the original error. A
// refusal (outside the prefix, a 4xx) is final and not read back.
func (s *Store) Write(ctx context.Context, key string, admit Admit, body io.ReadSeeker, size int64, sha []byte,
	contentType string) error {
	if len(sha) != sha256.Size {
		return fmt.Errorf("uploadstore: write %s without its SHA-256", key)
	}
	if admit == nil {
		return fmt.Errorf("%w: %s", ErrNotAdmitted, key)
	}
	if err := admit(ctx); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNotAdmitted, key, err)
	}
	return s.putChecked(ctx, key, body, size, sha, contentType)
}

// putChecked is Write after its admission: one PUT, then the read-back.
func (s *Store) putChecked(ctx context.Context, key string, body io.ReadSeeker, size int64, sha []byte,
	contentType string) error {
	err := s.client.PutReader(ctx, key, body, size, hex.EncodeToString(sha), contentType)
	if err != nil && !errors.Is(err, objectstore.ErrUnavailable) {
		return err
	}
	stored, readErr := s.matches(ctx, key, size, sha)
	switch {
	case readErr != nil && err != nil:
		return err
	case readErr != nil:
		return fmt.Errorf("uploadstore: read back %s: %w", key, readErr)
	case !stored:
		return fmt.Errorf("%w: %s", ErrObjectMismatch, key)
	}
	return nil
}

// Digest reads an object whole and returns its size and SHA-256, streaming:
// nothing of it is held. A missing object is objectstore.ErrNotFound.
func (s *Store) Digest(ctx context.Context, key string) (size int64, sum []byte, err error) {
	info, err := s.client.Head(ctx, key)
	if err != nil {
		return 0, nil, err
	}
	h := sha256.New()
	if info.Size > 0 {
		if streamErr := s.Stream(ctx, key, h, 0, info.Size); streamErr != nil {
			return 0, nil, streamErr
		}
	}
	return info.Size, h.Sum(nil), nil
}

// matches reads key back, bounded by size, and compares its hash. An absent
// or unreadable object is an error; a present one of another size or hash is
// false.
func (s *Store) matches(ctx context.Context, key string, size int64, sha []byte) (bool, error) {
	info, err := s.client.Head(ctx, key)
	if err != nil {
		return false, err
	}
	if info.Size != size {
		return false, nil
	}
	h := sha256.New()
	if err := s.Stream(ctx, key, h, 0, size); err != nil {
		return false, err
	}
	return bytes.Equal(h.Sum(nil), sha), nil
}

// Read returns a whole object of at most max bytes.
func (s *Store) Read(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	info, err := s.client.Head(ctx, key)
	if err != nil {
		return nil, err
	}
	if info.Size > maxBytes {
		return nil, fmt.Errorf("%w: %s holds %d bytes, at most %d", ErrObjectTooLarge, key, info.Size, maxBytes)
	}
	var buf bytes.Buffer
	if info.Size > 0 {
		if err := s.Stream(ctx, key, &buf, 0, info.Size); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// Stream copies length bytes of an object from off into w.
func (s *Store) Stream(ctx context.Context, key string, w io.Writer, off, length int64) error {
	body, err := s.client.Get(ctx, key, off, length, "")
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	if _, err := io.Copy(w, body); err != nil {
		return fmt.Errorf("uploadstore: read %s: %w", key, err)
	}
	return nil
}

// Names lists every object under the uploads prefix by its ledger name (the
// key without the prefix), for reconciliation. It reads only.
func (s *Store) Names(ctx context.Context) ([]string, error) {
	infos, err := s.client.List(ctx, s.prefix)
	if err != nil {
		return nil, fmt.Errorf("uploadstore: list %s: %w", s.prefix, err)
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		if name, ok := strings.CutPrefix(info.Key, s.prefix); ok && name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}
