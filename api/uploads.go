package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/email"
	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadstore"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/models"
	"gopds-api/services/kindlesend"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// The uploader's routes (plan Task 7.1). Every route resolves the record as
// the caller's own first: anyone else's id, a moderator's included, is the
// same 404 as an id that does not exist. Then the status decides, and only
// then is the store touched. Responses are models.OwnerUploadView, never the
// row. cmd/gopds registers none of this while uploads.audience is off.

const (
	// ownUploadPage is the uploads of one page of the uploader's list.
	ownUploadPage = 20
	// maxUploadListPage bounds the page number a list asks for.
	maxUploadListPage = 1000

	uploadKeyUploads = "uploads"
	uploadKeyHasMore = "has_more"
	uploadKeyFields  = "fields"
	uploadKeyStatus  = "status"

	uploadCodeNotFound      = "not_found"
	uploadCodeConflict      = "conflict"
	uploadCodeInvalid       = "invalid"
	uploadCodeUnavailable   = "unavailable"
	uploadCodeRangeRefused  = "range_not_satisfiable"
	fieldOtherEdition       = "other_edition"
	fieldTitle              = "title"
	fieldReasonRequired     = "required"
	defaultUploadBookName   = "book"
	uploadsNoStore          = "private, no-store"
	uploadFormatFB2         = "fb2"
	uploadFormatEPUB        = "epub"
	uploadFormatMOBI        = "mobi"
	kindleCodeKeyStatusSent = "sent"
)

// UploadsAPI serves the uploader's routes and, in moderation.go, the
// moderators'.
type UploadsAPI struct {
	db      *pg.DB
	store   *uploadstore.Store
	cfg     config.UploadsConfig
	kindle  *kindlesend.Sender
	preview UploadPreviewService
	// requests, once set, adds the request block to an upload's detail.
	requests *config.RequestsConfig
}

// WithRequests lets the moderation detail show the book requests an upload
// answers, while cfg admits the moderator. Nil-safe: uploads off is a nil API.
func (h *UploadsAPI) WithRequests(cfg *config.RequestsConfig) *UploadsAPI {
	if h != nil {
		h.requests = cfg
	}
	return h
}

// NewUploadsAPI serves uploads from db and store (the uploads key, read
// only here), mails Kindle sends through kindle and reads books through
// preview.
func NewUploadsAPI(db *pg.DB, store *uploadstore.Store, cfg *config.UploadsConfig, kindle *kindlesend.Sender,
	preview UploadPreviewService) *UploadsAPI {
	return &UploadsAPI{db: db, store: store, cfg: *cfg, kindle: kindle, preview: preview}
}

// SetupUploadOwnerRoutes registers the uploader's routes on group, which
// carries the session. The group ends in the audience guard; mutations need
// the CSRF header too.
func SetupUploadOwnerRoutes(group gin.IRouter, h *UploadsAPI) {
	g := group.Group("", h.Admit)
	g.GET("", h.list)
	g.GET("/:id", h.detail)
	g.GET("/:id/file/:format", h.file)
	g.HEAD("/:id/file/:format", h.file)
	h.setupPreviewRoutes(g)
	write := g.Group("", middlewares.CSRFMiddleware())
	write.POST("/:id/send", h.send)
	write.POST("/:id/withdraw", h.withdraw)
	write.POST("/:id/kindle", h.sendToKindle)
}

// Admit is the audience guard: 404 unless uploads.audience admits the
// caller by the moderator right their token carries.
func (h *UploadsAPI) Admit(c *gin.Context) {
	if !h.cfg.Admits(c.GetBool("is_moderator")) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return
	}
	c.Next()
}

func uploadAbort(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{jsonKeyError: code})
}

// own resolves :id as one of the caller's uploads; it has answered when ok
// is false.
func (h *UploadsAPI) own(c *gin.Context) (*models.Upload, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, false
	}
	up, err := database.GetOwnUpload(c.Request.Context(), h.db, id, c.GetInt64("user_id"))
	if errors.Is(err, database.ErrUploadNotFound) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, false
	}
	if err != nil {
		h.unavailable(c, "reading an upload", err)
		return nil, false
	}
	return up, true
}

func (h *UploadsAPI) unavailable(c *gin.Context, what string, err error) {
	logging.Errorf("Uploads: %s: %v", what, err)
	uploadAbort(c, http.StatusServiceUnavailable, uploadCodeUnavailable)
}

