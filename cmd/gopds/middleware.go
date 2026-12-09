package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"gopds-api/logging"

	"github.com/gin-gonic/gin"
)

// buildTime is the mtime of the running executable, used as a stable Last-Modified for embedded assets.
// This ensures 304 Not Modified works correctly within a deployment and changes only when the binary changes.
var buildTime = func() time.Time {
	exe, err := os.Executable()
	if err != nil {
		return time.Time{}
	}
	info, err := os.Stat(exe)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}()

// hashedAssetDirs are the directories a bundler writes content-hashed files to.
// Vite uses assets/, create-react-app used static/; both are kept so the rule
// does not silently stop applying when the build system changes.
var hashedAssetDirs = []string{"/assets/", "/static/"}

// bootScript is the entry document's own startup code, as the build serves
// it: a file, because the Content-Security-Policy refuses inline script. The
// frontend keeps it as public/boot.js.
const bootScript = "/boot.js"

// entryFiles are served under their own names and only work with the entry
// document they shipped with, so a browser must not keep one across a deploy.
// They are named as the build serves them.
var entryFiles = []string{bootScript}

// isEntryFile reports whether filePath is one of entryFiles, named as served
// (/boot.js) or by its place in the build.
func isEntryFile(filePath string) bool {
	for _, entry := range entryFiles {
		if filePath == entry || filePath == buildDir+entry {
			return true
		}
	}
	return false
}

// setStaticCacheHeaders sets Cache-Control based on the file path:
//   - index.html and the other entry files → no-cache (always revalidate so
//     new deploys are picked up, and a page never runs an old boot script)
//   - hashed bundler output → immutable for 1 year
//   - everything else → 1 hour
func setStaticCacheHeaders(c *gin.Context, filePath string) {
	switch {
	case strings.HasSuffix(filePath, "index.html") || filePath == "/" || filePath == "" || isEntryFile(filePath):
		c.Header("Cache-Control", "no-cache")
	case containsAny(filePath, hashedAssetDirs):
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
	default:
		c.Header("Cache-Control", "public, max-age=3600")
	}
}

// staticContentTypes overrides the media type Go would pick for a static
// file's extension. Go's built-in table maps .webm to audio/webm, and the
// production image has no /etc/mime.types to correct it; the frontend's .webm
// files are the reading-room videos. Set here, for the frontend's own files,
// rather than with mime.AddExtensionType, which would change it for the whole
// process.
var staticContentTypes = map[string]string{
	".webm": "video/webm",
}

// setStaticContentType sets Content-Type for the extensions in
// staticContentTypes; http.ServeContent keeps a type that is already set and
// infers the rest itself.
func setStaticContentType(c *gin.Context, filePath string) {
	if ct, ok := staticContentTypes[strings.ToLower(path.Ext(filePath))]; ok {
		c.Header("Content-Type", ct)
	}
}

// setupMiddleware configures global middleware for the gin.Engine instance.
// It includes a custom logger and, if in development mode, a CORS middleware.
func setupMiddleware(route *gin.Engine) {
	route.Use(logging.GinrusLogger())
	route.Use(securityHeadersMiddleware())
	if cfg.App.DevelMode {
		route.Use(corsOptionsMiddleware())
	}
}

// securityHeadersMiddleware adds Content-Security-Policy and other security headers.
// CSP connect-src is built per-request from the Host header so that the WebSocket
// URL always matches the origin the browser sees (works for both production domain
// and local binary runs).
//
// script-src is 'self' alone. The reader puts portions of a book on the page as
// HTML, and catalog files come from third parties, so an inline script or an
// event handler that arrived inside one must not run: the browser refuses it
// here, behind the renderer's own escaping. Every script the site's pages load
// is therefore a file of this origin.
func securityHeadersMiddleware() gin.HandlerFunc {
	// Static part of CSP (everything except connect-src). media-src is the
	// Send-to-Kindle how-to video the frontend ships under /videos/: without
	// it default-src 'none' blocks every <video> on the page.
	const cspTemplate = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; media-src 'self'; font-src 'self'; connect-src %s; manifest-src 'self'; " +
		"frame-src 'self'; frame-ancestors 'self'; form-action 'self'; base-uri 'self'; object-src 'none'"

	return func(c *gin.Context) {
		host := c.Request.Host // includes port if non-standard

		// Determine ws scheme from the request (TLS or plain)
		wsScheme := "ws"
		if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
			wsScheme = "wss"
		}

		connectSrc := fmt.Sprintf("'self' %s://%s", wsScheme, host)
		csp := fmt.Sprintf(cspTemplate, connectSrc)

		c.Header("Content-Security-Policy", csp)
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "SAMEORIGIN")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Header("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		c.Next()
	}
}

