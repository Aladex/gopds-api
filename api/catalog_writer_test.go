package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startScanIn starts a scan of kind through its HTTP handler, in the process
// whose scan state is the package's: intake or rescan of one archive, or a
// full scan.
func startScanIn(t *testing.T, kind, archive string) int {
	t.Helper()
	switch kind {
	case "intake":
		return postIntake(intakeRouter(t, testIntakeToken), testIntakeToken, fmt.Sprintf(`{"name":%q}`, archive)).Code
	case "rescan":
		r := gin.New()
		r.POST("/scan/archive", ScanSpecificArchive)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/scan/archive",
			strings.NewReader(fmt.Sprintf(`{"name":%q}`, archive))))
		return w.Code
	default:
		r := gin.New()
		r.POST("/scan", StartScan)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/scan", strings.NewReader("")))
		return w.Code
	}
}

// A scan in one site process holds the catalog writer from its start to its
// end: an approval in another process waits for it, and goes on after it.
// (Phase 4 review, B2, the other direction.)
func TestApprovalWaitsForAScanInAnotherProcess(t *testing.T) {
	for _, kind := range []string{"intake", "rescan", "full"} {
		t.Run(kind, func(t *testing.T) {
			e := newApprovalEnv(t)
			sent := uploadFB2("Подождёт другой процесс", kind)
			up := e.approving(sent, approvalGenre)
			library := scanfixture.WriteArchive(t, e.dir, time.Now())

			held, leave := make(chan struct{}), make(chan struct{})
			scanWriterHeldForTest = func() {
				close(held)
				<-leave
			}
			t.Cleanup(func() { scanWriterHeldForTest = nil })
			status := startScanIn(t, kind, filepath.Base(library))
			require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, status)
			select {
			case <-held:
			case <-time.After(30 * time.Second):
				t.Fatal("the scan never started")
			}

			// This process's own scan state is not the scanning one's.
			runner := e.runner(e.db)
			runner.scans, runner.fixes = &bookScanState{}, &fixScanState{}
			handled, err := runner.RunOnce(e.ctx)
			require.NoError(t, err)
			assert.False(t, handled, "an approval ran while another process scanned")
			assert.Empty(t, e.archivePuts())
			assert.Equal(t, models.UploadApproving, e.get(up.ID).Status)

			close(leave)
			waitIntakeScan(t)
			// The scan's goroutine gives the writer back just after its state
			// says finished.
			require.Eventually(t, func() bool {
				handled, err = runner.RunOnce(e.ctx)
				require.NoError(t, err)
				return handled
			}, 30*time.Second, 20*time.Millisecond)
			e.requireApproved(up, sent)
		})
	}
}

// The intake job's dry run sees an approval running in another process as
// a running scan, as it sees a scan.
func TestIntakeCheckOnlySeesAnApprovalElsewhere(t *testing.T) {
	e := newApprovalEnv(t)
	up := e.approving(uploadFB2("Проверка", "check-only"), approvalGenre)
	runner := e.runner(e.db)
	runner.scans, runner.fixes = &bookScanState{}, &fixScanState{}
	entered, gate := make(chan struct{}), make(chan struct{})
	approvalFaultForTest = func(step string) error {
		if step == approvalStepPublished {
			close(entered)
			<-gate
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { _, err := runner.RunOnce(e.ctx); done <- err }()
	<-entered
	w := postIntake(intakeRouter(t, testIntakeToken), testIntakeToken,
		fmt.Sprintf(`{"name":%q,"check_only":true}`, uploadstore.ArchiveName(up.PublicID)))
	close(gate)
	require.NoError(t, <-done)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, IntakeScanRunning, intakeAnswer(t, w).Status)
}

// Losing the session that holds the catalog writer is losing the approval:
// whichever step it was lost after, the runner does nothing more, not a PUT,
// not a scan, not the final transition, though nobody has taken over yet.
// The next run finishes it. (Phase 4 review, B3.)
func TestApprovalStopsOnceItsSessionIsLost(t *testing.T) {
	for _, c := range []struct {
		step        string
		puts, scans int
	}{
		{approvalStepArchiveRecorded, 0, 0},
		{approvalStepPublished, 1, 0},
		{approvalStepScanned, 1, 1},
	} {
		t.Run(c.step, func(t *testing.T) {
			e := newApprovalEnv(t)
			sent := uploadFB2("Потерянная сессия", c.step)
			up := e.approving(sent, approvalGenre)
			var once sync.Once
			approvalFaultForTest = func(step string) error {
				if step == c.step {
					once.Do(func() { terminateCatalogWriter(t, e.db) })
				}
				return nil
			}
			_, err := e.runner(e.db).RunOnce(e.ctx)
			require.ErrorIs(t, err, database.ErrCatalogOwnershipLost)
			assert.Len(t, e.archivePuts(), c.puts)
			assert.EqualValues(t, c.scans, e.scans.Load())
			assert.Equal(t, models.UploadApproving, e.get(up.ID).Status)

			approvalFaultForTest = nil
			handled, err := e.runner(e.db).RunOnce(e.ctx)
			require.NoError(t, err)
			require.True(t, handled)
			e.requireApproved(up, sent)
			assert.Len(t, e.archivePuts(), 1, "the archive was published again")
			assert.EqualValues(t, 1, e.scans.Load(), "the archive was scanned again")
		})
	}
}

// terminateCatalogWriter ends the session holding the catalog writer lock.
func terminateCatalogWriter(t *testing.T, db *pg.DB) {
	t.Helper()
	var pid int
	_, err := db.QueryOne(pg.Scan(&pid), `SELECT pid FROM pg_locks
		WHERE locktype = 'advisory' AND classid = ? AND objid = 1 AND objsubid = 2 AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, 0x75706c64)
	require.NoError(t, err)
	terminateBackend(t, db, pid)
}

// terminateBackend ends a backend of this test's database and waits until it
// is gone, with its locks: the signal is asynchronous.
func terminateBackend(t *testing.T, db *pg.DB, pid int) {
	t.Helper()
	var ended bool
	_, err := db.QueryOne(pg.Scan(&ended), `SELECT pg_terminate_backend(?)`, pid)
	require.NoError(t, err)
	require.True(t, ended)
	require.Eventually(t, func() bool {
		var alive bool
		_, qErr := db.QueryOne(pg.Scan(&alive), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = ?)`, pid)
		return qErr == nil && !alive
	}, 10*time.Second, 5*time.Millisecond)
}
