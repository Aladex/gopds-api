package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/scanfixture"
	"gopds-api/middlewares"
	"gopds-api/models"
	"gopds-api/sessions"
	"gopds-api/utils"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/go-redis/redis"
	"github.com/google/uuid"
	"github.com/spf13/viper"
)

// requestsWorld is the request routes as cmd/gopds registers them, on a
// scratch database, a session store and a separate limiter store (so the
// limiter can go down while sessions still work).
type requestsWorld struct {
	t        *testing.T
	ctx      context.Context
	db       *pg.DB
	cfg      config.RequestsConfig
	uploads  config.UploadsConfig
	router   *gin.Engine
	limiter  *miniredis.Miniredis
	sessions *miniredis.Miniredis
}

// reader is an account with an open session.
type reader struct {
	id    int64
	login string
	token string
}

func newRequestsWorld(t *testing.T, audience string) *requestsWorld {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := scanfixture.ScratchDB(t)

	sessionStore, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	limitStore, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	sessionClient := redis.NewClient(&redis.Options{Addr: sessionStore.Addr()})
	limitClient := redis.NewClient(&redis.Options{Addr: limitStore.Addr()})
	sessions.SetRedisConnections(sessionClient, sessionClient)
	middlewares.SetRateLimitRedis(limitClient)
	key, refresh := viper.GetString("sessions.key"), viper.GetString("sessions.refresh")
	viper.Set("sessions.key", "requests-test-access-key")
	viper.Set("sessions.refresh", "requests-test-refresh-key")
	t.Cleanup(func() {
		viper.Set("sessions.key", key)
		viper.Set("sessions.refresh", refresh)
		sessions.SetRedisConnections(nil, nil)
		middlewares.SetRateLimitRedis(nil)
		_ = sessionClient.Close()
		_ = limitClient.Close()
		sessionStore.Close()
		limitStore.Close()
	})

	w := &requestsWorld{t: t, ctx: context.Background(), db: db, limiter: limitStore, sessions: sessionStore,
		cfg: config.RequestsConfig{Audience: audience, OpenPerUser: 10, NewPerDay: 3, MatchPoll: time.Minute,
			MatchGiveUp: time.Hour, MatchSweepEvery: time.Hour, AppearedWindow: 30 * 24 * time.Hour,
			MailPerUserPerDay: 5, TitleOnlyMatches: true},
		uploads: config.UploadsConfig{Audience: config.UploadsAudienceModerators},
	}
	w.router = gin.New()
	SetupRequestRoutes(w.router, NewRequestsAPI(db, &w.cfg, &w.uploads))
	return w
}

var requestLogins atomic.Int64

// account creates a user and opens their session.
func (w *requestsWorld) account(prefix string, moderator bool, booksLang string) *reader {
	w.t.Helper()
	login := fmt.Sprintf("%s-%d", prefix, requestLogins.Add(1))
	var id int64
	if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login,
		 active, books_lang)
		VALUES ('x', ?, '', '', ?, false, ?, now(), now(), true, ?) RETURNING id`,
		login, login+"@example.test", moderator, booksLang); err != nil {
		w.t.Fatal(err)
	}
	access, _, err := utils.CreateTokenPair(models.User{ID: id, Login: login, IsModerator: moderator})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := sessions.SetSessionKey(w.ctx, models.LoggedInUser{User: login, Token: &access}); err != nil {
		w.t.Fatal(err)
	}
	return &reader{id: id, login: login, token: access}
}

func (w *requestsWorld) plain(prefix string) *reader { return w.account(prefix, false, "ru") }

func (w *requestsWorld) moderator(prefix string) *reader { return w.account(prefix, true, "ru") }

// call sends one request as r with the CSRF pair a browser holds.
func (w *requestsWorld) call(r *reader, method, path string, body any) (status int, out []byte) {
	return w.send(r, method, path, body, true)
}

func (w *requestsWorld) send(r *reader, method, path string, body any, csrf bool) (status int, out []byte) {
	w.t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			w.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(w.ctx, method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if r != nil {
		req.Header.Set("Authorization", r.token)
	}
	if csrf {
		req.AddCookie(&http.Cookie{Name: "csrf_token", Value: "requests-test-csrf"})
		req.Header.Set("X-CSRF-Token", "requests-test-csrf")
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// want sends and checks the status, returning the decoded body.
func (w *requestsWorld) want(status int, r *reader, method, path string, body any) map[string]any {
	w.t.Helper()
	code, raw := w.call(r, method, path, body)
	if code != status {
		w.t.Fatalf("%s %s: %d %s, want %d", method, path, code, raw, status)
	}
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			w.t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
		}
	}
	return out
}

// file creates a request through the route and returns its public id.
func (w *requestsWorld) file(r *reader, title, author string, extra map[string]any) uuid.UUID {
	w.t.Helper()
	body := map[string]any{"title": title, "author": author}
	for k, v := range extra {
		body[k] = v
	}
	out := w.want(http.StatusCreated, r, http.MethodPost, "/api/requests", body)
	return requestID(w.t, out)
}

func requestID(t *testing.T, out map[string]any) uuid.UUID {
	t.Helper()
	req, _ := out["request"].(map[string]any)
	id, err := uuid.Parse(fmt.Sprint(req["id"]))
	if err != nil {
		t.Fatalf("no request id in %v", out)
	}
	return id
}

func (w *requestsWorld) request(id uuid.UUID) *models.Request {
	w.t.Helper()
	req, err := database.GetRequestByPublicID(w.ctx, w.db, id)
	if err != nil {
		w.t.Fatal(err)
	}
	return req
}

func (w *requestsWorld) count(query string, params ...any) int {
	w.t.Helper()
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), query, params...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
	return n
}

var requestBookIDs atomic.Int64

// book inserts a visible Russian catalog book; the readers' books language
// is Russian too.
func (w *requestsWorld) book(title string) int64 {
	w.t.Helper()
	id := 1_800_000_000 + requestBookIDs.Add(1)
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		VALUES (?, ?, 'lib.zip', 'fb2', now(), '', 'ru', ?, '', true, false)`,
		id, fmt.Sprintf("%d.fb2", id), title); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// reqPath is the route of one request.
func reqPath(id uuid.UUID, rest string) string { return "/api/requests/" + id.String() + rest }

func modPath(id uuid.UUID) string { return "/api/moderation/requests/" + id.String() }
