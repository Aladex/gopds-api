package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gopds-api/email"
	"gopds-api/middlewares"
	"gopds-api/models"
	"gopds-api/sessions"
)

// account is one row of the fake user table, with its password in the clear.
type account struct {
	user     models.User
	password string
}

// authWorld fakes everything outside the auth handlers: the user table, the
// Redis stores (one miniredis, whose clock the tests move by hand) and the
// mail relay, which only records what it was handed.
type authWorld struct {
	store    *miniredis.Miniredis
	accounts map[string]account
	// now is the limiter's clock; advance moves it and the store's TTLs
	// together.
	now time.Time

	mu   sync.Mutex
	sent []email.SendType
	// mailed receives every message, so a test can wait for the goroutine
	// that sends it instead of sleeping.
	mailed chan email.SendType
}

func (w *authWorld) advance(d time.Duration) {
	w.now = w.now.Add(d)
	w.store.FastForward(d)
}

func (w *authWorld) mails() []email.SendType {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]email.SendType(nil), w.sent...)
}

func installAuthWorld(t *testing.T, accounts ...account) *authWorld {
	t.Helper()
	gin.SetMode(gin.TestMode)

	store, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: store.Addr()})
	sessions.SetRedisConnections(client, client)
	middlewares.SetRateLimitRedis(client)

	w := &authWorld{store: store, accounts: map[string]account{}, mailed: make(chan email.SendType, 16), now: time.Now()}
	restoreClock := middlewares.SetActivationClock(func() time.Time { return w.now })
	for _, a := range accounts {
		w.accounts[strings.ToLower(a.user.Login)] = a
	}

	previousCheck, previousSend := checkUserCredentials, sendActivationEmail
	previousURL := viper.GetString("project_url")
	viper.Set("project_url", "https://books.test")
	t.Cleanup(func() {
		// Every send this test started finishes against this test's fake,
		// whether the test passed or not, before the real sender is back.
		activationMailsInFlight.Wait()
		checkUserCredentials, sendActivationEmail = previousCheck, previousSend
		restoreClock()
		viper.Set("project_url", previousURL)
		sessions.SetRedisConnections(nil, nil)
		middlewares.SetRateLimitRedis(nil)
		_ = client.Close()
		store.Close()
	})

	// The same contract database.CheckUser keeps: an error for an unknown
	// login, false for a wrong password, and the row either way it is found.
	checkUserCredentials = func(r models.LoginRequest) (bool, models.User, error) {
		a, ok := w.accounts[strings.ToLower(r.Login)]
		if !ok {
			return false, models.User{}, errors.New("pg: no rows in result set")
		}
		return a.password == r.Password, a.user, nil
	}
	sendActivationEmail = func(m email.SendType) error {
		w.mu.Lock()
		w.sent = append(w.sent, m)
		w.mu.Unlock()
		w.mailed <- m
		return nil
	}
	return w
}

func (w *authWorld) waitMail(t *testing.T) email.SendType {
	t.Helper()
	select {
	case m := <-w.mailed:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no activation email was sent")
		return email.SendType{}
	}
}

func authRouter() *gin.Engine {
	r := gin.New()
	SetupAuthRoutes(r.Group("/api"))
	return r
}

type answer struct {
	status int
	header http.Header
	body   map[string]interface{}
	raw    string
}

func post(t *testing.T, r *gin.Engine, path, login, password string) answer {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"username": login, "password": password})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	out := answer{status: rec.Code, header: rec.Header(), raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func inactiveReader() account {
	return account{
		user:     models.User{ID: 7, Login: "reader", Email: "reader@example.com", Active: false},
		password: "right-password",
	}
}

func activeReader() account {
	return account{
		user:     models.User{ID: 8, Login: "regular", Email: "regular@example.com", Active: true},
		password: "right-password",
	}
}

// Someone who types an existing login with a wrong password must not learn
// whether that account has been activated: the answer is the one an active
// account with a wrong password gets, byte for byte.
func TestLoginInactiveWrongPasswordAnswersLikeWrongPassword(t *testing.T) {
	installAuthWorld(t, inactiveReader(), activeReader())
	r := authRouter()

	inactive := post(t, r, "/api/login", "reader", "guess")
	active := post(t, r, "/api/login", "regular", "guess")

	assert.Equal(t, http.StatusForbidden, inactive.status)
	assert.Equal(t, active.status, inactive.status)
	assert.Equal(t, active.raw, inactive.raw)
	assert.Equal(t, "bad password", inactive.body["message"])
	assert.NotContains(t, inactive.raw, "example.com")
}

// The right password on an unconfirmed account proves who is asking, so the
// answer says what is wrong and where the link went.
func TestLoginInactiveRightPasswordSaysNotActiveWithMaskedEmail(t *testing.T) {
	installAuthWorld(t, inactiveReader())

	got := post(t, authRouter(), "/api/login", "reader", "right-password")

	assert.Equal(t, http.StatusForbidden, got.status)
	assert.Equal(t, "user not active", got.body["message"])
	assert.Equal(t, "r***@example.com", got.body["email"])
	// No session for an account that cannot sign in.
	assert.Empty(t, got.header.Values("Set-Cookie"))
}

func TestResendRefusesWrongCredentialsTheWayLoginDoes(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())
	r := authRouter()

	for _, tc := range []struct{ name, login, password string }{
		{"wrong password", "reader", "guess"},
		{"unknown login", "nobody", "guess"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			login := post(t, r, "/api/login", tc.login, tc.password)
			resend := post(t, r, "/api/activation/resend", tc.login, tc.password)

			assert.Equal(t, login.status, resend.status)
			assert.Equal(t, login.raw, resend.raw)
		})
	}
	assert.Empty(t, w.mails())
}