// list godoc
// @Summary List my uploads
// @Description The caller's uploads, newest first, twenty to a page
// @Tags uploads
// @Produce json
// @Param page query int false "Page, from 1"
// @Success 200 {object} map[string]interface{}
// @Failure 404 {object} map[string]string
// @Router /api/uploads [get]
func (h *UploadsAPI) list(c *gin.Context) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}
	page = min(page, maxUploadListPage)
	rows, err := database.ListOwnUploads(c.Request.Context(), h.db, c.GetInt64("user_id"),
		database.Page{Limit: ownUploadPage + 1, Offset: (page - 1) * ownUploadPage})
	if err != nil {
		h.unavailable(c, "listing uploads", err)
		return
	}
	more := len(rows) > ownUploadPage
	if more {
		rows = rows[:ownUploadPage]
	}
	views := make([]models.OwnerUploadView, 0, len(rows))
	for i := range rows {
		views = append(views, models.NewOwnerUploadView(&rows[i]))
	}
	c.JSON(http.StatusOK, gin.H{uploadKeyUploads: views, uploadKeyHasMore: more})
}

// detail godoc
// @Summary One of my uploads
// @Tags uploads
// @Produce json
// @Param id path string true "Upload id"
// @Success 200 {object} models.OwnerUploadView
// @Failure 404 {object} map[string]string
// @Router /api/uploads/{id} [get]
func (h *UploadsAPI) detail(c *gin.Context) {
	up, ok := h.own(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, models.NewOwnerUploadView(up))
}

// uploadEditForm is what the draft form edits: the rest of the metadata
// stays as the file has it. WorkYear is the book's own year (FB2
// title-info), which a converted EPUB usually lacks; the edition's year
// (publish-info) is the file's and not in the form.
type uploadEditForm struct {
	Title        string                `json:"title"`
	Authors      []models.UploadPerson `json:"authors"`
	Series       string                `json:"series"`
	SeriesNumber int                   `json:"series_number"`
	Lang         string                `json:"lang"`
	WorkYear     string                `json:"work_year"`
}

// uploadSendRequest is the body of a send.
type uploadSendRequest struct {
	Meta         uploadEditForm `json:"meta"`
	OtherEdition bool           `json:"other_edition"`
}

// send godoc
// @Summary Send my draft to moderation
// @Description Validates the edited metadata and hands the draft to the send stage
// @Tags uploads
// @Accept json
// @Produce json
// @Param id path string true "Upload id"
// @Param body body uploadSendRequest true "Edited metadata"
// @Success 200 {object} models.OwnerUploadView
// @Failure 404 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Failure 422 {object} map[string]interface{}
// @Router /api/uploads/{id}/send [post]
func (h *UploadsAPI) send(c *gin.Context) {
	up, ok := h.own(c)
	if !ok {
		return
	}
	if up.Status != models.UploadDraft || up.ShownMeta() == nil {
		uploadAbort(c, http.StatusConflict, uploadCodeConflict)
		return
	}
	var req uploadSendRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		uploadAbort(c, http.StatusBadRequest, uploadCodeInvalid)
		return
	}
	ctx := c.Request.Context()
	genres, err := database.UploadGenreSet(ctx, h.db)
	if err != nil {
		h.unavailable(c, "reading genres", err)
		return
	}
	meta, fields := editedMeta(up.ShownMeta(), &req.Meta, genres)
	if len(fields) > 0 {
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{jsonKeyError: uploadCodeInvalid,
			uploadKeyFields: fields})
		return
	}
	err = database.RequestSend(ctx, h.db, up.ID, c.GetInt64("user_id"), &meta, req.OtherEdition)
	switch {
	case errors.Is(err, database.ErrNeedsOtherEdition):
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{jsonKeyError: uploadCodeInvalid,
			uploadKeyFields: map[string]string{fieldOtherEdition: fieldReasonRequired}})
		return
	case errors.Is(err, database.ErrUploadConflict):
		uploadAbort(c, http.StatusConflict, uploadCodeConflict)
		return
	case err != nil:
		h.unavailable(c, "sending an upload", err)
		return
	}
	h.answerFresh(c, up.PublicID)
}

