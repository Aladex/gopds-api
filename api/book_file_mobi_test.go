package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gopds-api/internal/conversiontest"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// headBookFileIn asks HeadBookFile about book 1 in format.
func headBookFileIn(t *testing.T, format string) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.HEAD("/files/:format/:id", HeadBookFile)
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/files/"+format+"/1", http.NoBody)
	router.ServeHTTP(response, request)
	return response
}

// The book file route serves MOBI as it serves EPUB: converted on the spot,
// as a download named after the book. The route's documentation has always
// listed it, and OPDS and the socket already convert the same way.
func TestBookFileServesMobi(t *testing.T) {
	kindlegenOrSkip(t)
	bucketWithConvertibleBook(t)

	response := getBookFileIn(t, "mobi")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, "application/x-mobipocket-ebook", response.Header().Get("Content-Type"))
	assert.True(t, strings.HasSuffix(response.Header().Get("Content-Disposition"), ".mobi"),
		response.Header().Get("Content-Disposition"))
	// A MOBI file is a PalmDB whose type and creator, at offset 60, are BOOKMOBI.
	body := response.Body.Bytes()
	require.Greater(t, len(body), 68, "no MOBI came out of the conversion")
	assert.True(t, bytes.Equal(body[60:68], []byte("BOOKMOBI")), "not a MOBI file: %q", body[60:68])

	head := headBookFileIn(t, "mobi")
	assert.Equal(t, http.StatusOK, head.Code, head.Body.String())
	assert.Equal(t, "application/x-mobipocket-ebook", head.Header().Get("Content-Type"))
}

// MOBI is a conversion, so it is admitted through the same gate as EPUB: with
// the gate full it is refused on the spot as one to retry.
func TestBookFileMobiBusyIs503(t *testing.T) {
	bucketWithConvertibleBook(t)
	conversiontest.HoldDefault(t)

	response := getBookFileIn(t, "mobi")
	assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
	assert.Equal(t, "30", response.Header().Get("Retry-After"))
	assert.Contains(t, response.Body.String(), "conversion_busy")
}
