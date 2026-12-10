package api

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- the catalog's duplicate fingerprint, compared with the one the scanner stores.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"gopds-api/database"
	"gopds-api/internal/objectstore"
	"gopds-api/internal/uploadstore"
	"gopds-api/logging"
	"gopds-api/models"
	"gopds-api/services"

	"github.com/go-pg/pg/v10"
)

const (
	// maxApprovalFB2Bytes bounds the sent.fb2 an approval reads whole: the
	// canonical FB2 of an upload, with its images inline.
	maxApprovalFB2Bytes = 256 << 20
	// approvalPublishTimeout bounds publishing one archive; the client's
	// request timeout is for small requests.
	approvalPublishTimeout = 10 * time.Minute
)

// The steps after which a stopped approval is resumed by the next run.
const (
	approvalStepArchiveRecorded = "archive_recorded"
	approvalStepPublished       = "published"
	approvalStepScanned         = "scanned"
	approvalStepVerified        = "verified"
)

// approvalFaultForTest, when set, fails an approval after the named step, as
// a process stopping there would. Nil outside tests.
var approvalFaultForTest func(step string) error

func approvalFault(step string) error {
	if approvalFaultForTest == nil {
		return nil
	}
	return approvalFaultForTest(step)
}

// errApprovalIntegrity is an artifact that is not what the moderator decided
// on; the approval fails rather than publish it.
var errApprovalIntegrity = errors.New("upload approval: artifact integrity")

// ApprovalRunner publishes approved uploads into the library from the site
// process that owns scanning. One approval at a time, as the catalog writer
// (database.CatalogWriter), which every scan of any process also is: it packs
// the decided sent.fb2 into the upload's archive, publishes it, scans it with
// the real scanner and verifies the catalog row by its bytes. Every side
// effect runs in a fenced section of the writer, so a runner that lost its
// ownership stops before the next one. Every step can be repeated, so a run
// stopped anywhere is finished by the next one, in this process or another.
type ApprovalRunner struct {
	db    *pg.DB
	store *uploadstore.Store
	pub   *uploadstore.ArchivePublisher
	poll  time.Duration
	// scans and fixes are this process's scan owner: an approval scans only
	// when neither is running, and holds scans while it does.
	scans *bookScanState
	fixes *fixScanState
	scan  func(ctx context.Context, sessionID, archivePath string) (*services.ArchiveReport, error)
	now   func() time.Time

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewApprovalRunner builds the runner over the uploads store (read only here)
// and the archive publisher; poll paces the loop when nothing is approving.
func NewApprovalRunner(db *pg.DB, store *uploadstore.Store, pub *uploadstore.ArchivePublisher,
	poll time.Duration) *ApprovalRunner {
	return &ApprovalRunner{db: db, store: store, pub: pub, poll: poll, scans: &scanState, fixes: &fixState,
		scan: scanArchiveNow, now: time.Now}
}

// Start runs the loop until ctx ends or Stop is called: an approval after
// another while there is work, a pause of poll otherwise or after an error.
func (r *ApprovalRunner) Start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done != nil {
		return
	}
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	go r.loop(ctx, r.done)
}

// Stop ends the loop and waits for the approval in hand, so the database
// pool can close after it. A nil runner (uploads off) stops as nothing.
func (r *ApprovalRunner) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

func (r *ApprovalRunner) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		handled, err := r.runOnceSafely(ctx)
		if err != nil && ctx.Err() == nil {
			logging.Errorf("upload approval: %v", err)
		}
		next := r.poll
		if handled && err == nil {
			next = 0
		}
		timer.Reset(next)
	}
}

func (r *ApprovalRunner) runOnceSafely(ctx context.Context) (handled bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			handled, err = false, fmt.Errorf("panic: %v", p)
		}
	}()
	return r.RunOnce(ctx)
}

