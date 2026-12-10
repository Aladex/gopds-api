package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An archive reset and a fix scan whose writer is taken over after they took
// it, before their first write, write nothing: their transactions check the
// token they carry. The reset answers busy; the fix scan ends with the
// ownership error. (Phase 4 re-review 2, B4.)
func TestAnAdminWriterTakenOverBeforeItWritesWritesNothing(t *testing.T) {
	for _, action := range []string{"reset", "fix"} {
		t.Run(action, func(t *testing.T) {
			e := newApprovalEnv(t)
			other := pg.Connect(e.db.Options())
			t.Cleanup(func() { _ = other.Close() })
			library := scanfixture.WriteArchive(t, e.dir, time.Now())
			_, err := newBookScanService().ScanArchive(library)
			require.NoError(t, err)
			_, err = e.db.Exec(`UPDATE opds_catalog_book SET title = 'stale title'`)
			require.NoError(t, err)
			state := func() (scanned bool, books int, titles []string) {
				_, qErr := e.db.QueryOne(pg.Scan(&scanned, &books), `SELECT is_scanned, books_count
					FROM opds_catalog_catalog WHERE cat_name = ?`, filepath.Base(library))
				require.NoError(t, qErr)
				_, qErr = e.db.Query(&titles, `SELECT title FROM opds_catalog_book ORDER BY id`)
				require.NoError(t, qErr)
				return scanned, books, titles
			}
			scanned, books, titles := state()
			require.True(t, scanned)

			var current *database.CatalogWriter
			scanWriterHeldForTest = func() {
				terminateCatalogWriter(t, other)
				next, ok, takeErr := database.TryCatalogWriter(e.ctx, other)
				if takeErr != nil || !ok {
					t.Errorf("the takeover: %v, %v", ok, takeErr)
					return
				}
				current = next
			}
			t.Cleanup(func() {
				scanWriterHeldForTest = nil
				current.Release()
			})

			r := gin.New()
			method, target, body := http.MethodDelete, "/reset/"+filepath.Base(library)+"?confirm=true&delete_books=true", ""
			if action == "reset" {
				r.DELETE("/reset/:name", ResetArchiveScanStatus)
			} else {
				r.POST("/fix", StartFixScan)
				method, target, body = http.MethodPost, "/fix", `{"workers":1}`
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(body)))
			if action == "fix" {
				require.Equal(t, http.StatusOK, w.Code)
				require.Eventually(t, func() bool { return !fixState.isRunning() }, 30*time.Second, 5*time.Millisecond)
				assert.Contains(t, fixState.snapshot().LastError, database.ErrCatalogOwnershipLost.Error())
			} else {
				assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			}
			afterScanned, afterBooks, afterTitles := state()
			assert.Equal(t, scanned, afterScanned, "the completion mark changed")
			assert.Equal(t, books, afterBooks, "the book count changed")
			assert.Equal(t, titles, afterTitles, "the books changed")
		})
	}
}

// takeTestWriter makes the test the catalog writer on db, as a handler does
// before it starts a scan.
func takeTestWriter(t *testing.T, db *pg.DB) *database.CatalogWriter {
	t.Helper()
	writer, ok, err := database.TryCatalogWriter(context.Background(), db)
	require.NoError(t, err)
	require.True(t, ok, "TryCatalogWriter was refused")
	t.Cleanup(writer.Release)
	return writer
}
