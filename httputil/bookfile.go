package httputil

import (
	"errors"
	"net/http"
	"strconv"

	"gopds-api/internal/archivestore"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
)

// storageRetryAfter is how long a client is told to wait, in seconds, when
// object storage cannot deliver a book.
const storageRetryAfter = "30"

// BookFileError answers a failure to get a book's file: 404 when the file
// exists nowhere, 503 when it cannot be delivered right now — object storage
// is down, or the site's conversions are all spoken for — and 500 otherwise.
// A 503 carries Retry-After: the file is fine, the answer is to come back.
//
// A client that went away while it waited for a place in the conversion gate
// is answered nothing at all: it left before anything ran, and there is
// nobody left to read an answer.
func BookFileError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, utils.ErrConversionLeft):
		return
	case errors.Is(err, archivestore.ErrNotFound):
		NewError(c, http.StatusNotFound, errors.New("book file not found"))
	case errors.Is(err, archivestore.ErrUnavailable):
		c.Header("Retry-After", storageRetryAfter)
		NewError(c, http.StatusServiceUnavailable, errors.New("book_storage_unavailable"))
	case errors.Is(err, utils.ErrConversionBusy):
		c.Header("Retry-After", strconv.Itoa(utils.ConversionRetryAfter))
		NewError(c, http.StatusServiceUnavailable, errors.New("conversion_busy"))
	default:
		NewError(c, http.StatusInternalServerError, err)
	}
}
