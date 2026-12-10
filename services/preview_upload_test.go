package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis"
	"github.com/google/uuid"
)

// uploadSubject is an upload subject over fixed bytes; loads counts reads.
func uploadSubject(id uuid.UUID, gen, owner int64, fingerprint string, data []byte,
	loads *atomic.Int32) UploadPreviewSubject {
	return UploadPreviewSubject{PublicID: id, Generation: gen, OwnerID: owner, Fingerprint: fingerprint,
		Load: func(context.Context, int64) ([]byte, error) {
			if loads != nil {
				loads.Add(1)
			}
			return data, nil
		}}
}

// uploadPreviewService is a preview service with a budget on a miniredis of
// its own: perOwner and global bytes, and a clock the test moves.
func uploadPreviewService(t *testing.T, cache PreviewCache, perOwner, global int64) (*PreviewService, *time.Time) {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	now := time.Now()
	budget := NewUploadPreviewBudget(client)
	budget.perOwner, budget.global = perOwner, global
	budget.now = func() time.Time { return now }
	svc := NewPreviewService(buildBookRepo(), &fakeArchiveLoader{data: []byte(fb2WithImage(t))}, cache, 4,
		defaultPreviewLimits(), 0, 0)
	svc.SetUploadBudget(budget)
	return svc, &now
}

func firstChunkOf(t *testing.T, cache *mockPreviewCache, manifest []byte) (key, html string) {
	t.Helper()
	var m PreviewManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("not a manifest: %v", err)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for k, chunks := range cache.chunks {
		if strings.HasPrefix(k, "preview-upload:"+m.Revision+":") {
			return k, string(chunks[0])
		}
	}
	t.Fatalf("no upload entry under revision %s", m.Revision)
	return "", ""
}

// An upload whose fingerprint equals a catalog book's MD5 still gets keys
// of its own namespace, never the book's, and its pictures are addressed
// under the upload's id.
func TestUploadPreviewKeySeparated(t *testing.T) {
	cache := newMockCache()
	svc, _ := uploadPreviewService(t, cache, 128<<20, 1<<30)
	if _, err := svc.Load(context.Background(), 1, false); err != nil {
		t.Fatalf("catalog Load: %v", err)
	}
	id := uuid.New()
	manifest, err := svc.LoadUpload(context.Background(),
		uploadSubject(id, 7, 42, "abc", []byte(fb2WithImage(t)), nil))
	if err != nil {
		t.Fatalf("LoadUpload: %v", err)
	}
	key, html := firstChunkOf(t, cache, manifest)
	catalogKey := buildCacheKey(1, "abc", svc.revision(buildBookRepo().books[1]))
	if key == catalogKey || strings.HasPrefix(key, "preview:") {
		t.Fatalf("the upload shares the catalog namespace: %s", key)
	}
	if want := fmt.Sprintf(":%s:7", id); !strings.HasSuffix(key, want) {
		t.Errorf("key %s does not end with the upload and generation %s", key, want)
	}
	if !strings.Contains(html, "/api/uploads/"+id.String()+"/preview/image/1?") {
		t.Errorf("the picture is not addressed under the upload: %.300s", html)
	}
	if strings.Contains(html, "/api/books/preview/") {
		t.Errorf("an upload picture points at a catalog address: %.300s", html)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.manifests) != 2 {
		t.Errorf("want one catalog and one upload manifest, have %d", len(cache.manifests))
	}
}

// Two generations of one upload are two entries, even when their bytes are
// the same: the second does not serve the first one's portions, whose
// pictures point at the first generation.
func TestUploadPreviewGenerationChange(t *testing.T) {
	cache := newMockCache()
	svc, _ := uploadPreviewService(t, cache, 128<<20, 1<<30)
	id := uuid.New()
	var loads atomic.Int32
	book := []byte(fb2WithImage(t))
	for _, gen := range []int64{1, 2} {
		subj := uploadSubject(id, gen, 42, "same-bytes", book, &loads)
		if _, err := svc.LoadUpload(context.Background(), subj); err != nil {
			t.Fatalf("gen %d: %v", gen, err)
		}
		var m PreviewManifest
		manifest, _ := svc.LoadUpload(context.Background(), subj)
		if err := json.Unmarshal(manifest, &m); err != nil {
			t.Fatal(err)
		}
		chunk, err := svc.ChunkUpload(context.Background(), subj, m.Revision, 0)
		if err != nil {
			t.Fatalf("gen %d chunk: %v", gen, err)
		}
		if want := fmt.Sprintf("g=%d", gen); !strings.Contains(string(chunk), want) {
			t.Errorf("gen %d serves pictures of another generation: %.300s", gen, chunk)
		}
	}
	if loads.Load() != 2 {
		t.Errorf("want one build per generation, loaded %d times", loads.Load())
	}
}

// chargeRecorder admits through the budget it wraps and keeps the bytes of
// the last admitted charge.
type chargeRecorder struct {
	previewBudget
	mu      sync.Mutex
	charged int64
}

func (r *chargeRecorder) reserve(ctx context.Context, owner int64, entry string, bytes int64,
	ttl time.Duration) error {
	if err := r.previewBudget.reserve(ctx, owner, entry, bytes, ttl); err != nil {
		return err
	}
	r.mu.Lock()
	r.charged = bytes
	r.mu.Unlock()
	return nil
}

