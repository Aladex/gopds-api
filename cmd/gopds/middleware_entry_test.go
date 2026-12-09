package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	assets "gopds-api"

	"github.com/gin-gonic/gin"
)

const bootScriptText = "document.documentElement.className = 'no-js';\n"

// buildFS is a frontend build holding a boot script and one other root file.
func buildFS(boot string) http.FileSystem {
	files := fstest.MapFS{
		"booksdump-frontend/build/boot.js":     {Data: []byte(boot)},
		"booksdump-frontend/build/favicon.ico": {Data: []byte("icon")},
	}
	return http.FS(files)
}

// rootFilesRouter serves a build's root files the way setupRoutes does.
func rootFilesRouter(files http.FileSystem) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(securityHeadersMiddleware())
	serveRootFiles(router, files)
	return router
}

// getRootFile is the answer to a GET of a root file, with the headers named
// in validators sent along as given.
func getRootFile(t *testing.T, router *gin.Engine, target string, validators map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	for header, value := range validators {
		req.Header.Set(header, value)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// contentTag is the ETag of a file's content, as a strong validator is written.
func contentTag(content string) string {
	sum := sha256.Sum256([]byte(content))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// The boot script has no hash in its name, so a browser revalidates it on
// every load. That has to be cheap: an ETag of the content and a
// Last-Modified that stays put, with which the browser's conditional request
// is answered 304 and not with the file again.
func TestBootScriptIsRevalidatedCheaply(t *testing.T) {
	router := rootFilesRouter(buildFS(bootScriptText))

	first := getRootFile(t, router, bootScript, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", first.Code, http.StatusOK)
	}
	if cc := first.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", cc)
	}
	if got, want := first.Header().Get("ETag"), contentTag(bootScriptText); got != want {
		t.Errorf("ETag = %q, want the hash of the content %q", got, want)
	}
	lastModified := first.Header().Get("Last-Modified")
	if lastModified == "" {
		t.Fatal("no Last-Modified: a browser with an old copy has nothing to revalidate against")
	}

	// What a browser that still holds the file asks, by either validator.
	for header, value := range map[string]string{"If-None-Match": first.Header().Get("ETag"), "If-Modified-Since": lastModified} {
		t.Run(header, func(t *testing.T) {
			again := getRootFile(t, router, bootScript, map[string]string{header: value})
			if again.Code != http.StatusNotModified {
				t.Fatalf("status = %d, want 304", again.Code)
			}
			if again.Body.Len() != 0 {
				t.Errorf("%d bytes were sent again", again.Body.Len())
			}
			if again.Header().Get("ETag") != first.Header().Get("ETag") {
				t.Errorf("the 304 does not carry the ETag the browser is to keep: %q", again.Header().Get("ETag"))
			}
		})
	}

	// A browser holding another boot script gets the new one.
	other := getRootFile(t, router, bootScript, map[string]string{"If-None-Match": contentTag("an older boot script")})
	if other.Code != http.StatusOK || other.Body.String() != bootScriptText {
		t.Fatalf("a stale copy was not replaced: status %d, %q", other.Code, other.Body.String())
	}
}

// The ETag follows the content and Last-Modified follows the binary: the
// same boot script in two deployments has the same ETag, so a browser is
// sent nothing when the file did not change, whatever the binary's time.
func TestBootScriptETagFollowsTheContent(t *testing.T) {
	first := getRootFile(t, rootFilesRouter(buildFS(bootScriptText)), bootScript, nil)

	previous := buildTime
	buildTime = buildTime.Add(time.Hour)
	t.Cleanup(func() { buildTime = previous })

	second := getRootFile(t, rootFilesRouter(buildFS(bootScriptText)), bootScript, nil)
	if second.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Errorf("the same file has two ETags across deployments: %q and %q",
			first.Header().Get("ETag"), second.Header().Get("ETag"))
	}
	if second.Header().Get("Last-Modified") == first.Header().Get("Last-Modified") {
		t.Errorf("Last-Modified did not follow the binary: %q", second.Header().Get("Last-Modified"))
	}
	third := getRootFile(t, rootFilesRouter(buildFS("another")), bootScript, nil)
	if third.Header().Get("ETag") == first.Header().Get("ETag") {
		t.Errorf("another file has the same ETag: %q", third.Header().Get("ETag"))
	}

	// A browser that held the file before the deployment is told it is
	// still good.
	still := getRootFile(t, rootFilesRouter(buildFS(bootScriptText)), bootScript,
		map[string]string{"If-None-Match": first.Header().Get("ETag")})
	if still.Code != http.StatusNotModified {
		t.Errorf("status = %d, want 304 across a deployment that did not change the file", still.Code)
	}
}

// The other root files keep their hour of caching and their headers as
// before: only the entry files are revalidated every time.
func TestOtherRootFilesAreUnchanged(t *testing.T) {
	rec := getRootFile(t, rootFilesRouter(buildFS(bootScriptText)), "/favicon.ico", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "icon" {
		t.Fatalf("favicon: status %d, %q", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q, want an hour", cc)
	}
	if rec.Header().Get("ETag") != "" {
		t.Errorf("an ETag appeared on an ordinary root file: %q", rec.Header().Get("ETag"))
	}
}

// An entry file the build does not have is a 404, not a panic.
func TestMissingEntryFileIs404(t *testing.T) {
	router := gin.New()
	router.GET("/absent.js", serveEntryFile(buildFS(bootScriptText)))
	if rec := getRootFile(t, router, "/absent.js", nil); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

// With the real build embedded, the boot script the binary serves is the one
// the frontend built, under its own tag. Skipped when only the development
// placeholder is embedded: it has no boot script.
func TestEmbeddedBootScriptIsServedWithItsTag(t *testing.T) {
	boot, err := fs.ReadFile(assets.Assets, "booksdump-frontend/build/boot.js")
	if err != nil {
		t.Skipf("no boot script is embedded: %v", err)
	}

	router := rootFilesRouter(NewHTTPFS(assets.Assets))
	first := getRootFile(t, router, bootScript, nil)
	if first.Code != http.StatusOK || first.Body.String() != string(boot) {
		t.Fatalf("boot script: status %d, %d bytes of %d", first.Code, first.Body.Len(), len(boot))
	}
	want := contentTag(string(boot))
	if got := first.Header().Get("ETag"); got != want {
		t.Errorf("ETag = %q, want the hash of the embedded file %q", got, want)
	}
	if cc := first.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", cc)
	}
	again := getRootFile(t, router, bootScript, map[string]string{"If-None-Match": want})
	if again.Code != http.StatusNotModified {
		t.Errorf("revalidating the embedded boot script: status %d, want 304", again.Code)
	}
}

// frontendRouter is the frontend's routing as setupRoutes assembles it: the
// security headers, then what serves the build.
func frontendRouter() *gin.Engine {
	router := gin.New()
	router.Use(securityHeadersMiddleware())
	setupFrontend(router, NewHTTPFS(assets.Assets))
	return router
}

// HEAD of the boot script answers what its GET does — the status, the type,
// the validators and the caching — and no body. The rollout check is a HEAD;
// answered by the SPA's shell, it described another resource.
func TestBootScriptHEADAnswersLikeGET(t *testing.T) {
	if _, err := fs.ReadFile(assets.Assets, "booksdump-frontend/build/boot.js"); err != nil {
		t.Skipf("no boot script is embedded: %v", err)
	}
	router := frontendRouter()

	get := httptest.NewRecorder()
	router.ServeHTTP(get, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/boot.js", http.NoBody))
	head := httptest.NewRecorder()
	router.ServeHTTP(head, httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/boot.js", http.NoBody))

	if head.Code != get.Code || get.Code != http.StatusOK {
		t.Fatalf("GET %d, HEAD %d", get.Code, head.Code)
	}
	for _, header := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified"} {
		if head.Header().Get(header) != get.Header().Get(header) {
			t.Errorf("%s: GET %q, HEAD %q", header, get.Header().Get(header), head.Header().Get(header))
		}
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD carried %d bytes of body", head.Body.Len())
	}
	if head.Header().Get("Content-Length") != get.Header().Get("Content-Length") {
		t.Errorf("Content-Length: GET %q, HEAD %q", get.Header().Get("Content-Length"), head.Header().Get("Content-Length"))
	}
}
