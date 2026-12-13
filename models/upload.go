package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// UploadStatus is where an upload is in its life (migration 88). The set is
// closed; the schema refuses anything else.
type UploadStatus string

const (
	UploadReceiving      UploadStatus = "receiving"
	UploadProcessing     UploadStatus = "processing"
	UploadFailed         UploadStatus = "failed"
	UploadDuplicate      UploadStatus = "duplicate"
	UploadDraft          UploadStatus = "draft"
	UploadSending        UploadStatus = "sending"
	UploadPending        UploadStatus = "pending"
	UploadApproving      UploadStatus = "approving"
	UploadApproved       UploadStatus = "approved"
	UploadApprovalFailed UploadStatus = "approval_failed"
	UploadRejected       UploadStatus = "rejected"
	UploadWithdrawn      UploadStatus = "withdrawn"
)

// UploadStatuses lists every status, in the schema's order.
func UploadStatuses() []UploadStatus {
	return []UploadStatus{UploadReceiving, UploadProcessing, UploadFailed, UploadDuplicate, UploadDraft,
		UploadSending, UploadPending, UploadApproving, UploadApproved, UploadApprovalFailed, UploadRejected,
		UploadWithdrawn}
}

// finalUploadStatuses are the statuses no transition leaves.
var finalUploadStatuses = map[UploadStatus]bool{
	UploadFailed: true, UploadDuplicate: true, UploadApproved: true, UploadRejected: true, UploadWithdrawn: true,
}

// IsFinal reports a status no transition leaves.
func (s UploadStatus) IsFinal() bool { return finalUploadStatuses[s] }

// Valid reports a status of the closed set.
func (s UploadStatus) Valid() bool {
	for _, known := range UploadStatuses() {
		if s == known {
			return true
		}
	}
	return false
}

// UploadErrorClass is why an upload failed, as its owner sees it (localized
// on the page). Moderator-only detail lives in the report, never here.
type UploadErrorClass string

const (
	UploadErrorNotEPUB          UploadErrorClass = "not_epub"
	UploadErrorDRM              UploadErrorClass = "drm"
	UploadErrorNoText           UploadErrorClass = "no_text"
	UploadErrorNoLanguage       UploadErrorClass = "no_language"
	UploadErrorTooLarge         UploadErrorClass = "too_large"
	UploadErrorBadArchive       UploadErrorClass = "bad_archive"
	UploadErrorNotFB2           UploadErrorClass = "not_fb2"
	UploadErrorUnsafeOnly       UploadErrorClass = "unsafe_only"
	UploadErrorProcessingFailed UploadErrorClass = "processing_failed"
	UploadErrorIntakeLost       UploadErrorClass = "intake_lost"
	UploadErrorExpired          UploadErrorClass = "expired"
	UploadErrorGenreMissing     UploadErrorClass = "genre_missing"
	UploadErrorScanFailed       UploadErrorClass = "scan_failed"
	// UploadErrorAccountDeleted withdrew an open upload whose uploader's
	// account was deleted.
	UploadErrorAccountDeleted UploadErrorClass = "account_deleted"
)

// UploadErrorClasses lists every class, in the schema's order.
func UploadErrorClasses() []UploadErrorClass {
	return []UploadErrorClass{UploadErrorNotEPUB, UploadErrorDRM, UploadErrorNoText, UploadErrorNoLanguage,
		UploadErrorTooLarge, UploadErrorBadArchive, UploadErrorNotFB2, UploadErrorUnsafeOnly,
		UploadErrorProcessingFailed, UploadErrorIntakeLost, UploadErrorExpired, UploadErrorGenreMissing,
		UploadErrorScanFailed, UploadErrorAccountDeleted}
}

// Valid reports a class of the closed set.
func (c UploadErrorClass) Valid() bool {
	for _, known := range UploadErrorClasses() {
		if c == known {
			return true
		}
	}
	return false
}

// UploadKind is the format a reader uploaded.
type UploadKind string

const (
	UploadKindEPUB   UploadKind = "epub"
	UploadKindFB2    UploadKind = "fb2"
	UploadKindFB2Zip UploadKind = "fb2zip"
)

// Valid reports a kind of the closed set.
func (k UploadKind) Valid() bool {
	return k == UploadKindEPUB || k == UploadKindFB2 || k == UploadKindFB2Zip
}

// UploadStage is a leased stage of the state machine.
type UploadStage string

