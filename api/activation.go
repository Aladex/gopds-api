package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"gopds-api/database"
	"gopds-api/email"
	"gopds-api/httputil"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/models"
	"gopds-api/sessions"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
)

// Seams for tests: the user table and the mail relay.
var (
	checkUserCredentials = database.CheckUser
	sendActivationEmail  = email.SendActivationEmail
)

// inactiveAccountError is the login answer for the right password on an
// account whose address is not confirmed yet. The message stays the string
// older clients already map; the masked address tells the owner where the
// link went.
type inactiveAccountError struct {
	Code    int    `json:"code" example:"403"`
	Message string `json:"message" example:"user not active"`
	Email   string `json:"email" example:"a***@gmail.com"`
}

// activationSent is the answer to a resend that went out.
type activationSent struct {
	Message string `json:"message" example:"activation_sent"`
	Email   string `json:"email" example:"a***@gmail.com"`
}

// activationLimited is the answer to a resend refused by the per-account
// limit: which limit, and how many seconds until another email may go.
type activationLimited struct {
	Code       int    `json:"code" example:"429"`
	Message    string `json:"message" example:"too_many_requests"`
	Limit      string `json:"limit" example:"minute"`
	RetryAfter int    `json:"retry_after" example:"42"`
}

// credentialsRefused writes the answer a login with these credentials gets
// when they are wrong, and reports whether it did. Login and resend share it,
// so neither can tell a stranger more than the other.
func credentialsRefused(c *gin.Context, ok bool, err error) bool {
	if err != nil {
		httputil.NewError(c, http.StatusForbidden, errors.New("bad_credentials"))
		return true
	}
	if !ok {
		httputil.NewError(c, http.StatusForbidden, errors.New("bad password"))
		return true
	}
	return false
}

// maskEmail shows enough of an address for its owner to recognise it: the
// first character of the local part, then *** and the whole domain.
func maskEmail(address string) string {
	address = strings.TrimSpace(address)
	if address == "" {
		return ""
	}
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return "***"
	}
	local, domain := address[:at], address[at+1:]
	// A rune, not a byte: a Cyrillic first letter is two bytes.
	_, size := utf8.DecodeRuneInString(local)
	return local[:size] + "***@" + domain
}

// sendActivationLink mints a fresh day-long token for login and mails the
// activation link to address, the way registration always has.
func sendActivationLink(login, address string) {
	token := sessions.GenerateActivationToken(login)
	message := email.SendType{
		// The wording comes from the configured language; only the address
		// and the link are this request's to know.
		URL:   fmt.Sprintf("%s/activate/%s", viper.GetString("project_url"), token),
		Email: address,
	}
	activationMailsInFlight.Add(1)
	go func() {
		defer activationMailsInFlight.Done()
		if err := sendActivationEmail(message); err != nil {
			logging.Error(err)
		}
	}()
}

// activationMailsInFlight counts the activation emails still being sent, so
// whoever swaps the sender (the tests) can wait for them first.
var activationMailsInFlight sync.WaitGroup

// recordRegistrationEmail counts the email registration sends toward the
// account's limits, so "send again" on the success screen does not mail a
// second link within the same minute.
func recordRegistrationEmail(login string) {
	if _, err := middlewares.ReserveActivationEmail(login); err != nil {
		logging.Errorf("counting the registration email: %v", err)
	}
}

// ResendActivation mails a fresh activation link to an unconfirmed account
// Auth godoc
// @Summary Resend the activation email
// @Description Sends a new activation link (valid 24 hours) to the address of an unconfirmed account. Ownership is proven by the password; at most one email a minute and five a day per account.
// @Tags login
// @Accept  json
// @Produce  json
// @Param  body body models.LoginRequest true "Login Data"
// @Success 200 {object} activationSent
// @Failure 400 {object} httputil.HTTPError
// @Failure 403 {object} httputil.HTTPError "Wrong credentials, the same answer login gives"
// @Failure 409 {object} httputil.HTTPError "already_active"
// @Failure 429 {object} activationLimited
// @Failure 503 {object} httputil.HTTPError
// @Router /api/activation/resend [post]
func ResendActivation(c *gin.Context) {
	var req models.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httputil.NewError(c, http.StatusBadRequest, errors.New("invalid_request"))
		return
	}

	// The password, never the login alone: otherwise anyone could fill a
	// stranger's mailbox with our emails.
	ok, dbUser, err := checkUserCredentials(req)
	if credentialsRefused(c, ok, err) {
		return
	}
	if dbUser.Active {
		httputil.NewError(c, http.StatusConflict, errors.New("already_active"))
		return
	}

	verdict, err := middlewares.ReserveActivationEmail(dbUser.Login)
	if err != nil {
		logging.Errorf("activation resend limiter: %v", err)
		httputil.NewError(c, http.StatusServiceUnavailable, errors.New("try_later"))
		return
	}
	if !verdict.Allowed() {
		c.Header("Retry-After", strconv.Itoa(verdict.RetryAfter))
		c.JSON(http.StatusTooManyRequests, activationLimited{
			Code:       http.StatusTooManyRequests,
			Message:    "too_many_requests",
			Limit:      verdict.Limit,
			RetryAfter: verdict.RetryAfter,
		})
		return
	}

	sendActivationLink(dbUser.Login, dbUser.Email)
	c.JSON(http.StatusOK, activationSent{Message: "activation_sent", Email: maskEmail(dbUser.Email)})
}