// editedMeta puts the form's fields over base and normalizes the result by
// the one metadata policy, against the catalog's genres. The fields it
// refuses come back by name.
func editedMeta(base *models.UploadMetadata, form *uploadEditForm,
	genres map[string]bool) (meta models.UploadMetadata, fields map[string]string) {
	merged := *base
	merged.Title, merged.Authors, merged.Series = form.Title, form.Authors, form.Series
	merged.SeriesNumber, merged.Lang, merged.WorkYear = form.SeriesNumber, form.Lang, form.WorkYear
	meta, errs := uploadgate.NormalizeMetadata(merged, uploadgate.DefaultLimits().Meta, genres)
	fields = map[string]string{}
	for _, e := range errs {
		if _, seen := fields[e.Field]; !seen {
			fields[e.Field] = e.Reason
		}
	}
	if len(errs) == 0 && strings.TrimSpace(meta.Title) == "" {
		fields[fieldTitle] = fieldReasonRequired
	}
	return meta, fields
}

// answerFresh answers with the caller's upload as it is now.
func (h *UploadsAPI) answerFresh(c *gin.Context, id uuid.UUID) {
	up, err := database.GetOwnUpload(c.Request.Context(), h.db, id, c.GetInt64("user_id"))
	if err != nil {
		h.unavailable(c, "reading an upload back", err)
		return
	}
	c.JSON(http.StatusOK, models.NewOwnerUploadView(up))
}

// withdraw godoc
// @Summary Withdraw my draft or pending upload
// @Tags uploads
// @Produce json
// @Param id path string true "Upload id"
// @Success 200 {object} models.OwnerUploadView
// @Failure 404 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Router /api/uploads/{id}/withdraw [post]
func (h *UploadsAPI) withdraw(c *gin.Context) {
	up, ok := h.own(c)
	if !ok {
		return
	}
	err := database.Withdraw(c.Request.Context(), h.db, up.ID, c.GetInt64("user_id"))
	if errors.Is(err, database.ErrUploadConflict) {
		uploadAbort(c, http.StatusConflict, uploadCodeConflict)
		return
	}
	if err != nil {
		h.unavailable(c, "withdrawing an upload", err)
		return
	}
	h.answerFresh(c, up.PublicID)
}

// readable resolves the caller's upload whose artifacts they may read, and
// the committed artifact of format at its generation.
func (h *UploadsAPI) readable(c *gin.Context, format string) (*models.Upload, *models.UploadObject, bool) {
	up, ok := h.own(c)
	if !ok {
		return nil, nil, false
	}
	kind, known := up.ArtifactKind(format)
	if !known || !models.OwnerMayRead(up) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, nil, false
	}
	obj, err := database.UploadArtifact(c.Request.Context(), h.db, up.ID, kind, *up.ArtifactGeneration())
	if errors.Is(err, database.ErrUploadNotFound) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, nil, false
	}
	if err != nil {
		h.unavailable(c, "reading an artifact", err)
		return nil, nil, false
	}
	return up, obj, true
}

// uploadDownloadName is the file name an upload's artifact is saved under:
// the catalog's name rule over the title.
func uploadDownloadName(up *models.Upload) string {
	title := ""
	if meta := up.ShownMeta(); meta != nil {
		title = meta.Title
	}
	name := (&models.Book{Title: title}).DownloadName()
	if strings.Trim(name, "_") == "" {
		return defaultUploadBookName
	}
	return name
}

// file godoc
// @Summary Download my upload as FB2, EPUB or MOBI
// @Description The stored artifact of the upload's current generation; single byte ranges are served
// @Tags uploads
// @Produce octet-stream
// @Param id path string true "Upload id"
// @Param format path string true "fb2, epub or mobi"
// @Success 200 {file} file
// @Success 206 {file} file
// @Failure 404 {object} map[string]string
// @Failure 416 {object} map[string]string
// @Router /api/uploads/{id}/file/{format} [get]
func (h *UploadsAPI) file(c *gin.Context) {
	format := c.Param("format")
	up, obj, ok := h.readable(c, format)
	if !ok {
		return
	}
	size := *obj.Size
	off, length, partial, ok := byteRange(c.GetHeader("Range"), size)
	if !ok {
		c.Header("Content-Range", fmt.Sprintf("bytes */%d", size))
		uploadAbort(c, http.StatusRequestedRangeNotSatisfiable, uploadCodeRangeRefused)
		return
	}
	header := c.Writer.Header()
	header.Set("Content-Type", bookTypes[format])
	header.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, uploadDownloadName(up), format))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", uploadsNoStore)
	header.Set("Accept-Ranges", "bytes")
	header.Set("Content-Length", strconv.FormatInt(length, 10))
	status := http.StatusOK
	if partial {
		status = http.StatusPartialContent
		header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, off+length-1, size))
	}
	c.Status(status)
	if c.Request.Method == http.MethodHead || length == 0 {
		c.Writer.WriteHeaderNow()
		return
	}
	if err := h.store.Stream(c.Request.Context(), h.store.Key(obj.ObjectKey), c.Writer, off, length); err != nil {
		// The status is out; the client sees a short body.
		logging.Errorf("Uploads: streaming %s of upload %d: %v", obj.Kind, up.ID, err)
	}
}