func TestResendRefusesAnActiveAccount(t *testing.T) {
	w := installAuthWorld(t, activeReader())

	got := post(t, authRouter(), "/api/activation/resend", "regular", "right-password")

	assert.Equal(t, http.StatusConflict, got.status)
	assert.Equal(t, "already_active", got.body["message"])
	assert.Empty(t, w.mails())
}

func TestResendSendsAFreshOneDayToken(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())

	got := post(t, authRouter(), "/api/activation/resend", "reader", "right-password")

	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, "activation_sent", got.body["message"])
	assert.Equal(t, "r***@example.com", got.body["email"])

	mail := w.waitMail(t)
	assert.Equal(t, "reader@example.com", mail.Email)
	require.True(t, strings.HasPrefix(mail.URL, "https://books.test/activate/"), mail.URL)
	token := strings.TrimPrefix(mail.URL, "https://books.test/activate/")
	assert.Equal(t, "reader", sessions.CheckTokenPassword(token))
	assert.Equal(t, 24*time.Hour, w.store.TTL("reader"))
}

// One email a minute per account: a second press right away is refused with
// how long to wait, and allowed once the minute is over.
func TestResendMinuteLimit(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())
	r := authRouter()

	require.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "reader", "right-password").status)
	w.waitMail(t)

	w.advance(20 * time.Second)
	limited := post(t, r, "/api/activation/resend", "reader", "right-password")
	assert.Equal(t, http.StatusTooManyRequests, limited.status)
	assert.Equal(t, "minute", limited.body["limit"])
	assert.EqualValues(t, 40, limited.body["retry_after"])
	assert.Equal(t, "40", limited.header.Get("Retry-After"))
	assert.Len(t, w.mails(), 1)

	w.advance(41 * time.Second)
	assert.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "reader", "right-password").status)
	w.waitMail(t)
}

// Five emails a day per account, however patiently they are spaced out.
func TestResendDayLimit(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())
	r := authRouter()

	for i := 0; i < 5; i++ {
		got := post(t, r, "/api/activation/resend", "reader", "right-password")
		require.Equal(t, http.StatusOK, got.status, "send %d: %s", i+1, got.raw)
		w.waitMail(t)
		w.advance(61 * time.Second)
	}

	limited := post(t, r, "/api/activation/resend", "reader", "right-password")
	assert.Equal(t, http.StatusTooManyRequests, limited.status)
	assert.Equal(t, "day", limited.body["limit"])
	wait, _ := limited.body["retry_after"].(float64)
	assert.Greater(t, wait, float64(23*60*60))
	assert.LessOrEqual(t, wait, float64(24*60*60))
	assert.Len(t, w.mails(), 5)

	w.advance(24 * time.Hour)
	assert.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "reader", "right-password").status)
	w.waitMail(t)
}

// The limit belongs to the account: another unconfirmed account is not held
// up by someone else's minute.
func TestResendLimitIsPerAccount(t *testing.T) {
	other := inactiveReader()
	other.user.ID, other.user.Login, other.user.Email = 9, "second", "second@example.com"
	w := installAuthWorld(t, inactiveReader(), other)
	r := authRouter()

	require.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "reader", "right-password").status)
	w.waitMail(t)
	require.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "second", "right-password").status)
	w.waitMail(t)
}

// The email registration sends counts toward the minute: pressing "send
// again" on the success screen right away does not send a second one. It goes
// through the real route, so a Registration handler that stopped counting its
// email fails here.
func TestRegistrationEmailCountsTowardTheMinute(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)
	r := authRouter()

	require.Equal(t, http.StatusCreated, register(t, r, "newcomer", "newcomer@example.com").Code)
	w.waitMail(t)
	got := post(t, r, "/api/activation/resend", "newcomer", "long-enough-pass")

	assert.Equal(t, http.StatusTooManyRequests, got.status, got.raw)
	assert.Equal(t, "minute", got.body["limit"])
	assert.Len(t, w.mails(), 1)

	w.advance(61 * time.Second)
	assert.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "newcomer", "long-enough-pass").status)
	w.waitMail(t)
}

