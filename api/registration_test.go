package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// registerAs posts a registration with every field spelled out; the shared
// register helper fixes the password.
func registerAs(t *testing.T, r *gin.Engine, login, email, password string) answer {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"username": login, "email": email, "password": password, "invite": "inv",
	})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/register", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	out := answer{status: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

// The answer names the field that failed, in the order the server checks
// them, instead of one bad_form for everything. Four Cyrillic letters are
// eight bytes: the password row also proves the minimum counts characters.
func TestRegistrationAnswersTheFailingField(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)
	r := authRouter()

	for _, tc := range []struct {
		name, login, email, password, code string
	}{
		{"short password", "newcomer", "newcomer@example.com", "seven77", "bad_password"},
		{"password of four cyrillic letters", "newcomer", "newcomer@example.com", "паро", "bad_password"},
		{"cyrillic login", "читатель", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"login with a space", "new comer", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"login of spaces only", "   ", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"login with an at sign", "new@comer", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"bad email", "newcomer", "not-an-email", "long-enough-pass", "bad_email"},
		{"email of spaces only", "newcomer", "   ", "long-enough-pass", "bad_email"},
		{"username reported before the email", "читатель", "not-an-email", "long-enough-pass", "bad_username"},
		{"email reported before the password", "newcomer", "not-an-email", "seven77", "bad_email"},
		// An empty value is a field's own answer, not a malformed request:
		// binding must let it reach CheckValues.
		{"empty username", "", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"empty email", "newcomer", "", "long-enough-pass", "bad_email"},
		{"empty password", "newcomer", "newcomer@example.com", "", "bad_password"},
		{"empty username before an empty email", "", "", "long-enough-pass", "bad_username"},
		{"bad username before an empty email", "читатель", "", "long-enough-pass", "bad_username"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := registerAs(t, r, tc.login, tc.email, tc.password)

			assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
			assert.Equal(t, tc.code, got.body["message"])
		})
	}
}

// postRegistrationBody posts the payload exactly as written, so a test can
// leave a field out of the JSON altogether.
func postRegistrationBody(t *testing.T, r *gin.Engine, payload string) answer {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/register", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	out := answer{status: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

// The invite is the only field still required at binding. An absent or
// empty username, email or password is that field's own answer, while an
// absent or empty invite is still a bad_request.
func TestRegistrationBindsOnlyTheInviteAsRequired(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)
	r := authRouter()

	for _, tc := range []struct{ name, payload, code string }{
		{
			"username absent",
			`{"email":"newcomer@example.com","password":"long-enough-pass","invite":"inv"}`,
			"bad_username",
		},
		{
			"email absent",
			`{"username":"newcomer","password":"long-enough-pass","invite":"inv"}`,
			"bad_email",
		},
		{
			"password absent",
			`{"username":"newcomer","email":"newcomer@example.com","invite":"inv"}`,
			"bad_password",
		},
		{
			"invite absent",
			`{"username":"newcomer","email":"newcomer@example.com","password":"long-enough-pass"}`,
			"bad_request",
		},
		{
			"invite empty",
			`{"username":"newcomer","email":"newcomer@example.com","password":"long-enough-pass","invite":""}`,
			"bad_request",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := postRegistrationBody(t, r, tc.payload)

			assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
			assert.Equal(t, tc.code, got.body["message"], got.raw)
		})
	}
}

// A dotted login is a login: prod accounts already have one.
func TestRegistrationAcceptsADottedLogin(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)

	got := registerAs(t, authRouter(), "new.comer", "new.comer@example.com", "long-enough-pass")

	assert.Equal(t, http.StatusCreated, got.status, got.raw)
	assert.Contains(t, w.accounts, "new.comer")
}

// The trimmed login and address are what is stored and mailed.
func TestRegistrationTrimsLoginAndEmailBeforeStoring(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)

	got := registerAs(t, authRouter(), "  newcomer  ", "  newcomer@example.com  ", "long-enough-pass")

	require.Equal(t, http.StatusCreated, got.status, got.raw)
	require.Contains(t, w.accounts, "newcomer")
	assert.Equal(t, "newcomer", w.accounts["newcomer"].user.Login)
	assert.Equal(t, "newcomer@example.com", w.accounts["newcomer"].user.Email)
	mail := w.waitMail(t)
	assert.Equal(t, "newcomer@example.com", mail.Email)
}

// The password keeps its spaces: they are characters someone chose. Ten
// characters with spaces around six letters would fall under the minimum
// if anything trimmed the password first.
func TestRegistrationStoresThePasswordExactlyAsTyped(t *testing.T) {
	w := installAuthWorld(t)
	installRegistration(t, w)

	got := registerAs(t, authRouter(), "newcomer", "newcomer@example.com", "  abcdef  ")

	require.Equal(t, http.StatusCreated, got.status, got.raw)
	require.Contains(t, w.accounts, "newcomer")
	assert.Equal(t, "  abcdef  ", w.accounts["newcomer"].password)
}

// A body that does not parse still answers bad_request; bad_form is gone.
func TestRegistrationAnswersBadRequestForAnUnparsableBody(t *testing.T) {
	installAuthWorld(t)
	r := authRouter()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/register", strings.NewReader("not json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "bad_request")
}
