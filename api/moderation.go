package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopds-api/database"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// The moderators' upload routes (plan Task 7.3). The group carries the
// session and the moderator right from the token (ModeratorMiddleware); the
// original download and the verdict ask the database again
// (RequireModeratorNow), and the verdict needs the CSRF header. Responses
// are models.ModeratorUploadView.

const (
	moderationUploadPage = 20
	// maxVerdictReasonRunes bounds a moderator's reason.
	maxVerdictReasonRunes = 1000

	verdictApprove = "approve"
	verdictReject  = "reject"
	verdictRetry   = "retry"

	fieldDecision = "decision"
	fieldReason   = "reason"
	reasonUnknown = "unknown"
	reasonTooLong = "too_long"

	uploadCodeBadStatus = "bad_status"
)

// originalExtensions is the file name extension of an original by kind.
var originalExtensions = map[models.UploadKind]string{
	models.UploadKindEPUB:   uploadFormatEPUB,
	models.UploadKindFB2:    uploadFormatFB2,
	models.UploadKindFB2Zip: "fb2.zip",
}

// SetupUploadModerationRoutes registers the moderators' upload routes on
// group, which carries the session and the moderator right.
func SetupUploadModerationRoutes(group gin.IRouter, h *UploadsAPI) {
	group.GET("", h.moderationUploads)
	group.GET("/:id", h.moderationUpload)
	group.GET("/:id/original", middlewares.RequireModeratorNow(h.db), h.original)
	group.POST("/:id/verdict", middlewares.CSRFMiddleware(), middlewares.RequireModeratorNow(h.db), h.verdict)
}

// anyUpload resolves :id as any upload.
func (h *UploadsAPI) anyUpload(c *gin.Context) (*models.Upload, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, false
	}
	up, err := database.GetUploadForModeration(c.Request.Context(), h.db, id)
	if errors.Is(err, database.ErrUploadNotFound) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, false
	}
	if err != nil {
		h.unavailable(c, "reading an upload for moderation", err)
		return nil, false
	}
	return up, true
}

// moderatorViews builds the list's views of ups, with their uploaders'
// logins and same-file notes.
func (h *UploadsAPI) moderatorViews(ctx context.Context, ups []models.Upload) ([]models.ModeratorUploadView, error) {
	var userIDs, uploadIDs []int64
	for i := range ups {
		if ups[i].UploaderID != nil {
			userIDs = append(userIDs, *ups[i].UploaderID)
		}
		if ups[i].SameFileUploadID != nil {
			uploadIDs = append(uploadIDs, *ups[i].SameFileUploadID)
		}
	}
	names, err := database.Usernames(ctx, h.db, userIDs)
	if err != nil {
		return nil, err
	}
	refs, err := database.UploadRefs(ctx, h.db, uploadIDs)
	if err != nil {
		return nil, err
	}
	out := make([]models.ModeratorUploadView, 0, len(ups))
	for i := range ups {
		up := &ups[i]
		var uploader *models.ModerationUser
		if up.UploaderID != nil {
			uploader = &models.ModerationUser{ID: *up.UploaderID, Username: names[*up.UploaderID]}
		}
		var sameFile *uuid.UUID
		if up.SameFileUploadID != nil {
			if ref, ok := refs[*up.SameFileUploadID]; ok {
				id := ref.PublicID
				sameFile = &id
			}
		}
		out = append(out, models.NewModeratorUploadView(up, uploader, sameFile))
	}
	return out, nil
}

// moderationUploads godoc
// @Summary List uploads for moderation
// @Description Uploads of one status (pending by default), oldest first
// @Tags moderation
// @Produce json
// @Param status query string false "Status, pending by default"
// @Param page query int false "Page, from 1"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Router /api/moderation/uploads [get]
func (h *UploadsAPI) moderationUploads(c *gin.Context) {
	status := models.UploadStatus(c.DefaultQuery("status", string(models.UploadPending)))
	if !status.Valid() {
		uploadAbort(c, http.StatusBadRequest, uploadCodeBadStatus)
		return
	}
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}
	page = min(page, maxUploadListPage)
	ctx := c.Request.Context()
	rows, err := database.ListModerationUploads(ctx, h.db, status,
		database.Page{Limit: moderationUploadPage + 1, Offset: (page - 1) * moderationUploadPage})
	if err != nil {
		h.unavailable(c, "listing uploads for moderation", err)
		return
	}
	more := len(rows) > moderationUploadPage
	if more {
		rows = rows[:moderationUploadPage]
	}
	views, err := h.moderatorViews(ctx, rows)
	if err != nil {
		h.unavailable(c, "reading the people of uploads", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{uploadKeyUploads: views, uploadKeyHasMore: more})
}

// moderationUpload godoc
// @Summary One upload for moderation
// @Tags moderation
// @Produce json
// @Param id path string true "Upload id"
// @Success 200 {object} models.ModeratorUploadView
// @Failure 404 {object} map[string]string
// @Router /api/moderation/uploads/{id} [get]
func (h *UploadsAPI) moderationUpload(c *gin.Context) {
	up, ok := h.anyUpload(c)
	if !ok {
		return
	}
	h.answerModeratorView(c, up)
}

