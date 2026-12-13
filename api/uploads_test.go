package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	pngenc "image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/email"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/scanfixture"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"
	"gopds-api/services/kindlesend"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const uploadsCSRF = "uploads-csrf-token"

// uploadsEnv serves the uploader and moderation routes on a scratch
// database and an s3test store. The session is test headers (the auth and
// moderator middlewares have tests of their own): X-Test-User is the user,
// X-Test-Moderator and X-Test-Super the token's claims; without a user the
// request is refused as the real session refuses it, 401.
type uploadsEnv struct {
	t      *testing.T
	ctx    context.Context
	db     *pg.DB
	s3     *s3test.Server
	store  *uploadstore.Store
	cfg    config.UploadsConfig
	router *gin.Engine
	h      *UploadsAPI
	// preview reads uploads; nil until withPreview.
	preview UploadPreviewService
	// mailed are the Kindle deliveries the fake relay took.
	mu     sync.Mutex
	mailed []email.KindleDelivery
}

// actor is who asks: a user with the token's claims, or nobody.
type actor struct {
	id        int64
	moderator bool
	superuser bool
	anonymous bool
}

func newUploadsEnv(t *testing.T) *uploadsEnv {
	t.Helper()
	e := &uploadsEnv{t: t, ctx: context.Background(), db: scanfixture.ScratchDB(t), s3: s3test.New(t)}
	e.store = uploadstore.New(e.s3.WriterClient(5*time.Second, uploadstore.Prefix), uploadstore.Prefix)
	e.cfg = config.UploadsConfig{Audience: config.UploadsAudienceEveryone}
	viper.Set("kindle.sender_domain", "booksdump.test")
	t.Cleanup(func() { viper.Set("kindle.sender_domain", "") })
	_, err := e.db.Exec(`INSERT INTO opds_catalog_genre (genre) VALUES ('sf') ON CONFLICT DO NOTHING`)
	require.NoError(t, err)
	e.start()
	return e
}

// kindleSender is the env's Kindle sender: a queue of its own, every reader
// with a Kindle address, and a relay that keeps what it is given.
func (e *uploadsEnv) kindleSender() *kindlesend.Sender {
	return &kindlesend.Sender{
		Queue: kindlesend.NewQueue(kindlesend.Concurrency, kindlesend.Admission),
		Target: func(userID int64) (database.KindleTarget, error) {
			return database.KindleTarget{Email: fmt.Sprintf("reader%d@kindle.com", userID), SenderID: "s" +
				strconv.FormatInt(userID, 10)}, nil
		},
		Mail: func(d email.KindleDelivery) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.mailed = append(e.mailed, d)
			return nil
		},
	}
}

func (e *uploadsEnv) start() {
	e.h = NewUploadsAPI(e.db, e.store, &e.cfg, e.kindleSender(), e.preview)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	session := func(c *gin.Context) {
		id, err := strconv.ParseInt(c.GetHeader("X-Test-User"), 10, 64)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "required_token"})
			return
		}
		c.Set("user_id", id)
		c.Set("is_moderator", c.GetHeader("X-Test-Moderator") == "1")
		c.Set("is_superuser", c.GetHeader("X-Test-Super") == "1")
		c.Next()
	}
	moderator := func(c *gin.Context) {
		if !c.GetBool("is_moderator") {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		c.Next()
	}
	SetupUploadOwnerRoutes(r.Group("/api/uploads", session), e.h)
	SetupUploadModerationRoutes(r.Group("/api/moderation/uploads", session, moderator), e.h)
	// The intake status route is the uploader's polling.
	intake := NewUploadIntake(e.db, e.store, &e.cfg)
	r.GET("/api/uploads/:id/status", session, intake.Status)
	e.router = r
}

