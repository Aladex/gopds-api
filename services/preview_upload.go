package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gopds-api/internal/converter"

	"github.com/google/uuid"
)

// The reader for uploads (plan Task 7.2). An upload's preview is built by the
// same pipeline as a catalog book's, from the upload's stored FB2 artifact,
// into a cache namespace of its own (preview-upload:...) keyed by the upload
// and the artifact generation, with its pictures addressed under the uploads
// routes. The caller resolves and authorizes the reader before any method
// here runs: nothing in this file knows who may read what. A build charges
// the bytes it caches to the upload's owner and to all uploads; over either
// budget it is refused with ErrPreviewBusy.

// ErrPreviewBusy is an upload preview refused because the bytes cached for
// upload previews, its owner's or everyone's, are at their budget.
var ErrPreviewBusy = errors.New("preview: the upload preview budget is spent")

// errNoFingerprint is an upload subject without the hash of its artifact.
var errNoFingerprint = errors.New("preview: an upload subject needs its artifact's fingerprint")

// What an upload preview may spend: rendered HTML and prepared pictures of
// one book, and how long its entry lives.
const (
	uploadPreviewMaxTotalBytes = 48 << 20
	uploadPreviewMaxImageBytes = 24 << 20
	uploadPreviewTTL           = 2 * time.Hour
)

// UploadPreviewSubject is one upload artifact a caller may read.
type UploadPreviewSubject struct {
	PublicID   uuid.UUID
	Generation int64
	// OwnerID is the uploader the cached bytes are charged to; 0 once the
	// account is deleted.
	OwnerID int64
	// Fingerprint is the artifact's content hash (the ledger's SHA-256, in
	// hex): a new artifact is a new revision.
	Fingerprint string
	// Load reads the artifact, at most max bytes.
	Load func(ctx context.Context, max int64) ([]byte, error)
}

// buildUploadCacheKey is the base key of one upload artifact's preview:
// preview-upload:{revision}:{upload}:{generation}. It shares no prefix with
// a catalog key, whatever the fingerprints.
func buildUploadCacheKey(publicID uuid.UUID, generation int64, revision string) string {
	return fmt.Sprintf("preview-upload:%s:%s:%d", revision, publicID, generation)
}

// SetUploadBudget sets the budget upload builds are charged to. Without one
// every upload build is refused.
func (s *PreviewService) SetUploadBudget(b previewBudget) {
	s.uploadBudget = b
}

// uploadSubject is the build of an authorized upload artifact.
func (s *PreviewService) uploadSubject(subj *UploadPreviewSubject) (*previewSubject, error) {
	if subj.Fingerprint == "" {
		return nil, errNoFingerprint
	}
	if subj.PublicID == uuid.Nil || subj.Generation <= 0 || subj.Load == nil {
		return nil, fmt.Errorf("preview: an upload subject needs its id, generation and loader")
	}
	revision := s.revisionOf(subj.Fingerprint)
	policy := s.chunkPolicy
	policy.MaxTotalBytes = min(policy.MaxTotalBytes, uploadPreviewMaxTotalBytes)
	key := buildUploadCacheKey(subj.PublicID, subj.Generation, revision)
	return &previewSubject{
		cacheKey: key,
		revision: revision,
		load:     subj.Load,
		imageBase: func(revision string) (converter.PreviewImageBase, error) {
			return converter.NewUploadPreviewImageBase(subj.PublicID, subj.Generation, revision)
		},
		chunkPolicy:           policy,
		maxPreparedImageBytes: min(s.limits.MaxPreparedImageBytes, uploadPreviewMaxImageBytes),
		ttl:                   uploadPreviewTTL,
		charge: func(ctx context.Context, bytes int64) error {
			if s.uploadBudget == nil {
				return fmt.Errorf("%w: no budget", ErrPreviewBusy)
			}
			return s.uploadBudget.reserve(ctx, subj.OwnerID, key, bytes, uploadPreviewTTL)
		},
	}, nil
}

// LoadUpload is Load for an upload artifact the caller already authorized.
func (s *PreviewService) LoadUpload(ctx context.Context, subj UploadPreviewSubject) ([]byte, error) {
	ps, err := s.uploadSubject(&subj)
	if err != nil {
		return nil, err
	}
	return s.load(ctx, ps)
}

// ChunkUpload is Chunk for an upload artifact the caller already authorized.
func (s *PreviewService) ChunkUpload(ctx context.Context, subj UploadPreviewSubject, revision string,
	index int) ([]byte, error) {
	ps, err := s.uploadSubject(&subj)
	if err != nil {
		return nil, err
	}
	return s.chunk(ctx, ps, revision, index)
}

// ImageUpload is Image for an upload artifact the caller already authorized.
func (s *PreviewService) ImageUpload(ctx context.Context, subj UploadPreviewSubject, revision string,
	ordinal int) (payload []byte, mime string, err error) {
	ps, err := s.uploadSubject(&subj)
	if err != nil {
		return nil, "", err
	}
	return s.image(ctx, ps, revision, ordinal)
}
