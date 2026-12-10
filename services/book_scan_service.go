package services

import (
	"archive/zip"
	"bytes"
	"context"

	// #nosec G501 -- MD5 identifies identical files during a scan. It is a
	// fingerprint, not a security control.
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopds-api/database"
	"gopds-api/internal/archivestore"
	"gopds-api/internal/parser"
	"gopds-api/internal/posters"
	"gopds-api/internal/safeio"
	"gopds-api/llm"
	"gopds-api/logging"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// BookScanService handles scanning new books from archives
type BookScanService struct {
	archivesDir      string
	coversDir        string
	languageDetector *LanguageDetector
	llmService       *llm.LLMService
	skipDuplicates   bool
	publisher        *ScanEventPublisher
	// authorSource writes the author metadata source snapshot of every new
	// book in the book's own transaction. The constructor installs it; a
	// scanner without one refuses to ingest.
	authorSource *AuthorMetadataSourceWriter

	// Progress tracking
	progressMu          sync.Mutex
	currentBookIndex    int
	totalBooksInArchive int
	// lastBookTitle is the title of the most recently ingested book, folded
	// into the throttled progress broadcast instead of a per-book event.
	lastBookTitle string
}

// ScanReport contains results of a scan operation
type ScanReport struct {
	TotalArchives  int             `json:"total_archives"`
	ProcessedBooks int             `json:"processed_books"`
	SkippedBooks   int             `json:"skipped_books"`
	Errors         []ScanError     `json:"errors"`
	Duration       time.Duration   `json:"duration"`
	ArchiveReports []ArchiveReport `json:"archive_reports"`
}

// ArchiveReport contains results for a single archive
type ArchiveReport struct {
	ArchiveName    string        `json:"archive_name"`
	BooksProcessed int           `json:"books_processed"`
	BooksSkipped   int           `json:"books_skipped"`
	Errors         []ScanError   `json:"errors"`
	Duration       time.Duration `json:"duration"`
}

// ScanError represents an error during scanning
type ScanError struct {
	FileName    string    `json:"file_name"`
	ArchiveName string    `json:"archive_name"`
	Error       string    `json:"error"`
	Timestamp   time.Time `json:"timestamp"`
}

// NewBookScanService creates a new BookScanService with the production author
// metadata source writer: every book it ingests gets its source snapshot.
func NewBookScanService(archivesDir, coversDir string, languageDetector *LanguageDetector, skipDuplicates bool, llmSvc *llm.LLMService) *BookScanService {
	return &BookScanService{
		archivesDir:      archivesDir,
		coversDir:        coversDir,
		languageDetector: languageDetector,
		llmService:       llmSvc,
		skipDuplicates:   skipDuplicates,
		authorSource:     NewAuthorMetadataSourceWriter(),
	}
}

// SetScanEventPublisher attaches a scan event publisher for WebSocket updates.
func (s *BookScanService) SetScanEventPublisher(publisher *ScanEventPublisher) {
	s.publisher = publisher
}

// GetScanProgress returns the current progress of the archive scan.
// Returns (currentBookIndex, totalBooksInArchive).
func (s *BookScanService) GetScanProgress() (processed int, total int) {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	return s.currentBookIndex, s.totalBooksInArchive
}

// PublishProgress sends progress update via WebSocket if publisher is available.
func (s *BookScanService) PublishProgress(currentArchive string, archivesProcessed, totalArchives, booksProcessed, totalBooks int, elapsedSeconds int64) {
	if s.publisher != nil {
		s.progressMu.Lock()
		lastBookTitle := s.lastBookTitle
		s.progressMu.Unlock()
		s.publisher.PublishScanProgress(
			currentArchive, archivesProcessed, totalArchives, booksProcessed, totalBooks,
			elapsedSeconds, lastBookTitle,
		)
	}
}

// PublishScanCompleted sends the completion frame, flushing the coalesced
// last-book title with it: the final book may land after the last progress
// tick of the 500 ms monitor, which has already stopped by then.
func (s *BookScanService) PublishScanCompleted(report *ScanReport) {
	if s.publisher != nil {
		s.progressMu.Lock()
		lastBookTitle := s.lastBookTitle
		s.progressMu.Unlock()
		s.publisher.PublishScanCompleted(report, lastBookTitle)
	}
}

// archiveListTimeout bounds asking object storage which archives it has.
const archiveListTimeout = 30 * time.Second

// GetUnscannedArchives returns list of unscanned archive file paths
func (s *BookScanService) GetUnscannedArchives() ([]string, error) {
	// 1. Get list of all ZIP files: on disk and in object storage
	archiveFiles, err := s.listArchives()
	if err != nil {
		return nil, err
	}

	logging.Infof("Found %d ZIP archives in %s", len(archiveFiles), s.archivesDir)

	// 2. Get scanned catalogs from database
	scannedCatalogs, err := database.GetScannedCatalogNames()
	if err != nil {
		return nil, err
	}

	// Create a map for faster lookup
	scannedMap := make(map[string]bool)
	for _, catName := range scannedCatalogs {
		scannedMap[catName] = true
	}

	// 3. Filter: archives on disk that are NOT scanned (no DB record or is_scanned=false)
	var unscannedArchives []string
	for _, archivePath := range archiveFiles {
		// Get relative path from archives directory
		relPath, err := filepath.Rel(s.archivesDir, archivePath)
		if err != nil {
			logging.Warnf("Failed to get relative path for %s: %v", archivePath, err)
			continue
		}

		// Include archive if it's NOT in the scanned list
		if !scannedMap[relPath] {
			unscannedArchives = append(unscannedArchives, archivePath)
		}
	}

	logging.Infof("Found %d unscanned archives", len(unscannedArchives))
	return unscannedArchives, nil
}

// listArchives is every archive there is, on disk and in object storage.
func (s *BookScanService) listArchives() ([]string, error) {
	local, err := s.localArchives()
	if err != nil {
		logging.Errorf("Failed to walk archives directory: %v", err)
		return nil, err
	}
	return append(local, s.remoteOnlyArchives(local)...), nil
}

// localArchives walks the archives directory. With object storage configured
// the directory may well be gone, every archive having moved to the bucket:
// that is an empty disk, not a failure. Without it, a missing directory is the
// misconfiguration it always was.
func (s *BookScanService) localArchives() ([]string, error) {
	if archivestore.Default().Remote() {
		if _, err := os.Stat(s.archivesDir); errors.Is(err, fs.ErrNotExist) {
			logging.Warnf("Archives directory %s does not exist, listing object storage only", s.archivesDir)
			return nil, nil
		}
	}
	var archives []string
	err := filepath.Walk(s.archivesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(strings.ToLower(info.Name()), ".zip") {
			archives = append(archives, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return archives, nil
}

// remoteOnlyArchives names the archives object storage has and the disk does
// not, as the paths they would have on disk. An archive moved off the disk
// stays an archive. A store that cannot answer is no reason to stop scanning
// what did arrive on disk.
func (s *BookScanService) remoteOnlyArchives(local []string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), archiveListTimeout)
	defer cancel()
	names, err := archivestore.Default().List(ctx)
	if err != nil {
		logging.Warnf("Failed to list archives in object storage: %v", err)
		return nil
	}
	known := make(map[string]bool, len(local))
	for _, path := range local {
		known[path] = true
	}
	var remote []string
	for _, name := range names {
		path := filepath.Join(s.archivesDir, filepath.FromSlash(name))
		if !known[path] {
			remote = append(remote, path)
		}
	}
	return remote
}

// BeginScanJob resets the per-job publication state: a fresh scan job must
// not inherit the previous job's last-book title. Within one job the title
// deliberately survives an empty or failed archive, so the completion frame
// still names the last book the job actually ingested.
func (s *BookScanService) BeginScanJob() {
	s.progressMu.Lock()
	s.lastBookTitle = ""
	s.progressMu.Unlock()
}

// ScanArchive scans a single archive and processes all FB2 files in it
func (s *BookScanService) ScanArchive(archivePath string) (*ArchiveReport, error) {
	return s.ScanArchiveContext(context.Background(), archivePath)
}

// ScanArchiveContext is ScanArchive for a scan whose ctx may carry the
// catalog writer (database.CatalogWriter.Context): every write of the scan,
// each in its own transaction as before, is then checked against it there.
// A writer that lost the catalog stops the scan at its first write with an
// error wrapping database.ErrCatalogOwnershipLost, and nothing of that write
// is kept.
//
//nolint:gocyclo,funlen // ScanArchive's body; only its writes gained the context
func (s *BookScanService) ScanArchiveContext(ctx context.Context, archivePath string) (*ArchiveReport, error) {
	startTime := time.Now()

	// Get archive name (relative path from archives directory)
	archiveName, err := filepath.Rel(s.archivesDir, archivePath)
	if err != nil {
		archiveName = filepath.Base(archivePath)
	}

	logging.Infof("Starting scan of archive: %s", archiveName)
	if s.publisher != nil {
		s.publisher.PublishArchiveStarted(archiveName)
	}

	report := &ArchiveReport{
		ArchiveName: archiveName,
		Errors:      []ScanError{},
	}

	// Ensure catalog entry exists
	err = database.GetOrCreateCatalogContext(ctx, archiveName)
	if err != nil {
		logging.Errorf("Failed to get/create catalog for %s: %v", archiveName, err)
		return nil, err
	}

	// Open ZIP archive
	zipReader, err := archivestore.Default().OpenWhole(context.Background(), archivePath)
	if err != nil {
		logging.Errorf("Failed to open archive %s: %v", archiveName, err)
		report.Errors = append(report.Errors, ScanError{
			FileName:    archiveName,
			ArchiveName: archiveName,
			Error:       fmt.Sprintf("failed to open archive: %v", err),
			Timestamp:   time.Now(),
		})
		return report, err
	}
	defer func() {
		if closeErr := zipReader.Close(); closeErr != nil {
			logging.Warnf("Failed to close archive reader: %v", closeErr)
		}
	}()

	// Count FB2 files in archive and initialize progress tracking
	fb2Files := make([]*zip.File, 0)
	for _, file := range zipReader.File {
		if !file.FileInfo().IsDir() && strings.HasSuffix(strings.ToLower(file.Name), ".fb2") {
			fb2Files = append(fb2Files, file)
		}
	}

	s.progressMu.Lock()
	s.totalBooksInArchive = len(fb2Files)
	s.currentBookIndex = 0
	s.progressMu.Unlock()

	logging.Infof("Found %d FB2 files in archive %s", len(fb2Files), archiveName)

	// Process each FB2 file in the archive
	for _, file := range fb2Files {
		fileName := file.Name

		// Process the book
		bookID, layerStatus, bookErr := s.processBook(ctx, file, archiveName)
		if errors.Is(bookErr, database.ErrCatalogOwnershipLost) {
			logging.Errorf("Scan of %s stopped at %s: %v", archiveName, fileName, bookErr)
			return report, bookErr
		}
		if layerStatus != "" {
			report.Errors = append(report.Errors, ScanError{
				FileName:    fileName,
				ArchiveName: archiveName,
				Error:       AuthorMetadataErrorPrefix + layerStatus,
				Timestamp:   time.Now(),
			})
		}
		if bookErr != nil {
			if bookErr.Error() == "duplicate" {
				report.BooksSkipped++
				logging.Debugf("Skipped duplicate book: %s in %s", fileName, archiveName)
			} else {
				report.Errors = append(report.Errors, ScanError{
					FileName:    fileName,
					ArchiveName: archiveName,
					Error:       bookErr.Error(),
					Timestamp:   time.Now(),
				})
				logging.Warnf("Failed to process book %s in %s: %v", fileName, archiveName, bookErr)
			}
		} else {
			report.BooksProcessed++
			logging.Debugf("Successfully processed book ID %d: %s", bookID, fileName)
		}

		// Increment progress counter after processing (successful or not)
		s.progressMu.Lock()
		s.currentBookIndex++
		s.progressMu.Unlock()

		// Update progress in database periodically
		if report.BooksProcessed%10 == 0 {
			progressErr := database.UpdateScanProgressContext(ctx, archiveName, report.BooksProcessed, len(report.Errors))
			if errors.Is(progressErr, database.ErrCatalogOwnershipLost) {
				return report, progressErr
			}
		}
	}

	// Mark archive as scanned
	err = database.MarkArchiveAsScannedContext(ctx, archiveName, report.BooksProcessed, len(report.Errors))
	if errors.Is(err, database.ErrCatalogOwnershipLost) {
		return report, err
	}
	if err != nil {
		logging.Errorf("Failed to mark archive %s as scanned: %v", archiveName, err)
	}

	report.Duration = time.Since(startTime)
	logging.Infof("Completed scan of %s: %d books processed, %d skipped, %d errors in %v",
		archiveName, report.BooksProcessed, report.BooksSkipped, len(report.Errors), report.Duration)
	if s.publisher != nil {
		s.publisher.PublishArchiveCompleted(report)
	}

	return report, nil
}

// ProcessBook processes a single FB2 file from an archive
func (s *BookScanService) ProcessBook(zipFile *zip.File, archiveName string) (int64, error) {
	id, _, err := s.processBook(context.Background(), zipFile, archiveName)
	return id, err
}

// processBook is ProcessBook that also returns the closed class of an author
// metadata failure on the book, empty when there was none, for the scan's
// error list.
//
//nolint:gocyclo,funlen // the ingest body ProcessBook had (27 branches, 68 statements); only its returns gained the status
func (s *BookScanService) processBook(ctx context.Context, zipFile *zip.File, archiveName string) (bookID int64,
	layerStatus string, err error) {
	if s.authorSource == nil {
		return 0, "", ErrAuthorSourceWriterMissing
	}
	fileName := zipFile.Name

	// 1. Extract and read FB2 content
	fileReader, err := zipFile.Open()
	if err != nil {
		return 0, "", fmt.Errorf("failed to open file in archive: %w", err)
	}
	defer func() {
		if closeErr := fileReader.Close(); closeErr != nil {
			logging.Warnf("Failed to close file reader: %v", closeErr)
		}
	}()

	fb2Content, err := io.ReadAll(fileReader)
	if err != nil {
		return 0, "", fmt.Errorf("failed to read file content: %w", err)
	}

	// 2. Parse FB2 file
	fb2Parser := parser.NewFB2Parser(true) // readCover=true
	parsedBook, err := fb2Parser.Parse(bytes.NewReader(fb2Content))
	if err != nil {
		return 0, "", fmt.Errorf("failed to parse FB2: %w", err)
	}
	if strings.TrimSpace(parsedBook.Title) == "" {
		return 0, "", fmt.Errorf("missing title")
	}
	if len(parsedBook.Authors) == 0 {
		parsedBook.Authors = []parser.Author{
			{
				Name:    models.UnknownAuthorName,
				Sortkey: models.UnknownAuthorName,
			},
		}
	}

	// 3. Detect language
	detectedLang := parsedBook.Language
	if s.languageDetector != nil {
		langResult := s.languageDetector.DetectLanguage(parsedBook.Language, parsedBook.BodySample)
		detectedLang = langResult.Language
		logging.Debugf("Language detected for %s: %s (confidence: %.2f, method: %s)",
			fileName, detectedLang, langResult.Confidence, langResult.Method)
	}

	// 4. Check for duplicates if enabled
	if s.skipDuplicates {
		isDuplicate, err := s.checkDuplicate(fb2Content, parsedBook.Title, parsedBook.Authors)
		if err != nil {
			logging.Warnf("Duplicate check failed for %s, proceeding anyway: %v", fileName, err)
		} else if isDuplicate {
			// The legacy side skips it; when the duplicate is this very
			// book — same archive, entry and bytes — its author layer is
			// refreshed from the bytes just read.
			status, refreshErr := s.refreshUnchangedBook(ctx, fb2Content, archiveName, fileName)
			if refreshErr != nil {
				return 0, "", refreshErr
			}
			return 0, status, fmt.Errorf("duplicate")
		}
	}

	// 5. Create book record in database
	book := &models.Book{
		Path:         archiveName,
		Format:       "fb2",
		FileName:     fileName,
		RegisterDate: time.Now(),
		DocDate:      parsedBook.DocDate,
		Lang:         detectedLang,
		Title:        parsedBook.Title,
		Cover:        len(parsedBook.Cover) > 0,
		Annotation:   parsedBook.Annotation,
		Approved:     true, // Auto-approve scanned books
	}

	// Compute MD5 hash for duplicate detection
	// #nosec G401 -- a fingerprint for duplicate detection, see the import.
	hash := md5.Sum(fb2Content)
	book.MD5 = hex.EncodeToString(hash[:])

	// The author metadata source comes from the same bytes, extracted before
	// the transaction; it never touches the legacy book fields above.
	authorSource, err := s.authorSource.Prepare(fb2Content, archiveName, fileName, book.MD5)
	if err != nil {
		return 0, "", err
	}

	// Start transaction
	tx, err := database.GetDB().Begin()
	if err != nil {
		return 0, "", fmt.Errorf("failed to start transaction: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && rollbackErr != pg.ErrTxDone {
			logging.Warnf("Failed to rollback transaction: %v", rollbackErr)
		}
	}()
	// The catalog writer's token first: nothing below, the cover included,
	// happens for a writer that lost the catalog.
	err = database.CheckCatalogWriter(ctx, tx)
	if err != nil {
		return 0, "", err
	}

	// Insert book
	_, err = tx.Model(book).Insert()
	if err != nil {
		return 0, "", fmt.Errorf("failed to insert book: %w", err)
	}
	// Its card, with the book: until the variants read model has a row for
	// it, the feed finds a new book only through this mark.
	if err = database.MarkBookVariantsDirty(context.Background(), tx, book.ID); err != nil {
		return 0, "", fmt.Errorf("failed to mark the book's card: %w", err)
	}

	// 6. Process cover if present
	if len(parsedBook.Cover) > 0 {
		err = s.ProcessCover(book, parsedBook.Cover)
		if err != nil {
			logging.Warnf("Failed to save cover for %s: %v", fileName, err)
			// Don't fail the entire operation if cover save fails
		}
	}

	// 7. Process authors
	err = s.ProcessAuthors(tx, book.ID, parsedBook.Authors)
	if err != nil {
		return 0, "", fmt.Errorf("failed to process authors: %w", err)
	}

	// 8. Process series if present
	if parsedBook.Series != nil {
		err = s.ProcessSeries(tx, book.ID, parsedBook.Series)
		if err != nil {
			return 0, "", fmt.Errorf("failed to process series: %w", err)
		}
	}

	// 9. Process genres/tags if present
	if len(parsedBook.Tags) > 0 {
		err = database.UpdateBookTags(tx, book.ID, parsedBook.Tags, s.llmService)
		if err != nil {
			return 0, "", fmt.Errorf("failed to process genres: %w", err)
		}
	}

	// 10. Author metadata source snapshot, in the same transaction: a failure
	// here rolls back the legacy rows too.
	if err = s.authorSource.Persist(tx, book.ID, authorSource); err != nil {
		return 0, "", fmt.Errorf("failed to write author metadata source: %w", err)
	}

	// Commit transaction
	err = tx.Commit()
	if err != nil {
		return 0, "", fmt.Errorf("failed to commit transaction: %w", err)
	}

	logging.Infof("Successfully added book ID %d: %s", book.ID, parsedBook.Title)
	if s.publisher != nil {
		s.progressMu.Lock()
		s.lastBookTitle = parsedBook.Title
		s.progressMu.Unlock()
	}
	return book.ID, string(authorSource.Failure()), nil
}

// refreshUnchangedBook writes the author metadata layer of the catalog book
// that is exactly this archive entry, if there is one, and returns the closed
// class of a failure (empty otherwise). A duplicate of another archive's book
// is not this book and is left alone. A writer that lost the catalog is an
// error and writes nothing.
func (s *BookScanService) refreshUnchangedBook(ctx context.Context, content []byte, archiveName,
	fileName string) (string, error) {
	_, bookMD5 := AuthorSourceHead(content)
	var bookID int64
	_, err := database.GetDB().QueryOne(pg.Scan(&bookID), `SELECT id FROM opds_catalog_book
		WHERE path = ? AND filename = ? AND md5 = ? ORDER BY id LIMIT 1`, archiveName, fileName, bookMD5)
	if errors.Is(err, pg.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		logAuthorSourceRefreshFailed(0, err)
		return AuthorMetadataRefreshUnavailable, nil
	}
	status := ""
	err = database.GetDB().RunInTransaction(ctx, func(tx *pg.Tx) error {
		if checkErr := database.CheckCatalogWriter(ctx, tx); checkErr != nil {
			return checkErr
		}
		status = s.authorSource.RefreshExisting(tx, bookID, content, archiveName, fileName)
		return nil
	})
	if errors.Is(err, database.ErrCatalogOwnershipLost) {
		return "", err
	}
	if err != nil {
		logAuthorSourceRefreshFailed(bookID, err)
		return AuthorMetadataRefreshUnavailable, nil
	}
	return status, nil
}

// checkDuplicate checks if a book is a duplicate based on MD5 hash and fuzzy title/author matching
// Note: title and authors parameters are reserved for future fuzzy matching implementation
func (s *BookScanService) checkDuplicate(content []byte, title string, authors []parser.Author) (bool, error) {
	// TODO: Implement fuzzy matching using title and authors parameters
	_ = title   // Reserved for future use
	_ = authors // Reserved for future use

	// Check by MD5 hash first (exact duplicate)
	// #nosec G401 -- a fingerprint for duplicate detection, see the import.
	hash := md5.Sum(content)
	md5Hash := hex.EncodeToString(hash[:])

	var count int
	count, err := database.GetDB().Model((*models.Book)(nil)).
		Where("md5 = ?", md5Hash).
		Count()
	if err != nil {
		return false, err
	}
	if count > 0 {
		logging.Debugf("Found exact duplicate by MD5: %s", md5Hash)
		return true, nil
	}

	// TODO: Implement fuzzy matching by title + authors
	// For now, only check exact MD5 matches

	return false, nil
}

// ProcessCover saves the cover image to disk
func (s *BookScanService) ProcessCover(book *models.Book, coverData []byte) error {
	// Compute cover file path using the same logic as Python
	coverPath := posters.FilePath(s.coversDir, book.Path, book.FileName)

	// Create parent directories if needed
	err := os.MkdirAll(filepath.Dir(coverPath), safeio.DirMode)
	if err != nil {
		return fmt.Errorf("failed to create cover directory: %w", err)
	}

	// Write cover image to file
	err = os.WriteFile(coverPath, coverData, safeio.FileMode)
	if err != nil {
		return fmt.Errorf("failed to write cover file: %w", err)
	}

	logging.Debugf("Saved cover to: %s", coverPath)
	return nil
}

// ProcessAuthors creates or links authors to the book
func (s *BookScanService) ProcessAuthors(tx *pg.Tx, bookID int64, authors []parser.Author) error {
	for _, parsedAuthor := range authors {
		// Get or create author
		author := &models.Author{}
		err := tx.Model(author).
			Where("full_name = ?", parsedAuthor.Name).
			Select()

		if err != nil {
			if err == pg.ErrNoRows {
				// Create new author
				author.FullName = parsedAuthor.Name
				_, err = tx.Model(author).Insert()
				if err != nil {
					return fmt.Errorf("failed to create author %s: %w", parsedAuthor.Name, err)
				}
				logging.Debugf("Created new author: %s (ID: %d)", author.FullName, author.ID)
			} else {
				return fmt.Errorf("failed to query author: %w", err)
			}
		}

		// Link author to book via junction table
		orderToAuthor := &models.OrderToAuthor{
			BookID:   bookID,
			AuthorID: author.ID,
		}
		_, err = tx.Model(orderToAuthor).Insert()
		if err != nil {
			return fmt.Errorf("failed to link author to book: %w", err)
		}
		logging.Debugf("Linked author %s to book %d", author.FullName, bookID)
	}

	return nil
}

// ProcessSeries creates or links series to the book
func (s *BookScanService) ProcessSeries(tx *pg.Tx, bookID int64, series *parser.Series) error {
	// Get or create series
	seriesModel := &models.Series{}
	err := tx.Model(seriesModel).
		Where("ser = ?", series.Title).
		Select()

	if err != nil {
		if err == pg.ErrNoRows {
			// Create new series
			seriesModel.Ser = series.Title
			_, err = tx.Model(seriesModel).Insert()
			if err != nil {
				return fmt.Errorf("failed to create series %s: %w", series.Title, err)
			}
			logging.Debugf("Created new series: %s (ID: %d)", seriesModel.Ser, seriesModel.ID)
		} else {
			return fmt.Errorf("failed to query series: %w", err)
		}
	}

	// Parse series number
	var serNo int64 = 0
	if series.Index != "" {
		_, err := fmt.Sscanf(series.Index, "%d", &serNo)
		if err != nil {
			logging.Debugf("Failed to parse series index '%s', using 0: %v", series.Index, err)
			serNo = 0
		}
	}

	// Link series to book via junction table
	orderToSeries := &models.OrderToSeries{
		BookID:   bookID,
		SeriesID: seriesModel.ID,
		SerNo:    serNo,
	}
	_, err = tx.Model(orderToSeries).Insert()
	if err != nil {
		return fmt.Errorf("failed to link series to book: %w", err)
	}
	logging.Debugf("Linked series %s (number %d) to book %d", seriesModel.Ser, serNo, bookID)

	return nil
}

// ScanAll scans all unscanned archives
func (s *BookScanService) ScanAll() (*ScanReport, error) {
	startTime := time.Now()

	logging.Info("Starting full archive scan")

	// The title is per job, not per archive: clear it before any early
	// return, so even an empty job cannot republish the previous job's title.
	s.BeginScanJob()

	report := &ScanReport{
		Errors:         []ScanError{},
		ArchiveReports: []ArchiveReport{},
	}

	// Get unscanned archives
	archives, err := s.GetUnscannedArchives()
	if err != nil {
		if s.publisher != nil {
			s.publisher.PublishScanError(err)
		}
		return nil, fmt.Errorf("failed to get unscanned archives: %w", err)
	}

	report.TotalArchives = len(archives)
	if s.publisher != nil {
		s.publisher.PublishScanStarted(report.TotalArchives)
	}
	if len(archives) == 0 {
		logging.Info("No unscanned archives found")
		report.Duration = time.Since(startTime)
		s.PublishScanCompleted(report)
		return report, nil
	}

	// Process each archive
	for _, archivePath := range archives {
		archiveReport, err := s.ScanArchive(archivePath)
		if err != nil {
			// Log error but continue with other archives
			logging.Errorf("Failed to scan archive %s: %v", archivePath, err)
			if s.publisher != nil {
				s.publisher.PublishScanError(err)
			}
			if archiveReport != nil {
				report.ArchiveReports = append(report.ArchiveReports, *archiveReport)
			}
			continue
		}

		report.ArchiveReports = append(report.ArchiveReports, *archiveReport)
		report.ProcessedBooks += archiveReport.BooksProcessed
		report.SkippedBooks += archiveReport.BooksSkipped
		report.Errors = append(report.Errors, archiveReport.Errors...)
	}

	report.Duration = time.Since(startTime)

	logging.Infof("Completed full scan: %d archives, %d books processed, %d skipped, %d errors in %v",
		report.TotalArchives, report.ProcessedBooks, report.SkippedBooks, len(report.Errors), report.Duration)
	s.PublishScanCompleted(report)

	return report, nil
}