// buildDir is where the frontend's build lives inside the embedded assets.
const buildDir = "booksdump-frontend/build"

// serveRootFiles gives every file of the frontend build's root a route of its
// own. The entry files are served to be revalidated, by HEAD as well as GET;
// the rest as they always were.
func serveRootFiles(route gin.IRouter, fs http.FileSystem) {
	for _, file := range listRootFiles() {
		if isEntryFile(file) {
			route.GET(file, serveEntryFile(fs))
			// Without a HEAD of its own, a HEAD falls through to the SPA's
			// shell, and answers with another resource's headers.
			route.HEAD(file, serveEntryFile(fs))
			continue
		}
		route.GET(file, func(c *gin.Context) {
			setStaticCacheHeaders(c, c.Request.URL.Path)
			c.FileFromFS(buildDir+c.Request.URL.Path, fs)
		})
	}
}

// serveEntryFile serves one of entryFiles the way the entry document is
// served. A browser revalidates these on every load, so revalidating has to
// be cheap: Last-Modified is the binary's own time and the ETag is a hash of
// the file's content, and a conditional request that still matches is
// answered 304, not with the file again. The ETag follows the content, so a
// deployment that left the file alone leaves every browser's copy good.
func serveEntryFile(fs http.FileSystem) gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Request.URL.Path
		file, err := fs.Open(buildDir + name)
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		// Entry files are small by what they are: code the page needs before
		// it can show anything.
		content, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		setStaticCacheHeaders(c, name)
		sum := sha256.Sum256(content)
		c.Header("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
		http.ServeContent(c.Writer, c.Request, name, buildTime, bytes.NewReader(content))
	}
}

// serveStaticFilesMiddleware serves static files from the root directory
func serveStaticFilesMiddleware(fs http.FileSystem) gin.HandlerFunc {
	return func(c *gin.Context) {
		requestPath := c.Request.URL.Path
		// Directly serve index.html for requests to root or /index.html
		if requestPath == "/" {
			indexFile, err := fs.Open("booksdump-frontend/build/index.html")
			if err != nil {
				// Log the error and send a 404 response if index.html cannot be opened
				logging.Errorf("Error opening index.html: %v", err)
				c.AbortWithStatus(http.StatusNotFound)
				return
			}
			defer indexFile.Close()

			// Serve index.html content
			setStaticCacheHeaders(c, "index.html")
			http.ServeContent(c.Writer, c.Request, "index.html", buildTime, indexFile)
			c.Abort()
		}

		// Handle serving other static files from distFolders
		for _, folder := range distFolders {
			if strings.HasPrefix(requestPath, folder) {
				filePath := path.Join("booksdump-frontend/build", requestPath)
				file, err := fs.Open(filePath)
				if err == nil {
					defer file.Close()
					setStaticCacheHeaders(c, requestPath)
					setStaticContentType(c, requestPath)
					http.ServeContent(c.Writer, c.Request, filePath, buildTime, file)
					c.Abort()
					return
				}
			}
		}

		// If no static file is found, proceed with the next middleware
		c.Next()
	}
}

// corsOptionsMiddleware returns a middleware that enables CORS support.
// It is only used in development mode for easier testing and development.
func corsOptionsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == "OPTIONS" {
			c.Header("Access-Control-Allow-Origin", "http://127.0.0.1:3000")
			c.Header("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Access-Control-Allow-Headers", "authorization, origin, content-type, accept, token")
			c.Header("Allow", "HEAD,GET,POST,PUT,PATCH,DELETE,OPTIONS")
			c.Header("Content-Type", "application/json")
			c.AbortWithStatus(http.StatusOK)
		} else {
			c.Header("Access-Control-Allow-Origin", "http://127.0.0.1:3000")
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
			c.Header("Access-Control-Allow-Headers", "authorization, origin, content-type, accept, token")
			c.Header("Allow", "HEAD,GET,POST,PUT,PATCH,DELETE,OPTIONS")
			c.Next()
		}
	}
}

// containsAny reports whether s contains any of the given substrings.
func containsAny(s string, substrings []string) bool {
	for _, sub := range substrings {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
