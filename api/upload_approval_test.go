package api

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- the catalog's duplicate fingerprint, as the scanner computes it.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/archivestore"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/scanfixture"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"
	"gopds-api/services"

	"github.com/go-pg/pg/v10"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	approvalArchivesPrefix = "archives/"
	approvalTimeout        = 5 * time.Second
	approvalGenre          = "prose_classic"
)

// approvalEnv is one site process over a scratch catalog and an S3 test
// server holding both the uploads and the library: the real scanner reads
// the published archive from the bucket, as in production.
type approvalEnv struct {
	t         *testing.T
	ctx       context.Context
	db        *pg.DB
	s3        *s3test.Server
	store     *uploadstore.Store
	pub       *uploadstore.ArchivePublisher
	dir       string
	moderator int64
	scans     atomic.Int32
	// markedScanned is, for each scan the runner made, whether the catalog
	// still marked the archive scanned when the scan began.
	markedScanned []bool
	seq           int
}

func newApprovalEnv(t *testing.T) *approvalEnv {
	t.Helper()
	t.Setenv("LLM_API_KEY", "")
	db := scanfixture.ScratchDB(t)
	e := &approvalEnv{t: t, ctx: context.Background(), db: db, s3: s3test.New(t), dir: t.TempDir() + "/"}
	viper.Set("app.files_path", e.dir)
	viper.Set("app.posters_path", t.TempDir()+"/")
	// The production default (config.setDefaults); a late duplicate is the
	// scanner's skip.
	viper.Set("scanning.skip_duplicates", true)
	t.Cleanup(func() {
		viper.Set("app.files_path", "")
		viper.Set("app.posters_path", "")
		viper.Set("scanning.skip_duplicates", nil)
	})
	library, err := archivestore.New(&archivestore.Config{
		Root: e.dir, Client: e.s3.Client(approvalTimeout, -1), Prefix: approvalArchivesPrefix, CacheDir: t.TempDir(),
	})
	require.NoError(t, err)
	previous := archivestore.Default()
	archivestore.SetDefault(library)
	t.Cleanup(func() { archivestore.SetDefault(previous) })
	e.store = uploadstore.New(e.s3.Client(approvalTimeout, -1), uploadstore.Prefix)
	e.pub = uploadstore.NewArchivePublisher(
		e.s3.WriterClient(approvalTimeout, uploadstore.ArchiveWritePrefix(approvalArchivesPrefix)), approvalArchivesPrefix)
	scanState = bookScanState{}
	fixState = fixScanState{}
	approvalFaultForTest = nil
	t.Cleanup(func() { approvalFaultForTest = nil })
	_, err = db.Exec(`INSERT INTO opds_catalog_genre (genre, title) VALUES (?, 'Классика') ON CONFLICT DO NOTHING`,
		approvalGenre)
	require.NoError(t, err)
	e.moderator = e.user("moderator")
	return e
}

// runner is a fresh runner on db, as a newly started process would build it;
// its scans are counted.
func (e *approvalEnv) runner(db *pg.DB) *ApprovalRunner {
	r := NewApprovalRunner(db, e.store, e.pub, time.Hour)
	scan := r.scan
	r.scan = func(ctx context.Context, sessionID, archivePath string) (*services.ArchiveReport, error) {
		e.scans.Add(1)
		status, err := database.GetScanStatus(filepath.Base(archivePath))
		require.NoError(e.t, err)
		e.markedScanned = append(e.markedScanned, status != nil && status.IsScanned)
		return scan(ctx, sessionID, archivePath)
	}
	return r
}

func (e *approvalEnv) user(login string) int64 {
	e.t.Helper()
	var id int64
	_, err := e.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', ?, '', '', ? || '@example.test', false, now(), now(), true) RETURNING id`, login, login)
	require.NoError(e.t, err)
	return id
}

