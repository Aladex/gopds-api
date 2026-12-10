package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/uploadstore"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecheckAdminWritersRespectApprovalOwnership(t *testing.T) {
	for _, action := range []string{"reset", "fix-other-process"} {
		t.Run(action, func(t *testing.T) {
			e := newApprovalEnv(t)
			up := e.approving(uploadFB2("Owned archive", "owned-archive"), approvalGenre)
			runner := e.runner(e.db)
			if action == "fix-other-process" {
				// Runner A and the HTTP handlers in B have separate local scan state.
				runner.scans, runner.fixes = &bookScanState{}, &fixScanState{}
			}
			reached, leave := make(chan struct{}), make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(leave) }) }
			approvalFaultForTest = func(step string) error {
				if step == approvalStepScanned {
					close(reached)
					<-leave
				}
				return nil
			}
			done := make(chan error, 1)
			go func() { _, err := runner.RunOnce(e.ctx); done <- err }()
			defer func() {
				release()
				require.NoError(t, <-done)
				final, err := database.GetScanStatus(uploadstore.ArchiveName(up.PublicID))
				require.NoError(t, err)
				t.Logf("after approval resumes: upload=%s catalog_scanned=%v books_count=%d", e.get(up.ID).Status, final.IsScanned, final.BooksCount)
			}()
			select {
			case <-reached:
			case <-time.After(30 * time.Second):
				t.Fatal("approval never reached its completed scan")
			}
			archive := uploadstore.ArchiveName(up.PublicID)
			before, err := database.GetScanStatus(archive)
			require.NoError(t, err)
			require.True(t, before.IsScanned)
			require.Equal(t, 1, before.BooksCount)
			busy, err := database.CatalogWriterBusy(e.ctx, e.db)
			require.NoError(t, err)
			require.True(t, busy)
			router := gin.New()
			method, target, body := http.MethodDelete, "/reset/"+archive+"?confirm=true", ""
			if action == "reset" {
				router.DELETE("/reset/:name", ResetArchiveScanStatus)
			} else {
				_, err = e.db.Exec(`UPDATE opds_catalog_book SET title='stale fixture title' WHERE path=?`, archive)
				require.NoError(t, err)
				router.POST("/fix", StartFixScan)
				method, target, body = http.MethodPost, "/fix", `{"workers":1}`
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body)))
			if action == "fix-other-process" {
				require.Eventually(t, func() bool { return !fixState.isRunning() }, 30*time.Second, 5*time.Millisecond)
				var title string
				_, err = e.db.QueryOne(pg.Scan(&title), `SELECT title FROM opds_catalog_book WHERE path=?`, archive)
				require.NoError(t, err)
				t.Logf("fix while approval paused: status=%d title=%q writer_still_held=true", response.Code, title)
				assert.Equal(t, "stale fixture title", title, "an unfenced fix changed the approval's catalog row")
			} else {
				after, readErr := database.GetScanStatus(archive)
				require.NoError(t, readErr)
				t.Logf("reset while approval paused: status=%d before=%+v after=%+v", response.Code, before, after)
				assert.True(t, after.IsScanned, "an unfenced reset changed the approval's completion marker")
				assert.Equal(t, 1, after.BooksCount)
			}
			assert.Equal(t, http.StatusConflict, response.Code, "admin writer was admitted during an approval")
		})
	}
}