// installRegistration fakes the invite and user tables: every invite is
// good, and a created user joins the world's accounts, unconfirmed.
func installRegistration(t *testing.T, w *authWorld) {
	t.Helper()
	previousInvite, previousCreate := checkInvite, createUser
	t.Cleanup(func() { checkInvite, createUser = previousInvite, previousCreate })
	checkInvite = func(string) (bool, error) { return true, nil }
	createUser = func(u models.RegisterRequest) error {
		w.accounts[strings.ToLower(u.Login)] = account{
			user:     models.User{ID: int64(len(w.accounts) + 100), Login: u.Login, Email: u.Email},
			password: u.Password,
		}
		return nil
	}
}

func register(t *testing.T, r *gin.Engine, login, address string) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"username": login, "email": address, "password": "long-enough-pass", "invite": "inv",
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/register", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestMaskEmail(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"andrey@gmail.com", "a***@gmail.com"},
		{"a@gmail.com", "a***@gmail.com"},
		{"ab@x.io", "a***@x.io"},
		{"ёжик@почта.рф", "ё***@почта.рф"},
		{"+tag@example.com", "+***@example.com"},
		{"a@b@example.com", "a***@example.com"},
		{"@example.com", "***@example.com"},
		{"no-at-sign", "***"},
		{"", ""},
		{"  Reader@Example.com ", "R***@Example.com"},
	} {
		assert.Equal(t, tc.want, maskEmail(tc.in), "mask of %q", tc.in)
	}
}

// Registration mails the same day-long activation link a resend does.
func TestRegistrationSendsAOneDayActivationLink(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)

	rec := register(t, authRouter(), "newcomer", "newcomer@example.com")

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Contains(t, w.accounts, "newcomer")
	mail := w.waitMail(t)
	assert.Equal(t, "newcomer@example.com", mail.Email)
	token := strings.TrimPrefix(mail.URL, "https://books.test/activate/")
	assert.Equal(t, "newcomer", sessions.CheckTokenPassword(token))
	assert.Equal(t, 24*time.Hour, w.store.TTL("newcomer"))
}

// A limiter store that fails answers 503 and sends nothing; once it is back
// the same request goes through, so the failure left nothing behind.
func TestResendStoreFailureAnswers503AndSendsNothing(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())
	r := authRouter()

	w.store.SetError("injected: store down")
	got := post(t, r, "/api/activation/resend", "reader", "right-password")
	w.store.SetError("")

	assert.Equal(t, http.StatusServiceUnavailable, got.status)
	assert.Equal(t, "try_later", got.body["message"])
	assert.Empty(t, w.mails())
	require.Equal(t, http.StatusOK, post(t, r, "/api/activation/resend", "reader", "right-password").status)
	w.waitMail(t)
}

// A command the store refuses inside the limiter's script, after the send was
// recorded (a Redis ACL denying PEXPIRE, say): the answer is 503, nothing is
// mailed, nothing stays counted, and the very next attempt goes through.
func TestResendFailureInsideTheLimiterLeavesNoReservation(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())
	r := authRouter()
	// Only the activation limiter's keys: the login limiter in front counts
	// every request, as it should.
	limiterState := func() string {
		var b strings.Builder
		for _, k := range w.store.Keys() {
			if !strings.HasPrefix(k, "activation_rl:") {
				continue
			}
			members, err := w.store.ZMembers(k)
			require.NoError(t, err)
			fmt.Fprintf(&b, "%s ttl=%v members=%v\n", k, w.store.TTL(k), members)
		}
		return b.String()
	}
	before := limiterState()

	hits := 0
	w.store.Server().SetPreHook(func(peer *server.Peer, name string, _ ...string) bool {
		if name == "PEXPIRE" && hits == 0 {
			hits++
			peer.WriteError("NOPERM injected: PEXPIRE denied")
			return true
		}
		return false
	})
	got := post(t, r, "/api/activation/resend", "reader", "right-password")
	w.store.Server().SetPreHook(nil)

	require.Equal(t, 1, hits, "the injected failure was never reached")
	assert.Equal(t, http.StatusServiceUnavailable, got.status, got.raw)
	assert.Empty(t, w.mails())
	assert.Equal(t, before, limiterState())
	retry := post(t, r, "/api/activation/resend", "reader", "right-password")
	require.Equal(t, http.StatusOK, retry.status, retry.raw)
	w.waitMail(t)
}