func digestOf(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func md5Of(b []byte) string {
	s := md5.Sum(b) // #nosec G401 -- as the scanner computes it.
	return hex.EncodeToString(s[:])
}

// uploadFB2 is a canonical FB2 as the send stage leaves it; an empty title
// is one the scanner rejects.
func uploadFB2(title, marker string) []byte {
	return []byte(`<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">
<description><title-info><genre>` + approvalGenre + `</genre>
<author><first-name>Анна</first-name><last-name>Загрузова</last-name></author>
<book-title>` + title + `</book-title><lang>ru</lang></title-info>
<document-info><id>` + marker + `</id><version>1.0</version></document-info></description>
<body><section><p>Текст книги ` + marker + `.</p></section></body>
</FictionBook>
`)
}

var approvalQuotas = database.Quotas{DailyPerUser: 20, OutstandingPerUser: 20, RetainedBytesPerUser: 1 << 30,
	GlobalStoredBytes: 50 << 30, GlobalOutstanding: 500}

// hold claims the one record ready for stage.
func (e *approvalEnv) hold(stage models.UploadStage, id int64) database.UploadHold {
	e.t.Helper()
	owner := database.NewLeaseOwner()
	claims, err := database.ClaimUploadWork(e.ctx, e.db, owner, stage,
		database.LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 3})
	require.NoError(e.t, err)
	require.Len(e.t, claims, 1)
	require.Equal(e.t, id, claims[0].ID)
	return database.NewUploadHold(owner, claims[0])
}

// write puts body in the uploads store as the held attempt's object of kind,
// through the ledger.
func (e *approvalEnv) write(hold database.UploadHold, kind models.UploadObjectKind, body []byte) *models.UploadObject {
	e.t.Helper()
	obj, err := database.ReserveObject(e.ctx, e.db, hold, kind, int64(len(body)), approvalQuotas)
	require.NoError(e.t, err)
	require.NoError(e.t, database.BeginObjectWrite(e.ctx, e.db, hold, obj.ID))
	e.s3.Put(e.store.Key(obj.ObjectKey), body)
	require.NoError(e.t, database.MarkObjectWritten(e.ctx, e.db, obj.ID, int64(len(body)), digestOf(body)))
	return obj
}

// approving takes a record along the real transitions, from intake to a
// moderator's approval, with sent as its sent.fb2 and genres in its final
// metadata.
func (e *approvalEnv) approving(sent []byte, genres ...string) *models.Upload {
	e.t.Helper()
	e.seq++
	name := fmt.Sprintf("upload-%d", e.seq)
	reader := e.user("reader-" + name)
	original := []byte("original " + name)
	in := &database.NewUpload{UploaderID: reader, OriginalName: name + ".fb2", Kind: models.UploadKindFB2,
		Size: int64(len(original)), SHA256: digestOf(original), MD5: md5Of(original)}
	up, obj, err := database.CreateUploadReceiving(e.ctx, e.db, in, approvalQuotas)
	require.NoError(e.t, err)
	require.NoError(e.t, database.BeginOriginalWrite(e.ctx, e.db, up.ID, obj.ID))
	e.s3.Put(e.store.Key(obj.ObjectKey), original)
	require.NoError(e.t, database.FinishReceiving(e.ctx, e.db, up.ID, obj.ID, in.SHA256, in.Size))
	meta := models.UploadMetadata{Title: "Книга " + name, Lang: "ru", Genres: genres}
	hold := e.hold(models.UploadStageProcess, up.ID)
	converted := e.write(hold, models.UploadObjectConvertedFB2, sent)
	require.NoError(e.t, database.CompleteProcessing(e.ctx, e.db, hold, &database.ProcessOutcome{
		Status: models.UploadDraft, ConvertedGen: converted.Generation, Objects: []int64{converted.ID},
		Extracted: &meta, Report: []byte(`{"images":0}`),
	}))
	require.NoError(e.t, database.RequestSend(e.ctx, e.db, up.ID, reader, &meta, false))
	hold = e.hold(models.UploadStageSend, up.ID)
	sentObj := e.write(hold, models.UploadObjectSentFB2, sent)
	require.NoError(e.t, database.CompleteSend(e.ctx, e.db, hold, &database.SendOutcome{
		SentGen: sentObj.Generation, SentSHA256: digestOf(sent), ServedMD5: md5Of(sent), Final: meta,
		Objects: []int64{sentObj.ID},
	}))
	require.NoError(e.t, database.Decide(e.ctx, e.db, up.ID, e.moderator, database.Verdict{Approve: true}))
	got := e.get(up.ID)
	require.Equal(e.t, models.UploadApproving, got.Status)
	return got
}

