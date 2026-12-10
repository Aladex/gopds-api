package api

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- the catalog's book identity, not a security use
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/uploadstore"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Intake of user uploads (plan Task 6.3). This file reads and stores bytes
// and parses none of them: every parse runs in the sandboxed parser, which
// the coordinator calls once intake has handed the record to processing.

const (
	maxUploadFilenameBytes = 255
	intakeCopyBuffer       = 64 << 10
	// kindSniffBytes is how much of a body the kind is told from.
	kindSniffBytes = 512
	// zip local file header: signature, fixed size and field offsets.
	zipLocalHeaderSize = 30
	zipMethodOffset    = 8
	zipNameLenOffset   = 26
	zipExtraLenOffset  = 28
	// intakeStoreDeadline bounds storing the original.
	intakeStoreDeadline = 5 * time.Minute
	// intakeAnswerMargin is the time the lookups, the record and the answer
	// may take beside receiving and storing the body.
	intakeAnswerMargin = time.Minute
	defaultUploadName  = "book"
)

// Answer keys and the refusal classes intake answers with.
const (
	intakeKeyError        = "error"
	intakeKeyID           = "id"
	intakeKeyBookID       = "book_id"
	intakeKeyErrorClass   = "error_class"
	intakeKeyResult       = "result"
	intakeKeyStatus       = "status"
	classQuotaDaily       = "quota_daily"
	classQuotaOutstanding = "quota_outstanding"
	classQuotaBytes       = "quota_bytes"
	classIntakeClosed     = "intake_closed"
	epubMimetypeEntry     = "mimetype"
)

var (
	zipMagic       = []byte("PK\x03\x04")
	utf8BOM        = []byte("\xef\xbb\xbf")
	epubMimetype   = []byte("application/epub+zip")
	xmlStarts      = [][]byte{[]byte("<?xml"), []byte("<FictionBook")}
	errBodyAborted = errors.New("upload body not received")
)

// UploadIntake receives upload bodies: POST /api/uploads and the owner's
// status read.
type UploadIntake struct {
	db    *pg.DB
	store *uploadstore.Store
	cfg   config.UploadsConfig
}

// NewUploadIntake is intake on db, storing originals through store (the
// uploads key) under cfg's limits.
func NewUploadIntake(db *pg.DB, store *uploadstore.Store, cfg *config.UploadsConfig) *UploadIntake {
	return &UploadIntake{db: db, store: store, cfg: *cfg}
}

// SetupUploadRoutes registers intake on group, which carries the session
// middleware; the upload itself needs the CSRF header too.
func SetupUploadRoutes(group *gin.RouterGroup, in *UploadIntake) {
	group.POST("", middlewares.CSRFMiddleware(), in.Create)
	group.GET("/:id/status", in.Status)
}

func (in *UploadIntake) quotas() database.Quotas {
	return database.Quotas{DailyPerUser: in.cfg.DailyPerUser, OutstandingPerUser: in.cfg.OutstandingPerUser,
		RetainedBytesPerUser: in.cfg.RetainedBytesPerUser, GlobalStoredBytes: in.cfg.GlobalStoredBytes,
		GlobalOutstanding: in.cfg.GlobalOutstanding}
}

func intakeError(c *gin.Context, status int, class string) {
	c.AbortWithStatusJSON(status, gin.H{intakeKeyError: class})
}

// quotaAnswer maps an admission refusal to its status and class.
func quotaAnswer(err error) (status int, class string, ok bool) {
	switch {
	case errors.Is(err, database.ErrQuotaDaily):
		return http.StatusTooManyRequests, classQuotaDaily, true
	case errors.Is(err, database.ErrQuotaOutstanding):
		return http.StatusTooManyRequests, classQuotaOutstanding, true
	case errors.Is(err, database.ErrQuotaBytes):
		return http.StatusInsufficientStorage, classQuotaBytes, true
	case errors.Is(err, database.ErrIntakeClosed):
		return http.StatusInsufficientStorage, classIntakeClosed, true
	}
	return 0, "", false
}

