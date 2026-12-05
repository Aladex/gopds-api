package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gopds-api/models"
	"gopds-api/sessions"
)

// installPasswordReset fakes the rows the reset link walks: reading the
// account behind the token, and the update that saves the new password. It
// returns the command the update was handed.
func installPasswordReset(t *testing.T, w *authWorld) *models.AdminCommandToUser {
	t.Helper()
	previousUser, previousAction := userObject, actionUser
	t.Cleanup(func() { userObject, actionUser = previousUser, previousAction })
	var saved models.AdminCommandToUser
	userObject = func(username string) (models.User, error) {
		a, ok := w.accounts[strings.ToLower(username)]
		if !ok {
			return models.User{}, errors.New("pg: no rows in result set")
		}
		return a.user, nil
	}
	actionUser = func(action models.AdminCommandToUser) (models.User, error) {
		saved = action
		return action.User, nil
	}
	return &saved
}

func resetRouter() *gin.Engine {
	r := gin.New()
	r.POST("/api/change-password", ChangeUserState)
	return r
}

func resetPassword(t *testing.T, r *gin.Engine, token, password string) answer {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"token": token, "password": password})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/change-password", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	out := answer{status: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

// The reset link's minimum counts characters, not bytes: four Cyrillic
// letters are eight bytes and still four characters.
func TestChangePasswordByLinkCountsCharactersNotBytes(t *testing.T) {
	for _, tc := range []struct {
		name, password string
	}{
		{"seven characters", "seven77"},
		{"four cyrillic letters, eight bytes", "паро"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := installAuthWorld(t, inactiveReader())
			installPasswordReset(t, w)
			r := resetRouter()
			token := sessions.GenerateTokenPassword("reader")

			got := resetPassword(t, r, token, tc.password)

			assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
			assert.Equal(t, "bad_password", got.body["message"])
		})
	}
}

// An eight-character password, Cyrillic letters or not, is accepted, saved
// as typed, and activates the account.
func TestChangePasswordByLinkAcceptsEightCharacters(t *testing.T) {
	w := installAuthWorld(t, inactiveReader())
	saved := installPasswordReset(t, w)
	r := resetRouter()
	token := sessions.GenerateTokenPassword("reader")

	got := resetPassword(t, r, token, "пароль12")

	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, "пароль12", saved.User.Password)
	assert.True(t, saved.User.Active)
	// Waiting for the token to disappear lets the goroutine that deletes it
	// finish against this test's store, before the cleanup closes it.
	require.Eventually(t, func() bool {
		return sessions.CheckTokenPassword(token) == ""
	}, 5*time.Second, 10*time.Millisecond)
}
