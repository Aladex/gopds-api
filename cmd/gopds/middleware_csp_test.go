package main

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	assets "gopds-api"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
)

// The Send-to-Kindle setup dialog plays a how-to video from /videos/. The
// policy denies everything it does not name, so a policy without media-src
// leaves the player empty with nothing but a console line to say why.
func TestContentSecurityPolicyAllowsSameOriginMedia(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(securityHeadersMiddleware())
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	router.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "media-src 'self'") {
		t.Errorf("the policy does not allow same-origin media: %q", csp)
	}
	if !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("the policy no longer denies by default: %q", csp)
	}
}

// securityHeader is a response header of a bare request through the security
// middleware.
func securityHeader(t *testing.T, name string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(securityHeadersMiddleware())
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	router.ServeHTTP(rec, req)
	return rec.Header().Get(name)
}

// cspDirectives returns the directives of a policy whose name begins with
// prefix, each exactly as written.
func cspDirectives(policy, prefix string) []string {
	var found []string
	for _, directive := range strings.Split(policy, ";") {
		if directive = strings.TrimSpace(directive); strings.HasPrefix(directive, prefix) {
			found = append(found, directive)
		}
	}
	return found
}

// A script may come from this origin and from nowhere else: not from a
// document, not from an event handler attribute, not from a string compiled at
// runtime. The reader puts a book's own HTML on the page, and this is the
// barrier behind the renderer's escaping. The expectation is written out here
// rather than read back from the middleware's constant, so that weakening the
// two together still fails.
func TestCSPScriptSrcHasNoUnsafeInline(t *testing.T) {
	policy := securityHeader(t, "Content-Security-Policy")

	sources := cspDirectives(policy, "script-src")
	if len(sources) != 1 || sources[0] != "script-src 'self'" {
		t.Errorf("script-src directives = %q, want exactly [script-src 'self']", sources)
	}
	// A more specific directive overrides script-src for its kind of script.
	for _, directive := range cspDirectives(policy, "default-src") {
		if strings.Contains(directive, "'unsafe-inline'") || strings.Contains(directive, "*") {
			t.Errorf("default-src lets script in beside script-src: %q", directive)
		}
	}
}

var (
	scriptTag    = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)
	scriptSrc    = regexp.MustCompile(`(?i)\ssrc\s*=\s*["']?([^"'\s>]+)`)
	tagWithAttrs = regexp.MustCompile(`(?is)<([a-z][a-z0-9-]*)\b([^<>]*)>`)
	isHandler    = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
)

// scriptSources lists what the script elements of an HTML document load: the
// src of each, without its query string.
func scriptSources(html string) []string {
	var sources []string
	for _, script := range scriptTag.FindAllStringSubmatch(html, -1) {
		if src := scriptSrc.FindStringSubmatch(script[1]); src != nil {
			path, _, _ := strings.Cut(src[1], "?")
			sources = append(sources, path)
		}
	}
	return sources
}

// inlineScripts names every place an HTML document carries code of its own: a
// script element without a src, or with a body beside its src, and an inline
// event handler attribute on any element.
func inlineScripts(name, html string) []string {
	var found []string
	for _, script := range scriptTag.FindAllStringSubmatch(html, -1) {
		if !scriptSrc.MatchString(script[1]) || strings.TrimSpace(script[2]) != "" {
			found = append(found, name+": script element with code of its own")
		}
	}
	for _, tag := range tagWithAttrs.FindAllStringSubmatch(html, -1) {
		if isHandler.MatchString(tag[2]) {
			found = append(found, name+": inline event handler on <"+tag[1]+">")
		}
	}
	return found
}

// embeddedHTML is every HTML document under the embedded frontend build.
func embeddedHTML(t *testing.T) map[string]string {
	t.Helper()
	pages := map[string]string{}
	err := fs.WalkDir(assets.Assets, "booksdump-frontend/build", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		html, err := fs.ReadFile(assets.Assets, path)
		if err != nil {
			return err
		}
		pages[path] = string(html)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) == 0 {
		t.Fatal("the binary embeds no HTML document")
	}
	return pages
}

// Every HTML document the binary embeds goes out under the policy above. One
// that carries an inline script would load with that script silently refused.
func TestEmbeddedHTMLHasNoInlineScript(t *testing.T) {
	for path, html := range embeddedHTML(t) {
		for _, found := range inlineScripts(path, html) {
			t.Errorf("%s is refused by script-src 'self'", found)
		}
	}
}

// A script the entry document names has to be one the binary serves, or the
// page starts without it: here, without the code that reveals it.
func TestEmbeddedHTMLScriptsAreServed(t *testing.T) {
	served := map[string]bool{}
	for _, file := range listRootFiles() {
		served[file] = true
	}
	for path, html := range embeddedHTML(t) {
		for _, src := range scriptSources(html) {
			if !served[src] {
				t.Errorf("%s loads %s, which the binary does not serve from this origin", path, src)
			}
		}
	}
}