// RunOnce takes the oldest approving upload, if this process may scan and
// is the catalog writer, and carries its approval as far as it goes. handled
// is true when an upload was taken up; an error leaves it approving for a
// later run.
func (r *ApprovalRunner) RunOnce(ctx context.Context) (handled bool, err error) {
	if r.fixes.isRunning() || r.scans.isRunning() {
		return false, nil
	}
	writer, ok, err := database.TryCatalogWriter(ctx, r.db)
	if err != nil || !ok {
		return false, err
	}
	defer writer.Release()
	up, err := database.ClaimApproving(ctx, r.db)
	if err != nil || up == nil {
		return false, err
	}
	sessionID := fmt.Sprintf("upload_%s_%d", up.PublicID, r.now().UnixNano())
	if !r.scans.tryStart(sessionID, r.now()) {
		return false, nil
	}
	defer r.scans.finish(sessionID)
	if r.fixes.isRunning() {
		return false, nil
	}
	out, err := r.approve(ctx, writer, up, sessionID)
	if err != nil {
		return true, fmt.Errorf("upload %s: %w", up.PublicID, err)
	}
	err = writer.Fenced(ctx, func(tx *pg.Tx) error { return database.FinishApproval(ctx, tx, up.ID, out) })
	if err != nil {
		return true, fmt.Errorf("upload %s: %w", up.PublicID, err)
	}
	logging.Infof("upload approval: %s ended %s", up.PublicID, out.Status)
	return true, nil
}

// approve is one approval up to its outcome. An error is a step that may
// work when repeated: the record stays approving.
//
//nolint:gocyclo,funlen // the approval is one ordered sequence of resumable steps; split, the order would hide
func (r *ApprovalRunner) approve(ctx context.Context, writer *database.CatalogWriter, up *models.Upload,
	sessionID string) (database.ApprovalOutcome, error) {
	failed := func(class models.UploadErrorClass) database.ApprovalOutcome {
		return database.ApprovalOutcome{Status: models.UploadApprovalFailed, ErrorClass: class,
			ArchiveSHA256: up.ArchiveSHA256}
	}
	var genres []string
	if up.FinalMeta != nil {
		genres = up.FinalMeta.Genres
	}
	missing, err := database.MissingGenres(ctx, r.db, genres)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	if len(missing) > 0 {
		logging.Warnf("upload approval: %s names genres not in the catalog: %v", up.PublicID, missing)
		return failed(models.UploadErrorGenreMissing), nil
	}

	fb2, err := r.decidedFB2(ctx, up)
	if errors.Is(err, errApprovalIntegrity) {
		logging.Errorf("upload approval: %s: %v", up.PublicID, err)
		return failed(models.UploadErrorScanFailed), nil
	}
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	served := *up.ServedMD5

	packed, err := uploadstore.PackArchive(up.PublicID, fb2)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	sum := sha256.Sum256(packed)
	sha, size := sum[:], int64(len(packed))
	var objectID int64
	err = writer.Fenced(ctx, func(tx *pg.Tx) (recErr error) {
		objectID, recErr = database.RecordApprovalArchive(ctx, tx, up.ID, sha, size)
		return recErr
	})
	if errors.Is(err, database.ErrUploadConflict) {
		logging.Errorf("upload approval: %s: %v: the archive packs to other bytes than recorded", up.PublicID,
			errApprovalIntegrity)
		return failed(models.UploadErrorScanFailed), nil
	}
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	up.ArchiveSHA256 = sha
	err = approvalFault(approvalStepArchiveRecorded)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}

	archive, entry := uploadstore.ArchiveName(up.PublicID), uploadstore.ArchiveEntry(up.PublicID)
	approved := func(bookID int64) (database.ApprovalOutcome, error) {
		if faultErr := approvalFault(approvalStepVerified); faultErr != nil {
			return database.ApprovalOutcome{}, faultErr
		}
		return database.ApprovalOutcome{Status: models.UploadApproved, CatalogBookID: &bookID, ArchiveSHA256: sha}, nil
	}

	// A full scan may have reached the published archive first: the entry is
	// in the catalog, and there is nothing to scan. Publishing again puts back
	// an archive the library lost since and leaves one it holds; only the
	// ledger is behind.
	bookID, found, err := database.FindCatalogEntry(ctx, r.db, archive, entry, served)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	err = r.publish(ctx, writer, up, objectID, packed, sha, found)
	if errors.Is(err, uploadstore.ErrArchiveConflict) {
		logging.Errorf("upload approval: %s: %v: %v; the library's object is kept", up.PublicID,
			errApprovalIntegrity, err)
		return failed(models.UploadErrorScanFailed), nil
	}
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	if found {
		return approved(bookID)
	}
	err = approvalFault(approvalStepPublished)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}

	// The entry is not in the catalog. An archive already marked scanned was
	// scanned without it (the book was skipped or rejected, or this is a
	// moderator's retry): it is scanned again, for this book's report.
	status, err := database.GetScanStatus(archive)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	if status != nil && status.IsScanned {
		err = writer.Fenced(ctx, func(tx *pg.Tx) error { return database.ResetArchiveScanned(ctx, tx, archive) })
		if err != nil {
			return database.ApprovalOutcome{}, err
		}
	}
	// The scanner writes through its own connections and transactions; it
	// carries the writer's token, which each of them checks.
	err = writer.Held(ctx)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	report, err := r.scan(writer.Context(ctx), sessionID, filepath.Join(getArchivesDir(), archive))
	if err != nil {
		return database.ApprovalOutcome{}, fmt.Errorf("scanning %s: %w", archive, err)
	}
	err = approvalFault(approvalStepScanned)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}

	bookID, found, err = database.FindCatalogEntry(ctx, r.db, archive, entry, served)
	if err != nil {
		return database.ApprovalOutcome{}, err
	}
	if found {
		return approved(bookID)
	}
	if report != nil && report.BooksSkipped > 0 {
		visible, ok, err := database.FindVisibleBookByMD5(ctx, r.db, served)
		if err != nil {
			return database.ApprovalOutcome{}, err
		}
		if ok {
			err = approvalFault(approvalStepVerified)
			if err != nil {
				return database.ApprovalOutcome{}, err
			}
			return database.ApprovalOutcome{Status: models.UploadDuplicate, CatalogBookID: &visible,
				ArchiveSHA256: sha}, nil
		}
	}
	var reasons []string
	if report != nil {
		for _, e := range report.Errors {
			reasons = append(reasons, e.Error)
		}
	}
	logging.Warnf("upload approval: %s: the scan did not catalog %s: %v", up.PublicID, entry, reasons)
	return failed(models.UploadErrorScanFailed), nil
}

