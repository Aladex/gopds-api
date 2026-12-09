// name the table; staticcheck sees a field nobody mentions.
//
//lint:file-ignore U1000 tableName is read by go-pg through reflection to
package models

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type LinkToken struct {
	Token string `form:"token" json:"token"`
}

type SignedURL struct {
	Expires   int64  `json:"expires" form:"expires"`
	Signature string `json:"signature" form:"signature"`
}

type UserTelegramRequest struct {
	TelegramID  int64  `json:"telegram_id"`
	Request     string `json:"request"`
	Page        int    `json:"page"`
	RequestType string `json:"request_type"`
	UpdateID    int    `json:"update_id"`
	MessageType string `json:"message_type"`
	BookID      int64  `json:"book_id"`
}

// User struct for user table
type User struct {
	tableName   struct{}  `pg:"auth_user,discard_unknown_columns" json:"-"`
	ID          int64     `pg:"id,pk" json:"id"`
	Login       string    `pg:"username" json:"username"`
	NewPassword string    `pg:"-" json:"new_password"`
	Password    string    `pg:"password" json:"-" form:"password"`
	LastLogin   time.Time `pg:"last_login" json:"last_login"`
	IsSuperUser bool      `pg:"is_superuser,use_zero" json:"is_superuser"`
	// IsModerator may moderate uploads (migration 88). A superuser may too,
	// whatever this says: tokens and the profile carry the effective right.
	IsModerator   bool   `pg:"is_moderator,use_zero" json:"is_moderator"`
	FirstName     string `pg:"first_name" json:"first_name" form:"first_name"`
	LastName      string `pg:"last_name" json:"last_name" form:"last_name"`
	BooksLang     string `pg:"books_lang" json:"books_lang" form:"books_lang"`
	InterfaceLang string `pg:"interface_lang" json:"interface_lang" form:"interface_lang"`
	Email         string `pg:"email" json:"email"`
	// The bot columns of the first Telegram connection. The connection lives
	// in telegram_bot / telegram_binding now; these are read once, at start,
	// to adopt old bots, and are never shown: a token is control of the bot.
	BotToken    string `pg:"bot_token" json:"-"`
	WebhookUUID string `pg:"webhook_uuid" json:"-"`
	TelegramID  int    `pg:"telegram_id" json:"-"`
	// Telegram is the connection as the admin list shows it, when there is one.
	Telegram        *UserTelegram       `pg:"-" json:"telegram,omitempty"`
	DateJoined      time.Time           `pg:"date_joined" json:"date_joined"`
	Active          bool                `pg:"active" json:"active"`
	Collections     []BookCollection    `pg:"rel:has-many" json:"collections"`
	TelegramRequest UserTelegramRequest `pg:"-" json:"-"`

	// Send to Kindle. The columns are NOT NULL, and go-pg writes a Go zero as
	// NULL unless told otherwise — so the address and both switches carry
	// use_zero, or turning a button off or clearing the address would fail on
	// every full-row update of the user. The switches also carry their
	// default: with use_zero alone an insert would write false over the
	// column's true, and a new reader would start with both buttons hidden.
	// The sender id has neither: the database assigns it on insert and it is
	// never written again.
	KindleEmail        string `pg:"kindle_email,use_zero" json:"-"`
	KindleSenderID     string `pg:"kindle_sender_id" json:"-"`
	ShowKindleButton   bool   `pg:"show_kindle_button,use_zero,default:true" json:"-"`
	ShowTelegramButton bool   `pg:"show_telegram_button,use_zero,default:true" json:"-"`
}

// UserTelegram is a user's Telegram connection, without secrets.
type UserTelegram struct {
	BotUsername string `json:"bot_username"`
	// State is connected, blocked or token_rejected.
	State string `json:"state"`
}

// LoggedInUser struct for user table with token
type LoggedInUser struct {
	User          string           `json:"username"`
	FirstName     string           `json:"first_name"`
	LastName      string           `json:"last_name"`
	BooksLang     string           `json:"books_lang"`
	InterfaceLang string           `json:"interface_lang"`
	HaveFavs      *bool            `json:"have_favs,omitempty"`
	Token         *string          `json:"token,omitempty"`
	Collections   []BookCollection `json:"collections"`
	IsSuperuser   *bool            `json:"is_superuser,omitempty"`
	IsModerator   *bool            `json:"is_moderator,omitempty"`
	DateJoined    *time.Time       `json:"date_joined,omitempty"`

	// KindleEmail is the reader's Send-to-Kindle address, "" when unset.
	KindleEmail string `json:"kindle_email"`
	// KindleSender is the full address their books are mailed from, the one
	// they approve on Amazon; "" when the installation names no domain.
	KindleSender       string `json:"kindle_sender"`
	ShowKindleButton   *bool  `json:"show_kindle_button,omitempty"`
	ShowTelegramButton *bool  `json:"show_telegram_button,omitempty"`
}

