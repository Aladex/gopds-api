package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- the catalog's book identity, not a security use
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/scanfixture"
	"gopds-api/internal/uploadstore"
	"gopds-api/middlewares"
	"gopds-api/models"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/go-redis/redis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const intakeCSRF = "intake-csrf-token"

// intakeEnv is the intake endpoint behind a real HTTP server (ReadTimeout
// 1 s, as Review Focus 5 asks), on a scratch database, an s3test store and a
// miniredis limiter. The session is a test header: the auth middleware has
// tests of its own.
type intakeEnv struct {
	t      *testing.T
	ctx    context.Context
	db     *pg.DB
	s3     *s3test.Server
	redis  *miniredis.Miniredis
	cfg    config.UploadsConfig
	srv    *httptest.Server
	dir    string
	intake *UploadIntake
	// done is closed-over by the router: it receives once per finished
	// request; bodyReads counts reads of the request body.
	done      chan struct{}
	bodyReads atomic.Int64
}

func newIntakeEnv(t *testing.T) *intakeEnv {
	t.Helper()
	e := &intakeEnv{t: t, ctx: context.Background(), db: scanfixture.ScratchDB(t), s3: s3test.New(t),
		dir: t.TempDir(), done: make(chan struct{}, 16)}
	e.cfg = config.UploadsConfig{Audience: config.UploadsAudienceEveryone, MaxUploadBytes: 8 << 20, DailyPerUser: 20,
		OutstandingPerUser: 20, RetainedBytesPerUser: 1 << 30, GlobalStoredBytes: 50 << 30, GlobalOutstanding: 500,
		GlobalConcurrentIntake: 4, IntakeDir: e.dir, IntakeReadTimeout: 5 * time.Second}
	store, err := miniredis.Run()
	require.NoError(t, err)
	e.redis = store
	client := redis.NewClient(&redis.Options{Addr: store.Addr()})
	middlewares.SetRateLimitRedis(client)
	t.Cleanup(func() {
		middlewares.SetRateLimitRedis(nil)
		_ = client.Close()
		store.Close()
	})
	e.start()
	return e
}

