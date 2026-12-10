package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/internal/uploadstore"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/require"
)

func TestReviewerRunnerPreservesExistingArchive(t *testing.T) {
	e := newApprovalEnv(t)
	up := e.approving(uploadFB2("New upload", "replacement"), approvalGenre)
	old, err := uploadstore.PackArchive(up.PublicID, uploadFB2("Existing library copy", "existing"))
	require.NoError(t, err)
	e.s3.Put(e.pub.Key(up.PublicID), old)
	handled, runErr := e.runner(e.db).RunOnce(e.ctx)
	stored, _, _ := e.s3.Object(e.pub.Key(up.PublicID))
	if !bytes.Equal(stored, old) || len(e.archivePuts()) != 0 {
		t.Fatalf("runner replaced an existing library archive: handled=%v err=%v status=%s PUTs=%d",
			handled, runErr, e.get(up.ID).Status, len(e.archivePuts()))
	}
}

func TestReviewerPublishSessionLossFencesOldRunner(t *testing.T) {
	e := newApprovalEnv(t)
	up := e.approving(uploadFB2("Session loss", "session-loss"), approvalGenre)
	otherPool := pg.Connect(e.db.Options())
	t.Cleanup(func() { _ = otherPool.Close() })
	first, second := e.runner(e.db), e.runner(otherPool)
	second.scans, second.fixes = &bookScanState{}, &fixScanState{}
	entered, gate := make(chan struct{}), make(chan struct{})
	var stopped atomic.Bool
	approvalFaultForTest = func(step string) error {
		if step == approvalStepPublished && stopped.CompareAndSwap(false, true) {
			close(entered)
			<-gate
		}
		return nil
	}
	type result struct {
		handled bool
		err     error
	}
	done := make(chan result, 1)
	go func() { handled, err := first.RunOnce(e.ctx); done <- result{handled, err} }()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		close(gate)
		t.Fatal("first runner did not reach published")
	}
	var pid int
	_, err := e.db.QueryOne(pg.Scan(&pid), `SELECT pid FROM pg_locks WHERE locktype = 'advisory'
		AND classid = ? AND objid = 1 AND database = (SELECT oid FROM pg_database WHERE datname=current_database()) AND granted`, 0x75706c64)
	if err != nil {
		close(gate)
		<-done
		t.Fatal(err)
	}
	var terminated bool
	_, err = e.db.QueryOne(pg.Scan(&terminated), `SELECT pg_terminate_backend(?)`, pid)
	if err != nil || !terminated {
		close(gate)
		<-done
		t.Fatalf("terminating this test's lock holder: %v %v", terminated, err)
	}
	handled, secondErr := second.RunOnce(e.ctx)
	close(gate)
	old := <-done
	if len(e.archivePuts()) > 1 || e.scans.Load() > 1 {
		t.Fatalf("lost lock did not fence the old runner: second handled=%v err=%v old handled=%v err=%v "+
			"PUTs=%d scans=%d status=%s", handled, secondErr, old.handled, old.err, len(e.archivePuts()),
			e.scans.Load(), e.get(up.ID).Status)
	}
}

func TestReviewerOtherProcessScanSharesPublishExclusion(t *testing.T) {
	for _, kind := range []string{"intake", "full"} {
		t.Run(kind, func(t *testing.T) {
			e := newApprovalEnv(t)
			up := e.approving(uploadFB2("Other process", kind), approvalGenre)
			runner := e.runner(e.db)
			// These are process A's states; the actual handlers use process B's globals.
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
			select {
			case <-entered:
			case <-time.After(30 * time.Second):
				close(gate)
				t.Fatal("approval did not publish")
			}
			var held int
			_, err := e.db.QueryOne(pg.Scan(&held), `SELECT count(*) FROM pg_locks WHERE locktype='advisory'
				AND classid=? AND objid=1 AND database=(SELECT oid FROM pg_database WHERE datname=current_database()) AND granted`, 0x75706c64)
			require.NoError(t, err)
			var status int
			if kind == "intake" {
				response := postIntake(intakeRouter(t, testIntakeToken), testIntakeToken,
					fmt.Sprintf(`{"name":%q}`, uploadstore.ArchiveName(up.PublicID)))
				status = response.Code
			} else {
				r := gin.New()
				r.POST("/scan", StartScan)
				response := httptest.NewRecorder()
				r.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/scan",
					strings.NewReader("")))
				status = response.Code
			}
			waitIntakeScan(t)
			rowsWhileApprovalPaused := len(e.catalogRows(up))
			close(gate)
			runErr := <-done
			if status != http.StatusConflict || rowsWhileApprovalPaused > 0 {
				t.Fatalf("other process's %s scan interleaved: HTTP=%d held publish locks=%d "+
					"catalog rows while approval paused=%d approval err=%v",
					kind, status, held, rowsWhileApprovalPaused, runErr)
			}
		})
	}
}