// decidedFB2 reads the sent.fb2 of the decided generation and checks it is
// the one the moderator decided on, and the one whose MD5 the catalog row
// will carry. Bytes that are not are errApprovalIntegrity.
func (r *ApprovalRunner) decidedFB2(ctx context.Context, up *models.Upload) ([]byte, error) {
	if up.SentGen == nil || up.ServedMD5 == nil || len(up.DecidedSHA256) != sha256.Size {
		return nil, fmt.Errorf("%w: the record lacks its decided artifact", errApprovalIntegrity)
	}
	key := r.store.Key(uploadstore.ObjectName(up.PublicID, *up.SentGen, models.UploadObjectSentFB2))
	fb2, err := r.store.Read(ctx, key, maxApprovalFB2Bytes)
	switch {
	case errors.Is(err, objectstore.ErrNotFound), errors.Is(err, uploadstore.ErrObjectTooLarge):
		return nil, fmt.Errorf("%w: %s: %w", errApprovalIntegrity, key, err)
	case err != nil:
		return nil, err
	}
	sum := sha256.Sum256(fb2)
	if !bytes.Equal(sum[:], up.DecidedSHA256) {
		return nil, fmt.Errorf("%w: %s is not the decided sent.fb2", errApprovalIntegrity, key)
	}
	md := md5.Sum(fb2) // #nosec G401 -- the catalog's fingerprint, see the import.
	if hex.EncodeToString(md[:]) != *up.ServedMD5 {
		return nil, fmt.Errorf("%w: %s does not have the served MD5", errApprovalIntegrity, key)
	}
	return fb2, nil
}

// publish stores the recorded archive and settles its ledger row as written,
// in one fenced section. The publisher writes an absent archive, finds the
// same bytes already there a no-op, and refuses other bytes
// (uploadstore.ErrArchiveConflict). restoring is an archive the catalog has
// scanned already: one the library lost is put back, with a log line.
func (r *ApprovalRunner) publish(ctx context.Context, writer *database.CatalogWriter, up *models.Upload,
	objectID int64, packed, sha []byte, restoring bool) error {
	return writer.Fenced(ctx, func(tx *pg.Tx) error {
		if restoring {
			stored, err := r.pub.Stored(ctx, up.PublicID, sha)
			if err != nil {
				return err
			}
			if !stored {
				logging.Warnf("upload approval: %s: the catalog has %s but the library not its recorded bytes",
					up.PublicID, uploadstore.ArchiveName(up.PublicID))
			}
		}
		putCtx, cancel := context.WithTimeout(ctx, approvalPublishTimeout)
		defer cancel()
		if err := r.pub.Publish(putCtx, up.PublicID, packed, sha); err != nil {
			return err
		}
		size := int64(len(packed))
		if restoring {
			return database.ResolveObjectWritten(ctx, tx, objectID, size, sha)
		}
		return database.MarkObjectWritten(ctx, tx, objectID, size, sha)
	})
}
