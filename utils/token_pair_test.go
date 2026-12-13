package utils

import (
	"testing"
	"time"

	"gopds-api/models"

	"github.com/golang-jwt/jwt/v4"
	"github.com/spf13/viper"
)

// withTokenKeys signs this test's tokens with keys of its own.
func withTokenKeys(t *testing.T) {
	t.Helper()
	key, refresh := viper.GetString("sessions.key"), viper.GetString("sessions.refresh")
	viper.Set("sessions.key", "pair-test-access-key")
	viper.Set("sessions.refresh", "pair-test-refresh-key")
	t.Cleanup(func() { viper.Set("sessions.key", key); viper.Set("sessions.refresh", refresh) })
}

// Every pair is its own, even for one user within one second: the claims of
// two such pairs are otherwise equal to the second, and a refresh would
// rotate to the very token it had just revoked.
func TestTokenPairsIssuedInOneSecondDiffer(t *testing.T) {
	withTokenKeys(t)
	frozen := time.Now()
	t.Cleanup(SetTokenClock(func() time.Time { return frozen }))

	user := models.User{ID: 7, Login: "reader"}
	seen := map[string]string{}
	for i := 0; i < 3; i++ {
		access, refresh, err := CreateTokenPair(user)
		if err != nil {
			t.Fatal(err)
		}
		for kind, token := range map[string]string{"access": access, "refresh": refresh} {
			if earlier, ok := seen[token]; ok {
				t.Fatalf("pair %d: its %s token repeats an earlier %s token", i, kind, earlier)
			}
			seen[token] = kind
		}
		if _, err := AccessClaims(access); err != nil {
			t.Fatalf("pair %d: access token: %v", i, err)
		}
		if _, _, _, err := CheckRefreshToken(refresh); err != nil {
			t.Fatalf("pair %d: refresh token: %v", i, err)
		}
	}
}

// Tokens issued before tokens carried an ID keep working: a reader logged in
// before the deploy is not logged out by it.
func TestTokensWithoutAnIDStillVerify(t *testing.T) {
	withTokenKeys(t)
	issued := time.Now().Add(-time.Minute)
	old := func(kind string, lifetime time.Duration, key string) string {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, Token{
			UserID:     "reader",
			DatabaseID: 7,
			TokenType:  kind,
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer:    "gopds-api",
				IssuedAt:  jwt.NewNumericDate(issued),
				ExpiresAt: jwt.NewNumericDate(issued.Add(lifetime)),
			},
		}).SignedString([]byte(viper.GetString(key)))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	if user, id, _, err := CheckAccessToken(old("access", 15*time.Minute, "sessions.key")); err != nil || user != "reader" || id != 7 {
		t.Errorf("an access token without an ID: %q %d %v", user, id, err)
	}
	if user, id, _, err := CheckRefreshToken(old("refresh", 7*24*time.Hour, "sessions.refresh")); err != nil || user != "reader" || id != 7 {
		t.Errorf("a refresh token without an ID: %q %d %v", user, id, err)
	}
}
