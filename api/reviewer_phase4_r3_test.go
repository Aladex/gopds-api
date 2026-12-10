package api

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/uploadstore"
	"gopds-api/services"

	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/require"
)

func TestRecheckLostSectionCannotScanAfterTakeover(t *testing.T) {
	e := newApprovalEnv(t)
	up := e.approving(uploadFB2("Lost section", "lost-section"), approvalGenre)
	other := pg.Connect(e.db.Options())
	t.Cleanup(func() { _ = other.Close() })
	first, second := e.runner(e.db), e.runner(other)
	second.scans, second.fixes = &bookScanState{}, &fixScanState{}
	entered, leave := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(leave) }) }
	scan := first.scan
	first.scan = func(ctx context.Context, session, path string) (*services.ArchiveReport, error) {
		close(entered)
		<-leave
		return scan(ctx, session, path)
	}
	done := make(chan error, 1)
	go func() { _, err := first.RunOnce(e.ctx); done <- err }()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		release()
		t.Fatal("first runner did not enter its fenced scan")
	}
	t.Cleanup(release)
	// Ported: the scan no longer runs inside a fence transaction, so there
	// may be none to end; any that holds the fence is ended as before.
	var sectionPIDs []int
	_, err := other.Query(&sectionPIDs, `SELECT pid FROM pg_locks WHERE locktype='relation'
  AND relation='catalog_writer_fence'::regclass AND mode='RowShareLock' AND granted
  AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`)
	require.NoError(t, err)
	for _, pid := range sectionPIDs {
		terminateBackend(t, other, pid)
	}
	terminateCatalogWriter(t, other)
	handled, secondErr := second.RunOnce(e.ctx)
	require.NoError(t, secondErr)
	require.True(t, handled)
	before, err := database.GetScanStatus(uploadstore.ArchiveName(up.PublicID))
	require.NoError(t, err)
	beforeCount := before.BooksCount
	release()
	var oldErr error
	select {
	case oldErr = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("old runner did not finish")
	}
	after, err := database.GetScanStatus(filepath.Base(uploadstore.ArchiveName(up.PublicID)))
	require.NoError(t, err)
	t.Logf("old error=%v PUTs=%d scans=%d catalog books before stale resume=%d after=%d final=%s",
		oldErr, len(e.archivePuts()), e.scans.Load(), beforeCount, after.BooksCount, e.get(up.ID).Status)
	require.Equal(t, beforeCount, after.BooksCount, "stale work changed the completed scan result")
	// Added in the port: the stale runner ends with the ownership error,
	// having scanned nothing more than its entry into the scanner.
	require.ErrorIs(t, oldErr, database.ErrCatalogOwnershipLost)
	require.Len(t, e.archivePuts(), 1)
}