// swaggerDocuments is every HTML document among the files of the API
// documentation (swagger-ui's own, embedded), read from where the route
// serves them.
func swaggerDocuments(t *testing.T) map[string]string {
	t.Helper()
	dir, err := swaggerFiles.FS.OpenFile(swaggerFiles.CTX, "/", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := dir.Readdir(-1)
	if err != nil {
		t.Fatal(err)
	}
	documents := map[string]string{}
	for _, info := range infos {
		if !strings.HasSuffix(strings.ToLower(info.Name()), ".html") {
			continue
		}
		file, err := swaggerFiles.FS.OpenFile(swaggerFiles.CTX, "/"+info.Name(), os.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		html, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		documents[info.Name()] = string(html)
	}
	return documents
}

// swaggerAliases are the names a document of the API documentation can be
// asked under: the catch-all part of its address, which follows /swagger.
// The documentation's filesystem cleans a path before it opens the file — a
// trailing slash, a "/./", a doubled slash and a parent segment are all one
// file — and its route matcher stops at the document's name, whatever
// follows: a query string, or a trailing dot. The first six are the
// reviewer's.
func swaggerAliases(name string) []string {
	return []string{
		"/" + name,
		"/" + name + "/",
		"/" + name + "/./",
		"/" + name + "%2f",
		"/" + name + ".",
		"/" + name + "?x=1",
		"/./" + name,
		"//" + name,
		"/elsewhere/../" + name,
	}
}

// swaggerPage is what the site answers to a GET under /swagger/.
func swaggerPage(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.GET("/swagger/*any", swaggerUI())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))
	return rec
}

// Every HTML document the site serves is served under script-src 'self', and
// so none may carry code of its own. This is the inventory as a test: the
// embedded frontend build, the API documentation's page, and every HTML
// document among the documentation's files — each asked for under every name
// it can be asked under, and either checked or counted as refused.
func TestEveryServedHTMLHasNoInlineScript(t *testing.T) {
	served := embeddedHTML(t)
	if _, isShell := served["booksdump-frontend/build/index.html"]; !isShell {
		t.Fatal("the entry document is not in the inventory")
	}

	// The documentation's page is written by its route, not read from a file.
	page := swaggerPage(t, "/swagger/index.html")
	if page.Code != http.StatusOK {
		t.Fatalf("the API documentation: status %d", page.Code)
	}
	served["/swagger/index.html"] = page.Body.String()

	// Every HTML document among the documentation's own files, by its name.
	files := swaggerDocuments(t)
	if len(files) < 2 {
		t.Fatalf("swagger-ui's files hold %d HTML documents: its page and its redirect page are expected", len(files))
	}
	for name := range files {
		for _, alias := range swaggerAliases(name) {
			path := "/swagger" + alias
			answer := swaggerPage(t, path)
			switch answer.Code {
			case http.StatusNotFound:
				// Refused, so not served.
			case http.StatusOK:
				served[path] = answer.Body.String()
			default:
				t.Fatalf("%s: status %d", path, answer.Code)
			}
		}
	}

	for path, html := range served {
		for _, found := range inlineScripts(path, html) {
			t.Errorf("%s is refused by script-src 'self'", found)
		}
	}
}

// swagger-ui ships one HTML document with an inline script, its OAuth2
// redirect page. The policy would leave it dead on arrival, and the API
// declares no OAuth2 flow that could reach it: it is refused.
func TestSwaggerRefusesItsRedirectPage(t *testing.T) {
	if _, shipped := swaggerDocuments(t)["oauth2-redirect.html"]; !shipped {
		t.Skip("this swagger-ui ships no oauth2-redirect.html")
	}
	if answer := swaggerPage(t, "/swagger/oauth2-redirect.html"); answer.Code != http.StatusNotFound {
		t.Fatalf("the redirect page: status %d, want 404 — it carries an inline script, which the policy refuses", answer.Code)
	}
}

// The redirect page under every name it can be asked under. The guard sees
// the path the filesystem would open, cleaned as it cleans it: asked for
// with a trailing slash or a "/./", the page used to be served all the same,
// inline script included. (The reviewer's probe, ported.)
func TestSwaggerRefusesTheRedirectPageUnderEveryAlias(t *testing.T) {
	if _, shipped := swaggerDocuments(t)["oauth2-redirect.html"]; !shipped {
		t.Skip("this swagger-ui ships no oauth2-redirect.html")
	}
	for _, alias := range swaggerAliases("oauth2-redirect.html") {
		t.Run(alias, func(t *testing.T) {
			answer := swaggerPage(t, "/swagger"+alias)
			inline := strings.Contains(answer.Body.String(), "<script")
			if answer.Code == http.StatusOK && inline {
				t.Fatalf("status %d: served the redirect page's inline script", answer.Code)
			}
		})
	}
}
