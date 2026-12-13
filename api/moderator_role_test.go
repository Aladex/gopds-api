package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"
	"gopds-api/models"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// The profile says whether the reader may moderate: a moderator, or a
// superuser, who is one too.
func TestProfileCarriesTheModeratorRight(t *testing.T) {
	for _, tc := range []struct {
		user models.User
		want bool
	}{
		{models.User{Login: "mod", IsModerator: true}, true},
		{models.User{Login: "root", IsSuperUser: true}, true},
		{models.User{Login: "reader"}, false},
	} {
		profile := profileOf(&tc.user, false)
		require.NotNil(t, profile.IsModerator, tc.user.Login)
		require.Equal(t, tc.want, *profile.IsModerator, tc.user.Login)
	}
}

// A moderator's right lives in the access token until it expires; the next
// refresh reads the flag again, so clearing it ends the right within one
// access-token lifetime.
func TestRefreshDropsAClearedModeratorFlag(t *testing.T) {
	db := scanfixture.ScratchDB(t)
	installAuthWorld(t)
	key, refresh := viper.GetString("sessions.key"), viper.GetString("sessions.refresh")
	viper.Set("sessions.key", "refresh-test-access-key")
	viper.Set("sessions.refresh", "refresh-test-refresh-key")
	t.Cleanup(func() { viper.Set("sessions.key", key); viper.Set("sessions.refresh", refresh) })

	var id int64
	_, err := db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login, active)
		VALUES ('x', 'flagged', '', '', 'flagged@example.test', false, true, now(), now(), true) RETURNING id`)
	require.NoError(t, err)
	user, err := database.GetUser("flagged")
	require.NoError(t, err)
	require.True(t, user.IsModerator, "GetUser reads the flag")

	refreshOnce := func(refreshToken string) (*utils.Token, string) {
		t.Helper()
		r := gin.New()
		r.POST("/api/refresh-token", RefreshToken)
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/refresh-token", nil)
		req.AddCookie(&http.Cookie{Name: "refresh_token", Value: refreshToken})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var access, next string
		for _, c := range rec.Result().Cookies() {
			switch c.Name {
			case "token":
				access = c.Value
			case "refresh_token":
				next = c.Value
			}
		}
		claims, claimsErr := utils.AccessClaims(access)
		require.NoError(t, claimsErr)
		return claims, next
	}

	access, refreshToken, err := utils.CreateTokenPair(user)
	require.NoError(t, err)
	claims, err := utils.AccessClaims(access)
	require.NoError(t, err)
	require.True(t, claims.IsModerator, "the token issued while flagged")

	_, err = db.Exec(`UPDATE auth_user SET is_moderator = false WHERE id = ?`, id)
	require.NoError(t, err)
	claims, next := refreshOnce(refreshToken)
	require.False(t, claims.IsModerator, "a refresh after the flag was cleared")

	// The next refresh reads the flag again, however soon it comes.
	_, err = db.Exec(`UPDATE auth_user SET is_moderator = true WHERE id = ?`, id)
	require.NoError(t, err)
	claims, _ = refreshOnce(next)
	require.True(t, claims.IsModerator, "a refresh after the flag was set again")
}