func (e *approvalEnv) get(id int64) *models.Upload {
	e.t.Helper()
	up := &models.Upload{}
	require.NoError(e.t, e.db.Model(up).Where("id = ?", id).Select())
	return up
}

func (e *approvalEnv) sentKey(up *models.Upload) string {
	return e.store.Key(uploadstore.ObjectName(up.PublicID, *up.SentGen, models.UploadObjectSentFB2))
}

type catalogRow struct {
	ID       int64
	Path     string
	Filename string
	MD5      string
	Approved bool
}

// catalogRows are the catalog books of up's archive.
func (e *approvalEnv) catalogRows(up *models.Upload) []catalogRow {
	e.t.Helper()
	var rows []catalogRow
	_, err := e.db.Query(&rows, `SELECT id, path, filename, md5, approved FROM opds_catalog_book
		WHERE path = ? ORDER BY id`, uploadstore.ArchiveName(up.PublicID))
	require.NoError(e.t, err)
	return rows
}

// archivePuts are the PUTs the library received.
func (e *approvalEnv) archivePuts() []string {
	var puts []string
	for _, key := range e.s3.Writes() {
		if strings.HasPrefix(key, approvalArchivesPrefix) {
			puts = append(puts, key)
		}
	}
	return puts
}

func (e *approvalEnv) mails(up *models.Upload) []models.UploadMailKind {
	e.t.Helper()
	var kinds []models.UploadMailKind
	_, err := e.db.Query(&kinds, `SELECT kind FROM book_upload_mail WHERE upload_id = ? ORDER BY id`, up.ID)
	require.NoError(e.t, err)
	return kinds
}

func errorClass(up *models.Upload) string {
	if up.ErrorClass == nil {
		return ""
	}
	return *up.ErrorClass
}

// requireApproved checks an approved record against its one catalog row and
// its archive in the library, and returns the row.
func (e *approvalEnv) requireApproved(up *models.Upload, sent []byte) catalogRow {
	e.t.Helper()
	got := e.get(up.ID)
	require.Equal(e.t, models.UploadApproved, got.Status, "error class %q", errorClass(got))
	rows := e.catalogRows(up)
	require.Len(e.t, rows, 1)
	row := rows[0]
	assert.Equal(e.t, uploadstore.ArchiveEntry(up.PublicID), row.Filename)
	assert.Equal(e.t, md5Of(sent), row.MD5)
	assert.Equal(e.t, *up.ServedMD5, row.MD5)
	assert.True(e.t, row.Approved)
	require.NotNil(e.t, got.CatalogBookID)
	assert.Equal(e.t, row.ID, *got.CatalogBookID)
	packed, err := uploadstore.PackArchive(up.PublicID, sent)
	require.NoError(e.t, err)
	stored, _, ok := e.s3.Object(e.pub.Key(up.PublicID))
	require.True(e.t, ok, "no archive in the library")
	assert.Equal(e.t, packed, stored)
	assert.Equal(e.t, digestOf(packed), got.ArchiveSHA256)
	var state string
	_, err = e.db.QueryOne(pg.Scan(&state), `SELECT state FROM book_upload_object WHERE upload_id = ? AND kind = 'archive'`,
		up.ID)
	require.NoError(e.t, err)
	assert.Equal(e.t, "written", state)
	assert.Equal(e.t, []models.UploadMailKind{models.UploadMailApproved}, e.mails(up))
	assert.False(e.t, scanState.isRunning(), "the approval left its scan session open")
	return row
}

