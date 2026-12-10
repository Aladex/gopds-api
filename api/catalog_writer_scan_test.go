package api

import (
	"path/filepath"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"

	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scan whose writer loses the catalog after its last check, before the
// scanner writes, writes nothing: the scanner's own transactions check the
// token it carries and refuse, and the scan fails with the ownership error.
// (Phase 4 re-review, B3, for the scans of the admin and intake endpoints.)
func TestAScanTakenOverBeforeItWritesWritesNothing(t *testing.T) {
	for _, kind := range []string{"intake", "rescan", "full"} {
		t.Run(kind, func(t *testing.T) {
			e := newApprovalEnv(t)
			other := pg.Connect(e.db.Options())
			t.Cleanup(func() { _ = other.Close() })
			library := scanfixture.WriteArchive(t, e.dir, time.Now())

			var current *database.CatalogWriter
			scanWriterHeldForTest = func() {
				terminateCatalogWriter(t, other)
				next, ok, err := database.TryCatalogWriter(e.ctx, other)
				if err != nil || !ok {
					t.Errorf("the takeover: %v, %v", ok, err)
					return
				}
				current = next
			}
			t.Cleanup(func() {
				scanWriterHeldForTest = nil
				current.Release()
			})
			require.Contains(t, []int{200, 202}, startScanIn(t, kind, filepath.Base(library)))
			waitIntakeScan(t)

			var catalogs, books int
			_, err := e.db.QueryOne(pg.Scan(&catalogs, &books), `SELECT
				(SELECT count(*) FROM opds_catalog_catalog WHERE cat_name = ?),
				(SELECT count(*) FROM opds_catalog_book)`, filepath.Base(library))
			require.NoError(t, err)
			assert.Zero(t, catalogs, "the stale scan created the catalog row")
			assert.Zero(t, books, "the stale scan wrote books")
			status := scanState.snapshot()
			assert.Contains(t, status.LastError, database.ErrCatalogOwnershipLost.Error())
		})
	}
}
