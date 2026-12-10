package api

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/models"
	"gopds-api/services"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spyCache counts every read of the preview cache it wraps.
type spyCache struct {
	services.PreviewCache
	reads atomic.Int32
}

func (s *spyCache) GetManifest(ctx context.Context, key string) ([]byte, error) {
	s.reads.Add(1)
	return s.PreviewCache.GetManifest(ctx, key)
}

func (s *spyCache) GetChunk(ctx context.Context, key string, index int) ([]byte, error) {
	s.reads.Add(1)
	return s.PreviewCache.GetChunk(ctx, key, index)
}

func (s *spyCache) GetImage(ctx context.Context, key string, ordinal int) (payload []byte, mime string, err error) {
	s.reads.Add(1)
	return s.PreviewCache.GetImage(ctx, key, ordinal)
}

// withPreview serves the env's uploads with a real preview service over a
// miniredis cache, whose reads spy counts.
func (e *uploadsEnv) withPreview() *spyCache {
	e.t.Helper()
	mr, err := miniredis.Run()
	require.NoError(e.t, err)
	e.t.Cleanup(mr.Close)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	e.t.Cleanup(func() { _ = client.Close() })
	spy := &spyCache{PreviewCache: services.NewRedisPreviewCache(client)}
	svc := services.NewPreviewService(nil, nil, spy, 2, services.PreviewLimits{}, time.Minute, 0)
	svc.SetUploadBudget(services.NewUploadPreviewBudget(client))
	e.t.Cleanup(svc.Shutdown)
	e.preview = svc
	e.start()
	return spy
}

var imgSrc = regexp.MustCompile(`<img src="([^"]+)"`)

// previewOf opens an upload's preview and returns the manifest.
func (e *uploadsEnv) previewOf(up *models.Upload, who actor) models.PreviewManifestResponse {
	e.t.Helper()
	got := e.do(http.MethodGet, "/api/uploads/"+up.PublicID.String()+"/preview", who, nil, nil)
	require.Equal(e.t, http.StatusOK, got.status, string(got.body))
	var m models.PreviewManifestResponse
	require.NoError(e.t, json.Unmarshal(got.body, &m))
	return m
}

// As for catalog books: a picture's address taken out of the rendered HTML
// is one the registered router serves.
func TestUploadImageRouteMatchesRenderedSrc(t *testing.T) {
	e := newUploadsEnv(t)
	e.withPreview()
	owner := e.user("owner", false)
	up := e.seed(owner, models.UploadDraft)
	m := e.previewOf(up, actor{id: owner})
	assert.Contains(t, m.FirstChunk, "converted_fb2 "+up.PublicID.String(), "a draft reads its converted book")
	match := imgSrc.FindStringSubmatch(m.FirstChunk)
	require.NotNil(t, match, m.FirstChunk)
	src := html.UnescapeString(match[1])
	assert.Contains(t, src, fmt.Sprintf("g=%d", *up.ConvertedGen))
	got := e.do(http.MethodGet, src, actor{id: owner}, nil, nil)
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	assert.Equal(t, "image/png", got.header.Get("Content-Type"))
	assert.Equal(t, "nosniff", got.header.Get("X-Content-Type-Options"))
	assert.Contains(t, got.header.Get("Cache-Control"), "no-store")

	chunk := e.do(http.MethodGet, "/api/uploads/"+up.PublicID.String()+"/preview/chunk/0?revision="+m.Revision,
		actor{id: owner}, nil, nil)
	require.Equal(t, http.StatusOK, chunk.status, string(chunk.body))

	stale := e.do(http.MethodGet, regexp.MustCompile(`g=\d+`).ReplaceAllString(src, "g=999999"), actor{id: owner}, nil, nil)
	assert.Equal(t, http.StatusGone, stale.status, "a picture of another generation")
}

// A warms its upload's preview; B, asking with A's id and the right
// revision, is refused before the cache is read at all.
func TestUploadPreviewTwoUsersWarmCache(t *testing.T) {
	e := newUploadsEnv(t)
	spy := e.withPreview()
	a, b, mod := e.user("alice", false), e.user("bob", false), e.user("moderator", true)
	up := e.seed(a, models.UploadPending)
	m := e.previewOf(up, actor{id: a})
	assert.Contains(t, m.FirstChunk, "sent_fb2 "+up.PublicID.String(), "a sent upload reads its sent book")
	src := html.UnescapeString(imgSrc.FindStringSubmatch(m.FirstChunk)[1])
	spy.reads.Store(0)
	e.s3.Reset()
	id := up.PublicID.String()
	for _, path := range []string{"/api/uploads/" + id + "/preview",
		"/api/uploads/" + id + "/preview/chunk/0?revision=" + m.Revision, src} {
		got := e.do(http.MethodGet, path, actor{id: b}, nil, nil)
		assert.Equal(t, http.StatusNotFound, got.status, path)
		assert.NotContains(t, string(got.body), "ТЕКСТ", path)
	}
	assert.Zero(t, spy.reads.Load(), "the cache was read for another user")
	assert.Zero(t, e.s3.Requests(), "the store was read for another user")

	moderated := e.previewOf(up, actor{id: mod, moderator: true})
	assert.Equal(t, m.Revision, moderated.Revision, "a moderator reads the same book")
}

// A spent budget is a temporary refusal the reader can tell apart.
func TestUploadPreviewBusyIs503(t *testing.T) {
	refusal := classifyPreviewError(fmt.Errorf("wrapped: %w", services.ErrPreviewBusy))
	assert.Equal(t, http.StatusServiceUnavailable, refusal.status)
	assert.Equal(t, "preview_busy", refusal.reason)
	assert.NotEmpty(t, refusal.retryAfter)
}