const (
	// UploadStageProcess turns the original into the converted artifacts:
	// it claims processing records.
	UploadStageProcess UploadStage = "process"
	// UploadStageSend writes the artifacts the moderators judge: it claims
	// sending records.
	UploadStageSend UploadStage = "send"
	// UploadStageApprove packs and scans a decided upload (phase 4).
	UploadStageApprove UploadStage = "approve"
)

// UploadObjectKind is what a stored object of an upload is.
type UploadObjectKind string

const (
	UploadObjectOriginal      UploadObjectKind = "original"
	UploadObjectConvertedFB2  UploadObjectKind = "converted_fb2"
	UploadObjectConvertedEPUB UploadObjectKind = "converted_epub"
	UploadObjectConvertedMOBI UploadObjectKind = "converted_mobi"
	UploadObjectSentFB2       UploadObjectKind = "sent_fb2"
	UploadObjectSentEPUB      UploadObjectKind = "sent_epub"
	UploadObjectSentMOBI      UploadObjectKind = "sent_mobi"
	UploadObjectArchive       UploadObjectKind = "archive"
)

// UploadObjectKinds lists every kind, in the schema's order.
func UploadObjectKinds() []UploadObjectKind {
	return []UploadObjectKind{UploadObjectOriginal, UploadObjectConvertedFB2, UploadObjectConvertedEPUB,
		UploadObjectConvertedMOBI, UploadObjectSentFB2, UploadObjectSentEPUB, UploadObjectSentMOBI,
		UploadObjectArchive}
}

// Valid reports a kind of the closed set.
func (k UploadObjectKind) Valid() bool {
	for _, known := range UploadObjectKinds() {
		if k == known {
			return true
		}
	}
	return false
}

// UploadObjectState is where a ledger row is. A reserved object has no
// writer yet and so is not in the store; writing has its one admitted writer,
// whose PUT may land at any time; written exists and counts forever (a losing
// or orphaned generation included); committed is the one a record points at;
// released counts nothing, and turns written again if its object turns up.
type UploadObjectState string

const (
	UploadObjectReserved  UploadObjectState = "reserved"
	UploadObjectWriting   UploadObjectState = "writing"
	UploadObjectWritten   UploadObjectState = "written"
	UploadObjectCommitted UploadObjectState = "committed"
	UploadObjectReleased  UploadObjectState = "released"
)

// UploadMailKind is a decision mail the outbox sends once.
type UploadMailKind string

const (
	UploadMailApproved  UploadMailKind = "approved"
	UploadMailRejected  UploadMailKind = "rejected"
	UploadMailDuplicate UploadMailKind = "duplicate"
)

// UploadPerson is one name of a book's metadata.
type UploadPerson struct {
	First    string `json:"first,omitempty"`
	Middle   string `json:"middle,omitempty"`
	Last     string `json:"last,omitempty"`
	Nickname string `json:"nickname,omitempty"`
}

// UploadMetadata is a book's public metadata as extracted, edited and sent.
// Phase 5 bounds and normalizes it (uploadgate.NormalizeMetadata).
type UploadMetadata struct {
	Title        string         `json:"title"`
	Authors      []UploadPerson `json:"authors,omitempty"`
	Translators  []UploadPerson `json:"translators,omitempty"`
	Series       string         `json:"series,omitempty"`
	SeriesNumber int            `json:"series_number,omitempty"`
	Lang         string         `json:"lang,omitempty"`
	Genres       []string       `json:"genres,omitempty"`
	Annotation   string         `json:"annotation,omitempty"`
	Publisher    string         `json:"publisher,omitempty"`
	Year         string         `json:"year,omitempty"`
	WorkYear     string         `json:"work_year,omitempty"`
	ISBN         string         `json:"isbn,omitempty"`
}

// SimilarBook is a catalog book an upload may be another edition of.
type SimilarBook struct {
	BookID  int64  `json:"book_id"`
	Title   string `json:"title"`
	Authors string `json:"authors"`
	Lang    string `json:"lang"`
}