func TestApprovalHappyPath(t *testing.T) {
	e := newApprovalEnv(t)
	sent := uploadFB2("Счастливая книга", "happy")
	up := e.approving(sent, approvalGenre)
	r := e.runner(e.db)

	handled, err := r.RunOnce(e.ctx)
	require.NoError(t, err)
	require.True(t, handled)
	e.requireApproved(up, sent)
	assert.Equal(t, []string{e.pub.Key(up.PublicID)}, e.archivePuts())
	assert.EqualValues(t, 1, e.scans.Load())

	handled, err = r.RunOnce(e.ctx)
	require.NoError(t, err)
	assert.False(t, handled, "a run with nothing approving handled something")
}

// failAt makes the approval fail once at step.
func failAt(step string) {
	var once sync.Once
	approvalFaultForTest = func(at string) error {
		fired := false
		if at == step {
			once.Do(func() { fired = true })
		}
		if fired {
			return errors.New("fault at " + step)
		}
		return nil
	}
}

// Review Focus 3: a process that stops after any step leaves a record the
// next process (a fresh runner) finishes, to one catalog row and the same
// archive bytes.
func TestApprovalResumesAfterEachStep(t *testing.T) {
	e := newApprovalEnv(t)
	for _, step := range []string{"archive_recorded", "published", "scanned", "verified"} {
		t.Run(step, func(t *testing.T) {
			sent := uploadFB2("Книга "+step, "resume-"+step)
			up := e.approving(sent, approvalGenre)
			failAt(step)
			handled, err := e.runner(e.db).RunOnce(e.ctx)
			require.Error(t, err)
			assert.True(t, handled)
			after := e.get(up.ID)
			require.Equal(t, models.UploadApproving, after.Status)
			assert.False(t, scanState.isRunning(), "a failed approval left its scan session open")
			recorded := after.ArchiveSHA256

			approvalFaultForTest = nil
			handled, err = e.runner(e.db).RunOnce(e.ctx)
			require.NoError(t, err)
			require.True(t, handled)
			e.requireApproved(up, sent)
			assert.Equal(t, recorded, e.get(up.ID).ArchiveSHA256, "the resumed approval packed other bytes")
		})
	}
}

// A full scan that reaches the published archive before the runner scans it
// leaves the runner nothing to publish or scan: it verifies and approves.
func TestApprovalAfterFullScanGotThereFirst(t *testing.T) {
	e := newApprovalEnv(t)
	sent := uploadFB2("Опередили", "first")
	up := e.approving(sent, approvalGenre)
	failAt("published")
	_, err := e.runner(e.db).RunOnce(e.ctx)
	require.Error(t, err)
	require.Len(t, e.archivePuts(), 1)

	report, err := newBookScanService().ScanArchive(filepath.Join(e.dir, uploadstore.ArchiveName(up.PublicID)))
	require.NoError(t, err)
	require.Equal(t, 1, report.BooksProcessed)

	approvalFaultForTest = nil
	handled, err := e.runner(e.db).RunOnce(e.ctx)
	require.NoError(t, err)
	require.True(t, handled)
	e.requireApproved(up, sent)
	assert.Len(t, e.archivePuts(), 1, "the runner published an archive the catalog already had")
	assert.Zero(t, e.scans.Load(), "the runner scanned an archive the catalog already had")
}

