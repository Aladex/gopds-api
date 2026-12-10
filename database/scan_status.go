package database

import (
	"context"
	"fmt"
	"time"

	"gopds-api/logging"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// GetScannedCatalogNames returns a list of catalog names that have been successfully scanned
func GetScannedCatalogNames() ([]string, error) {
	var catalogs []models.Catalog
	err := db.Model(&catalogs).
		Where("is_scanned = ?", true).
		Select()

	if err != nil {
		logging.Error(fmt.Sprintf("Failed to get scanned catalogs: %v", err))
		return nil, err
	}

	catalogNames := make([]string, len(catalogs))
	for i, catalog := range catalogs {
		catalogNames[i] = catalog.CatName
	}

	logging.Debug(fmt.Sprintf("Found %d scanned catalogs", len(catalogNames)))
	return catalogNames, nil
}

// GetAllCatalogs returns all catalogs from the database
func GetAllCatalogs() ([]models.Catalog, error) {
	var catalogs []models.Catalog
	err := db.Model(&catalogs).
		Order("cat_name ASC").
		Select()

	if err != nil {
		logging.Error(fmt.Sprintf("Failed to get all catalogs: %v", err))
		return nil, err
	}

	return catalogs, nil
}

// GetScanStatus returns the scan status for a specific archive by name
func GetScanStatus(archiveName string) (*models.Catalog, error) {
	catalog := &models.Catalog{}
	err := db.Model(catalog).
		Where("cat_name = ?", archiveName).
		Select()

	if err != nil {
		if err == pg.ErrNoRows {
			logging.Debug(fmt.Sprintf("Catalog not found: %s", archiveName))
			return nil, nil
		}
		logging.Error(fmt.Sprintf("Failed to get scan status for %s: %v", archiveName, err))
		return nil, err
	}

	return catalog, nil
}

// GetOrCreateCatalog gets an existing catalog or creates a new one if it doesn't exist
func GetOrCreateCatalog(archiveName string) (*models.Catalog, error) {
	return getOrCreateCatalog(context.Background(), archiveName)
}

// GetOrCreateCatalogContext is GetOrCreateCatalog for a scan whose ctx may
// carry the catalog writer: creating the row is then checked against it
// (CheckCatalogWriter).
func GetOrCreateCatalogContext(ctx context.Context, archiveName string) error {
	_, err := getOrCreateCatalog(ctx, archiveName)
	return err
}

func getOrCreateCatalog(ctx context.Context, archiveName string) (*models.Catalog, error) {
	catalog, err := GetScanStatus(archiveName)
	if err != nil {
		return nil, err
	}

	if catalog != nil {
		return catalog, nil
	}

	// Create new catalog entry
	newCatalog := &models.Catalog{
		CatName:     archiveName,
		IsScanned:   false,
		BooksCount:  0,
		ErrorsCount: 0,
	}

	err = withCatalogWriter(ctx, func(conn pg.DBI) error {
		_, insertErr := conn.Model(newCatalog).Insert()
		return insertErr
	})
	if err != nil {
		logging.Error(fmt.Sprintf("Failed to create catalog %s: %v", archiveName, err))
		return nil, err
	}

	logging.Info(fmt.Sprintf("Created new catalog entry: %s", archiveName))
	return newCatalog, nil
}

// MarkArchiveAsScanned marks an archive as scanned with the given book count and error count
func MarkArchiveAsScanned(archiveName string, booksCount, errorsCount int) error {
	return MarkArchiveAsScannedContext(context.Background(), archiveName, booksCount, errorsCount)
}

// MarkArchiveAsScannedContext is MarkArchiveAsScanned for a scan whose ctx
// may carry the catalog writer: the mark is then checked against it
// (CheckCatalogWriter).
func MarkArchiveAsScannedContext(ctx context.Context, archiveName string, booksCount, errorsCount int) error {
	now := time.Now()

	var result pg.Result
	err := withCatalogWriter(ctx, func(conn pg.DBI) (updateErr error) {
		result, updateErr = conn.Model((*models.Catalog)(nil)).
			Set("is_scanned = ?", true).
			Set("scanned_at = ?", now).
			Set("books_count = ?", booksCount).
			Set("errors_count = ?", errorsCount).
			Where("cat_name = ?", archiveName).
			Update()
		return updateErr
	})

	if err != nil {
		logging.Error(fmt.Sprintf("Failed to mark archive %s as scanned: %v", archiveName, err))
		return err
	}

	if result.RowsAffected() == 0 {
		logging.Warn(fmt.Sprintf("No catalog found to update: %s", archiveName))
		return fmt.Errorf("catalog not found: %s", archiveName)
	}

	logging.Info(fmt.Sprintf("Marked archive %s as scanned (books: %d, errors: %d)",
		archiveName, booksCount, errorsCount))
	return nil
}

// MarkArchiveAsUnscanned marks an archive as unscanned (for re-scanning)
func MarkArchiveAsUnscanned(archiveName string) error {
	return MarkArchiveAsUnscannedContext(context.Background(), archiveName)
}

// MarkArchiveAsUnscannedContext is MarkArchiveAsUnscanned for an archive
// reset whose ctx may carry the catalog writer: the mark is then checked
// against it (CheckCatalogWriter).
func MarkArchiveAsUnscannedContext(ctx context.Context, archiveName string) error {
	var result pg.Result
	err := withCatalogWriter(ctx, func(conn pg.DBI) (updateErr error) {
		result, updateErr = conn.Model((*models.Catalog)(nil)).
			Set("is_scanned = ?", false).
			Set("scanned_at = ?", nil).
			Set("books_count = ?", 0).
			Set("errors_count = ?", 0).
			Where("cat_name = ?", archiveName).
			Update()
		return updateErr
	})

	if err != nil {
		logging.Error(fmt.Sprintf("Failed to mark archive %s as unscanned: %v", archiveName, err))
		return err
	}

	if result.RowsAffected() == 0 {
		logging.Warn(fmt.Sprintf("No catalog found to update: %s", archiveName))
		return fmt.Errorf("catalog not found: %s", archiveName)
	}

	logging.Info(fmt.Sprintf("Marked archive %s as unscanned for re-scan", archiveName))
	return nil
}

// UpdateScanProgress updates the book count and error count for an archive during scanning
func UpdateScanProgress(archiveName string, booksCount, errorsCount int) error {
	return UpdateScanProgressContext(context.Background(), archiveName, booksCount, errorsCount)
}

// UpdateScanProgressContext is UpdateScanProgress for a scan whose ctx may
// carry the catalog writer: the progress is then checked against it
// (CheckCatalogWriter).
func UpdateScanProgressContext(ctx context.Context, archiveName string, booksCount, errorsCount int) error {
	var result pg.Result
	err := withCatalogWriter(ctx, func(conn pg.DBI) (updateErr error) {
		result, updateErr = conn.Model((*models.Catalog)(nil)).
			Set("books_count = ?", booksCount).
			Set("errors_count = ?", errorsCount).
			Where("cat_name = ?", archiveName).
			Update()
		return updateErr
	})

	if err != nil {
		logging.Error(fmt.Sprintf("Failed to update scan progress for %s: %v", archiveName, err))
		return err
	}

	if result.RowsAffected() == 0 {
		logging.Warn(fmt.Sprintf("No catalog found to update: %s", archiveName))
		return fmt.Errorf("catalog not found: %s", archiveName)
	}

	logging.Debug(fmt.Sprintf("Updated scan progress for %s (books: %d, errors: %d)",
		archiveName, booksCount, errorsCount))
	return nil
}

// DeleteBooksByArchive deletes books and related data for a specific archive.
func DeleteBooksByArchive(archiveName string) (int, error) {
	return DeleteBooksByArchiveContext(context.Background(), archiveName)
}

// DeleteBooksByArchiveContext is DeleteBooksByArchive for an archive reset
// whose ctx may carry the catalog writer: the deletion's transaction checks
// it first (CheckCatalogWriter).
func DeleteBooksByArchiveContext(ctx context.Context, archiveName string) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		logging.Error(fmt.Sprintf("Failed to start delete transaction for %s: %v", archiveName, err))
		return 0, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && rollbackErr != pg.ErrTxDone {
			logging.Warn(fmt.Sprintf("Failed to rollback delete transaction: %v", rollbackErr))
		}
	}()
	err = CheckCatalogWriter(ctx, tx)
	if err != nil {
		return 0, err
	}

	deleted, err := deleteArchiveBooks(tx, archiveName)
	if err != nil {
		logging.Error(fmt.Sprintf("Failed to delete books for %s: %v", archiveName, err))
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		logging.Error(fmt.Sprintf("Failed to commit delete transaction for %s: %v", archiveName, err))
		return 0, err
	}

	logging.Info(fmt.Sprintf("Deleted %d books for archive %s", deleted, archiveName))
	return deleted, nil
}