// byteRange reads a Range header over size bytes: one range is served as a
// part, anything else as the whole. ok is false for a range that starts past
// the end.
func byteRange(header string, size int64) (off, length int64, partial, ok bool) {
	spec, found := strings.CutPrefix(header, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, size, false, true
	}
	first, last, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return 0, size, false, true
	}
	if first == "" {
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil || n <= 0 {
			return 0, size, false, true
		}
		if size == 0 {
			return 0, 0, false, false
		}
		n = min(n, size)
		return size - n, n, true, true
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 {
		return 0, size, false, true
	}
	if start >= size {
		return 0, 0, false, false
	}
	end := size - 1
	if last != "" {
		e, parseErr := strconv.ParseInt(last, 10, 64)
		if parseErr != nil || e < start {
			return 0, size, false, true
		}
		end = min(e, size-1)
	}
	return start, end - start + 1, true, true
}

// kindleAnswers is the status each send outcome answers with.
var kindleAnswers = map[string]int{
	kindlesend.CodeNotConfigured:    http.StatusConflict,
	kindlesend.CodeNotFound:         http.StatusNotFound,
	kindlesend.CodeTooLarge:         http.StatusRequestEntityTooLarge,
	kindlesend.CodeInProgress:       http.StatusConflict,
	kindlesend.CodeBusy:             http.StatusTooManyRequests,
	kindlesend.CodeConversionFailed: http.StatusBadGateway,
	kindlesend.CodeSendFailed:       http.StatusBadGateway,
}

// sendToKindle godoc
// @Summary Send my upload to my Kindle
// @Description Mails the upload's stored EPUB to the caller's saved Kindle address
// @Tags uploads
// @Produce json
// @Param id path string true "Upload id"
// @Success 200 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Failure 409 {object} map[string]string
// @Failure 413 {object} map[string]string
// @Failure 429 {object} map[string]string
// @Failure 502 {object} map[string]string
// @Router /api/uploads/{id}/kindle [post]
func (h *UploadsAPI) sendToKindle(c *gin.Context) {
	up, obj, ok := h.readable(c, uploadFormatEPUB)
	if !ok {
		return
	}
	userID := c.GetInt64("user_id")
	key := kindlesend.Key{UserID: userID, UploadID: up.ID}
	if code := h.kindle.Queue.Admit(key); code != "" {
		uploadAbort(c, kindleAnswers[code], code)
		return
	}
	defer h.kindle.Queue.Leave(key)
	// The upload must still be the caller's and readable at the same
	// generation, before the wait for a slot and again right before mailing.
	gen := *up.ArtifactGeneration()
	check := func() string {
		fresh, err := database.GetOwnUpload(context.Background(), h.db, up.PublicID, userID)
		if err != nil || !models.OwnerMayRead(fresh) || *fresh.ArtifactGeneration() != gen {
			return kindlesend.CodeNotFound
		}
		return ""
	}
	load := func() (kindlesend.Book, error) {
		data, err := h.store.Read(context.Background(), h.store.Key(obj.ObjectKey), email.MaxKindleBookBytes)
		if errors.Is(err, uploadstore.ErrObjectTooLarge) {
			return kindlesend.Book{}, fmt.Errorf("%w: %w", email.ErrBookTooLarge, err)
		}
		if err != nil {
			return kindlesend.Book{}, err
		}
		title := ""
		if meta := up.ShownMeta(); meta != nil {
			title = meta.Title
		}
		return kindlesend.Book{Title: title, Filename: uploadDownloadName(up) + "." + uploadFormatEPUB, Data: data}, nil
	}
	code := h.kindle.RunBook(userID, key, load, check, check, c.Request.Context().Done())
	switch code {
	case "":
		c.JSON(http.StatusOK, gin.H{uploadKeyStatus: kindleCodeKeyStatusSent})
	case kindlesend.OutcomeDropped:
		c.Abort()
	default:
		status, known := kindleAnswers[code]
		if !known {
			status = http.StatusBadGateway
		}
		uploadAbort(c, status, code)
	}
}