// The catalog has the entry but the library lost the archive: the runner
// puts the recorded archive back and approves, without scanning again. Other
// bytes under the archive's name are never replaced: the approval fails and
// they stay. (Phase 4 review, B1.)
func TestApprovalRestoresAnArchiveTheCatalogOutlived(t *testing.T) {
	for _, c := range []struct {
		name  string
		other []byte
	}{{"missing", nil}, {"different", []byte("not the archive")}} {
		t.Run(c.name, func(t *testing.T) {
			e := newApprovalEnv(t)
			sent := uploadFB2("Потерянный архив", "lost-"+c.name)
			up := e.approving(sent, approvalGenre)
			failAt("published")
			_, err := e.runner(e.db).RunOnce(e.ctx)
			require.Error(t, err)
			_, err = newBookScanService().ScanArchive(filepath.Join(e.dir, uploadstore.ArchiveName(up.PublicID)))
			require.NoError(t, err)
			if c.other == nil {
				e.s3.Delete(e.pub.Key(up.PublicID))
			} else {
				e.s3.Put(e.pub.Key(up.PublicID), c.other)
			}

			approvalFaultForTest = nil
			handled, err := e.runner(e.db).RunOnce(e.ctx)
			require.NoError(t, err)
			require.True(t, handled)
			assert.Zero(t, e.scans.Load())
			if c.other == nil {
				e.requireApproved(up, sent)
				assert.Len(t, e.archivePuts(), 2)
				return
			}
			got := e.get(up.ID)
			require.Equal(t, models.UploadApprovalFailed, got.Status)
			assert.Equal(t, string(models.UploadErrorScanFailed), errorClass(got))
			stored, _, _ := e.s3.Object(e.pub.Key(up.PublicID))
			assert.Equal(t, c.other, stored, "the library's object was replaced")
			assert.Len(t, e.archivePuts(), 1)
		})
	}
}

// Review Focus 4: the same bytes approved twice end as one book: the second
// record is a duplicate of the first's.
func TestApprovalLateDuplicateEndsDuplicate(t *testing.T) {
	e := newApprovalEnv(t)
	sent := uploadFB2("Близнецы", "twins")
	first := e.approving(sent, approvalGenre)
	second := e.approving(sent, approvalGenre)
	r := e.runner(e.db)
	for range 2 {
		handled, err := r.RunOnce(e.ctx)
		require.NoError(t, err)
		require.True(t, handled)
	}
	row := e.requireApproved(first, sent)
	got := e.get(second.ID)
	require.Equal(t, models.UploadDuplicate, got.Status, "error class %q", errorClass(got))
	require.NotNil(t, got.CatalogBookID)
	assert.Equal(t, row.ID, *got.CatalogBookID)
	assert.Empty(t, e.catalogRows(second))
	assert.Equal(t, []models.UploadMailKind{models.UploadMailDuplicate}, e.mails(second))
	var open int
	_, err := e.db.QueryOne(pg.Scan(&open), `SELECT count(*) FROM book_upload WHERE status = 'approving'`)
	require.NoError(t, err)
	assert.Zero(t, open)
	handled, err := r.RunOnce(e.ctx)
	require.NoError(t, err)
	assert.False(t, handled)
}

// A book the scanner rejects fails the approval; a moderator's retry scans
// it again, fails the same way, and stops.
func TestApprovalScanErrorEndsApprovalFailed(t *testing.T) {
	e := newApprovalEnv(t)
	sent := uploadFB2("", "untitled")
	up := e.approving(sent, approvalGenre)
	r := e.runner(e.db)
	for round := 1; round <= 2; round++ {
		handled, err := r.RunOnce(e.ctx)
		require.NoError(t, err)
		require.True(t, handled)
		got := e.get(up.ID)
		require.Equal(t, models.UploadApprovalFailed, got.Status)
		assert.Equal(t, string(models.UploadErrorScanFailed), errorClass(got))
		assert.NotEmpty(t, got.ArchiveSHA256, "the failure dropped the recorded archive hash")
		assert.EqualValues(t, round, e.scans.Load(), "round %d", round)
		assert.Empty(t, e.catalogRows(up))
		assert.Empty(t, e.mails(up))
		if round == 1 {
			require.NoError(t, database.Decide(e.ctx, e.db, up.ID, e.moderator, database.Verdict{Approve: true}))
		}
	}
	handled, err := r.RunOnce(e.ctx)
	require.NoError(t, err)
	assert.False(t, handled, "a failed approval was taken up again without a moderator")
	assert.Equal(t, []bool{false, false}, e.markedScanned, "the retry scanned an archive still marked scanned")
}

