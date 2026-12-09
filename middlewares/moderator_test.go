package middlewares

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gopds-api/internal/scanfixture"
	"gopds-api/models"
	"gopds-api/sessions"
	"gopds-api/utils"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/go-redis/redis"
	"github.com/spf13/viper"
)

// useSessionStore points sessions at a fresh miniredis and signs tokens with
// test keys, restoring both at the end.
func useSessionStore(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: store.Addr()})
	sessions.SetRedisConnections(client, client)
	key, refresh := viper.GetString("sessions.key"), viper.GetString("sessions.refresh")
	viper.Set("sessions.key", "moderator-test-access-key")
	viper.Set("sessions.refresh", "moderator-test-refresh-key")
	t.Cleanup(func() {
		viper.Set("sessions.key", key)
		viper.Set("sessions.refresh", refresh)
		sessions.SetRedisConnections(nil, nil)
		_ = client.Close()
		store.Close()
	})
}

// loggedIn signs a token pair for user and opens its session, as login does.
func loggedIn(t *testing.T, user *models.User) string {
	t.Helper()
	access, _, err := utils.CreateTokenPair(*user)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.SetSessionKey(context.Background(), models.LoggedInUser{User: user.Login, Token: &access}); err != nil {
		t.Fatal(err)
	}
	return access
}

type seen struct {
	UserID      int64  `json:"user_id"`
	Username    string `json:"username"`
	IsModerator bool   `json:"is_moderator"`
	Error       string `json:"error"`
}

// serve runs handlers in front of one that reports what the context holds.
func serve(t *testing.T, token string, handlers ...gin.HandlerFunc) (int, seen) {
	t.Helper()
	r := gin.New()
	r.GET("/x", append(handlers, func(c *gin.Context) {
		c.JSON(http.StatusOK, seen{UserID: c.GetInt64("user_id"), Username: c.GetString("username"),
			IsModerator: c.GetBool("is_moderator")})
	})...)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x", http.NoBody)
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var body seen
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func TestModeratorMiddleware(t *testing.T) {
	useSessionStore(t)
	moderator := loggedIn(t, &models.User{ID: 7, Login: "mod", IsModerator: true})
	super := loggedIn(t, &models.User{ID: 8, Login: "root", IsSuperUser: true})
	plain := loggedIn(t, &models.User{ID: 9, Login: "reader"})

	code, body := serve(t, moderator, ModeratorMiddleware())
	if code != http.StatusOK || body.UserID != 7 || body.Username != "mod" || !body.IsModerator {
		t.Fatalf("a moderator: %d %+v", code, body)
	}
	if code, body := serve(t, super, ModeratorMiddleware()); code != http.StatusOK || !body.IsModerator {
		t.Fatalf("a superuser: %d %+v", code, body)
	}
	if code, body := serve(t, plain, ModeratorMiddleware()); code != http.StatusNotFound || body.Error != "not_found" {
		t.Fatalf("a plain user: %d %+v, want 404 not_found", code, body)
	}
	if code, _ := serve(t, "", ModeratorMiddleware()); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}

	if code, body := serve(t, moderator, AuthMiddleware()); code != http.StatusOK || !body.IsModerator {
		t.Fatalf("AuthMiddleware on a moderator: %d %+v", code, body)
	}
	if code, body := serve(t, plain, AuthMiddleware()); code != http.StatusOK || body.IsModerator {
		t.Fatalf("AuthMiddleware on a plain user: %d %+v", code, body)
	}
	if code, _ := serve(t, moderator, AdminMiddleware()); code != http.StatusNotFound {
		t.Fatalf("a moderator passed the admin gate: %d", code)
	}
}

// The token says moderator for up to its lifetime; the original download and
// the verdict ask the database, so a revoked flag stops them at once.
func TestRequireModeratorNow(t *testing.T) {
	useSessionStore(t)
	db := scanfixture.ScratchDB(t)
	var id int64
	if _, err := db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login, active)
		VALUES ('x', 'revoked', '', '', 'revoked@example.test', false, true, now(), now(), true) RETURNING id`); err != nil {
		t.Fatal(err)
	}
	token := loggedIn(t, &models.User{ID: id, Login: "revoked", IsModerator: true})

	if code, body := serve(t, token, ModeratorMiddleware(), RequireModeratorNow(db)); code != http.StatusOK || body.UserID != id {
		t.Fatalf("a moderator still flagged: %d %+v", code, body)
	}
	if _, err := db.Exec(`UPDATE auth_user SET is_moderator = false WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	code, body := serve(t, token, ModeratorMiddleware(), RequireModeratorNow(db))
	if code != http.StatusNotFound || body.Error != "not_found" {
		t.Fatalf("a revoked moderator with a live token: %d %+v, want 404", code, body)
	}
	if code, _ := serve(t, "", RequireModeratorNow(db)); code != http.StatusNotFound {
		t.Fatalf("no user in the context: %d", code)
	}
}