// deleteArchiveBooks deletes the archive's books and everything that hangs
// off them inside the caller's transaction: favorites, collections, covers,
// legacy author, series and genre links, and their author metadata layer.
//
// The books are locked once, in ID order, and that set is the target of
// every statement: a book the scanner adds to the archive meanwhile is not
// locked, so it is neither cleaned up nor deleted — it simply stays. Locking
// the books before any row that hangs off them also matches a fix scan, which
// updates a book and then its links.
func deleteArchiveBooks(tx pg.DBI, archiveName string) (int, error) {
	var ids []int64
	if _, err := tx.Query(&ids, `SELECT id FROM opds_catalog_book WHERE path = ? ORDER BY id FOR UPDATE`,
		archiveName); err != nil {
		return 0, fmt.Errorf("locking the books: %w", err)
	}
	return deleteBooksWithLayer(tx, ids)
}

// deleteBooksWithLayer deletes the given books — already locked by the
// caller, in ID order — and everything that hangs off them, inside the
// caller's transaction: the archive deletion's semantics for any set of its
// books, so a large archive can be deleted a slice at a time.
func deleteBooksWithLayer(tx pg.DBI, ids []int64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	books := pg.Array(ids)
	// The author layer exclusively, right after the books and before any
	// row whose deletion marks an entity build: a fenced build holds the
	// layer shared and then takes the marks SHARE, so a deletion that marked
	// first and waited for the layer second would deadlock with it (E4b-2
	// review). author_layer_delete_books takes it again, a no-op.
	if err := lockAuthorLayerExclusive(context.Background(), tx); err != nil {
		return 0, err
	}
	deleteRelated := []string{
		"DELETE FROM favorite_books WHERE book_id = ANY (?)",
		"DELETE FROM book_collection_books WHERE book_id = ANY (?)",
		"DELETE FROM covers WHERE book_id = ANY (?)",
		"DELETE FROM opds_catalog_bauthor WHERE book_id = ANY (?)",
		"DELETE FROM opds_catalog_bseries WHERE book_id = ANY (?)",
		// Genre links reference the book with a constraint checked at
		// commit: left in place they failed every deletion of an archive
		// whose books have tags.
		"DELETE FROM opds_catalog_bgenre WHERE book_id = ANY (?)",
	}
	// Their cards are due: the drain finds the books gone and takes them out.
	if err := MarkBookVariantsDirty(context.Background(), tx, ids...); err != nil {
		return 0, fmt.Errorf("marking the books' cards: %w", err)
	}
	for _, query := range deleteRelated {
		if _, err := tx.Exec(query, books); err != nil {
			return 0, fmt.Errorf("deleting related rows: %w", err)
		}
	}

	// The author display read model goes with them, its name index too, under
	// the model's lock: a rebuild cannot write the books' rows back.
	if err := deleteAuthorDisplayOf(context.Background(), tx, ids); err != nil {
		return 0, fmt.Errorf("deleting the books' author display: %w", err)
	}

	// The books' author metadata layer references them and goes first.
	if _, err := tx.Exec(`SELECT author_layer_delete_books(?::bigint[])`, books); err != nil {
		return 0, fmt.Errorf("deleting the books' author metadata: %w", err)
	}
	result, err := tx.Exec(`DELETE FROM opds_catalog_book WHERE id = ANY (?)`, books)
	if err != nil {
		return 0, fmt.Errorf("deleting books: %w", err)
	}
	return result.RowsAffected(), nil
}

