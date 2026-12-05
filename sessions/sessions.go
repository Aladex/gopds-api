package sessions

import (
	"context"
	"errors"
	"strings"
	"time"

	"gopds-api/logging"
	"gopds-api/models"
	"gopds-api/utils"

	"github.com/go-redis/redis"
	"github.com/google/uuid"
)

const themeKeyPrefix = "session:theme:"

// ErrSessionNotFound: the session store answered, and the token is not in
// it. Any other lookup error is infrastructure, not a verdict on the session.
var ErrSessionNotFound = errors.New("session_not_found")

// CheckSessionExists reports whether token has a live session, separating a
// confirmed miss from a store failure so callers can fail closed without
// treating a Redis blip as a logout.
func CheckSessionExists(ctx context.Context, token string) error {
	_, err := rdb.WithContext(ctx).Get(token).Result()
	if err == redis.Nil {
		return ErrSessionNotFound
	}
	return err
}

func CheckSessionKeyInRedis(ctx context.Context, token string) (string, error) {
	username, err := rdb.WithContext(ctx).Get(token).Result()
	if err != nil {
		return "", err
	}
	return username, nil
}

func SetSessionKey(ctx context.Context, lu models.LoggedInUser) error {
	_, err := rdb.WithContext(ctx).Set(*lu.Token, strings.ToLower(lu.User), 24*time.Hour).Result()
	if err != nil {
		logging.Error(err)
		return err
	}
	return nil
}

// DeleteSessionKey deletes a user's session key.
func DeleteSessionKey(ctx context.Context, lu models.LoggedInUser) error {
	_, err := rdb.WithContext(ctx).Del(*lu.Token, themeKeyPrefix+*lu.Token).Result()
	if err != nil {
		logging.Error(err)
		return err
	}
	return nil
}

// DropAllSessions removes all session keys for a user.
func DropAllSessions(token string) {
	username, _, _, err := utils.CheckAccessToken(token)
	if err != nil {
		logging.Error(err)
		return
	}
	keys, err := rdb.Keys("*").Result()
	if err != nil {
		logging.Error(err)
		return
	}
	for _, k := range keys {
		if strings.HasPrefix(k, themeKeyPrefix) {
			keyToken := strings.TrimPrefix(k, themeKeyPrefix)
			if checkedUser, _, _, err := utils.CheckAccessToken(keyToken); err == nil && checkedUser == username {
				rdb.Del(k)
			}
			continue
		}
		if checkedUser, _, _, err := utils.CheckAccessToken(k); err == nil && checkedUser == username {
			rdb.Del(k, themeKeyPrefix+k)
		}
	}
}

func SetThemeForToken(ctx context.Context, token, theme string) error {
	ttl, err := rdb.WithContext(ctx).TTL(token).Result()
	if err != nil || ttl <= 0 {
		ttl = 24 * time.Hour
	}
	_, err = rdb.WithContext(ctx).Set(themeKeyPrefix+token, theme, ttl).Result()
	if err != nil {
		logging.Error(err)
		return err
	}
	return nil
}

func GetThemeForToken(ctx context.Context, token string) (string, error) {
	theme, err := rdb.WithContext(ctx).Get(themeKeyPrefix + token).Result()
	if err != nil {
		if err == redis.Nil {
			return "", nil
		}
		return "", err
	}
	return theme, nil
}

// The two lifetimes of the one-per-login token. A reset link is short-lived
// because it changes a password; an activation link lives a day so that a
// person who registers in the evening can still use it in the morning.
const (
	passwordTokenTTL   = 90 * time.Minute
	activationTokenTTL = 24 * time.Hour
)

// GenerateTokenPassword generates a temporary token for password change.
func GenerateTokenPassword(user string) string {
	return generateToken(user, passwordTokenTTL)
}

// GenerateActivationToken generates the token for an activation link. It
// shares the store with the reset token, so a newer token of either kind
// replaces the older one.
func GenerateActivationToken(user string) string {
	return generateToken(user, activationTokenTTL)
}

func generateToken(user string, ttl time.Duration) string {
	token := uuid.New().String()
	if err := rdbToken.Set(user, token, ttl).Err(); err != nil {
		logging.Error(err)
	}
	return token
}

// CheckTokenPassword checks if a temporary token exists for a user.
func CheckTokenPassword(token string) string {
	keys, err := rdbToken.Keys("*").Result()
	if err != nil {
		logging.Error(err)
		return ""
	}
	for _, k := range keys {
		if rdbToken.Get(k).Val() == token {
			return k
		}
	}
	return ""
}

// DeleteTokenPassword removes a user's temporary token.
func DeleteTokenPassword(token string) {
	keys, err := rdbToken.Keys("*").Result()
	if err != nil {
		logging.Error(err)
		return
	}
	for _, k := range keys {
		if rdbToken.Get(k).Val() == token {
			rdbToken.Del(k)
		}
	}
}

// BlacklistRefreshToken adds a refresh token to blacklist
func BlacklistRefreshToken(ctx context.Context, refreshToken string) error {
	// Calculate remaining time until token expires (7 days max)
	remainingTime := 7 * 24 * time.Hour

	// Store in Redis with prefix to identify blacklisted tokens
	blacklistKey := "blacklist:refresh:" + refreshToken
	_, err := rdb.WithContext(ctx).Set(blacklistKey, "revoked", remainingTime).Result()
	if err != nil {
		logging.Error("Error blacklisting refresh token:", err)
		return err
	}
	return nil
}

// IsRefreshTokenBlacklisted checks if refresh token is blacklisted
func IsRefreshTokenBlacklisted(ctx context.Context, refreshToken string) bool {
	blacklistKey := "blacklist:refresh:" + refreshToken
	_, err := rdb.WithContext(ctx).Get(blacklistKey).Result()
	return err == nil // If key exists, token is blacklisted
}
