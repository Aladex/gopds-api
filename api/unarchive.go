package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopds-api/database"
	"gopds-api/httputil"
	"gopds-api/internal/archivestore"
	"gopds-api/logging"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
)

// bookByID is the database call behind a book's download and conversion,
// replaced in tests.
var bookByID = database.GetBook

var bookTypes = map[string]string{
	"fb2":  "application/fb2+xml",
	"zip":  "application/zip",
	"epub": "application/epub+zip",
	"mobi": "application/x-mobipocket-ebook",
}

var readyChannels sync.Map // Temporary storage for mobi files

// GetBookFile returns the file of a book in the requested format
// Auth godoc
// @Summary Return book file in the specified format
// @Description Retrieve the file of a book in the specified format
// @Tags files
// @Accept  json
// @Produce  json
// @Param  format path string true "Book format" Enums(fb2, zip, epub, mobi)
// @Param  id path int true "Book ID"
// @Success 200 {object} models.BookDownload
// @Failure 400 {object} httputil.HTTPError "Bad request - invalid input parameters"
// @Failure 403 {object} httputil.HTTPError "Forbidden - access denied"
// @Failure 404 {object} httputil.HTTPError "Not found - book not found"
// @Failure 503 {object} httputil.HTTPError "Service unavailable - storage is down or every conversion is busy, retry later"
// @Failure 500 {object} httputil.HTTPError "Internal server error"
// @Router /files/books/get [get]
func GetBookFile(c *gin.Context) {
	bookID, err := strconv.ParseInt(c.Param("id"), 10, 0)
	if err != nil {
		httputil.NewError(c, http.StatusBadRequest, errors.New("bad_book_id"))
		return
	}
	format := strings.ToLower(c.Param("format"))
	contentType, ok := bookTypes[format]
	if !ok {
		httputil.NewError(c, http.StatusBadRequest, errors.New("unknown book format"))
		return
	}

	book, err := bookByID(bookID)
	if err != nil {
		httputil.NewError(c, http.StatusNotFound, err)
		return
	}
	zipPath := viper.GetString("app.files_path") + book.Path
	readCtx := archivestore.Default().StartRead(c.Request.Context())
	if checkErr := archivestore.Default().Check(readCtx, zipPath); checkErr != nil {
		httputil.BookFileError(c, checkErr)
		return
	}

	bp := utils.NewBookProcessor(book.FileName, zipPath).
		WithReadContext(readCtx).
		// The wait for a place in the conversion gate follows the request: a
		// client that went away leaves the queue at once, and costs the site
		// nothing. The conversion itself does not follow it — see
		// WithWaitContext: a conversion is atomic.
		WithWaitContext(c.Request.Context())

	var rc io.ReadCloser
	switch format {
	case "epub":
		rc, err = bp.Epub()
	case "mobi":
		rc, err = bp.Mobi()
	case "fb2":
		rc, err = bp.FB2()
	case "zip":
		rc, err = bp.Zip(book.FileName)
	default:
		httputil.NewError(c, http.StatusBadRequest, errors.New("unsupported format"))
		return
	}
	if err != nil {
		httputil.BookFileError(c, err)
		return
	}
	defer rc.Close()

	var buf bytes.Buffer
	_, err = io.Copy(&buf, rc)
	if err != nil {
		logging.Errorf("failed to buffer file: %v", err)
		httputil.BookFileError(c, err)
		return
	}

	reader := bytes.NewReader(buf.Bytes())
	c.Writer.Header().Set("Content-Type", contentType)
	c.Writer.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.%s", book.DownloadName(), format))
	http.ServeContent(c.Writer, c.Request, book.DownloadName()+"."+format, time.Now(), reader)
}

// DownloadConvertedEpub serves a converted EPUB file from the in-memory store.
func DownloadConvertedEpub(c *gin.Context) {
	bookID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		httputil.NewError(c, http.StatusBadRequest, fmt.Errorf("invalid book ID: %v", err))
		return
	}

	val, ok := epubStore.Load(bookID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "Converted file not found"})
		return
	}
	cf := val.(*ConvertedFile)

	c.Writer.Header().Set("Content-Type", cf.ContentType)
	c.Writer.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", cf.Filename))
	http.ServeContent(c.Writer, c.Request, cf.Filename, time.Now(), bytes.NewReader(cf.Data))

	epubStore.Delete(bookID)
}

// HeadConvertedEpub handles HEAD requests for converted EPUB files.
func HeadConvertedEpub(c *gin.Context) {
	bookID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		httputil.NewError(c, http.StatusBadRequest, fmt.Errorf("invalid book ID: %v", err))
		return
	}

	val, ok := epubStore.Load(bookID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "Converted file not found"})
		return
	}
	cf := val.(*ConvertedFile)

	c.Writer.Header().Set("Content-Type", cf.ContentType)
	c.Status(http.StatusOK)
}

// HeadBookFile handles HEAD requests for book files without streaming content.
func HeadBookFile(c *gin.Context) {
	bookID, err := strconv.ParseInt(c.Param("id"), 10, 0)
	if err != nil {
		httputil.NewError(c, http.StatusBadRequest, errors.New("bad_book_id"))
		return
	}
	format := strings.ToLower(c.Param("format"))
	contentType, ok := bookTypes[format]
	if !ok {
		httputil.NewError(c, http.StatusBadRequest, errors.New("unknown book format"))
		return
	}

	book, err := bookByID(bookID)
	if err != nil {
		httputil.NewError(c, http.StatusNotFound, err)
		return
	}
	zipPath := viper.GetString("app.files_path") + book.Path
	if checkErr := archivestore.Default().Check(c.Request.Context(), zipPath); checkErr != nil {
		httputil.BookFileError(c, checkErr)
		return
	}

	// Validate supported formats (same as GetBookFile)
	switch format {
	case "epub", "mobi", "fb2", "zip":
	default:
		httputil.NewError(c, http.StatusBadRequest, errors.New("unsupported format"))
		return
	}

	c.Writer.Header().Set("Content-Type", contentType)
	c.Writer.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.%s", book.DownloadName(), format))
	c.Status(http.StatusOK)
}
