package httputil

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"gopds-api/internal/archivestore"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
)

func TestBookFileError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, c := range map[string]struct {
		err        error
		status     int
		retryAfter string
		// silent: nothing at all is to be written, so the recorder must
		// still hold its defaults.
		silent bool
	}{
		"nowhere": {err: archivestore.ErrNotFound, status: http.StatusNotFound},
		"store down": {
			err:        fmt.Errorf("reading: %w", archivestore.ErrUnavailable),
			status:     http.StatusServiceUnavailable,
			retryAfter: storageRetryAfter,
		},
		"gate full": {
			err:        fmt.Errorf("failed to generate EPUB: %w", utils.ErrConversionBusy),
			status:     http.StatusServiceUnavailable,
			retryAfter: "30",
		},
		"client left": {
			err:    fmt.Errorf("%w: %w", utils.ErrConversionLeft, context.Canceled),
			status: http.StatusOK,
			silent: true,
		},
		"bad archive": {err: errors.New("zip: not a valid zip file"), status: http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			BookFileError(ctx, c.err)
			if c.silent && (recorder.Body.Len() != 0 || len(recorder.Header()) != 0) {
				t.Fatalf("a client that is gone was answered: %q, %v", recorder.Body.String(), recorder.Header())
			}
			if recorder.Code != c.status {
				t.Fatalf("status = %d, want %d", recorder.Code, c.status)
			}
			if got := recorder.Header().Get("Retry-After"); got != c.retryAfter {
				t.Fatalf("Retry-After = %q", got)
			}
		})
	}
}
