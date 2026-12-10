package models

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
)

// RequestStatus is where a book request is in its life (migration 90). The
// set is closed; the schema refuses anything else.
type RequestStatus string

const (
	RequestWaiting     RequestStatus = "waiting"
	RequestClaimed     RequestStatus = "claimed"
	RequestBought      RequestStatus = "bought"
	RequestAppeared    RequestStatus = "appeared"
	RequestNotPossible RequestStatus = "not_possible"
	RequestRemoved     RequestStatus = "removed"
	RequestMerged      RequestStatus = "merged"
	RequestAbandoned   RequestStatus = "abandoned"
)

// RequestStatuses lists every status, in the schema's order.
func RequestStatuses() []RequestStatus {
	return []RequestStatus{RequestWaiting, RequestClaimed, RequestBought, RequestAppeared, RequestNotPossible,
		RequestRemoved, RequestMerged, RequestAbandoned}
}

// OpenRequestStatuses are the statuses a request is still wanted in.
func OpenRequestStatuses() []RequestStatus {
	return []RequestStatus{RequestWaiting, RequestClaimed, RequestBought}
}

// Valid reports a status of the closed set.
func (s RequestStatus) Valid() bool { return slices.Contains(RequestStatuses(), s) }

// IsOpen reports a request still wanted: waiting, claimed or bought.
func (s RequestStatus) IsOpen() bool { return slices.Contains(OpenRequestStatuses(), s) }

// IsFinal reports a status no transition leaves.
func (s RequestStatus) IsFinal() bool { return s.Valid() && !s.IsOpen() }

// RequestSource is where the book of an appeared request came from.
type RequestSource string

const (
	SourceBought  RequestSource = "bought"
	SourceUpload  RequestSource = "upload"
	SourceArchive RequestSource = "archive"
	SourceFree    RequestSource = "free"
	SourceCatalog RequestSource = "catalog"
)

// Valid reports a source of the closed set.
func (s RequestSource) Valid() bool {
	return slices.Contains([]RequestSource{SourceBought, SourceUpload, SourceArchive, SourceFree, SourceCatalog}, s)
}

// RequestReasonClass is why a request was closed as not possible or removed.
type RequestReasonClass string

const (
	// Not possible.
	ReasonNoEbook      RequestReasonClass = "no_ebook"
	ReasonRegion       RequestReasonClass = "region"
	ReasonTooExpensive RequestReasonClass = "too_expensive"
	// Removed.
	ReasonNotABook  RequestReasonClass = "not_a_book"
	ReasonDuplicate RequestReasonClass = "duplicate"
	ReasonRudeOrAd  RequestReasonClass = "rude_or_ad"
	ReasonBanned    RequestReasonClass = "banned"
	// Either.
	ReasonOther RequestReasonClass = "other"
)

// ValidFor reports whether the class belongs to the closing status.
func (c RequestReasonClass) ValidFor(s RequestStatus) bool {
	if s == RequestNotPossible {
		return slices.Contains([]RequestReasonClass{ReasonNoEbook, ReasonRegion, ReasonTooExpensive, ReasonOther}, c)
	}
	if s == RequestRemoved {
		return slices.Contains([]RequestReasonClass{ReasonNotABook, ReasonDuplicate, ReasonRudeOrAd, ReasonBanned,
			ReasonOther}, c)
	}
	return false
}

// MatchState is where a proposed or remembered pair of request and book is.
type MatchState string

const (
	MatchPending    MatchState = "pending"
	MatchConfirmed  MatchState = "confirmed"
	MatchRejected   MatchState = "rejected"
	MatchSuperseded MatchState = "superseded"
	// MatchInfo is a book the reader saw in the form's check and sent the
	// request anyway: remembered, never proposed.
	MatchInfo MatchState = "info"
)

// MatchVerdict is why a book was paired with a request.
type MatchVerdict string

const (
	VerdictEntity          MatchVerdict = "entity"
	VerdictName            MatchVerdict = "name"
	VerdictTitleOnly       MatchVerdict = "title_only"
	VerdictUploadDuplicate MatchVerdict = "upload_duplicate"
	VerdictUserSaw         MatchVerdict = "user_saw"
)

// RequestMailKind is the mail a request sends.
type RequestMailKind string

const (
	RequestMailAppeared    RequestMailKind = "appeared"
	RequestMailNotPossible RequestMailKind = "not_possible"
	RequestMailRemoved     RequestMailKind = "removed"
)