// An approval never adds a genre: one missing ends it before anything is
// published.
func TestApprovalGenreMissing(t *testing.T) {
	e := newApprovalEnv(t)
	up := e.approving(uploadFB2("Без жанра", "genre"), approvalGenre, "made_up_genre")
	handled, err := e.runner(e.db).RunOnce(e.ctx)
	require.NoError(t, err)
	require.True(t, handled)
	got := e.get(up.ID)
	require.Equal(t, models.UploadApprovalFailed, got.Status)
	assert.Equal(t, string(models.UploadErrorGenreMissing), errorClass(got))
	assert.Empty(t, e.archivePuts())
	assert.Zero(t, e.scans.Load())
	var archives int
	_, err = e.db.QueryOne(pg.Scan(&archives), `SELECT count(*) FROM book_upload_object WHERE kind = 'archive'`)
	require.NoError(t, err)
	assert.Zero(t, archives)
}

// A scan or a fix scan in progress owns the catalog: the runner waits.
func TestApprovalWaitsForRunningScan(t *testing.T) {
	e := newApprovalEnv(t)
	up := e.approving(uploadFB2("Подождёт", "wait"), approvalGenre)
	r := e.runner(e.db)

	require.True(t, scanState.tryStart("admin", time.Now()))
	handled, err := r.RunOnce(e.ctx)
	require.NoError(t, err)
	assert.False(t, handled)
	assert.Equal(t, "admin", scanState.sessionID)
	scanState.finish("admin")

	require.True(t, fixState.tryStart("fix", time.Now(), func() {}))
	handled, err = r.RunOnce(e.ctx)
	require.NoError(t, err)
	assert.False(t, handled)
	fixState.finish("fix")

	assert.Equal(t, models.UploadApproving, e.get(up.ID).Status)
	assert.Empty(t, e.archivePuts())
	assert.Zero(t, e.scans.Load())
}