func (r *chargeRecorder) last() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.charged
}

// Upload previews are budgeted by cached bytes, per owner and in all: an
// owner over theirs is refused while another owner is not; an expired entry
// frees its share; a budget that cannot be read refuses.
func TestUploadPreviewBudget(t *testing.T) {
	cache := newMockCache()
	probe, _ := uploadPreviewService(t, newMockCache(), 1<<40, 1<<40)
	charged := &chargeRecorder{previewBudget: probe.uploadBudget}
	probe.SetUploadBudget(charged)
	m0, err := probe.LoadUpload(context.Background(), uploadSubject(uuid.New(), 1, 1, "f", []byte(fb2WithImage(t)), nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = m0
	one := charged.last()
	if one <= 0 {
		t.Fatalf("a build charged %d bytes", one)
	}
	svc, now := uploadPreviewService(t, cache, one+one/2, 3*one+one/2)
	book := []byte(fb2WithImage(t))
	ctx := context.Background()
	if _, err := svc.LoadUpload(ctx, uploadSubject(uuid.New(), 1, 1, "a", book, nil)); err != nil {
		t.Fatalf("the first of owner 1: %v", err)
	}
	second := uploadSubject(uuid.New(), 1, 1, "b", book, nil)
	if _, err := svc.LoadUpload(ctx, second); !errors.Is(err, ErrPreviewBusy) {
		t.Fatalf("owner 1 over their budget: %v, want ErrPreviewBusy", err)
	}
	cache.mu.Lock()
	written := len(cache.manifests)
	cache.mu.Unlock()
	if written != 1 {
		t.Errorf("a refused build wrote to the cache: %d manifests", written)
	}
	for owner := int64(2); owner <= 3; owner++ {
		if _, err := svc.LoadUpload(ctx, uploadSubject(uuid.New(), 1, owner, fmt.Sprint(owner), book, nil)); err != nil {
			t.Fatalf("owner %d: %v", owner, err)
		}
	}
	if _, err := svc.LoadUpload(ctx, uploadSubject(uuid.New(), 1, 4, "4", book, nil)); !errors.Is(err, ErrPreviewBusy) {
		t.Fatalf("over the global budget: %v, want ErrPreviewBusy", err)
	}
	*now = now.Add(uploadPreviewTTL + time.Minute)
	if _, err := svc.LoadUpload(ctx, second); err != nil {
		t.Fatalf("after the entries expired: %v", err)
	}

	down, _ := uploadPreviewService(t, newMockCache(), 1<<40, 1<<40)
	_ = down.uploadBudget.(*UploadPreviewBudget).client.Close()
	if _, err := down.LoadUpload(ctx, uploadSubject(uuid.New(), 1, 1, "x", book, nil)); err == nil {
		t.Fatal("a budget that cannot be read let the build through")
	}
}

// A cached upload preview is read only for its own revision; a stale one is
// told so, a missing portion is not rebuilt.
func TestUploadPreviewChunkAndImage(t *testing.T) {
	cache := newMockCache()
	svc, _ := uploadPreviewService(t, cache, 128<<20, 1<<30)
	subj := uploadSubject(uuid.New(), 3, 9, "fp", []byte(fb2WithImage(t)), nil)
	manifest, err := svc.LoadUpload(context.Background(), subj)
	if err != nil {
		t.Fatal(err)
	}
	var m PreviewManifest
	if err = json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.ChunkUpload(context.Background(), subj, "stale", 0); !errors.Is(err, ErrRevisionStale) {
		t.Errorf("a stale revision: %v", err)
	}
	if _, err = svc.ChunkUpload(context.Background(), subj, m.Revision, 99); !errors.Is(err, ErrChunkNotFound) {
		t.Errorf("a missing portion: %v", err)
	}
	payload, mime, err := svc.ImageUpload(context.Background(), subj, m.Revision, 1)
	if err != nil || mime != "image/png" || len(payload) == 0 {
		t.Errorf("the picture: %d bytes, %q, %v", len(payload), mime, err)
	}
	if _, _, err := svc.ImageUpload(context.Background(), subj, m.Revision, 5); !errors.Is(err, ErrImageNotFound) {
		t.Errorf("a missing picture: %v", err)
	}
	bad := subj
	bad.Fingerprint = ""
	if _, err := svc.LoadUpload(context.Background(), bad); err == nil {
		t.Error("an upload without a fingerprint was keyed")
	}
}

// One budget serves every upload build, and builds run concurrently: their
// reservations share nothing outside Redis, so the race detector finds
// nothing, and every one within the limits is admitted. (Ported from the
// phase 7 review's TestReviewConcurrentBudgetReservations.)
func TestUploadPreviewBudgetTakesConcurrentReservations(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	budget := NewUploadPreviewBudget(client)

	const builds = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, builds)
	for i := range builds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- budget.reserve(context.Background(), int64(i), fmt.Sprint(i), 100, time.Minute)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("a reservation within the limits was refused: %v", err)
		}
	}
	if got := len(mr.Keys()); got != 2+2*builds {
		t.Errorf("budget keys %d, want the global pair and a pair per owner (%d)", got, 2+2*builds)
	}
}