// GetCatalogStats returns aggregated statistics across all catalogs
func GetCatalogStats() (map[string]interface{}, error) {
	var totalCatalogs, scannedCatalogs, totalBooks, totalErrors int

	// Count total catalogs
	totalCatalogs, err := db.Model((*models.Catalog)(nil)).Count()
	if err != nil {
		logging.Error(fmt.Sprintf("Failed to count total catalogs: %v", err))
		return nil, err
	}

	// Count scanned catalogs
	scannedCatalogs, err = db.Model((*models.Catalog)(nil)).
		Where("is_scanned = ?", true).
		Count()
	if err != nil {
		logging.Error(fmt.Sprintf("Failed to count scanned catalogs: %v", err))
		return nil, err
	}

	// Sum total books and errors
	type aggregateResult struct {
		TotalBooks  int `pg:"total_books"`
		TotalErrors int `pg:"total_errors"`
	}

	var result aggregateResult
	err = db.Model((*models.Catalog)(nil)).
		ColumnExpr("COALESCE(SUM(books_count), 0) AS total_books").
		ColumnExpr("COALESCE(SUM(errors_count), 0) AS total_errors").
		Select(&result)
	if err != nil {
		logging.Error(fmt.Sprintf("Failed to sum books and errors: %v", err))
		return nil, err
	}

	totalBooks = result.TotalBooks
	totalErrors = result.TotalErrors

	stats := map[string]interface{}{
		"total_catalogs":     totalCatalogs,
		"scanned_catalogs":   scannedCatalogs,
		"unscanned_catalogs": totalCatalogs - scannedCatalogs,
		"total_books":        totalBooks,
		"total_errors":       totalErrors,
	}

	return stats, nil
}
