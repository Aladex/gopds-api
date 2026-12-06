package api

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	assets "gopds-api"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/bmp"
)

// posterSources stores one cover where the route reads covers from: the
// disk, or the bucket alone.
var posterSources = map[string]func(t *testing.T, dir string, data []byte){
	"disk": func(t *testing.T, dir string, data []byte) { writeTestCover(t, dir, data) },
	"bucket": func(t *testing.T, _ string, data []byte) {
		withRemoteCovers(t).Put("covers"+testCoverPath, data)
	},
}

func noCoverAsset(t *testing.T) []byte {
	t.Helper()
	data, err := assets.Assets.ReadFile("static_assets/posters/no-cover.png")
	require.NoError(t, err)
	return data
}

// wantCoverCSP is the cover routes' policy, spelled out here rather than
// taken from the handler's constant, so that weakening the constant fails
// the tests instead of moving them along with it: sandbox with no allow-*
// token (an opaque origin, no scripts, no forms, no popups) and default-src
// 'none' (nothing may be fetched), and nothing else.
const wantCoverCSP = "sandbox; default-src 'none'"

// assertPosterHeaders checks what every answer of the cover routes carries,
// whatever it serves: a policy under which the response can run nothing and
// load nothing even if a browser opens it as a page, and no type sniffing.
func assertPosterHeaders(t *testing.T, response *http.Response) {
	t.Helper()
	assert.Equal(t, wantCoverCSP, response.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", response.Header.Get("X-Content-Type-Options"))
}

// A stored cover that is not one of the four raster types is never served:
// the route answers with the placeholder instead. A comment-prefixed SVG is
// sniffed as text/html and, opened as a page under the site's origin, would
// run its script there. The check is made on every read, from the disk and
// from the bucket, so covers stored before it are covered without a rescan.
func TestPosterThatIsNotARasterIsNoCover(t *testing.T) {
	hostile := map[string][]byte{
		"svg":                    []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"comment-prefixed svg":   []byte(`<!-- x --><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
		"html":                   []byte(`<!DOCTYPE html><html><body><script>alert(1)</script></body></html>`),
		"xml":                    []byte(`<?xml version="1.0"?><doc><script>alert(1)</script></doc>`),
		"unknown":                []byte("not a picture at all"),
		"prose starting with BM": []byte("BMW is a car <script>alert(1)</script>"),
	}
	for source, store := range posterSources {
		for name, data := range hostile {
			t.Run(source+"/"+name, func(t *testing.T) {
				route, dir := coverRoutes(t)
				store(t, dir, data)
				response := get(route, "/books-posters"+testCoverPath)
				assert.Equal(t, http.StatusOK, response.Code)
				assert.Equal(t, "image/png", response.Header().Get("Content-Type"))
				assert.Equal(t, noCoverAsset(t), response.Body.Bytes())
				assert.Equal(t, noCoverRevalidate, response.Header().Get("Cache-Control"))
				assertPosterHeaders(t, response.Result())
			})
		}
	}
}

// A picture cover is served as itself, with the exact type its leading bytes
// name, from the disk and from the bucket alike.
func TestPosterRasterIsServedWithItsExactType(t *testing.T) {
	var pngData, gifData bytes.Buffer
	picture := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	require.NoError(t, png.Encode(&pngData, picture))
	require.NoError(t, gif.Encode(&gifData, picture, nil))
	var bmpData bytes.Buffer
	require.NoError(t, bmp.Encode(&bmpData, picture))
	rasters := map[string]struct {
		data []byte
		mime string
	}{
		"jpeg": {testCover(t), "image/jpeg"},
		"png":  {pngData.Bytes(), "image/png"},
		"gif":  {gifData.Bytes(), "image/gif"},
		"webp": {[]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), "image/webp"},
		// BMP and TIFF are not active content, and old covers stored before
		// the scanner normalised them still are these: they keep being
		// served, as themselves.
		"bmp":  {bmpData.Bytes(), "image/bmp"},
		"tiff": {[]byte("II*\x00\x08\x00\x00\x00\x00\x00"), "image/tiff"},
	}
	for source, store := range posterSources {
		for name, raster := range rasters {
			t.Run(source+"/"+name, func(t *testing.T) {
				route, dir := coverRoutes(t)
				store(t, dir, raster.data)
				response := get(route, "/books-posters"+testCoverPath)
				assert.Equal(t, http.StatusOK, response.Code)
				assert.Equal(t, raster.mime, response.Header().Get("Content-Type"))
				assert.Equal(t, raster.data, response.Body.Bytes())
				assert.Equal(t, coverCacheControl, response.Header().Get("Cache-Control"))
				assertPosterHeaders(t, response.Result())
			})
		}
	}
}

// The placeholders carry the same policy: the missing cover, the loading
// picture and the stand-in during an outage.
func TestPosterPlaceholdersCarryThePolicy(t *testing.T) {
	route, _ := coverRoutes(t)
	assertPosterHeaders(t, get(route, "/books-posters"+testCoverPath).Result())
	assertPosterHeaders(t, get(route, "/books-posters/cover-loading.png").Result())
	server := withRemoteCovers(t)
	server.SetDown(true)
	assertPosterHeaders(t, get(route, "/books-posters"+testCoverPath).Result())
}

// A thumbnail is made by decoding the cover and encoding a JPEG, so an SVG
// or HTML original has no thumbnail: there is no decoder for it, and the
// route answers 404 rather than serving the bytes.
func TestThumbnailOfANonRasterCoverIs404(t *testing.T) {
	for source, store := range posterSources {
		for name, data := range map[string][]byte{
			"svg":  []byte(`<!-- x --><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
			"html": []byte(`<!DOCTYPE html><html><script>alert(1)</script></html>`),
		} {
			t.Run(source+"/"+name, func(t *testing.T) {
				route, dir := coverRoutes(t)
				store(t, dir, data)
				response := get(route, "/books-thumbs"+testCoverPath)
				assert.Equal(t, http.StatusNotFound, response.Code)
				assert.NotContains(t, response.Body.String(), "alert")
			})
		}
	}
}

// Every branch of both cover routes carries the policy: a served picture and
// its 304, the placeholder for a cover that is not a picture, for a missing
// one and during an outage, the loading picture, a read failure, and each
// answer of the thumbnail route.
func TestEveryCoverAnswerCarriesThePolicy(t *testing.T) {
	check := func(t *testing.T, response *httptest.ResponseRecorder, status int) {
		t.Helper()
		assert.Equal(t, status, response.Code)
		assertPosterHeaders(t, response.Result())
	}
	t.Run("poster served and revalidated", func(t *testing.T) {
		route, dir := coverRoutes(t)
		writeTestCover(t, dir, testCover(t))
		served := get(route, "/books-posters"+testCoverPath)
		check(t, served, http.StatusOK)
		check(t, get(route, "/books-posters"+testCoverPath, "If-Modified-Since", served.Header().Get("Last-Modified")),
			http.StatusNotModified)
	})
	t.Run("poster that is not a picture", func(t *testing.T) {
		route, dir := coverRoutes(t)
		writeTestCover(t, dir, []byte(`<!-- x --><svg xmlns="http://www.w3.org/2000/svg"/>`))
		check(t, get(route, "/books-posters"+testCoverPath), http.StatusOK)
	})
	t.Run("missing poster and loading picture", func(t *testing.T) {
		route, _ := coverRoutes(t)
		check(t, get(route, "/books-posters"+testCoverPath), http.StatusOK)
		check(t, get(route, "/books-posters/cover-loading.png"), http.StatusOK)
	})
	t.Run("poster during an outage", func(t *testing.T) {
		route, _ := coverRoutes(t)
		withRemoteCovers(t).SetDown(true)
		check(t, get(route, "/books-posters"+testCoverPath), http.StatusOK)
	})
	t.Run("unreadable poster", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads everything")
		}
		route, dir := coverRoutes(t)
		writeTestCover(t, dir, testCover(t))
		full := filepath.Join(dir, testCoverPath)
		require.NoError(t, os.Chmod(full, 0o000))
		t.Cleanup(func() { _ = os.Chmod(full, 0o600) })
		check(t, get(route, "/books-posters"+testCoverPath), http.StatusInternalServerError)
	})
	t.Run("thumbnail served, revalidated and missing", func(t *testing.T) {
		route, dir := coverRoutes(t)
		check(t, get(route, "/books-thumbs"+testCoverPath), http.StatusNotFound)
		writeTestCover(t, dir, testCover(t))
		served := get(route, "/books-thumbs"+testCoverPath)
		check(t, served, http.StatusOK)
		check(t, get(route, "/books-thumbs"+testCoverPath, "If-Modified-Since", served.Header().Get("Last-Modified")),
			http.StatusNotModified)
	})
	t.Run("thumbnail during an outage", func(t *testing.T) {
		route, _ := coverRoutes(t)
		withRemoteCovers(t).SetDown(true)
		check(t, get(route, "/books-thumbs"+testCoverPath), http.StatusServiceUnavailable)
	})
}
