package middlewares

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// AdminMiddleware checks for admin privileges using the Authorization token.
func AdminMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		var token string
		var err error

		// Try to get token from header or cookie
		authHeader := c.GetHeader("Authorization")
		if authHeader != "" {
			token = authHeader
		} else {
			//
			token, err = c.Cookie("token")
			if err != nil || token == "" {
				abortWithStatus(c, http.StatusUnauthorized, "required_token")
				return
			}
		}

		// Validate token
		claims, err := validateToken(token)
		if err != nil {
			abortWithStatus(c, http.StatusUnauthorized, err.Error())
			return
		}
		// If user is not an admin, return 404
		if !claims.IsSuperUser {
			abortWithStatus(c, http.StatusNotFound, "not_admin")
			return
		}

		// Set username and user_id in context
		c.Set("username", claims.UserID)
		c.Set("user_id", claims.DatabaseID)
		c.Next()
	}
}
