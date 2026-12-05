package api

import (
	"errors"
	"net/http"

	"gopds-api/database"
	"gopds-api/httputil"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
)

// Seams for tests: the invite and user tables.
var (
	checkInvite = database.CheckInvite
	createUser  = database.CreateUser
)

// Registration creates a new user
// Auth godoc
// @Summary Create a new user
// @Description Register a new user
// @Tags login
// @Accept  json
// @Produce  json
// @Param  body body models.RegisterRequest true "User Data"
// @Success 201 {object} string "User created successfully"
// @Failure 409 {object} httputil.HTTPError "Conflict - user already exists"
// @Failure 400 {object} httputil.HTTPError "Bad request - invalid input parameters"
// @Router /api/register [post]
func Registration(c *gin.Context) {
	var newUser models.RegisterRequest
	if err := c.ShouldBindJSON(&newUser); err == nil {
		if code := newUser.CheckValues(); code != "" {
			httputil.NewError(c, http.StatusBadRequest, errors.New(code))
			return
		}

		_, err := checkInvite(newUser.Invite)
		if err != nil {
			httputil.NewError(c, http.StatusBadRequest, errors.New("bad_invite"))
			return
		}

		err = createUser(newUser)
		if err != nil {
			httputil.NewError(c, http.StatusConflict, errors.New("user_exists"))
			return
		}

		recordRegistrationEmail(newUser.Login)
		sendActivationLink(newUser.Login, newUser.Email)

		c.JSON(201, "user_created")
		return
	}
	httputil.NewError(c, http.StatusBadRequest, errors.New("bad_request"))
}