func (e *uploadsEnv) user(login string, moderator bool) int64 {
	e.t.Helper()
	var id int64
	_, err := e.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login, active)
		VALUES ('x', ?, '', '', ? || '@example.test', false, ?, now(), now(), true) RETURNING id`, login, login, moderator)
	require.NoError(e.t, err)
	return id
}

// response is one answered request.
type response struct {
	status int
	header http.Header
	body   []byte
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(r.body, &out), string(r.body))
	return out
}

func (e *uploadsEnv) do(method, path string, who actor, body any, header map[string]string) response {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(e.t, err)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if !who.anonymous {
		req.Header.Set("X-Test-User", strconv.FormatInt(who.id, 10))
		if who.moderator || who.superuser {
			req.Header.Set("X-Test-Moderator", "1")
		}
		if who.superuser {
			req.Header.Set("X-Test-Super", "1")
		}
	}
	req.Header.Set("X-CSRF-Token", uploadsCSRF)
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: uploadsCSRF})
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return response{status: w.Code, header: w.Header(), body: w.Body.Bytes()}
}

// artifactBytes is the content seeded for one artifact of one upload.
func artifactBytes(id uuid.UUID, kind models.UploadObjectKind) []byte {
	if kind == models.UploadObjectConvertedFB2 || kind == models.UploadObjectSentFB2 {
		return previewFB2(string(kind) + " " + id.String())
	}
	return []byte(fmt.Sprintf("%s of %s, padded to have a few bytes to range over", kind, id))
}

// seed writes an upload of owner in status, with its original and, where
// the status has them, its converted and sent artifacts committed and in
// the store. owner 0 is a deleted account.
func (e *uploadsEnv) seed(owner int64, status models.UploadStatus) *models.Upload {
	e.t.Helper()
	sha := sha256.Sum256([]byte(uuid.NewString()))
	extracted := models.UploadMetadata{Title: "Мастер и Маргарита", Lang: "ru", Genres: []string{"sf"},
		Authors: []models.UploadPerson{{First: "Михаил", Last: "Булгаков"}}}
	hasSent := status != models.UploadDraft && status != models.UploadProcessing && status != models.UploadFailed
	// A deleted account's upload is written as someone's, then let go.
	uploader := owner
	if owner == 0 {
		uploader = e.user("deleted"+uuid.NewString()[:8], false)
	}
	up := &models.Upload{}
	_, err := e.db.QueryOne(up, `INSERT INTO book_upload (uploader_id, status, original_name, kind, original_size,
			original_sha256, original_md5, extracted_meta, similar_books, report)
		VALUES (?, 'draft', 'master.epub', 'epub', 1234, ?, 'md5', ?, '[]', '{"dropped_images": ["cover.svg"]}')
		RETURNING *`, uploader, sha[:], &extracted)
	require.NoError(e.t, err)
	e.object(up, models.UploadObjectOriginal, 0, []byte("the uploaded bytes"))
	// As the coordinator writes them: every object has a generation of its
	// own, and the FB2's names the artifact set its attempt wrote. A dead
	// attempt's EPUB stays behind, written and never committed.
	e.object(up, models.UploadObjectConvertedEPUB, 1, []byte("a dead attempt's converted_epub"))
	converted := e.object(up, models.UploadObjectConvertedFB2, 2, artifactBytes(up.PublicID, models.UploadObjectConvertedFB2))
	for _, kind := range []models.UploadObjectKind{models.UploadObjectConvertedEPUB, models.UploadObjectConvertedMOBI} {
		e.object(up, kind, 2, artifactBytes(up.PublicID, kind))
	}
	_, err = e.db.Exec(`UPDATE book_upload SET converted_gen = ? WHERE id = ?`, converted, up.ID)
	require.NoError(e.t, err)
	if hasSent {
		sent := e.object(up, models.UploadObjectSentFB2, 3, artifactBytes(up.PublicID, models.UploadObjectSentFB2))
		for _, kind := range []models.UploadObjectKind{models.UploadObjectSentEPUB, models.UploadObjectSentMOBI} {
			e.object(up, kind, 3, artifactBytes(up.PublicID, kind))
		}
		sentSHA := sha256.Sum256(artifactBytes(up.PublicID, models.UploadObjectSentFB2))
		_, err = e.db.Exec(`UPDATE book_upload SET sent_gen = ?, sent_sha256 = ?, served_md5 = 'served',
			edited_meta = extracted_meta, final_meta = extracted_meta, sent_at = now() WHERE id = ?`,
			sent, sentSHA[:], up.ID)
		require.NoError(e.t, err)
	}
	// Only the decided statuses carry a decision.
	if decided := map[models.UploadStatus]bool{models.UploadApproving: true, models.UploadApproved: true,
		models.UploadApprovalFailed: true, models.UploadRejected: true}; decided[status] {
		_, err = e.db.Exec(`UPDATE book_upload SET decided_sha256 = sent_sha256, decided_at = now(),
			decided_by_name = 'moderator', decision_reason = CASE WHEN ? = 'rejected' THEN 'Плохой скан' END
			WHERE id = ?`, string(status), up.ID)
		require.NoError(e.t, err)
	}
	_, err = e.db.Exec(`UPDATE book_upload SET status = ? WHERE id = ?`, string(status), up.ID)
	require.NoError(e.t, err)
	if owner == 0 {
		_, err = e.db.Exec(`UPDATE book_upload SET uploader_id = NULL WHERE id = ?`, up.ID)
		require.NoError(e.t, err)
	}
	return e.reload(up)
}

// object stores one committed object of attempt (0: the original, no
// attempt; 1: a dead attempt, whose object is written and never committed)
// under a generation of its own, and returns the generation.
func (e *uploadsEnv) object(up *models.Upload, kind models.UploadObjectKind, attempt int, data []byte) int64 {
	e.t.Helper()
	var gen int64
	_, err := e.db.QueryOne(pg.Scan(&gen), `SELECT nextval('book_upload_generation_seq')`)
	require.NoError(e.t, err)
	var attemptNo any
	state := "committed"
	if attempt > 0 {
		attemptNo = attempt
		_, err = e.db.Exec(`INSERT INTO book_upload_attempt (upload_id, attempt_no, stage, finished_at, outcome)
			VALUES (?, ?, 'process', now(), 'done') ON CONFLICT DO NOTHING`, up.ID, attempt)
		require.NoError(e.t, err)
	}
	if attempt == 1 {
		state = "written"
	}
	name := uploadstore.ObjectName(up.PublicID, gen, kind)
	sum := sha256.Sum256(data)
	_, err = e.db.Exec(`INSERT INTO book_upload_object (upload_id, kind, generation, object_key, reserved_bytes,
			size, sha256, state, attempt_no, write_started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, now())`, up.ID, string(kind), gen, name, len(data), len(data), sum[:],
		state, attemptNo)
	require.NoError(e.t, err)
	e.s3.Put(uploadstore.Prefix+name, data)
	return gen
}

func (e *uploadsEnv) reload(up *models.Upload) *models.Upload {
	e.t.Helper()
	fresh := &models.Upload{}
	require.NoError(e.t, e.db.Model(fresh).Where("id = ?", up.ID).Select())
	return fresh
}

// uploadRoute is one uploader route of the matrix.
type uploadRoute struct {
	name   string
	method string
	path   func(id string) string
	body   any
	header map[string]string
}

func ownerRoutes() []uploadRoute {
	form := map[string]any{"meta": map[string]any{"title": "Мастер и Маргарита (исправлено)", "lang": "ru",
		"authors": []map[string]string{{"first": "Михаил", "last": "Булгаков"}}}, "other_edition": true}
	return []uploadRoute{
		{name: "detail", method: http.MethodGet, path: func(id string) string { return "/api/uploads/" + id }},
		{name: "send", method: http.MethodPost, path: func(id string) string { return "/api/uploads/" + id + "/send" },
			body: form},
		{name: "withdraw", method: http.MethodPost,
			path: func(id string) string { return "/api/uploads/" + id + "/withdraw" }},
		{name: "file GET", method: http.MethodGet,
			path: func(id string) string { return "/api/uploads/" + id + "/file/epub" }},
		{name: "file HEAD", method: http.MethodHead,
			path: func(id string) string { return "/api/uploads/" + id + "/file/epub" }},
		{name: "file range", method: http.MethodGet,
			path:   func(id string) string { return "/api/uploads/" + id + "/file/epub" },
			header: map[string]string{"Range": "bytes=2-9"}},
		{name: "status", method: http.MethodGet, path: func(id string) string { return "/api/uploads/" + id + "/status" }},
		{name: "kindle", method: http.MethodPost,
			path: func(id string) string { return "/api/uploads/" + id + "/kindle" }},
	}
}

// ownerExpects is the design's matrix for the owner: what each route answers
// on an upload of each status.
var ownerExpects = map[string]map[models.UploadStatus]int{
	"detail":     {models.UploadDraft: 200, models.UploadPending: 200, models.UploadRejected: 200, models.UploadWithdrawn: 200},
	"send":       {models.UploadDraft: 200, models.UploadPending: 409, models.UploadRejected: 409, models.UploadWithdrawn: 409},
	"withdraw":   {models.UploadDraft: 200, models.UploadPending: 200, models.UploadRejected: 409, models.UploadWithdrawn: 409},
	"file GET":   {models.UploadDraft: 200, models.UploadPending: 200, models.UploadRejected: 404, models.UploadWithdrawn: 404},
	"file HEAD":  {models.UploadDraft: 200, models.UploadPending: 200, models.UploadRejected: 404, models.UploadWithdrawn: 404},
	"file range": {models.UploadDraft: 206, models.UploadPending: 206, models.UploadRejected: 404, models.UploadWithdrawn: 404},
	"status":     {models.UploadDraft: 200, models.UploadPending: 200, models.UploadRejected: 200, models.UploadWithdrawn: 200},
	"kindle":     {models.UploadDraft: 200, models.UploadPending: 200, models.UploadRejected: 404, models.UploadWithdrawn: 404},
}

// The design's matrix: the owner reads and acts on their own upload by its
// status; another user, a moderator and a superuser get the very answer a
// missing id gets on every uploader route, list included (it lists only the
// caller's own); nobody signed in gets 401.
func TestUploadAuthorizationMatrix(t *testing.T) {
	e := newUploadsEnv(t)
	owner, other := e.user("owner", false), e.user("other", false)
	mod, super := e.user("moderator", true), e.user("superuser", false)
	actors := map[string]actor{"owner": {id: owner}, "other user": {id: other}, "moderator": {id: mod, moderator: true},
		"superuser": {id: super, superuser: true}, "anonymous": {anonymous: true}}
	statuses := []models.UploadStatus{models.UploadDraft, models.UploadPending, models.UploadRejected,
		models.UploadWithdrawn}
	missing := map[string]response{}
	for _, route := range ownerRoutes() {
		missing[route.name] = e.do(route.method, route.path(uuid.NewString()), actor{id: owner}, route.body, route.header)
		require.Equal(t, http.StatusNotFound, missing[route.name].status, "%s of a missing id", route.name)
	}
	for name, who := range actors {
		for _, status := range statuses {
			for _, route := range ownerRoutes() {
				up := e.seed(owner, status)
				got := e.do(route.method, route.path(up.PublicID.String()), who, route.body, route.header)
				cell := fmt.Sprintf("%s × %s × %s", name, route.name, status)
				switch name {
				case "owner":
					assert.Equal(t, ownerExpects[route.name][status], got.status, "%s: %s", cell, got.body)
				case "anonymous":
					assert.Equal(t, http.StatusUnauthorized, got.status, cell)
				default:
					assert.Equal(t, http.StatusNotFound, got.status, cell)
					assert.Equal(t, string(missing[route.name].body), string(got.body), "%s: the body of a missing id", cell)
					assert.Equal(t, status, e.reload(up).Status, "%s changed the record", cell)
				}
			}
			up := e.seed(owner, status)
			list := e.do(http.MethodGet, "/api/uploads", who, nil, nil)
			if name == "anonymous" {
				assert.Equal(t, http.StatusUnauthorized, list.status)
				continue
			}
			require.Equal(t, http.StatusOK, list.status, string(list.body))
			assert.Equal(t, name == "owner", strings.Contains(string(list.body), up.PublicID.String()),
				"%s × list × %s", name, status)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, d := range e.mailed {
		assert.Equal(t, fmt.Sprintf("reader%d@kindle.com", owner), d.To, "a Kindle mail went to someone else")
	}
}

// uploadKeys lists the keys of a JSON object, sorted.
func uploadKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The owner's view carries the allowlisted keys and nothing else: no
// storage names, report, other uploads, hashes or moderator names.
func TestOwnerViewHasNoModeratorFields(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	allow := []string{"can_edit", "can_read", "can_withdraw", "catalog_book_id", "created_at", "error_class", "id",
		"kind", "meta", "original_name", "reason", "similar_books", "status"}
	for _, status := range []models.UploadStatus{models.UploadDraft, models.UploadPending, models.UploadRejected,
		models.UploadApprovalFailed} {
		up := e.seed(owner, status)
		other := e.seed(e.user("first"+string(status), false), models.UploadDraft)
		_, err := e.db.Exec(`UPDATE book_upload SET same_file_upload_id = ?, error_class = 'scan_failed'
			WHERE id = ? AND status = 'approval_failed'`, other.ID, up.ID)
		require.NoError(t, err)
		detail := e.do(http.MethodGet, "/api/uploads/"+up.PublicID.String(), actor{id: owner}, nil, nil)
		require.Equal(t, http.StatusOK, detail.status)
		body := detail.json(t)
		assert.Equal(t, allow, uploadKeys(body), "%s detail", status)
		raw := string(detail.body)
		for _, secret := range []string{other.PublicID.String(), "uploads/", "dropped_images", "moderator", "served",
			"scan_failed"} {
			assert.NotContains(t, raw, secret, "%s detail", status)
		}
		list := e.do(http.MethodGet, "/api/uploads", actor{id: owner}, nil, nil)
		require.Equal(t, http.StatusOK, list.status)
		var page struct {
			Uploads []map[string]any `json:"uploads"`
		}
		require.NoError(t, json.Unmarshal(list.body, &page))
		require.NotEmpty(t, page.Uploads)
		for _, item := range page.Uploads {
			assert.Equal(t, allow, uploadKeys(item), "%s list item", status)
		}
		if status == models.UploadApprovalFailed {
			assert.Equal(t, "pending", body["status"], "a failed publish is still pending to the uploader")
		}
		if status == models.UploadRejected {
			assert.Equal(t, "Плохой скан", body["reason"])
		}
	}
}

// User B's range request for A's upload is a 404 and reads no byte of the
// store, the same as for an id that does not exist; A's range request reads
// exactly the range.
func TestFileRangeTwoUsers(t *testing.T) {
	e := newUploadsEnv(t)
	a, b := e.user("alice", false), e.user("bob", false)
	up := e.seed(a, models.UploadPending)
	path := "/api/uploads/" + up.PublicID.String() + "/file/epub"
	e.s3.Reset()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		got := e.do(method, path, actor{id: b}, nil, map[string]string{"Range": "bytes=0-4"})
		assert.Equal(t, http.StatusNotFound, got.status, method)
		assert.NotContains(t, string(got.body), "sent_epub", method)
		assert.Empty(t, got.header.Get("Content-Range"), method)
	}
	assert.Zero(t, e.s3.Requests(), "the store was read for another user's upload")

	whole := artifactBytes(up.PublicID, models.UploadObjectSentEPUB)
	got := e.do(http.MethodGet, path, actor{id: a}, nil, map[string]string{"Range": "bytes=2-9"})
	require.Equal(t, http.StatusPartialContent, got.status, string(got.body))
	assert.Equal(t, string(whole[2:10]), string(got.body))
	assert.Equal(t, fmt.Sprintf("bytes 2-9/%d", len(whole)), got.header.Get("Content-Range"))
	assert.Equal(t, "8", got.header.Get("Content-Length"))
	assert.Equal(t, "nosniff", got.header.Get("X-Content-Type-Options"))
	assert.Contains(t, got.header.Get("Cache-Control"), "private")
	assert.Contains(t, got.header.Get("Cache-Control"), "no-store")
	assert.Contains(t, got.header.Get("Content-Disposition"), "attachment")
	assert.Contains(t, got.header.Get("Content-Disposition"), `filename="master_i_margarita.epub"`)

	head := e.do(http.MethodHead, path, actor{id: a}, nil, nil)
	require.Equal(t, http.StatusOK, head.status)
	assert.Empty(t, head.body)
	assert.Equal(t, strconv.Itoa(len(whole)), head.header.Get("Content-Length"))
	assert.Equal(t, "bytes", head.header.Get("Accept-Ranges"))

	full := e.do(http.MethodGet, path, actor{id: a}, nil, nil)
	require.Equal(t, http.StatusOK, full.status)
	assert.Equal(t, string(whole), string(full.body))

	suffix := e.do(http.MethodGet, path, actor{id: a}, nil, map[string]string{"Range": "bytes=-5"})
	require.Equal(t, http.StatusPartialContent, suffix.status)
	assert.Equal(t, string(whole[len(whole)-5:]), string(suffix.body))

	beyond := e.do(http.MethodGet, path, actor{id: a}, nil, map[string]string{"Range": fmt.Sprintf("bytes=%d-", len(whole))})
	assert.Equal(t, http.StatusRequestedRangeNotSatisfiable, beyond.status)
	assert.Equal(t, fmt.Sprintf("bytes */%d", len(whole)), beyond.header.Get("Content-Range"))
}

// A draft serves its converted artifacts, a sent upload its sent ones.
func TestFileServesTheRecordsGeneration(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	draft, pending := e.seed(owner, models.UploadDraft), e.seed(owner, models.UploadPending)
	for _, format := range []string{"fb2", "epub", "mobi"} {
		got := e.do(http.MethodGet, "/api/uploads/"+draft.PublicID.String()+"/file/"+format, actor{id: owner}, nil, nil)
		require.Equal(t, http.StatusOK, got.status, format)
		assert.Contains(t, string(got.body), "converted_"+format)
		got = e.do(http.MethodGet, "/api/uploads/"+pending.PublicID.String()+"/file/"+format, actor{id: owner}, nil, nil)
		require.Equal(t, http.StatusOK, got.status, format)
		assert.Contains(t, string(got.body), "sent_"+format)
	}
	got := e.do(http.MethodGet, "/api/uploads/"+draft.PublicID.String()+"/file/original", actor{id: owner}, nil, nil)
	assert.Equal(t, http.StatusNotFound, got.status, "the original is never the uploader's download")
}

// Once withdrawn, an upload is unreadable to its owner: no file, no range,
// no Kindle, no preview; its detail still says what happened.
func TestWithdrawnIsUnreadable(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	up := e.seed(owner, models.UploadPending)
	id := up.PublicID.String()
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/uploads/"+id+"/file/fb2", actor{id: owner}, nil, nil).status)
	withdraw := e.do(http.MethodPost, "/api/uploads/"+id+"/withdraw", actor{id: owner}, nil, nil)
	require.Equal(t, http.StatusOK, withdraw.status, string(withdraw.body))
	assert.Equal(t, "withdrawn", withdraw.json(t)["status"])
	assert.Equal(t, false, withdraw.json(t)["can_read"])
	e.s3.Reset()
	for _, path := range []string{"/file/fb2", "/file/epub", "/file/mobi", "/preview"} {
		got := e.do(http.MethodGet, "/api/uploads/"+id+path, actor{id: owner}, nil, map[string]string{"Range": "bytes=0-3"})
		assert.Equal(t, http.StatusNotFound, got.status, path)
	}
	assert.Equal(t, http.StatusNotFound, e.do(http.MethodPost, "/api/uploads/"+id+"/kindle", actor{id: owner}, nil, nil).status)
	assert.Zero(t, e.s3.Requests())
	detail := e.do(http.MethodGet, "/api/uploads/"+id, actor{id: owner}, nil, nil)
	require.Equal(t, http.StatusOK, detail.status)
	assert.Equal(t, "withdrawn", detail.json(t)["status"])
}

// The send validates the form against the metadata rules and the live
// genres, answers 422 with the refused fields, asks for the other edition
// when similar books were found, and otherwise hands the draft to sending
// with the form's fields over the file's other metadata.
func TestSendValidatesTheForm(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	up := e.seed(owner, models.UploadDraft)
	edition := time.Now().AddDate(-5, 0, 0).Format("2006")
	work := time.Now().AddDate(-90, 0, 0).Format("2006")
	_, err := e.db.Exec(`UPDATE book_upload SET extracted_meta = extracted_meta ||
		jsonb_build_object('annotation', 'Аннотация', 'year', ?::text),
		similar_books = '[{"book_id": 7, "title": "Мастер и Маргарита", "authors": "Булгаков", "lang": "ru"}]'
		WHERE id = ?`, edition, up.ID)
	require.NoError(t, err)
	path := "/api/uploads/" + up.PublicID.String() + "/send"

	long := strings.Repeat("я", 5000)
	bad := e.do(http.MethodPost, path, actor{id: owner}, map[string]any{"meta": map[string]any{"title": long,
		"lang": "zz", "authors": []map[string]string{{"last": "Булгаков"}}, "work_year": "около " + work},
		"other_edition": true}, nil)
	require.Equal(t, http.StatusUnprocessableEntity, bad.status, string(bad.body))
	fields, ok := bad.json(t)["fields"].(map[string]any)
	require.True(t, ok, string(bad.body))
	assert.Contains(t, fields, "title")
	assert.Contains(t, fields, "lang")
	assert.Contains(t, fields, "work_year")

	empty := e.do(http.MethodPost, path, actor{id: owner}, map[string]any{"meta": map[string]any{"title": "  ",
		"lang": "ru"}, "other_edition": true}, nil)
	require.Equal(t, http.StatusUnprocessableEntity, empty.status, string(empty.body))

	noEdition := e.do(http.MethodPost, path, actor{id: owner}, map[string]any{"meta": map[string]any{
		"title": "Мастер", "lang": "ru", "authors": []map[string]string{{"last": "Булгаков"}}}}, nil)
	require.Equal(t, http.StatusUnprocessableEntity, noEdition.status, string(noEdition.body))
	assert.Contains(t, noEdition.json(t)["fields"], "other_edition")
	assert.Equal(t, models.UploadDraft, e.reload(up).Status)

	ok2 := e.do(http.MethodPost, path, actor{id: owner}, map[string]any{"meta": map[string]any{
		"title": "  Мастер  и  Маргарита ", "lang": "ru", "series": "Собрание", "series_number": 3,
		"work_year": work, "year": work,
		"authors": []map[string]string{{"first": "Михаил", "last": "Булгаков"}}}, "other_edition": true}, nil)
	require.Equal(t, http.StatusOK, ok2.status, string(ok2.body))
	fresh := e.reload(up)
	assert.Equal(t, models.UploadSending, fresh.Status)
	require.NotNil(t, fresh.EditedMeta)
	assert.Equal(t, "Мастер и Маргарита", fresh.EditedMeta.Title)
	assert.Equal(t, "Собрание", fresh.EditedMeta.Series)
	assert.Equal(t, 3, fresh.EditedMeta.SeriesNumber)
	assert.Equal(t, []string{"sf"}, fresh.EditedMeta.Genres, "the file's genres stay")
	assert.Equal(t, "Аннотация", fresh.EditedMeta.Annotation, "the file's annotation stays")
	assert.Equal(t, work, fresh.EditedMeta.WorkYear, "the book's own year is the uploader's")
	assert.Equal(t, edition, fresh.EditedMeta.Year, "the edition's year stays the file's")
	assert.True(t, fresh.OtherEdition)
	assert.Equal(t, "sending", ok2.json(t)["status"])

	again := e.do(http.MethodPost, path, actor{id: owner}, map[string]any{"meta": map[string]any{"title": "Т",
		"lang": "ru"}, "other_edition": true}, nil)
	assert.Equal(t, http.StatusConflict, again.status, "a second send of the same draft")
}

// Kindle mails the record's stored EPUB to the asker's own address, at the
// record's generation, and never converts anything.
func TestUploadKindleSendsTheStoredEPUB(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	up := e.seed(owner, models.UploadPending)
	got := e.do(http.MethodPost, "/api/uploads/"+up.PublicID.String()+"/kindle", actor{id: owner}, nil, nil)
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	e.mu.Lock()
	defer e.mu.Unlock()
	require.Len(t, e.mailed, 1)
	d := e.mailed[0]
	assert.Equal(t, fmt.Sprintf("reader%d@kindle.com", owner), d.To)
	assert.Equal(t, string(artifactBytes(up.PublicID, models.UploadObjectSentEPUB)), string(d.Book.Data))
	assert.Equal(t, "master_i_margarita.epub", d.Book.Filename)
	assert.Equal(t, "Мастер и Маргарита", d.Title)
}

// Uploader routes do not exist for a reader the audience leaves out.
func TestUploadRoutesFollowTheAudience(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	up := e.seed(owner, models.UploadDraft)
	e.cfg.Audience = config.UploadsAudienceModerators
	e.start()
	got := e.do(http.MethodGet, "/api/uploads/"+up.PublicID.String(), actor{id: owner}, nil, nil)
	assert.Equal(t, http.StatusNotFound, got.status)
	assert.Equal(t, http.StatusNotFound, e.do(http.MethodGet, "/api/uploads", actor{id: owner}, nil, nil).status)
	mod := e.user("moderator", true)
	mine := e.seed(mod, models.UploadDraft)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/uploads/"+mine.PublicID.String(),
		actor{id: mod, moderator: true}, nil, nil).status)
}

// Uploads are listed newest first, twenty to a page.
func TestOwnUploadsNewestFirst(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	var ids []uuid.UUID
	for i := 0; i < 22; i++ {
		up := e.seed(owner, models.UploadDraft)
		_, err := e.db.Exec(`UPDATE book_upload SET created_at = now() - ? * interval '1 minute' WHERE id = ?`, 100-i, up.ID)
		require.NoError(t, err)
		ids = append(ids, up.PublicID)
	}
	var page struct {
		Uploads []models.OwnerUploadView `json:"uploads"`
		HasMore bool                     `json:"has_more"`
	}
	first := e.do(http.MethodGet, "/api/uploads", actor{id: owner}, nil, nil)
	require.NoError(t, json.Unmarshal(first.body, &page))
	require.Len(t, page.Uploads, 20)
	assert.True(t, page.HasMore)
	assert.Equal(t, ids[21], page.Uploads[0].ID)
	second := e.do(http.MethodGet, "/api/uploads?page=2", actor{id: owner}, nil, nil)
	page.Uploads = nil
	require.NoError(t, json.Unmarshal(second.body, &page))
	require.Len(t, page.Uploads, 2)
	assert.False(t, page.HasMore)
	assert.Equal(t, ids[0], page.Uploads[1].ID)
}

// A session middleware stand-in must not hide the real CSRF check: every
// uploader mutation refuses a request without the token.
func TestUploadMutationsNeedCSRF(t *testing.T) {
	e := newUploadsEnv(t)
	owner := e.user("owner", false)
	for _, route := range ownerRoutes() {
		if route.method != http.MethodPost {
			continue
		}
		up := e.seed(owner, models.UploadDraft)
		req := httptest.NewRequestWithContext(context.Background(), route.method, route.path(up.PublicID.String()),
			strings.NewReader(`{}`))
		req.Header.Set("X-Test-User", strconv.FormatInt(owner, 10))
		w := httptest.NewRecorder()
		e.router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code, route.name)
		assert.Equal(t, models.UploadDraft, e.reload(up).Status, route.name)
	}
}

// previewFB2 is a small canonical-looking book whose text says text and
// whose one picture is a real PNG, so a preview has a portion and an image.
func previewFB2(text string) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	var png bytes.Buffer
	if err := pngenc.Encode(&png, img); err != nil {
		panic(err)
	}
	return []byte(`<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">
<description><title-info><genre>sf</genre><author><first-name>Михаил</first-name><last-name>Булгаков</last-name></author>
<book-title>Мастер и Маргарита</book-title><lang>ru</lang></title-info></description>
<body><section><title><p>Глава первая</p></title><p>` + text + `</p><image l:href="#pic.png"/></section></body>
<binary id="pic.png" content-type="image/png">` + base64.StdEncoding.EncodeToString(png.Bytes()) + `</binary>
</FictionBook>`)
}
