package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// The response shapes of user uploads (plan Task 7.1, 7.3). Owner and
// moderator views are separate allowlisted types built from an Upload: the
// owner never sees storage names, the report, other uploads or raw errors,
// only their own data, the localized error class and the moderator's
// rejection reason.

// ownerStatuses is what the uploader is told for the internal statuses:
// receiving is still processing to them, and the steps of publishing are
// still pending until they end.
var ownerStatuses = map[UploadStatus]UploadStatus{
	UploadReceiving:      UploadProcessing,
	UploadApproving:      UploadPending,
	UploadApprovalFailed: UploadPending,
}

// OwnerStatus is the status an uploader sees for s.
func OwnerStatus(s UploadStatus) UploadStatus {
	if shown, ok := ownerStatuses[s]; ok {
		return shown
	}
	return s
}

// ownerReadable are the statuses whose artifacts the uploader may read: a
// draft's converted book, and the sent book while it waits and once approved.
var ownerReadable = map[UploadStatus]bool{
	UploadDraft: true, UploadPending: true, UploadApproving: true, UploadApprovalFailed: true, UploadApproved: true,
}

// OwnerMayRead reports whether the uploader may read the record's artifacts.
func OwnerMayRead(up *Upload) bool {
	return ownerReadable[up.Status] && up.ArtifactGeneration() != nil
}

// ArtifactGeneration is the generation the record's FB2, EPUB and MOBI are
// read at: the sent one once the uploader sent it, else the converted one;
// nil before processing made any.
func (u *Upload) ArtifactGeneration() *int64 {
	if u.SentGen != nil {
		return u.SentGen
	}
	return u.ConvertedGen
}

// ArtifactKind is the ledger kind of the record's format at its artifact
// generation: fb2, epub or mobi.
func (u *Upload) ArtifactKind(format string) (UploadObjectKind, bool) {
	sent := u.SentGen != nil
	switch format {
	case "fb2":
		return pick(sent, UploadObjectSentFB2, UploadObjectConvertedFB2), true
	case "epub":
		return pick(sent, UploadObjectSentEPUB, UploadObjectConvertedEPUB), true
	case "mobi":
		return pick(sent, UploadObjectSentMOBI, UploadObjectConvertedMOBI), true
	}
	return "", false
}

func pick(sent bool, ifSent, ifConverted UploadObjectKind) UploadObjectKind {
	if sent {
		return ifSent
	}
	return ifConverted
}

// ShownMeta is the record's metadata as its pages show it: the edits once
// made, else what the file carried.
func (u *Upload) ShownMeta() *UploadMetadata {
	if u.EditedMeta != nil {
		return u.EditedMeta
	}
	return u.ExtractedMeta
}

// OwnerUploadView is everything an uploader sees of their upload, and
// nothing else.
type OwnerUploadView struct {
	ID         uuid.UUID    `json:"id"`
	Status     UploadStatus `json:"status"`
	ErrorClass *string      `json:"error_class"`
	// Reason is the moderator's rejection reason, only on a rejection.
	Reason       *string         `json:"reason"`
	OriginalName string          `json:"original_name"`
	Kind         UploadKind      `json:"kind"`
	CreatedAt    time.Time       `json:"created_at"`
	Meta         *UploadMetadata `json:"meta"`
	SimilarBooks []SimilarBook   `json:"similar_books"`
	CanRead      bool            `json:"can_read"`
	CanEdit      bool            `json:"can_edit"`
	CanWithdraw  bool            `json:"can_withdraw"`
	// CatalogBookID is the catalog book an approved or duplicate upload is.
	CatalogBookID *int64 `json:"catalog_book_id"`
}

// NewOwnerUploadView is the uploader's view of up.
func NewOwnerUploadView(up *Upload) OwnerUploadView {
	v := OwnerUploadView{ID: up.PublicID, Status: OwnerStatus(up.Status), OriginalName: up.OriginalName,
		Kind: up.Kind, CreatedAt: up.CreatedAt, Meta: up.ShownMeta(), SimilarBooks: up.SimilarBooks,
		CanRead: OwnerMayRead(up), CanEdit: up.Status == UploadDraft,
		CanWithdraw:   up.Status == UploadDraft || up.Status == UploadPending,
		CatalogBookID: up.CatalogBookID}
	if v.SimilarBooks == nil {
		v.SimilarBooks = []SimilarBook{}
	}
	// A publishing failure is the moderators' to retry; the uploader is
	// still waiting, with no class of their own.
	if up.Status != UploadApprovalFailed {
		v.ErrorClass = up.ErrorClass
	}
	if up.Status == UploadRejected {
		v.Reason = up.DecisionReason
	}
	return v
}

