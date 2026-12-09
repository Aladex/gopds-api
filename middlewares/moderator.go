package middlewares

import (
	"context"
	"net/http"
	"time"

	"gopds-api/database"
	"gopds-api/logging"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
)

// notFound is how every moderation route answers anyone who may not use it:
// the same as a route that does not exist.
const notFound = "not_found"

// moderatorCheckTimeout bounds the database read of RequireModeratorNow.
const moderatorCheckTimeout = 2 * time.Second

// ModeratorMiddleware admits a token that carries the moderator right (the
// flag or a superuser), as AdminMiddleware admits a superuser. Anyone else
// with a valid session gets 404.
func ModeratorMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := c.GetHeader("Authorization")
		if token == "" {
			var err error
			token, err = c.Cookie("token")
			if err != nil || token == "" {
				abortWithStatus(c, http.StatusUnauthorized, "required_token")
				return
			}
		}
		claims, err := validateToken(token)
		if err != nil {
			abortWithStatus(c, http.StatusUnauthorized, err.Error())
			return
		}
		if !claims.IsModerator {
			abortWithStatus(c, http.StatusNotFound, notFound)
			return
		}
		c.Set("username", claims.UserID)
		c.Set("user_id", claims.DatabaseID)
		c.Set("is_superuser", claims.IsSuperUser)
		c.Set("is_moderator", true)
		c.Next()
	}
}

// RequireModeratorNow asks the database whether the user is still a
// moderator, for the routes where a token's word is not enough: the original
// download and the verdict. It runs after ModeratorMiddleware; a revoked
// flag, or no user at all, is 404. A database error is 503 and admits nobody.
func RequireModeratorNow(db pg.DBI) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetInt64("user_id")
		if id <= 0 {
			abortWithStatus(c, http.StatusNotFound, notFound)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), moderatorCheckTimeout)
		defer cancel()
		ok, err := database.IsModeratorByID(ctx, db, id)
		if err != nil {
			logging.Errorf("re-reading the moderator flag: %v", err)
			abortWithStatus(c, http.StatusServiceUnavailable, "moderator_check_failed")
			return
		}
		if !ok {
			abortWithStatus(c, http.StatusNotFound, notFound)
			return
		}
		c.Next()
	}
}