func (h *UploadsAPI) answerModeratorView(c *gin.Context, up *models.Upload) {
	views, err := h.moderatorViews(c.Request.Context(), []models.Upload{*up})
	if err != nil {
		h.unavailable(c, "reading the people of an upload", err)
		return
	}
	view := views[0]
	view.WithDetail(up)
	titles, err := database.GenreTitles(c.Request.Context(), h.db, view.GenreCodes())
	if err != nil {
		h.unavailable(c, "reading the genre titles of an upload", err)
		return
	}
	view.GenreTitles = titles
	if h.requests != nil && h.requests.Admits(c.GetBool("is_moderator")) {
		linked, similar, err := database.RequestsForUpload(c.Request.Context(), h.db, up.ID)
		if err != nil {
			h.unavailable(c, "reading the requests of an upload", err)
			return
		}
		view.Requests = models.NewUploadRequestsView(linked, similar)
	}
	c.JSON(http.StatusOK, view)
}

// original godoc
// @Summary Download an upload's original file
// @Description The uploaded bytes as an attachment, never rendered; the moderator right is read from the database
// @Tags moderation
// @Produce octet-stream
// @Param id path string true "Upload id"
// @Success 200 {file} file
// @Failure 404 {object} map[string]string
// @Router /api/moderation/uploads/{id}/original [get]
func (h *UploadsAPI) original(c *gin.Context) {
	up, ok := h.anyUpload(c)
	if !ok {
		return
	}
	obj, err := database.UploadOriginal(c.Request.Context(), h.db, up.ID)
	if errors.Is(err, database.ErrUploadNotFound) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return
	}
	if err != nil {
		h.unavailable(c, "reading an original", err)
		return
	}
	header := c.Writer.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Disposition", `attachment; filename="upload-`+up.PublicID.String()+"."+
		originalExtensions[up.Kind]+`"`)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	header.Set("Cache-Control", uploadsNoStore)
	header.Set("Content-Length", strconv.FormatInt(*obj.Size, 10))
	c.Status(http.StatusOK)
	if *obj.Size == 0 {
		c.Writer.WriteHeaderNow()
		return
	}
	if err := h.store.Stream(c.Request.Context(), h.store.Key(obj.ObjectKey), c.Writer, 0, *obj.Size); err != nil {
		logging.Errorf("Uploads: streaming the original of upload %d: %v", up.ID, err)
	}
}

// uploadVerdictRequest is the body of a verdict.
type uploadVerdictRequest struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// verdict godoc
// @Summary Decide an upload
// @Description approve or reject a pending upload, retry or reject one whose publishing failed; a rejection needs a reason
// @Tags moderation
// @Accept json
// @Produce json
// @Param id path string true "Upload id"
// @Param body body uploadVerdictRequest true "The decision"
// @Success 200 {object} models.ModeratorUploadView
// @Failure 404 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Failure 422 {object} map[string]interface{}
// @Router /api/moderation/uploads/{id}/verdict [post]
// checkVerdict is the request's trimmed reason and the fields it refuses.
func checkVerdict(req *uploadVerdictRequest) (reason string, fields map[string]string) {
	reason = strings.TrimSpace(req.Reason)
	fields = map[string]string{}
	switch req.Decision {
	case verdictApprove, verdictRetry:
	case verdictReject:
		if reason == "" {
			fields[fieldReason] = fieldReasonRequired
		}
	default:
		fields[fieldDecision] = reasonUnknown
	}
	if utf8.RuneCountInString(reason) > maxVerdictReasonRunes {
		fields[fieldReason] = reasonTooLong
	}
	return reason, fields
}

func (h *UploadsAPI) verdict(c *gin.Context) {
	up, ok := h.anyUpload(c)
	if !ok {
		return
	}
	var req uploadVerdictRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		uploadAbort(c, http.StatusBadRequest, uploadCodeInvalid)
		return
	}
	reason, fields := checkVerdict(&req)
	if len(fields) > 0 {
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{jsonKeyError: uploadCodeInvalid,
			uploadKeyFields: fields})
		return
	}
	ctx := c.Request.Context()
	moderator := c.GetInt64("user_id")
	var err error
	switch req.Decision {
	case verdictApprove:
		if up.Status != models.UploadPending {
			err = database.ErrUploadConflict
			break
		}
		err = database.Decide(ctx, h.db, up.ID, moderator, database.Verdict{Approve: true})
	case verdictRetry:
		err = database.RetryApproval(ctx, h.db, up.ID, moderator)
	case verdictReject:
		err = database.Decide(ctx, h.db, up.ID, moderator, database.Verdict{Reason: reason})
	}
	if errors.Is(err, database.ErrUploadConflict) {
		uploadAbort(c, http.StatusConflict, uploadCodeConflict)
		return
	}
	if err != nil {
		h.unavailable(c, "recording a verdict", err)
		return
	}
	fresh, err := database.GetUploadForModeration(ctx, h.db, up.PublicID)
	if err != nil {
		h.unavailable(c, "reading a decided upload", err)
		return
	}
	h.answerModeratorView(c, fresh)
}