// start serves the routes with the env's current configuration.
func (e *intakeEnv) start() {
	if e.srv != nil {
		e.srv.Close()
	}
	e.intake = NewUploadIntake(e.db, uploadstore.New(e.s3.WriterClient(5*time.Second, uploadstore.Prefix),
		uploadstore.Prefix), &e.cfg)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	group := r.Group("/api/uploads", func(c *gin.Context) {
		id, err := strconv.ParseInt(c.GetHeader("X-Test-User"), 10, 64)
		if err != nil {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("user_id", id)
		c.Request.Body = &countingBody{ReadCloser: c.Request.Body, reads: &e.bodyReads}
		defer func() { e.done <- struct{}{} }()
		c.Next()
	})
	SetupUploadRoutes(group, e.intake)
	e.srv = httptest.NewUnstartedServer(r)
	// The site's own timeouts are short; a slow body must outlast both.
	e.srv.Config.ReadTimeout = time.Second
	e.srv.Config.WriteTimeout = time.Second
	e.srv.Start()
	e.t.Cleanup(e.srv.Close)
}

type countingBody struct {
	io.ReadCloser
	reads *atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.reads.Add(int64(n))
	return n, err
}

func (e *intakeEnv) user(login string, moderator bool) int64 {
	e.t.Helper()
	var id int64
	_, err := e.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login, active)
		VALUES ('x', ?, '', '', ? || '@example.test', false, ?, now(), now(), true) RETURNING id`, login, login, moderator)
	require.NoError(e.t, err)
	return id
}

// intakeResult is one answered upload.
type intakeResult struct {
	status int
	body   map[string]any
	raw    string
}

func (e *intakeEnv) request(user int64, body io.Reader, size int64, header map[string]string) intakeResult {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.ctx, http.MethodPost, e.srv.URL+"/api/uploads", body)
	require.NoError(e.t, err)
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Test-User", strconv.FormatInt(user, 10))
	req.Header.Set("X-Upload-Filename", url.PathEscape("Мастер и Маргарита.fb2"))
	req.Header.Set("X-CSRF-Token", intakeCSRF)
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: intakeCSRF})
	for k, v := range header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(e.t, err)
	out := intakeResult{status: resp.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func (e *intakeEnv) upload(user int64, data []byte) intakeResult {
	e.t.Helper()
	return e.request(user, bytes.NewReader(data), int64(len(data)), nil)
}

func (e *intakeEnv) records(user int64) []models.Upload {
	e.t.Helper()
	var out []models.Upload
	require.NoError(e.t, e.db.Model(&out).Where("uploader_id = ?", user).Order("id").Select())
	return out
}

// tempFiles lists what intake left in its directory.
func (e *intakeEnv) tempFiles() []string {
	e.t.Helper()
	entries, err := os.ReadDir(e.dir)
	require.NoError(e.t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// awaitHandler waits for the handler of the last request to return.
func (e *intakeEnv) awaitHandler() {
	e.t.Helper()
	select {
	case <-e.done:
	case <-time.After(10 * time.Second):
		e.t.Fatal("the handler did not return")
	}
}

func (e *intakeEnv) abuses(user int64) int {
	e.t.Helper()
	members, err := e.redis.ZMembers("upload_rl:abuse:" + strconv.FormatInt(user, 10))
	if errors.Is(err, miniredis.ErrKeyNotFound) {
		return 0
	}
	require.NoError(e.t, err)
	return len(members)
}

func fb2Body(title string) []byte {
	return []byte(`<?xml version="1.0" encoding="utf-8"?><FictionBook><description><title-info><book-title>` + title +
		`</book-title></title-info></description><body><p>text</p></body></FictionBook>`)
}

// slowReader gives its bytes at a rate of chunk bytes per pause, however
// small the reads the transport makes.
type slowReader struct {
	left  int64
	chunk int64
	pause time.Duration
}

func (r *slowReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), r.chunk, r.left)
	time.Sleep(time.Duration(int64(r.pause) * n / r.chunk))
	for i := range p[:n] {
		p[i] = 'a'
	}
	r.left -= n
	return int(n), nil
}

// A 4 MiB body trickled over two seconds is received and answered although
// the server's own read and write timeouts are one second: intake sets its
// own deadlines.
func TestIntakeSlowBodyWithinDeadline(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("slow", false)
	head := fb2Body("Медленно")
	size := int64(4 << 20)
	body := io.MultiReader(bytes.NewReader(head), &slowReader{left: size - int64(len(head)), chunk: 256 << 10,
		pause: 125 * time.Millisecond})
	got := e.request(u, body, size, nil)
	require.Equal(t, http.StatusAccepted, got.status, got.raw)
	assert.Equal(t, "processing", got.body["status"])
	recs := e.records(u)
	require.Len(t, recs, 1)
	assert.Equal(t, models.UploadProcessing, recs[0].Status)
	assert.Equal(t, size, recs[0].OriginalSize)
	assert.Equal(t, recs[0].PublicID.String(), got.body["id"])
}

// A client that goes away mid-body frees its slot at once and spends one of
// its failed attempts; nothing is recorded or stored.
func TestIntakeAbortedBodyReleasesSlot(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("aborts", false)
	conn, err := (&net.Dialer{}).DialContext(e.ctx, "tcp", e.srv.Listener.Addr().String())
	require.NoError(t, err)
	header := "POST /api/uploads HTTP/1.1\r\nHost: test\r\nContent-Type: application/octet-stream\r\n" +
		"Content-Length: 4194304\r\nX-Test-User: " + strconv.FormatInt(u, 10) + "\r\nX-Upload-Filename: a.fb2\r\n" +
		"X-CSRF-Token: " + intakeCSRF + "\r\nCookie: csrf_token=" + intakeCSRF + "\r\n\r\n"
	_, err = conn.Write([]byte(header))
	require.NoError(t, err)
	_, err = conn.Write(append(fb2Body("Обрыв"), bytes.Repeat([]byte("a"), 1<<20)...))
	require.NoError(t, err)
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, conn.Close())
	e.awaitHandler()

	slot, verdict, err := middlewares.ReserveUploadSlot(u, e.cfg.GlobalConcurrentIntake)
	require.NoError(t, err)
	require.Empty(t, verdict, "the aborted upload still holds its slot")
	require.NoError(t, slot.Release(false))
	assert.Equal(t, 1, e.abuses(u))
	assert.Empty(t, e.records(u))
	assert.Empty(t, e.s3.Writes())
	assert.Empty(t, e.tempFiles())
}

// repeatReader is n bytes of one byte, produced without holding them.
type repeatReader struct{ left int64 }

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), r.left)
	for i := range p[:n] {
		p[i] = 'a'
	}
	r.left -= n
	return int(n), nil
}

// A body over the cap is 413 and leaves nothing: by its declared length
// before it is read, and by counting when none is declared. Intake streams
// the body to disk, so its heap stays far below the body.
func TestIntakeOverCap(t *testing.T) {
	e := newIntakeEnv(t)
	e.cfg.MaxUploadBytes = 32 << 20
	e.start()
	u := e.user("big", false)
	over := e.cfg.MaxUploadBytes + 1

	got := e.request(u, io.MultiReader(bytes.NewReader(fb2Body("Большая")), &repeatReader{left: over}),
		over+int64(len(fb2Body("Большая"))), nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, got.status, got.raw)
	e.awaitHandler()
	assert.Zero(t, e.bodyReads.Load(), "a declared length over the cap was read")

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got = e.request(u, io.NopCloser(io.MultiReader(bytes.NewReader(fb2Body("Большая")), &repeatReader{left: over})), -1, nil)
	runtime.ReadMemStats(&after)
	require.Equal(t, http.StatusRequestEntityTooLarge, got.status, got.raw)
	e.awaitHandler()
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(e.cfg.MaxUploadBytes/2),
		"receiving the body allocated as much as the body")
	assert.Empty(t, e.tempFiles())
	assert.Empty(t, e.records(u))
	assert.Equal(t, 2, e.abuses(u))
}

// Without a declared length the cap is counted while the body streams; the
// temporary file is removed and the slot is free again.
func TestIntakeChunkedOverCap(t *testing.T) {
	e := newIntakeEnv(t)
	e.cfg.MaxUploadBytes = 1 << 20
	e.start()
	u := e.user("chunked", false)
	got := e.request(u, io.NopCloser(io.MultiReader(bytes.NewReader(fb2Body("Без длины")),
		&repeatReader{left: 2 << 20})), -1, nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, got.status, got.raw)
	e.awaitHandler()
	assert.Empty(t, e.tempFiles())
	assert.Empty(t, e.records(u))
	assert.Empty(t, e.s3.Writes())
	slot, verdict, err := middlewares.ReserveUploadSlot(u, e.cfg.GlobalConcurrentIntake)
	require.NoError(t, err)
	require.Empty(t, verdict)
	require.NoError(t, slot.Release(false))
}

// A user's second upload while the first is still arriving is 429 busy.
func TestIntakeOneInFlightPerUser(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("eager", false)
	head := fb2Body("Первая")
	size := int64(2 << 20)
	var wg sync.WaitGroup
	wg.Add(1)
	var first intakeResult
	go func() {
		defer wg.Done()
		first = e.request(u, io.MultiReader(bytes.NewReader(head), &slowReader{left: size - int64(len(head)),
			chunk: 128 << 10, pause: 100 * time.Millisecond}), size, nil)
	}()
	time.Sleep(500 * time.Millisecond)
	second := e.upload(u, fb2Body("Вторая"))
	assert.Equal(t, http.StatusTooManyRequests, second.status, second.raw)
	assert.Equal(t, middlewares.UploadSlotBusy, second.body["error"])
	wg.Wait()
	assert.Equal(t, http.StatusAccepted, first.status, first.raw)
}

// Without the limiter's store intake refuses at once, before it reads a
// byte of the body.
func TestIntakeRedisDownFailsClosed(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("closed", false)
	e.redis.Close()
	got := e.upload(u, fb2Body("Закрыто"))
	e.awaitHandler()
	assert.Equal(t, http.StatusServiceUnavailable, got.status, got.raw)
	assert.Zero(t, e.bodyReads.Load(), "the body was read before the slot was refused")
	assert.Empty(t, e.records(u))
}

// Bytes a visible catalog book already has are not taken: the answer names
// the book.
func TestIntakeExistingCatalogBook(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("reader", false)
	data := fb2Body("Уже есть")
	sum := md5.Sum(data) // #nosec G401 -- the catalog's book identity
	var book int64
	_, err := e.db.QueryOne(pg.Scan(&book), `INSERT INTO opds_catalog_book (filename, path, format, registerdate,
		docdate, lang, title, annotation, cover, approved, md5, duplicate_hidden)
		VALUES ('b.fb2', 'a.zip', 'fb2', now(), '', 'ru', 'Уже есть', '', false, true, ?, false) RETURNING id`,
		hex.EncodeToString(sum[:]))
	require.NoError(t, err)
	got := e.upload(u, data)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, "exists", got.body["result"])
	assert.EqualValues(t, book, got.body["book_id"])
	assert.Empty(t, e.records(u))
	assert.Empty(t, e.s3.Writes())
}

// The uploader's own earlier upload of the same bytes blocks a new one while
// it is pending, approving, approved or rejected; once withdrawn the bytes
// are taken again as a new upload.
func TestIntakeOwnDuplicate(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("again", false)
	data := fb2Body("Дважды")
	first := e.upload(u, data)
	require.Equal(t, http.StatusAccepted, first.status, first.raw)
	_, err := e.db.Exec(`UPDATE book_upload SET status = 'pending', sent_gen = 1 WHERE uploader_id = ?`, u)
	require.NoError(t, err)
	got := e.upload(u, data)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, "exists_upload", got.body["result"])
	assert.Equal(t, first.body["id"], got.body["upload_id"])
	_, err = e.db.Exec(`UPDATE book_upload SET status = 'withdrawn' WHERE uploader_id = ?`, u)
	require.NoError(t, err)
	again := e.upload(u, data)
	require.Equal(t, http.StatusAccepted, again.status, again.raw)
	assert.NotEqual(t, first.body["id"], again.body["id"])
	assert.Len(t, e.records(u), 2)
}

// Another user's upload of the same bytes is not revealed: the answer is a
// fresh upload's; only the record keeps the link, for moderators.
func TestIntakeOtherUsersDuplicateIsNotRevealed(t *testing.T) {
	e := newIntakeEnv(t)
	first, second := e.user("first", false), e.user("second", false)
	data := fb2Body("Общая")
	a := e.upload(first, data)
	require.Equal(t, http.StatusAccepted, a.status, a.raw)
	_, err := e.db.Exec(`UPDATE book_upload SET status = 'pending', sent_gen = 1 WHERE uploader_id = ?`, first)
	require.NoError(t, err)
	b := e.upload(second, data)
	require.Equal(t, http.StatusAccepted, b.status, b.raw)
	assert.Len(t, b.body, 2, "the answer has other fields than a fresh upload's: %s", b.raw)
	assert.Equal(t, "processing", b.body["status"])
	assert.NotContains(t, b.raw, a.body["id"])
	recs := e.records(second)
	require.Len(t, recs, 1)
	firstRec := e.records(first)[0]
	require.NotNil(t, recs[0].SameFileUploadID)
	assert.Equal(t, firstRec.ID, *recs[0].SameFileUploadID)
}

// Intake parses nothing: a book of a million nested elements is taken as
// fast as its bytes arrive, and the handler's file imports no parser.
func TestIntakeNeverParses(t *testing.T) {
	e := newIntakeEnv(t)
	e.cfg.MaxUploadBytes = 64 << 20
	e.start()
	u := e.user("deep", false)
	var deep bytes.Buffer
	deep.WriteString(`<?xml version="1.0"?><FictionBook>`)
	deep.WriteString(strings.Repeat("<p>", 1_000_000))
	deep.WriteString(strings.Repeat("</p>", 1_000_000))
	deep.WriteString(`</FictionBook>`)
	start := time.Now()
	got := e.upload(u, deep.Bytes())
	elapsed := time.Since(start)
	require.Equal(t, http.StatusAccepted, got.status, got.raw)
	assert.Less(t, elapsed, time.Second)

	file, err := parser.ParseFile(token.NewFileSet(), "upload_intake.go", nil, parser.ImportsOnly)
	require.NoError(t, err)
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		for _, forbidden := range []string{"encoding/xml", "archive/zip", "gopds-api/internal/parser",
			"gopds-api/internal/converter", "gopds-api/internal/epub2fb2", "gopds-api/internal/uploadgate",
			"gopds-api/internal/fb2sanitize", "gopds-api/services"} {
			assert.NotEqual(t, forbidden, path, "intake imports a parser")
		}
	}
}

// With uploads off nobody may upload; the route answers as if it did not
// exist.
func TestIntakeAudienceOff(t *testing.T) {
	e := newIntakeEnv(t)
	e.cfg.Audience = config.UploadsAudienceOff
	e.start()
	u := e.user("off", true)
	got := e.upload(u, fb2Body("Выключено"))
	assert.Equal(t, http.StatusNotFound, got.status, got.raw)
	assert.Empty(t, e.records(u))
}

// With uploads for moderators, a reader's upload is 404 and a moderator's is
// taken. The flag is read from the database, not the session.
func TestIntakeAudienceModerators(t *testing.T) {
	e := newIntakeEnv(t)
	e.cfg.Audience = config.UploadsAudienceModerators
	e.start()
	reader, moderator := e.user("reader", false), e.user("moderator", true)
	got := e.upload(reader, fb2Body("Читатель"))
	assert.Equal(t, http.StatusNotFound, got.status, got.raw)
	got = e.upload(moderator, fb2Body("Модератор"))
	assert.Equal(t, http.StatusAccepted, got.status, got.raw)
}

// Each quota answers with its class, before the body is read.
func TestIntakeQuotaClasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tune   func(*config.UploadsConfig)
		status int
		class  string
	}{
		{"daily", func(c *config.UploadsConfig) { c.DailyPerUser = 1 }, http.StatusTooManyRequests, "quota_daily"},
		{"outstanding", func(c *config.UploadsConfig) { c.OutstandingPerUser = 1 }, http.StatusTooManyRequests,
			"quota_outstanding"},
		{"bytes", func(c *config.UploadsConfig) { c.RetainedBytesPerUser = c.MaxUploadBytes + 1 },
			http.StatusInsufficientStorage, "quota_bytes"},
		{"intake closed", func(c *config.UploadsConfig) { c.GlobalOutstanding = 1 }, http.StatusInsufficientStorage,
			"intake_closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newIntakeEnv(t)
			tc.tune(&e.cfg)
			e.start()
			u := e.user("quota", false)
			first := e.upload(u, fb2Body("Первая"))
			require.Equal(t, http.StatusAccepted, first.status, first.raw)
			reads := e.bodyReads.Load()
			got := e.upload(u, fb2Body("Вторая"))
			e.awaitHandler()
			e.awaitHandler()
			assert.Equal(t, tc.status, got.status, got.raw)
			assert.Equal(t, tc.class, got.body["error"])
			assert.Equal(t, reads, e.bodyReads.Load(), "the body was read before the quota refused it")
		})
	}
}

// A state-changing upload needs the CSRF header.
func TestIntakeCSRF(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("csrf", false)
	data := fb2Body("CSRF")
	got := e.request(u, bytes.NewReader(data), int64(len(data)), map[string]string{"X-CSRF-Token": ""})
	assert.Equal(t, http.StatusForbidden, got.status, got.raw)
	assert.Empty(t, e.records(u))
}

func zipOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range entries {
		var w io.Writer
		var err error
		if entry[0] == "mimetype" {
			w, err = zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
		} else {
			w, err = zw.Create(entry[0])
		}
		require.NoError(t, err)
		_, err = w.Write([]byte(entry[1]))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// The kind is a routing hint from the first bytes: an EPUB's stored
// mimetype entry, any other zip, an XML or FictionBook start after an
// optional BOM; anything else is 415.
func TestIntakeKinds(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("kinds", false)
	for i, tc := range []struct {
		data []byte
		kind models.UploadKind
	}{
		{zipOf(t, [2]string{"mimetype", "application/epub+zip"}, [2]string{"OEBPS/a.xhtml", "<html/>"}), models.UploadKindEPUB},
		{zipOf(t, [2]string{"book.fb2", string(fb2Body("Zip"))}), models.UploadKindFB2Zip},
		{zipOf(t, [2]string{"mimetype", "application/zip"}), models.UploadKindFB2Zip},
		{append([]byte("\xef\xbb\xbf"), fb2Body("BOM")...), models.UploadKindFB2},
		{[]byte(`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><body/></FictionBook>`), models.UploadKindFB2},
	} {
		got := e.upload(u, tc.data)
		require.Equal(t, http.StatusAccepted, got.status, "case %d: %s", i, got.raw)
		recs := e.records(u)
		assert.Equal(t, tc.kind, recs[len(recs)-1].Kind, "case %d", i)
	}
	for _, data := range [][]byte{[]byte("%PDF-1.7"), []byte("  <?xml"), []byte("MZ")} {
		got := e.upload(u, data)
		assert.Equal(t, http.StatusUnsupportedMediaType, got.status, got.raw)
		assert.Equal(t, "unsupported_format", got.body["error"])
	}
	assert.Len(t, e.records(u), 5)
	assert.Empty(t, e.tempFiles())
}

// The file name is display text: percent-decoded, at most 255 bytes,
// reduced to letters, digits and . - _ and spaces.
func TestIntakeFilename(t *testing.T) {
	e := newIntakeEnv(t)
	u := e.user("names", false)
	got := e.request(u, bytes.NewReader(fb2Body("Имя")), int64(len(fb2Body("Имя"))),
		map[string]string{"X-Upload-Filename": url.PathEscape("../<script>Мастер_и-Маргарита 2.fb2")})
	require.Equal(t, http.StatusAccepted, got.status, got.raw)
	assert.Equal(t, "..scriptМастер_и-Маргарита 2.fb2", e.records(u)[0].OriginalName)
	long := url.PathEscape(strings.Repeat("я", 128))
	got = e.request(u, bytes.NewReader(fb2Body("Длинное")), int64(len(fb2Body("Длинное"))),
		map[string]string{"X-Upload-Filename": long})
	assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
	assert.Equal(t, "bad_filename", got.body["error"])
}

// An upload's status is its uploader's; anyone else, or a malformed id, gets
// 404.
func TestIntakeStatus(t *testing.T) {
	e := newIntakeEnv(t)
	owner, other := e.user("owner", false), e.user("other", false)
	created := e.upload(owner, fb2Body("Статус"))
	require.Equal(t, http.StatusAccepted, created.status, created.raw)
	_, err := e.db.Exec(`UPDATE book_upload SET status = 'failed', error_class = 'drm' WHERE uploader_id = ?`, owner)
	require.NoError(t, err)
	get := func(user int64, id string) intakeResult {
		req, reqErr := http.NewRequestWithContext(e.ctx, http.MethodGet, e.srv.URL+"/api/uploads/"+id+"/status", http.NoBody)
		require.NoError(t, reqErr)
		req.Header.Set("X-Test-User", strconv.FormatInt(user, 10))
		resp, doErr := http.DefaultClient.Do(req)
		require.NoError(t, doErr)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		out := intakeResult{status: resp.StatusCode, raw: string(raw)}
		_ = json.Unmarshal(raw, &out.body)
		return out
	}
	id := fmt.Sprint(created.body["id"])
	got := get(owner, id)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, map[string]any{"status": "failed", "error_class": "drm"}, got.body)
	assert.Equal(t, http.StatusNotFound, get(other, id).status)
	assert.Equal(t, http.StatusNotFound, get(owner, "not-a-uuid").status)
}
