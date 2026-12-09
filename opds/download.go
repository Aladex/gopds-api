package opds

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"gopds-api/database"
	"gopds-api/httputil"
	"gopds-api/internal/archivestore"
	"gopds-api/logging"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
)

var bookTypes = map[string]string{
	"fb2":  "application/fb2+xml",
	"zip":  "application/zip",
	"epub": "application/epub+zip",
	"mobi": "application/x-mobipocket-ebook",
}

// bookByID is the database call behind DownloadBook, replaced in tests.
var bookByID = database.GetBook

// DownloadBook returns a book file
func DownloadBook(c *gin.Context) {
	bookID, err := strconv.ParseInt(c.Param("id"), 10, 0)
	if err != nil {
		httputil.NewError(c, http.StatusBadRequest, errors.New("bad_book_id"))
		return
	}

	format := c.Param("format")
	userID := c.GetInt64("user_id")

	book, err := bookByID(bookID)
	if err != nil {
		httputil.NewError(c, http.StatusNotFound, err)
		return
	}

	if !book.Approved {
		httputil.NewError(c, http.StatusNotFound, errors.New("book_not_approved"))
		return
	}

	// Log user access if needed
	if userID != 0 {
		logging.Infof("User %d downloading book %d in format %s", userID, bookID, format)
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
	contentDisp := "attachment; filename=%s.%s"

	switch strings.ToLower(format) {
	case "epub":
		rc, err = bp.Epub()
	case "mobi":
		rc, err = bp.Mobi()
	case "fb2":
		rc, err = bp.FB2()
	case "zip":
		rc, err = bp.Zip(book.FileName)
	default:
		httputil.NewError(c, http.StatusBadRequest, errors.New("unknown book format"))
		return
	}

	if err != nil {
		httputil.BookFileError(c, err)
		return
	}

	defer func() {
		if cerr := rc.Close(); cerr != nil {
			logging.Errorf("failed to close file: %v", cerr)
		}
	}()

	c.Header("Content-Disposition", fmt.Sprintf(contentDisp, book.DownloadName(), format))
	c.Header("Content-Type", bookTypes[strings.ToLower(format)])
	_, err = io.Copy(c.Writer, rc)

	if err != nil {
		logging.Infof("Client closed connection: %v", err)
		return
	}
}
