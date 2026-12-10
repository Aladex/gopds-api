package models

import (
	"time"

	"github.com/google/uuid"
)

// The JSON views of a book request. Each audience gets its own type and
// nothing else: the database row (Request) is never serialized, so a column
// added to it later reaches no response until a view names it.

// PublicRequestView is a request as any admitted reader sees it: no filer, no
// voter, no link, comment or complaint, no moderator. The book, its source,
// the close time and the voters at close are filled only for an appeared
// request; MergedInto only for a merged one.
type PublicRequestView struct {
	ID            uuid.UUID      `json:"id"`
	Title         string         `json:"title"`
	Author        string         `json:"author"`
	Voters        int            `json:"voters"`
	Status        RequestStatus  `json:"status"`
	YouWait       bool           `json:"you_wait"`
	MergedInto    *uuid.UUID     `json:"merged_into,omitempty"`
	BookID        *int64         `json:"book_id,omitempty"`
	Source        *RequestSource `json:"source,omitempty"`
	ClosedAt      *time.Time     `json:"closed_at,omitempty"`
	VotersAtClose *int           `json:"voters_at_close,omitempty"`
}

// OwnerRequestView is a request in its filer's or a voter's own list: the
// public fields, the caller's own vote, and why it closed. The reason text of
// a removed request reaches its filer only; the class reaches every owner.
type OwnerRequestView struct {
	PublicRequestView
	FiledByYou bool `json:"filed_by_you"`
	// VotedAt is nil for a filer who withdrew their own vote.
	VotedAt         *time.Time `json:"voted_at,omitempty"`
	StatusChangedAt time.Time  `json:"status_changed_at"`
	Changed         bool       `json:"changed"`
	ReasonClass     *string    `json:"reason_class,omitempty"`
	ReasonText      *string    `json:"reason_text,omitempty"`
}

// CatalogHitView is a catalog book the request form shows before sending:
// «похоже, она уже есть».
type CatalogHitView struct {
	BookID  int64     `json:"book_id"`
	Title   string    `json:"title"`
	Authors string    `json:"authors"`
	Lang    string    `json:"lang"`
	Added   time.Time `json:"added"`
}

// ModerationUser is an account as a moderator sees it beside a request.
type ModerationUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// ModerationVoteView is one vote with what the voter wrote.
type ModerationVoteView struct {
	UserID   int64     `json:"user_id"`
	Username string    `json:"username"`
	Link     string    `json:"link"`
	Comment  string    `json:"comment"`
	At       time.Time `json:"at"`
}

// ModerationMatchView is a proposed, rejected, confirmed or seen book.
type ModerationMatchView struct {
	ID      int64        `json:"id"`
	BookID  int64        `json:"book_id"`
	Title   string       `json:"title"`
	Authors string       `json:"authors"`
	Lang    string       `json:"lang"`
	Added   *time.Time   `json:"added,omitempty"`
	Verdict MatchVerdict `json:"verdict"`
	State   MatchState   `json:"state"`
}

// ModerationComplaintView is one complaint.
type ModerationComplaintView struct {
	Username string    `json:"username"`
	Note     string    `json:"note"`
	At       time.Time `json:"at"`
	Resolved bool      `json:"resolved"`
}

// ModerationUploadView is an upload a reader linked to the request.
type ModerationUploadView struct {
	UploadID uuid.UUID `json:"upload_id"`
	Status   string    `json:"status"`
}

// ModerationEventView is one signed event; Actor is nil for the system.
type ModerationEventView struct {
	Actor  *string        `json:"actor"`
	Action string         `json:"action"`
	Detail map[string]any `json:"detail"`
	At     time.Time      `json:"at"`
}

// ModerationRequestView is everything a moderator sees of a request. The list
// fills only the public fields and the people; the detail fills the rest.
type ModerationRequestView struct {
	PublicRequestView
	Lang           string                    `json:"lang"`
	Filer          *ModerationUser           `json:"filer"`
	ClaimedBy      *ModerationUser           `json:"claimed_by"`
	ClaimedAt      *time.Time                `json:"claimed_at"`
	BoughtAt       *time.Time                `json:"bought_at"`
	CreatedAt      time.Time                 `json:"created_at"`
	OpenComplaints int                       `json:"open_complaints"`
	PendingMatches int                       `json:"pending_matches"`
	Votes          []ModerationVoteView      `json:"votes,omitempty"`
	Matches        []ModerationMatchView     `json:"matches,omitempty"`
	Complaints     []ModerationComplaintView `json:"complaints,omitempty"`
	Uploads        []ModerationUploadView    `json:"uploads,omitempty"`
	Events         []ModerationEventView     `json:"events,omitempty"`
	ReasonClass    *string                   `json:"reason_class"`
	ReasonText     *string                   `json:"reason_text"`
	DecidedBy      *string                   `json:"decided_by"`
}