// LoginRequest struct for login request
type LoginRequest struct {
	Login    string `form:"username" json:"username" binding:"required"`
	Password string `form:"password" json:"password" binding:"required"`
}

// RegisterRequest struct for register request. Only the invite is required
// at binding: an empty or missing username, email or password is that
// field's own answer from CheckValues, not a malformed request.
type RegisterRequest struct {
	Login    string `form:"username" json:"username"`
	Password string `form:"password" json:"password"`
	Email    string `form:"email" json:"email"`
	Invite   string `form:"invite" json:"invite" binding:"required"`
}

// Invite struct for invite table
type Invite struct {
	tableName  struct{}  `pg:"invites,discard_unknown_columns" json:"-"`
	ID         int64     `pg:"id,pk" json:"id,omitempty" form:"id,omitempty"`
	Invite     string    `pg:"invite" json:"invite" form:"invite"`
	BeforeDate time.Time `pg:"before_date" json:"before_date" form:"before_date" time_format:"2006-01-02T15:04:05.000Z07:00"`
}

var (
	emailRegex = regexp.MustCompile("^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+" +
		"@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\\.[a-zA-Z0-9]" +
		"(?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$")
	// loginRegex admits Latin letters, digits, dot, underscore and hyphen.
	// The dot is on purpose: prod accounts already have one.
	loginRegex = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
)

// The codes a registration answer carries when a field fails, in the order
// the fields are checked. bad_password is the code the password change
// endpoints answer for the same rule.
const (
	CodeBadUsername = "bad_username"
	CodeBadEmail    = "bad_email"
	CodeBadPassword = "bad_password"
)

// MinPasswordLength is the smallest number of characters a password may
// have, wherever a new one is set.
const MinPasswordLength = 8

// PasswordTooShort reports whether the password has fewer characters than
// MinPasswordLength. Characters, not bytes: two bytes are one Cyrillic
// letter, not two of the eight.
func PasswordTooShort(password string) bool {
	return utf8.RuneCountInString(password) < MinPasswordLength
}

// CheckValues trims what a person cannot see around the login and the
// address — never around the password, whose spaces are characters someone
// chose — and reports the first field that fails, as the code the answer
// carries; "" is a valid request. The login is checked first, then the
// address, then the password. A login of spaces only trims to the empty
// string, which the regex rejects the same way.
func (r *RegisterRequest) CheckValues() string {
	r.Login = strings.TrimSpace(r.Login)
	r.Email = strings.TrimSpace(r.Email)
	if !loginRegex.MatchString(r.Login) {
		return CodeBadUsername
	}
	if !emailRegex.MatchString(r.Email) {
		return CodeBadEmail
	}
	if PasswordTooShort(r.Password) {
		return CodeBadPassword
	}
	return ""
}

// UserFilters params for user filters
type UserFilters struct {
	Limit    int    `form:"limit" json:"limit"`
	Offset   int    `form:"offset" json:"offset"`
	Username string `form:"username" json:"username"`
	Order    string `form:"order" json:"order"`
	DESC     bool   `form:"desc" json:"desc"`
}

// AdminCommandToUser command to user from admin panel
type AdminCommandToUser struct {
	Action string `form:"action"`
	User   User   `form:"user"`
}

// SelfUserChangeRequest structure
type SelfUserChangeRequest struct {
	FirstName     string `json:"first_name" form:"first_name"`
	LastName      string `json:"last_name" form:"last_name"`
	Password      string `json:"password" form:"password"`
	NewPassword   string `json:"new_password" form:"new_password"`
	BooksLang     string `json:"books_lang" form:"books_lang"`
	InterfaceLang string `json:"interface_lang" form:"interface_lang"`

	// The two book card buttons. Pointers, because the profile's Save sends
	// the whole form and a switch it does not mention must stay as it is:
	// nil leaves the setting alone, true and false set it.
	ShowKindleButton   *bool `json:"show_kindle_button" form:"show_kindle_button"`
	ShowTelegramButton *bool `json:"show_telegram_button" form:"show_telegram_button"`
}