// Two site processes, each with its own pool and scan state, run together:
// one publishes and scans, the other finds the catalog writer taken.
func TestTwoRunnersOnePublisher(t *testing.T) {
	e := newApprovalEnv(t)
	sent := uploadFB2("Одна на двоих", "two")
	up := e.approving(sent, approvalGenre)
	otherPool := pg.Connect(e.db.Options())
	t.Cleanup(func() { _ = otherPool.Close() })
	first, second := e.runner(e.db), e.runner(otherPool)
	second.scans = &bookScanState{}
	second.fixes = &fixScanState{}

	// The first runner to record the archive stops there until the second
	// has run; any later caller passes straight through.
	entered, gate := make(chan struct{}), make(chan struct{})
	var stopped atomic.Bool
	approvalFaultForTest = func(step string) error {
		if step == "archive_recorded" && stopped.CompareAndSwap(false, true) {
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
	go func() {
		handled, err := first.RunOnce(e.ctx)
		done <- result{handled, err}
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the first runner never reached its archive")
	}
	handled, err := second.RunOnce(e.ctx)
	close(gate)
	require.NoError(t, err)
	assert.False(t, handled, "the second process approved while the first was the catalog writer")
	res := <-done
	require.NoError(t, res.err)
	require.True(t, res.handled)
	e.requireApproved(up, sent)
	assert.Len(t, e.archivePuts(), 1)
	assert.EqualValues(t, 1, e.scans.Load())
}

// The approval publishes the bytes the moderator decided on, and approves the
// catalog row holding them, nothing else.
func TestApprovalRefusesTamperedArtifact(t *testing.T) {
	e := newApprovalEnv(t)
	t.Run("sent.fb2 changed after the verdict", func(t *testing.T) {
		up := e.approving(uploadFB2("Подменённая", "tampered"), approvalGenre)
		e.s3.Put(e.sentKey(up), uploadFB2("Подменённая", "other bytes"))
		handled, err := e.runner(e.db).RunOnce(e.ctx)
		require.NoError(t, err)
		require.True(t, handled)
		got := e.get(up.ID)
		require.Equal(t, models.UploadApprovalFailed, got.Status)
		assert.Equal(t, string(models.UploadErrorScanFailed), errorClass(got))
		assert.Empty(t, e.archivePuts())
		assert.Zero(t, e.scans.Load())
	})
	t.Run("decided SHA-256 not the sent bytes'", func(t *testing.T) {
		before := len(e.archivePuts())
		up := e.approving(uploadFB2("Чужое решение", "decided"), approvalGenre)
		_, err := e.db.Exec(`UPDATE book_upload SET decided_sha256 = ? WHERE id = ?`, digestOf([]byte("other")), up.ID)
		require.NoError(t, err)
		handled, err := e.runner(e.db).RunOnce(e.ctx)
		require.NoError(t, err)
		require.True(t, handled)
		got := e.get(up.ID)
		require.Equal(t, models.UploadApprovalFailed, got.Status)
		assert.Equal(t, string(models.UploadErrorScanFailed), errorClass(got))
		assert.Len(t, e.archivePuts(), before, "bytes the moderator did not decide on were published")
	})
	t.Run("served MD5 not the sent bytes'", func(t *testing.T) {
		before := len(e.archivePuts())
		up := e.approving(uploadFB2("Чужой отпечаток", "served"), approvalGenre)
		_, err := e.db.Exec(`UPDATE book_upload SET served_md5 = ? WHERE id = ?`, md5Of([]byte("other")), up.ID)
		require.NoError(t, err)
		handled, err := e.runner(e.db).RunOnce(e.ctx)
		require.NoError(t, err)
		require.True(t, handled)
		got := e.get(up.ID)
		require.Equal(t, models.UploadApprovalFailed, got.Status)
		assert.Equal(t, string(models.UploadErrorScanFailed), errorClass(got))
		assert.Len(t, e.archivePuts(), before, "an archive whose catalog row could never verify was published")
	})
	t.Run("a catalog row at the archive's name with other bytes", func(t *testing.T) {
		sent := uploadFB2("Под чужим именем", "squatted")
		up := e.approving(sent, approvalGenre)
		var squatter int64
		_, err := e.db.QueryOne(pg.Scan(&squatter), `INSERT INTO opds_catalog_book (filename, path, format,
			registerdate, docdate, lang, title, annotation, cover, approved, md5, duplicate_hidden)
			VALUES (?, ?, 'fb2', now(), '', 'ru', 'Чужая', '', false, true, ?, false) RETURNING id`,
			uploadstore.ArchiveEntry(up.PublicID), uploadstore.ArchiveName(up.PublicID), md5Of([]byte("other")))
		require.NoError(t, err)
		handled, err := e.runner(e.db).RunOnce(e.ctx)
		require.NoError(t, err)
		require.True(t, handled)
		got := e.get(up.ID)
		require.Equal(t, models.UploadApproved, got.Status, "error class %q", errorClass(got))
		require.NotNil(t, got.CatalogBookID)
		assert.NotEqual(t, squatter, *got.CatalogBookID, "approved against a row with other bytes")
		var fingerprint string
		_, err = e.db.QueryOne(pg.Scan(&fingerprint), `SELECT md5 FROM opds_catalog_book WHERE id = ?`, *got.CatalogBookID)
		require.NoError(t, err)
		assert.Equal(t, md5Of(sent), fingerprint)
	})
}

// Start polls until stopped; Stop waits for the loop.
func TestApprovalRunnerStartStop(t *testing.T) {
	e := newApprovalEnv(t)
	sent := uploadFB2("Сама", "loop")
	up := e.approving(sent, approvalGenre)
	r := NewApprovalRunner(e.db, e.store, e.pub, 20*time.Millisecond)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	r.Start(ctx)
	require.Eventually(t, func() bool { return e.get(up.ID).Status == models.UploadApproved },
		30*time.Second, 20*time.Millisecond)
	r.Stop()
	r.Stop()
	e.requireApproved(up, sent)
	assert.True(t, bytes.Equal(digestOf(sent), e.get(up.ID).DecidedSHA256))
}