// ModeratorUploadView is everything a moderator sees of an upload. The list
// leaves out the report and the three metadata sets; the detail fills them.
type ModeratorUploadView struct {
	ID           uuid.UUID    `json:"id"`
	Status       UploadStatus `json:"status"`
	ErrorClass   *string      `json:"error_class"`
	OriginalName string       `json:"original_name"`
	Kind         UploadKind   `json:"kind"`
	OriginalSize int64        `json:"original_size"`
	CreatedAt    time.Time    `json:"created_at"`
	SentAt       *time.Time   `json:"sent_at"`
	// Uploader is nil once the account is deleted.
	Uploader      *ModerationUser `json:"uploader"`
	Meta          *UploadMetadata `json:"meta"`
	ExtractedMeta *UploadMetadata `json:"extracted_meta,omitempty"`
	EditedMeta    *UploadMetadata `json:"edited_meta,omitempty"`
	FinalMeta     *UploadMetadata `json:"final_meta,omitempty"`
	Report        json.RawMessage `json:"report,omitempty" swaggertype:"object"`
	SimilarBooks  []SimilarBook   `json:"similar_books"`
	OtherEdition  bool            `json:"other_edition"`
	// SameFileUploadID is the first upload of the same bytes by someone else.
	SameFileUploadID *uuid.UUID `json:"same_file_upload_id"`
	CatalogBookID    *int64     `json:"catalog_book_id"`
	// DecidedBy is nil once the moderator's account is deleted;
	// DecidedByName, the signature, stays.
	DecidedBy      *int64     `json:"decided_by"`
	DecidedByName  *string    `json:"decided_by_name"`
	DecidedAt      *time.Time `json:"decided_at"`
	DecisionReason *string    `json:"decision_reason"`
	CanRead        bool       `json:"can_read"`
	CanApprove     bool       `json:"can_approve"`
	CanReject      bool       `json:"can_reject"`
	CanRetry       bool       `json:"can_retry"`
	// GenreTitles names the genre codes of the metadata above, as the
	// catalog titles them; a code without a title is not in it.
	GenreTitles map[string]string `json:"genre_titles,omitempty"`
	// Requests is the book requests the upload answers or resembles; absent
	// while requests are not open to the moderator.
	Requests *UploadRequestsView `json:"requests,omitempty"`
}

// UploadRequestsView is the request block of an upload's moderation
// detail: the request its uploader linked, and the open ones it looks like.
type UploadRequestsView struct {
	Linked  *UploadRequestView  `json:"linked"`
	Similar []UploadRequestView `json:"similar"`
}

// NewUploadRequestsView is the block of linked and similar: never nil, and
// its similar list an empty one rather than null.
func NewUploadRequestsView(linked *Request, similar []Request) *UploadRequestsView {
	v := &UploadRequestsView{Similar: make([]UploadRequestView, 0, len(similar))}
	if linked != nil {
		one := newUploadRequestView(linked)
		v.Linked = &one
	}
	for i := range similar {
		v.Similar = append(v.Similar, newUploadRequestView(&similar[i]))
	}
	return v
}

func newUploadRequestView(r *Request) UploadRequestView {
	return UploadRequestView{ID: r.PublicID, Title: r.Title, Author: r.Author, Voters: r.Voters, Status: r.Status}
}

// UploadRequestView is one request as the upload's detail names it.
type UploadRequestView struct {
	ID     uuid.UUID     `json:"id"`
	Title  string        `json:"title"`
	Author string        `json:"author"`
	Voters int           `json:"voters"`
	Status RequestStatus `json:"status"`
}

// NewModeratorUploadView is the list's view of up: uploader names the
// uploader, sameFile the other upload of the same bytes.
func NewModeratorUploadView(up *Upload, uploader *ModerationUser, sameFile *uuid.UUID) ModeratorUploadView {
	v := ModeratorUploadView{ID: up.PublicID, Status: up.Status, ErrorClass: up.ErrorClass,
		OriginalName: up.OriginalName, Kind: up.Kind, OriginalSize: up.OriginalSize, CreatedAt: up.CreatedAt,
		SentAt: up.SentAt, Uploader: uploader, Meta: up.ShownMeta(), SimilarBooks: up.SimilarBooks,
		OtherEdition: up.OtherEdition, SameFileUploadID: sameFile, CatalogBookID: up.CatalogBookID,
		DecidedBy: up.DecidedBy, DecidedByName: up.DecidedByName, DecidedAt: up.DecidedAt,
		DecisionReason: up.DecisionReason, CanRead: up.ArtifactGeneration() != nil,
		CanApprove: up.Status == UploadPending,
		CanReject:  up.Status == UploadPending || up.Status == UploadApprovalFailed,
		CanRetry:   up.Status == UploadApprovalFailed}
	if v.SimilarBooks == nil {
		v.SimilarBooks = []SimilarBook{}
	}
	return v
}

// WithDetail adds what only the detail shows.
func (v *ModeratorUploadView) WithDetail(up *Upload) {
	v.ExtractedMeta, v.EditedMeta, v.FinalMeta = up.ExtractedMeta, up.EditedMeta, up.FinalMeta
	v.Report = up.Report
}

// GenreCodes is every genre code the view's metadata names, each once, in
// the order they first appear.
func (v *ModeratorUploadView) GenreCodes() []string {
	seen := map[string]bool{}
	var codes []string
	for _, meta := range []*UploadMetadata{v.Meta, v.ExtractedMeta, v.EditedMeta, v.FinalMeta} {
		if meta == nil {
			continue
		}
		for _, code := range meta.Genres {
			if !seen[code] {
				seen[code] = true
				codes = append(codes, code)
			}
		}
	}
	return codes
}
