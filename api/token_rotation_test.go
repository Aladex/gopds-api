package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"
	"gopds-api/sessions"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rotationWorld is one reader with a session, a Redis client the test can
// watch, and the token clock frozen inside one second.
type rotationWorld struct {
	t      *testing.T
	client *redis.Client
	router *gin.Engine
}

// refreshAnswer is what one call of /api/refresh-token gave.
type refreshAnswer struct {
	code    int
	body    string
	access  string
	refresh string
}

func newRotationWorld(t *testing.T) (world *rotationWorld, first string) {
	t.Helper()
	db := scanfixture.ScratchDB(t)
	auth := installAuthWorld(t)
	key, refresh := viper.GetString("sessions.key"), viper.GetString("sessions.refresh")
	viper.Set("sessions.key", "rotation-test-access-key")
	viper.Set("sessions.refresh", "rotation-test-refresh-key")
	t.Cleanup(func() { viper.Set("sessions.key", key); viper.Set("sessions.refresh", refresh) })

	// A client of the test's own on the auth world's store, so that a test
	// can see and order the commands the handler sends.
	client := redis.NewClient(&redis.Options{Addr: auth.store.Addr()})
	sessions.SetRedisConnections(client, client)
	t.Cleanup(func() { _ = client.Close() })

	// Every token of the test is issued within one second.
	frozen := time.Now()
	t.Cleanup(utils.SetTokenClock(func() time.Time { return frozen }))

	_, err := db.Exec(`INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login, active)
		VALUES ('x', 'rotating', '', '', 'rotating@example.test', false, false, now(), now(), true)`)
	require.NoError(t, err)
	user, err := database.GetUser("rotating")
	require.NoError(t, err)
	_, first, err = utils.CreateTokenPair(user)
	require.NoError(t, err)

	router := gin.New()
	router.POST("/api/refresh-token", RefreshToken)
	return &rotationWorld{t: t, client: client, router: router}, first
}

func (w *rotationWorld) refresh(token string) refreshAnswer {
	w.t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/refresh-token", nil)
	req.AddCookie(&http.Cookie{Name: "refresh_token", Value: token})
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	answer := refreshAnswer{code: rec.Code, body: rec.Body.String()}
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case "token":
			answer.access = c.Value
		case "refresh_token":
			answer.refresh = c.Value
		}
	}
	return answer
}

// rotated asserts that a refresh answered with a new pair, and that the new
// access token has a session of its own.
func (w *rotationWorld) rotated(answer refreshAnswer, what string) {
	w.t.Helper()
	require.Equal(w.t, http.StatusOK, answer.code, "%s: %s", what, answer.body)
	require.NotEmpty(w.t, answer.access, what)
	require.NotEmpty(w.t, answer.refresh, what)
	require.NoError(w.t, sessions.CheckSessionExists(context.Background(), answer.access), "%s: the session", what)
}

// revoked asserts that a refresh was refused as a reuse of a rotated token.
func (w *rotationWorld) revoked(answer refreshAnswer, what string) {
	w.t.Helper()
	assert.Equal(w.t, http.StatusUnauthorized, answer.code, what)
	assert.Contains(w.t, answer.body, "refresh_token_revoked", what)
}

// Two refreshes in one second, one after the other (two tabs that share the
// cookies, or one tab twice): the second presents the token the first one
// issued, and is answered with a pair of its own. Each refresh token works
// once: after its refresh it is revoked.
func TestRefreshTwiceWithinOneSecond(t *testing.T) {
	w, first := newRotationWorld(t)

	one := w.refresh(first)
	w.rotated(one, "the first refresh")
	require.NotEqual(t, first, one.refresh, "the first refresh rotated to the token it revoked")

	two := w.refresh(one.refresh)
	w.rotated(two, "the second refresh, within the same second")
	assert.NotEqual(t, one.refresh, two.refresh)
	assert.NotEqual(t, first, two.refresh)
	assert.NotEqual(t, one.access, two.access, "two sessions would share one key")

	w.revoked(w.refresh(first), "the token the first refresh rotated")
	w.revoked(w.refresh(one.refresh), "the token the second refresh rotated")
	w.rotated(w.refresh(two.refresh), "the newest token")
}

// Two refreshes that present the same token at the same moment, as a page
// does when several of its calls meet an expired access token at once: the
// app has no single refresh in flight, so each call refreshes on its own.
//
// The rule is: a refresh token is good until its revocation is stored, and a
// refresh that checked it before then is answered. So both refreshes here
// are answered, each with a pair of its own; the browser keeps whichever
// cookie came last, and the other refresh token is never presented again.
// The presented token is revoked afterwards for everyone. A refresh that
// checks it after the revocation landed is refused, as any reuse is.
func TestConcurrentRefreshesOfOneToken(t *testing.T) {
	w, first := newRotationWorld(t)

	// Both refreshes read the revocation list before either writes to it:
	// a write of the presented token's revocation waits for both reads.
	key := "blacklist:refresh:" + first
	var reads atomic.Int32
	bothRead := make(chan struct{})
	w.client.WrapProcess(func(next func(redis.Cmder) error) func(redis.Cmder) error {
		return func(cmd redis.Cmder) error {
			args := cmd.Args()
			if len(args) < 2 || fmt.Sprint(args[1]) != key {
				return next(cmd)
			}
			switch strings.ToLower(fmt.Sprint(args[0])) {
			case "set":
				select {
				case <-bothRead:
				case <-time.After(settles):
					return fmt.Errorf("the second refresh never read the revocation list")
				}
			case "get":
				err := next(cmd)
				if reads.Add(1) == 2 {
					close(bothRead)
				}
				return err
			}
			return next(cmd)
		}
	})

	answers := make([]refreshAnswer, 2)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = w.refresh(first)
		}()
	}
	wg.Wait()

	w.rotated(answers[0], "one of the concurrent refreshes")
	w.rotated(answers[1], "the other concurrent refresh")
	assert.NotEqual(t, answers[0].refresh, answers[1].refresh, "the two refreshes got one refresh token")
	assert.NotEqual(t, answers[0].access, answers[1].access, "the two refreshes got one session")

	w.revoked(w.refresh(first), "the token both refreshes presented, presented later")
	w.rotated(w.refresh(answers[0].refresh), "the first answer's refresh token")
	w.rotated(w.refresh(answers[1].refresh), "the second answer's refresh token")
}