// Request is one row of book_request. It is the database's view: public,
// owner and moderator responses are separate allowlisted types built from it.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type Request struct {
	tableName struct{} `pg:"book_request,discard_unknown_columns"`

	ID       int64     `pg:"id,pk"`
	PublicID uuid.UUID `pg:"public_id,type:uuid"`
	// FilerID is nil once the filer's account is deleted.
	FilerID         *int64        `pg:"filer_id"`
	Title           string        `pg:"title"`
	Author          string        `pg:"author,use_zero"`
	Lang            string        `pg:"lang,use_zero"`
	TitleKey        string        `pg:"title_key,use_zero"`
	SearchText      string        `pg:"search_text,use_zero"`
	AuthorEntityIDs []uuid.UUID   `pg:"author_entity_ids,type:uuid[],array"`
	Status          RequestStatus `pg:"status"`
	Voters          int           `pg:"voters,use_zero"`
	// ClaimedBy is nil on an open request whose claimer's account was
	// deleted after buying.
	ClaimedBy     *int64              `pg:"claimed_by"`
	ClaimedAt     *time.Time          `pg:"claimed_at"`
	BoughtAt      *time.Time          `pg:"bought_at"`
	BookID        *int64              `pg:"book_id"`
	Source        *RequestSource      `pg:"source"`
	ReasonClass   *RequestReasonClass `pg:"reason_class"`
	ReasonText    *string             `pg:"reason_text"`
	MergedInto    *int64              `pg:"merged_into"`
	VotersAtClose *int                `pg:"voters_at_close"`
	// DecidedBy is nil once the moderator's account is deleted;
	// DecidedByName is their login at the decision and stays.
	DecidedBy       *int64     `pg:"decided_by"`
	DecidedByName   *string    `pg:"decided_by_name"`
	ClosedAt        *time.Time `pg:"closed_at"`
	StatusChangedAt time.Time  `pg:"status_changed_at"`
	BackfilledAt    *time.Time `pg:"backfilled_at"`
	SweptAt         *time.Time `pg:"swept_at"`
	WalkKind        *string    `pg:"walk_kind"`
	WalkAfterTitle  *string    `pg:"walk_after_title"`
	WalkAfterID     *int64     `pg:"walk_after_id"`
	WalkStartedAt   *time.Time `pg:"walk_started_at"`
	WalkPages       *int       `pg:"walk_pages"`
	OpenComplaints  int        `pg:"open_complaints,use_zero"`
	CreatedAt       time.Time  `pg:"created_at"`
}

// RequestVote is one row of book_request_vote: a reader who wants the book,
// the filer included.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type RequestVote struct {
	tableName struct{} `pg:"book_request_vote,discard_unknown_columns"`

	RequestID int64     `pg:"request_id,pk"`
	UserID    int64     `pg:"user_id,pk"`
	Link      string    `pg:"link,use_zero"`
	Comment   string    `pg:"comment,use_zero"`
	CreatedAt time.Time `pg:"created_at"`
	SeenAt    time.Time `pg:"seen_at"`
}

// RequestMatch is one row of book_request_match.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type RequestMatch struct {
	tableName struct{} `pg:"book_request_match,discard_unknown_columns"`

	ID        int64        `pg:"id,pk"`
	RequestID int64        `pg:"request_id"`
	BookID    int64        `pg:"book_id"`
	Verdict   MatchVerdict `pg:"verdict"`
	State     MatchState   `pg:"state"`
	FoundAt   time.Time    `pg:"found_at"`
	DecidedBy *int64       `pg:"decided_by"`
	DecidedAt *time.Time   `pg:"decided_at"`
}

// RequestEvent is one row of book_request_event, the signed log.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type RequestEvent struct {
	tableName struct{} `pg:"book_request_event,discard_unknown_columns"`

	ID        int64 `pg:"id,pk"`
	RequestID int64 `pg:"request_id"`
	// ActorID is nil for the system, or once the actor's account is deleted;
	// ActorName is the actor's login at the time and stays.
	ActorID   *int64          `pg:"actor_id"`
	ActorName *string         `pg:"actor_name"`
	Action    string          `pg:"action"`
	Detail    json.RawMessage `pg:"detail,type:jsonb"`
	At        time.Time       `pg:"at"`
}

// RequestComplaint is one row of book_request_complaint.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type RequestComplaint struct {
	tableName struct{} `pg:"book_request_complaint,discard_unknown_columns"`

	RequestID  int64      `pg:"request_id,pk"`
	UserID     int64      `pg:"user_id,pk"`
	Note       string     `pg:"note,use_zero"`
	CreatedAt  time.Time  `pg:"created_at"`
	ResolvedAt *time.Time `pg:"resolved_at"`
	ResolvedBy *int64     `pg:"resolved_by"`
}

// RequestUploadLink is one row of book_request_upload: an upload a reader
// linked to a request.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type RequestUploadLink struct {
	tableName struct{} `pg:"book_request_upload,discard_unknown_columns"`

	UploadID   int64      `pg:"upload_id,pk"`
	RequestID  int64      `pg:"request_id"`
	UserID     int64      `pg:"user_id"`
	CreatedAt  time.Time  `pg:"created_at"`
	ResolvedAt *time.Time `pg:"resolved_at"`
	Outcome    *string    `pg:"outcome"`
}

// RequestMail is one row of book_request_mail, the request outbox.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type RequestMail struct {
	tableName struct{} `pg:"book_request_mail,discard_unknown_columns"`

	ID             int64           `pg:"id,pk"`
	RequestID      int64           `pg:"request_id"`
	UserID         int64           `pg:"user_id"`
	Kind           RequestMailKind `pg:"kind"`
	LeaseOwner     *string         `pg:"lease_owner,type:uuid"`
	LeaseExpiresAt *time.Time      `pg:"lease_expires_at"`
	AttemptCount   int             `pg:"attempt_count,use_zero"`
	NextAttemptAt  time.Time       `pg:"next_attempt_at"`
	SentAt         *time.Time      `pg:"sent_at"`
	CreatedAt      time.Time       `pg:"created_at"`
}
