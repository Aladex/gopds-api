package services_test

import (
	"context"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"
	"gopds-api/services"

	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// takeWriter takes the catalog writer on db.
func takeWriter(t *testing.T, db *pg.DB) *database.CatalogWriter {
	t.Helper()
	w, ok, err := database.TryCatalogWriter(context.Background(), db)
	require.NoError(t, err)
	require.True(t, ok, "TryCatalogWriter was refused")
	t.Cleanup(w.Release)
	return w
}

// loseWriter ends the session holding the catalog writer lock.
func loseWriter(t *testing.T, db *pg.DB) {
	t.Helper()
	var pid int
	_, err := db.QueryOne(pg.Scan(&pid), `SELECT pid FROM pg_locks
		WHERE locktype = 'advisory' AND classid = ? AND objid = 1 AND objsubid = 2 AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, 0x75706c64)
	require.NoError(t, err)
	var ended bool
	_, err = db.QueryOne(pg.Scan(&ended), `SELECT pg_terminate_backend(?)`, pid)
	require.NoError(t, err)
	require.True(t, ended)
	// The signal is asynchronous: the lock goes with the backend.
	require.Eventually(t, func() bool {
		var alive bool
		_, qErr := db.QueryOne(pg.Scan(&alive), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = ?)`, pid)
		return qErr == nil && !alive
	}, 10*time.Second, 5*time.Millisecond)
}

type scanCounts struct {
	Catalogs, Books, Snapshots int
	Scanned                    bool
	BooksCount, ErrorsCount    int
}

func countScan(t *testing.T, db *pg.DB) scanCounts {
	t.Helper()
	var c scanCounts
	_, err := db.QueryOne(&c, `SELECT
		(SELECT count(*) FROM opds_catalog_catalog) AS catalogs,
		(SELECT count(*) FROM opds_catalog_book) AS books,
		(SELECT count(*) FROM book_metadata_snapshot) AS snapshots,
		coalesce((SELECT is_scanned FROM opds_catalog_catalog WHERE cat_name = ?0), false) AS scanned,
		coalesce((SELECT books_count FROM opds_catalog_catalog WHERE cat_name = ?0), 0) AS books_count,
		coalesce((SELECT errors_count FROM opds_catalog_catalog WHERE cat_name = ?0), 0) AS errors_count`,
		scanfixture.ArchiveName)
	require.NoError(t, err)
	return c
}

// A scanner whose writer lost the catalog to a new one writes nothing: not
// a catalog row, a book, a refreshed author layer, progress or the scanned
// mark. It stops at its first write with the ownership error, whatever the
// archive's state, an archive without books included. (Phase 4 re-review, B3: the token is checked in the
// scanner's own write transactions.)
func TestAStaleScannerWritesNothing(t *testing.T) {
	for _, state := range []string{"new", "unscanned", "scanned", "empty"} {
		t.Run(state, func(t *testing.T) {
			db := scanfixture.ScratchDB(t)
			other := pg.Connect(db.Options())
			t.Cleanup(func() { _ = other.Close() })
			dir := t.TempDir()
			path := scanfixture.WriteArchive(t, dir, time.Now())
			scanner := services.NewBookScanService(dir, t.TempDir(), services.NewLanguageDetector(false, 5*time.Second),
				true, nil)

			stale := takeWriter(t, db)
			loseWriter(t, other)
			current := takeWriter(t, other)
			now := current.Context(context.Background())
			switch state {
			case "unscanned":
				require.NoError(t, database.GetOrCreateCatalogContext(now, scanfixture.ArchiveName))
			case "empty":
				// No book to write: the scanned mark is the first write.
				writeEntries(t, dir, scanfixture.ArchiveName, map[string][]byte{"readme.txt": []byte("no books")})
				require.NoError(t, database.GetOrCreateCatalogContext(now, scanfixture.ArchiveName))
			case "scanned":
				report, err := scanner.ScanArchiveContext(now, path)
				require.NoError(t, err)
				require.Equal(t, 3, report.BooksProcessed)
				// Without its layer, a rescan of the same bytes would write
				// it again.
				var ids []int64
				_, err = db.Query(&ids, `SELECT id FROM opds_catalog_book`)
				require.NoError(t, err)
				_, err = db.Exec(`SELECT author_layer_delete_books(?::bigint[])`, pg.Array(ids))
				require.NoError(t, err)
			}
			before := countScan(t, db)

			_, err := scanner.ScanArchiveContext(stale.Context(context.Background()), path)
			require.ErrorIs(t, err, database.ErrCatalogOwnershipLost)
			assert.Equal(t, before, countScan(t, db), "the stale scanner wrote")
		})
	}
}