// Upload is one row of book_upload. It is the database's view: owner and
// moderator responses are separate allowlisted types built from it.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type Upload struct {
	tableName struct{} `pg:"book_upload,discard_unknown_columns"`

	ID       int64     `pg:"id,pk"`
	PublicID uuid.UUID `pg:"public_id,type:uuid"`
	// UploaderID is nil once the uploader's account is deleted.
	UploaderID       *int64          `pg:"uploader_id"`
	Status           UploadStatus    `pg:"status"`
	ErrorClass       *string         `pg:"error_class"`
	OriginalName     string          `pg:"original_name"`
	Kind             UploadKind      `pg:"kind"`
	OriginalSize     int64           `pg:"original_size"`
	OriginalSHA256   []byte          `pg:"original_sha256"`
	OriginalMD5      string          `pg:"original_md5"`
	SameFileUploadID *int64          `pg:"same_file_upload_id"`
	ConvertedGen     *int64          `pg:"converted_gen"`
	SentGen          *int64          `pg:"sent_gen"`
	SentSHA256       []byte          `pg:"sent_sha256"`
	ServedMD5        *string         `pg:"served_md5"`
	Report           json.RawMessage `pg:"report,type:jsonb"`
	ExtractedMeta    *UploadMetadata `pg:"extracted_meta,type:jsonb"`
	EditedMeta       *UploadMetadata `pg:"edited_meta,type:jsonb"`
	FinalMeta        *UploadMetadata `pg:"final_meta,type:jsonb"`
	SimilarBooks     []SimilarBook   `pg:"similar_books,type:jsonb"`
	OtherEdition     bool            `pg:"other_edition,use_zero"`
	// DecidedBy is nil once the moderator's account is deleted;
	// DecidedByName is their login at the decision and stays.
	DecidedBy      *int64     `pg:"decided_by"`
	DecidedByName  *string    `pg:"decided_by_name"`
	DecidedAt      *time.Time `pg:"decided_at"`
	DecisionReason *string    `pg:"decision_reason"`
	DecidedSHA256  []byte     `pg:"decided_sha256"`
	CatalogBookID  *int64     `pg:"catalog_book_id"`
	ArchiveSHA256  []byte     `pg:"archive_sha256"`
	LeaseOwner     *string    `pg:"lease_owner,type:uuid"`
	LeaseExpiresAt *time.Time `pg:"lease_expires_at"`
	LeaseAttempt   *int       `pg:"lease_attempt"`
	AttemptCount   int        `pg:"attempt_count,use_zero"`
	NextAttemptAt  time.Time  `pg:"next_attempt_at"`
	CreatedAt      time.Time  `pg:"created_at"`
	UpdatedAt      time.Time  `pg:"updated_at"`
	SentAt         *time.Time `pg:"sent_at"`
	FinishedAt     *time.Time `pg:"finished_at"`
}

// UploadObject is one row of book_upload_object, the storage ledger.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type UploadObject struct {
	tableName struct{} `pg:"book_upload_object,discard_unknown_columns"`

	ID            int64             `pg:"id,pk"`
	UploadID      int64             `pg:"upload_id"`
	Kind          UploadObjectKind  `pg:"kind"`
	Generation    int64             `pg:"generation"`
	ObjectKey     string            `pg:"object_key"`
	ReservedBytes int64             `pg:"reserved_bytes,use_zero"`
	Size          *int64            `pg:"size"`
	SHA256        []byte            `pg:"sha256"`
	State         UploadObjectState `pg:"state"`
	// AttemptNo is the attempt that reserved a derived object; nil for the
	// original.
	AttemptNo      *int       `pg:"attempt_no"`
	WriteStartedAt *time.Time `pg:"write_started_at"`
	CreatedAt      time.Time  `pg:"created_at"`
	UpdatedAt      time.Time  `pg:"updated_at"`
}

// UploadMail is one row of book_upload_mail, the decision outbox.
//
//lint:ignore U1000 tableName is read by go-pg through reflection.
type UploadMail struct {
	tableName struct{} `pg:"book_upload_mail,discard_unknown_columns"`

	ID             int64          `pg:"id,pk"`
	UploadID       int64          `pg:"upload_id"`
	Kind           UploadMailKind `pg:"kind"`
	LeaseOwner     *string        `pg:"lease_owner,type:uuid"`
	LeaseExpiresAt *time.Time     `pg:"lease_expires_at"`
	AttemptCount   int            `pg:"attempt_count,use_zero"`
	NextAttemptAt  time.Time      `pg:"next_attempt_at"`
	SentAt         *time.Time     `pg:"sent_at"`
	CreatedAt      time.Time      `pg:"created_at"`
}

// UploadObjectPrefix is where every upload object lives in the bucket, and the
// only prefix the uploads key may write.
const UploadObjectPrefix = "uploads/"