// Create godoc
// @Summary Upload a book
// @Description Receives an EPUB, FB2 or zipped FB2 as the raw request body and hands it to processing
// @Tags uploads
// @Accept octet-stream
// @Produce json
// @Param X-Upload-Filename header string false "Percent-encoded file name, for display"
// @Success 202 {object} map[string]string
// @Success 200 {object} map[string]interface{} "The bytes are already a catalog book or the uploader's upload"
// @Failure 404 {object} map[string]string
// @Failure 413 {object} map[string]string
// @Failure 415 {object} map[string]string
// @Failure 429 {object} map[string]string
// @Failure 503 {object} map[string]string
// @Failure 507 {object} map[string]string
// @Router /api/uploads [post]
//
//nolint:funlen,gocyclo // the intake order is one sequence; each step answers for itself
func (in *UploadIntake) Create(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetInt64("user_id")
	if !in.admits(ctx, userID) {
		intakeError(c, http.StatusNotFound, "not_found")
		return
	}
	name, ok := uploadFilename(c.GetHeader("X-Upload-Filename"))
	if !ok {
		intakeError(c, http.StatusBadRequest, "bad_filename")
		return
	}
	// The slot comes before any byte of the body: without the limiter's
	// store nothing is read (fail closed).
	slot, verdict, err := middlewares.ReserveUploadSlot(userID, in.cfg.GlobalConcurrentIntake)
	if err != nil {
		logging.Errorf("Upload intake: the slot limiter: %v", err)
		intakeError(c, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if verdict != "" {
		intakeError(c, http.StatusTooManyRequests, verdict)
		return
	}
	failed := false
	defer func() {
		if releaseErr := slot.Release(failed); releaseErr != nil {
			logging.Warnf("Upload intake: releasing a slot: %v", releaseErr)
		}
	}()
	if admitErr := database.CheckUploadAdmission(ctx, in.db, userID, in.quotas(), in.cfg.MaxUploadBytes); admitErr != nil {
		if status, class, isQuota := quotaAnswer(admitErr); isQuota {
			intakeError(c, status, class)
			return
		}
		logging.Errorf("Upload intake: admission: %v", admitErr)
		intakeError(c, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if c.Request.ContentLength > in.cfg.MaxUploadBytes {
		failed = true
		intakeError(c, http.StatusRequestEntityTooLarge, "too_large")
		return
	}

	body, err := in.receive(c)
	if body != nil {
		defer body.remove()
	}
	if err != nil {
		failed = true
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			intakeError(c, http.StatusRequestEntityTooLarge, "too_large")
		case errors.Is(err, errBodyAborted):
			logging.Infof("Upload intake: %v", err)
			intakeError(c, http.StatusBadRequest, "aborted")
		default:
			logging.Errorf("Upload intake: receiving a body: %v", err)
			failed = false
			intakeError(c, http.StatusServiceUnavailable, "unavailable")
		}
		return
	}
	kind, ok := uploadKind(body.head)
	if !ok {
		failed = true
		intakeError(c, http.StatusUnsupportedMediaType, "unsupported_format")
		return
	}

	if book, found, findErr := database.VisibleBookByMD5(ctx, in.db, body.md5); findErr != nil {
		in.unavailable(c, "catalog lookup", findErr)
		return
	} else if found {
		c.JSON(http.StatusOK, gin.H{intakeKeyResult: "exists", intakeKeyBookID: book})
		return
	}
	own, err := database.FindOwnUploadBySHA(ctx, in.db, userID, body.sha)
	if err != nil {
		in.unavailable(c, "own uploads lookup", err)
		return
	}
	if own != nil {
		c.JSON(http.StatusOK, gin.H{intakeKeyResult: "exists_upload", "upload_id": own.PublicID.String()})
		return
	}
	// Another user's upload of the same bytes is noted for moderators only;
	// the answer stays a fresh upload's.
	var sameFile *int64
	if other, findErr := database.FindAnyUploadBySHA(ctx, in.db, body.sha); findErr != nil {
		in.unavailable(c, "uploads lookup", findErr)
		return
	} else if other != nil && (other.UploaderID == nil || *other.UploaderID != userID) {
		sameFile = &other.ID
	}

	up, obj, err := database.CreateUploadReceiving(ctx, in.db, &database.NewUpload{UploaderID: userID,
		OriginalName: name, Kind: kind, Size: body.size, SHA256: body.sha, MD5: body.md5, SameFileUploadID: sameFile},
		in.quotas())
	if err != nil {
		if status, class, isQuota := quotaAnswer(err); isQuota {
			intakeError(c, status, class)
			return
		}
		in.unavailable(c, "creating the record", err)
		return
	}
	if err := in.storeOriginal(ctx, up, obj, body); err != nil {
		// The record stays receiving: the coordinator's sweeper finishes it
		// if the PUT landed and fails it as intake_lost if not.
		in.unavailable(c, "storing the original", err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{intakeKeyID: up.PublicID.String(), intakeKeyStatus: string(models.UploadProcessing)})
}

func (in *UploadIntake) unavailable(c *gin.Context, what string, err error) {
	logging.Errorf("Upload intake: %s: %v", what, err)
	intakeError(c, http.StatusServiceUnavailable, "unavailable")
}

// admits reports whether the user may upload. The moderator right is read
// from the database as it is now, not from the session.
func (in *UploadIntake) admits(ctx context.Context, userID int64) bool {
	if userID <= 0 || !in.cfg.Enabled() {
		return false
	}
	if in.cfg.Audience == config.UploadsAudienceEveryone {
		return true
	}
	moderator, err := database.IsModeratorByID(ctx, in.db, userID)
	if err != nil {
		logging.Errorf("Upload intake: reading the moderator flag: %v", err)
		return false
	}
	return in.cfg.Admits(moderator)
}

// receivedBody is a body on local disk with its digests and first bytes.
type receivedBody struct {
	file *os.File
	size int64
	sha  []byte
	md5  string
	head []byte
}

func (b *receivedBody) remove() {
	_ = b.file.Close()
	if err := os.Remove(b.file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
		logging.Warnf("Upload intake: removing %s: %v", b.file.Name(), err)
	}
}

// headWriter keeps the first bytes written to it.
type headWriter struct{ buf []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := kindSniffBytes - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// receive streams the body, bounded by MaxUploadBytes and read by
// IntakeReadTimeout, to a file in IntakeDir while hashing it. It holds no
// more of it than the copy buffer and the first bytes. A returned body is to
// be removed by the caller, on error too.
func (in *UploadIntake) receive(c *gin.Context) (*receivedBody, error) {
	// The server's own timeouts are for ordinary requests: the read one would
	// cut a slow body, and the write one, counted from the request's start,
	// would drop the answer to it. Intake sets both for itself.
	now := time.Now()
	rc := http.NewResponseController(c.Writer)
	if err := rc.SetReadDeadline(now.Add(in.cfg.IntakeReadTimeout)); err != nil {
		return nil, err
	}
	if err := rc.SetWriteDeadline(now.Add(in.cfg.IntakeReadTimeout + intakeStoreDeadline + intakeAnswerMargin)); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(in.cfg.IntakeDir, "upload-*")
	if err != nil {
		return nil, err
	}
	body := &receivedBody{file: file}
	shaSum, md5Sum, head := sha256.New(), md5.New(), &headWriter{} // #nosec G401 -- the catalog's book identity
	reader := http.MaxBytesReader(c.Writer, c.Request.Body, in.cfg.MaxUploadBytes)
	n, err := io.CopyBuffer(io.MultiWriter(file, shaSum, md5Sum, head), reader, make([]byte, intakeCopyBuffer))
	if err != nil {
		var tooBig *http.MaxBytesError
		var pathErr *os.PathError
		if errors.As(err, &tooBig) || errors.As(err, &pathErr) {
			return body, err
		}
		return body, fmt.Errorf("%w: %w", errBodyAborted, err)
	}
	if n == 0 {
		return body, errBodyAborted
	}
	body.size, body.sha, body.md5, body.head = n, shaSum.Sum(nil), hexSum(md5Sum), head.buf
	return body, nil
}

func hexSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// storeOriginal writes the body as the record's original, admitted by the
// ledger, and hands the record to processing.
func (in *UploadIntake) storeOriginal(ctx context.Context, up *models.Upload, obj *models.UploadObject,
	body *receivedBody) error {
	if _, err := body.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	admit := func(ctx context.Context) error { return database.BeginOriginalWrite(ctx, in.db, up.ID, obj.ID) }
	putCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), intakeStoreDeadline)
	defer cancel()
	if err := in.store.Write(putCtx, in.store.Key(obj.ObjectKey), admit, body.file, body.size, body.sha,
		"application/octet-stream"); err != nil {
		return err
	}
	return database.FinishReceiving(putCtx, in.db, up.ID, obj.ID, body.sha, body.size)
}

// uploadKind tells the routing kind from the first bytes, parsing nothing:
// a zip whose first entry is a stored mimetype of application/epub+zip, read
// from its local header, is an EPUB and any other zip a zipped FB2; an XML
// declaration or a FictionBook element, after an optional BOM, is an FB2.
func uploadKind(head []byte) (models.UploadKind, bool) {
	if bytes.HasPrefix(head, zipMagic) {
		if epubMimetypeFirst(head) {
			return models.UploadKindEPUB, true
		}
		return models.UploadKindFB2Zip, true
	}
	text := bytes.TrimPrefix(head, utf8BOM)
	for _, start := range xmlStarts {
		if bytes.HasPrefix(text, start) {
			return models.UploadKindFB2, true
		}
	}
	return "", false
}

func epubMimetypeFirst(head []byte) bool {
	if len(head) < zipLocalHeaderSize || binary.LittleEndian.Uint16(head[zipMethodOffset:]) != 0 {
		return false
	}
	nameLen := int(binary.LittleEndian.Uint16(head[zipNameLenOffset:]))
	extraLen := int(binary.LittleEndian.Uint16(head[zipExtraLenOffset:]))
	nameEnd := zipLocalHeaderSize + nameLen
	dataStart := nameEnd + extraLen
	if len(head) < dataStart+len(epubMimetype) || string(head[zipLocalHeaderSize:nameEnd]) != epubMimetypeEntry {
		return false
	}
	return bytes.HasPrefix(head[dataStart:], epubMimetype)
}

// uploadFilename decodes the header's percent-encoded name and keeps only
// letters, digits, '.', '-', '_' and spaces: it is shown, never used as a
// path. A name over 255 bytes once decoded, or one that does not decode, is
// refused; an empty one becomes "book".
func uploadFilename(header string) (string, bool) {
	decoded, err := url.PathUnescape(header)
	if err != nil || len(decoded) > maxUploadFilenameBytes {
		return "", false
	}
	clean := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' || r == ' ' {
			return r
		}
		return -1
	}, decoded)
	clean = strings.TrimSpace(clean)
	if clean == "" {
		clean = defaultUploadName
	}
	return clean, true
}

// Status godoc
// @Summary Upload status
// @Description The uploader's view of one upload's status
// @Tags uploads
// @Produce json
// @Param id path string true "Upload id"
// @Success 200 {object} map[string]interface{}
// @Failure 404 {object} map[string]string
// @Router /api/uploads/{id}/status [get]
func (in *UploadIntake) Status(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		intakeError(c, http.StatusNotFound, "not_found")
		return
	}
	up, err := database.GetOwnUpload(c.Request.Context(), in.db, id, c.GetInt64("user_id"))
	if errors.Is(err, database.ErrUploadNotFound) {
		intakeError(c, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		in.unavailable(c, "reading a status", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{intakeKeyStatus: string(up.Status), intakeKeyErrorClass: up.ErrorClass})
}
