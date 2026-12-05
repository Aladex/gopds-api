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

	"gopds-api/models"
)

// installProfileChange fakes the rows change-me writes, and returns the
// update it was handed.
func installProfileChange(t *testing.T) *models.SelfUserChangeRequest {
	t.Helper()
	previousUpdate, previousFavs := updateUserProfile, haveFavs
	t.Cleanup(func() { updateUserProfile, haveFavs = previousUpdate, previousFavs })
	var saved models.SelfUserChangeRequest
	updateUserProfile = func(userID int64, updates models.SelfUserChangeRequest) (models.User, error) {
		saved = updates
		return models.User{ID: userID, Login: "regular", Active: true}, nil
	}
	haveFavs = func(int64) (bool, error) { return true, nil }
	return &saved
}

// changeMeRouter is change-me behind the middleware that has already read
// the session: the handler only needs the username in the context.
func changeMeRouter(login string) *gin.Engine {
	r := gin.New()
	r.POST("/api/books/change-me", func(c *gin.Context) {
		c.Set("username", login)
		c.Next()
	}, ChangeUser)
	return r
}

func changeMe(t *testing.T, r *gin.Engine, password, newPassword string) answer {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"password": password, "new_password": newPassword})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/books/change-me", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	out := answer{status: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

// The profile's minimum for a new password counts characters, not bytes:
// four Cyrillic letters are eight bytes and still four characters.
func TestChangeMeCountsPasswordCharactersNotBytes(t *testing.T) {
	for _, tc := range []struct {
		name, newPassword string
	}{
		{"seven characters", "seven77"},
		{"four cyrillic letters, eight bytes", "паро"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installAuthWorld(t, activeReader())
			installProfileChange(t)
			r := changeMeRouter("regular")

			got := changeMe(t, r, "right-password", tc.newPassword)

			assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
			assert.Equal(t, "bad_password", got.body["message"])
		})
	}
}

// An eight-character new password, Cyrillic letters or not, is saved as
// typed.
func TestChangeMeAcceptsAnEightCharacterPassword(t *testing.T) {
	installAuthWorld(t, activeReader())
	saved := installProfileChange(t)
	r := changeMeRouter("regular")

	got := changeMe(t, r, "right-password", "пароль12")

	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, "пароль12", saved.NewPassword)
}
