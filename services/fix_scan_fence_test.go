package services_test

import (
	"context"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/archivestore"
	"gopds-api/internal/scanfixture"
	"gopds-api/services"

	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A fix scan whose writer lost the catalog to a new one writes nothing: each
// book's transaction checks the token first, and the run stops with the
// ownership error. The current writer's run, and a run without a token,
// refresh the books as before. (Phase 4 re-review 2, B4.)
func TestAStaleFixScanWritesNothing(t *testing.T) {
	db := scanfixture.ScratchDB(t)
	other := pg.Connect(db.Options())
	t.Cleanup(func() { _ = other.Close() })
	dir := t.TempDir()
	path := scanfixture.WriteArchive(t, dir, time.Now())
	local, err := archivestore.New(&archivestore.Config{Root: dir})
	require.NoError(t, err)
	previous := archivestore.Default()
	archivestore.SetDefault(local)
	t.Cleanup(func() { archivestore.SetDefault(previous) })
	report, err := services.NewBookScanService(dir, t.TempDir(), services.NewLanguageDetector(false, 5*time.Second),
		false, nil).ScanArchive(path)
	require.NoError(t, err)
	require.Equal(t, 3, report.BooksProcessed)

	stale := func() []string {
		_, execErr := db.Exec(`UPDATE opds_catalog_book SET title = 'stale title'`)
		require.NoError(t, execErr)
		return titles(t, db)
	}
	fix := func(ctx context.Context) error {
		_, runErr := services.NewFixScanService(dir, t.TempDir(), nil, nil).RunFixScan(ctx, 2)
		return runErr
	}

	staleWriter := takeWriter(t, db)
	loseWriter(t, other)
	current := takeWriter(t, other)

	before := stale()
	err = fix(staleWriter.Context(context.Background()))
	require.ErrorIs(t, err, database.ErrCatalogOwnershipLost)
	assert.Equal(t, before, titles(t, db), "the stale fix scan wrote")

	for name, ctx := range map[string]context.Context{"current": current.Context(context.Background()),
		"no token": context.Background()} {
		stale()
		require.NoError(t, fix(ctx), name)
		assert.NotContains(t, titles(t, db), "stale title", name)
	}
}

func titles(t *testing.T, db *pg.DB) []string {
	t.Helper()
	var out []string
	_, err := db.Query(&out, `SELECT title FROM opds_catalog_book ORDER BY id`)
	require.NoError(t, err)
	return out
}
