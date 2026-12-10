// Package uploadcoord is the upload coordinator: it claims uploads that are
// processing or sending, runs their jobs on the sandboxed parser, checks what
// comes back, stores the artifacts under the uploads key and completes the
// records; a sweeper settles what intake and dead attempts left behind.
//
// It reads the catalog (genres, books by md5, similar books) and never writes
// it: publishing is the site's approval runner, under the catalog writer.
package uploadcoord

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- the catalog's book identity, not a security use
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadproto"
	"gopds-api/internal/uploadstore"
	"gopds-api/logging"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

const (
	metaReplyCap  = 64 << 10
	errorReplyCap = 4 << 10

	// maxAttempts and retryBase are the leased stages' retry policy: a
	// transient failure waits retryBase × 2^(n-1) after its n-th attempt.
	maxAttempts = 3
	retryBase   = 30 * time.Second
	// defaultLease is a claim's lease; heartbeats renew it every third.
	defaultLease = 2 * time.Minute
	defaultPoll  = 2 * time.Second
	// putDeadline bounds one artifact PUT. It stays well below
	// uploadWriteWindow, after which the sweeper may release a reservation
	// whose PUT never reported.
	putDeadline       = 5 * time.Minute
	uploadWriteWindow = 30 * time.Minute
	// maxGenres and maxGenreBytes bound the genre allowlist sent with a job,
	// as the parser does.
	maxGenres     = 1000
	maxGenreBytes = 64
	similarLimit  = 10
	// jobMargin is how long a parser call may take past the job deadline:
	// sending the request and reading the reply.
)

// Attempt error classes the coordinator writes for a failed attempt.
const (
	attemptParserUnavailable = "parser_unavailable"
	attemptStoreFailed       = "store_failed"
	attemptQuota             = "quota"
	attemptSendRefused       = "send_refused"
)

// parserClasses are the error classes the parser may give a record; any
// other answer is processing_failed.
var parserClasses = map[models.UploadErrorClass]bool{
	models.UploadErrorNotEPUB: true, models.UploadErrorDRM: true, models.UploadErrorNoText: true,
	models.UploadErrorNoLanguage: true, models.UploadErrorTooLarge: true, models.UploadErrorBadArchive: true,
	models.UploadErrorNotFB2: true, models.UploadErrorUnsafeOnly: true, models.UploadErrorProcessingFailed: true,
	models.UploadErrorGenreMissing: true,
}

// Content types of the artifacts.
const (
	contentTypeFB2  = "application/x-fictionbook+xml"
	contentTypeEPUB = "application/epub+zip"
	contentTypeMOBI = "application/x-mobipocket-ebook"
)

// heartbeatsPerLease is how many heartbeats fall in one lease.
const heartbeatsPerLease = 3

// The artifacts of one stage, in the order they are written.
var (
	processArtifacts = []artifact{
		{uploadproto.SectionFB2, models.UploadObjectConvertedFB2, contentTypeFB2},
		{uploadproto.SectionEPUB, models.UploadObjectConvertedEPUB, contentTypeEPUB},
		{uploadproto.SectionMOBI, models.UploadObjectConvertedMOBI, contentTypeMOBI},
	}
	sendArtifacts = []artifact{
		{uploadproto.SectionFB2, models.UploadObjectSentFB2, contentTypeFB2},
		{uploadproto.SectionEPUB, models.UploadObjectSentEPUB, contentTypeEPUB},
		{uploadproto.SectionMOBI, models.UploadObjectSentMOBI, contentTypeMOBI},
	}
)

type artifact struct {
	section     byte
	kind        models.UploadObjectKind
	contentType string
}

// replyCaps bounds each section of a parser reply by the gate's own limits.
func replyCaps() uploadproto.ReplyCaps {
	lim := uploadgate.DefaultLimits()
	return uploadproto.ReplyCaps{
		uploadproto.SectionFB2:    lim.MaxFB2Bytes,
		uploadproto.SectionMeta:   metaReplyCap,
		uploadproto.SectionReport: int64(lim.Meta.MaxReportBytes),
		uploadproto.SectionEPUB:   lim.MaxEPUBBytes,
		uploadproto.SectionMOBI:   lim.MaxMOBIBytes,
		uploadproto.SectionError:  errorReplyCap,
	}
}

// artifactCap is what a stage reserves for an artifact of kind.
func artifactCap(kind models.UploadObjectKind) int64 {
	lim := uploadgate.DefaultLimits()
	switch kind {
	case models.UploadObjectConvertedEPUB, models.UploadObjectSentEPUB:
		return lim.MaxEPUBBytes
	case models.UploadObjectConvertedMOBI, models.UploadObjectSentMOBI:
		return lim.MaxMOBIBytes
	case models.UploadObjectOriginal, models.UploadObjectConvertedFB2, models.UploadObjectSentFB2,
		models.UploadObjectArchive:
		return lim.MaxFB2Bytes
	}
	return lim.MaxFB2Bytes
}

// Coordinator claims uploads and runs their parser jobs.
type Coordinator struct {
	db     *pg.DB
	store  *uploadstore.Store
	parser ParserClient
	cfg    config.UploadsConfig
	// owner is this coordinator's lease token for its lifetime.
	owner string
	lease time.Duration
	poll  time.Duration
	// beforeComplete, when set, runs once an attempt's artifacts are written,
	// before its completion. Nil outside tests.
	beforeComplete func()
}

// New is a coordinator with a lease owner of its own.
func New(db *pg.DB, store *uploadstore.Store, parser ParserClient, cfg *config.UploadsConfig) *Coordinator {
	return &Coordinator{db: db, store: store, parser: parser, cfg: *cfg, owner: database.NewLeaseOwner(),
		lease: defaultLease, poll: defaultPoll}
}

func (c *Coordinator) claimOptions() database.LeaseClaimOptions {
	return database.LeaseClaimOptions{Limit: 1, Lease: c.lease, MaxAttempts: maxAttempts}
}

func (c *Coordinator) quotas() database.Quotas {
	return database.Quotas{DailyPerUser: c.cfg.DailyPerUser, OutstandingPerUser: c.cfg.OutstandingPerUser,
		RetainedBytesPerUser: c.cfg.RetainedBytesPerUser, GlobalStoredBytes: c.cfg.GlobalStoredBytes,
		GlobalOutstanding: c.cfg.GlobalOutstanding}
}

// Run claims and runs jobs until ctx ends, at most ParserConcurrency at
// once, and sweeps every minute. With uploads off it claims nothing and only
// sweeps, which settles whatever an earlier time with uploads on left behind.
func (c *Coordinator) Run(ctx context.Context) error {
	if !c.cfg.Enabled() {
		logging.Info("Upload coordinator: uploads are off")
		c.sweepLoop(ctx)
		return nil
	}
	slots := make(chan struct{}, max(c.cfg.ParserConcurrency, 1))
	var jobs sync.WaitGroup
	defer jobs.Wait()
	go c.sweepLoop(ctx)
	ticker := time.NewTicker(c.poll)
	defer ticker.Stop()
	for {
		for _, stage := range []models.UploadStage{models.UploadStageProcess, models.UploadStageSend} {
			c.claimInto(ctx, stage, slots, &jobs)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// claimInto claims stage's ready work while a slot is free and runs each
// claim in its own goroutine.
func (c *Coordinator) claimInto(ctx context.Context, stage models.UploadStage, slots chan struct{}, jobs *sync.WaitGroup) {
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		default:
			return
		}
		claims, err := database.ClaimUploadWork(ctx, c.db, c.owner, stage, c.claimOptions())
		if err != nil || len(claims) == 0 {
			<-slots
			if err != nil && ctx.Err() == nil {
				logging.Errorf("Upload coordinator: claiming %s work: %v", stage, err)
			}
			return
		}
		jobs.Add(1)
		go func(claim database.LeaseClaim) {
			defer jobs.Done()
			defer func() { <-slots }()
			run := c.ProcessOne
			if stage == models.UploadStageSend {
				run = c.SendOne
			}
			if runErr := run(ctx, claim); runErr != nil {
				logging.Warnf("Upload coordinator: %s of upload %d: %v", stage, claim.ID, runErr)
			}
		}(claims[0])
	}
}

// attempt is one claimed attempt in progress.
type attempt struct {
	hold     database.UploadHold
	upload   *models.Upload
	reserved map[models.UploadObjectKind]*models.UploadObject
}

// heartbeat renews the hold's lease every third of it until stop; a lost
// lease cancels the attempt's work.
func (c *Coordinator) heartbeat(ctx context.Context, cancel context.CancelFunc, hold database.UploadHold) (stop func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		ticker := time.NewTicker(c.lease / heartbeatsPerLease)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := database.HeartbeatUpload(ctx, c.db, hold, c.lease); errors.Is(err, database.ErrLeaseLost) {
					cancel()
					return
				}
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// begin starts an attempt: the heartbeat and the record.
func (c *Coordinator) begin(ctx context.Context, claim database.LeaseClaim) (context.Context, func(), *attempt, error) {
	hold := database.NewUploadHold(c.owner, claim)
	work, cancel := context.WithCancel(ctx)
	stop := c.heartbeat(work, cancel, hold)
	end := func() { stop(); cancel() }
	up := &models.Upload{}
	if err := c.db.ModelContext(work, up).Where("id = ?", claim.ID).Select(); err != nil {
		end()
		return nil, nil, nil, fmt.Errorf("reading upload %d: %w", claim.ID, err)
	}
	return work, end, &attempt{hold: hold, upload: up, reserved: map[models.UploadObjectKind]*models.UploadObject{}}, nil
}

// ProcessOne runs the processing attempt claim: the parser's process job on
// the original, then the record goes to draft, duplicate or failed, or the
// attempt fails and is retried. It returns an error only when the attempt
// could not be recorded at all, such as a lost lease. A reclaimed attempt
// repeats its parser step by design; a dead attempt's objects stay written.
func (c *Coordinator) ProcessOne(ctx context.Context, claim database.LeaseClaim) error {
	work, end, a, err := c.begin(ctx, claim)
	if err != nil {
		return err
	}
	defer end()
	original, err := c.readObject(work, a.upload.ID, models.UploadObjectOriginal, nil, c.cfg.MaxUploadBytes)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	genres, err := c.genres(work)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	if reserveErr := c.reserve(work, a, processArtifacts); reserveErr != nil {
		return c.retry(work, a, attemptQuota, reserveErr)
	}
	reply, err := c.parser.Do(work, &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: string(a.upload.Kind),
		Genres: genres}, original, replyCaps())
	if err != nil {
		return c.parserFailed(work, a, err, c.failProcessing)
	}
	if class, failed := replyClass(reply); failed {
		return c.failProcessing(work, a, class)
	}
	meta, fb2, ok := c.checkBook(reply, genres)
	if !ok {
		return c.failProcessing(work, a, models.UploadErrorProcessingFailed)
	}
	_, sum := digests(fb2)
	// The duplicate check comes before anything is written: a duplicate
	// stores nothing.
	if book, found, findErr := database.VisibleBookByMD5(work, c.db, sum); findErr != nil {
		return c.retry(work, a, attemptStoreFailed, findErr)
	} else if found {
		return database.CompleteProcessing(work, c.db, a.hold, &database.ProcessOutcome{Status: models.UploadDuplicate,
			CatalogBookID: &book, Extracted: &meta, Report: reply.Sections[uploadproto.SectionReport]})
	}
	similar, err := database.SimilarBooks(work, c.db, meta.Title, fullNames(meta.Authors), similarLimit)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	written, err := c.writeArtifacts(work, a, processArtifacts, reply)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	if c.beforeComplete != nil {
		c.beforeComplete()
	}
	return database.CompleteProcessing(work, c.db, a.hold, &database.ProcessOutcome{Status: models.UploadDraft,
		ConvertedGen: a.reserved[models.UploadObjectConvertedFB2].Generation, Objects: written,
		Report: reply.Sections[uploadproto.SectionReport], Extracted: &meta, Similar: similar})
}

// SendOne runs the send attempt claim: the parser's send job applies the
// uploader's edits to the draft's converted FB2, and the record goes to
// pending with the result. A send ends back in its draft when it fails for
// good.
func (c *Coordinator) SendOne(ctx context.Context, claim database.LeaseClaim) error {
	work, end, a, err := c.begin(ctx, claim)
	if err != nil {
		return err
	}
	defer end()
	if a.upload.ConvertedGen == nil || a.upload.EditedMeta == nil {
		return c.endSend(work, a)
	}
	converted, err := c.readObject(work, a.upload.ID, models.UploadObjectConvertedFB2, a.upload.ConvertedGen,
		uploadgate.DefaultLimits().MaxFB2Bytes)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	genres, err := c.genres(work)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	edits, err := json.Marshal(a.upload.EditedMeta)
	if err != nil {
		return c.endSend(work, a)
	}
	if reserveErr := c.reserve(work, a, sendArtifacts); reserveErr != nil {
		return c.retry(work, a, attemptQuota, reserveErr)
	}
	reply, err := c.parser.Do(work, &uploadproto.RequestHeader{Op: uploadproto.OpSend, Genres: genres, Edits: edits},
		converted, replyCaps())
	if err != nil {
		return c.parserFailed(work, a, err, func(ctx context.Context, a *attempt, _ models.UploadErrorClass) error {
			return c.endSend(ctx, a)
		})
	}
	if _, failed := replyClass(reply); failed {
		return c.endSend(work, a)
	}
	meta, fb2, ok := c.checkBook(reply, genres)
	if !ok {
		return c.endSend(work, a)
	}
	written, err := c.writeArtifacts(work, a, sendArtifacts, reply)
	if err != nil {
		return c.retry(work, a, attemptStoreFailed, err)
	}
	sha, sum := digests(fb2)
	if c.beforeComplete != nil {
		c.beforeComplete()
	}
	return database.CompleteSend(work, c.db, a.hold, &database.SendOutcome{
		SentGen: a.reserved[models.UploadObjectSentFB2].Generation, SentSHA256: sha, ServedMD5: sum, Final: meta,
		Objects: written})
}

// readObject reads the record's committed object of kind (of generation,
// when given), at most maxBytes.
func (c *Coordinator) readObject(ctx context.Context, uploadID int64, kind models.UploadObjectKind, gen *int64,
	maxBytes int64) ([]byte, error) {
	obj := &models.UploadObject{}
	q := c.db.ModelContext(ctx, obj).Where("upload_id = ? AND kind = ? AND state = 'committed'", uploadID, kind)
	if gen != nil {
		q = q.Where("generation = ?", *gen)
	}
	if err := q.Order("generation DESC").Limit(1).Select(); err != nil {
		return nil, fmt.Errorf("finding upload %d's %s: %w", uploadID, kind, err)
	}
	return c.store.Read(ctx, c.store.Key(obj.ObjectKey), maxBytes)
}

// genres is the catalog's genre allowlist as the parser takes it.
func (c *Coordinator) genres(ctx context.Context) ([]string, error) {
	var genres []string
	if _, err := c.db.QueryContext(ctx, &genres, `SELECT genre FROM opds_catalog_genre
		WHERE octet_length(genre) BETWEEN 1 AND ? ORDER BY genre LIMIT ?`, maxGenreBytes, maxGenres); err != nil {
		return nil, fmt.Errorf("reading the catalog genres: %w", err)
	}
	return genres, nil
}

// reserve reserves every artifact of a stage at its cap for the attempt.
// What is not written stays reserved until the sweeper releases it.
func (c *Coordinator) reserve(ctx context.Context, a *attempt, artifacts []artifact) error {
	for _, art := range artifacts {
		obj, err := database.ReserveObject(ctx, c.db, a.hold, art.kind, artifactCap(art.kind), c.quotas())
		if err != nil {
			return fmt.Errorf("reserving %s: %w", art.kind, err)
		}
		a.reserved[art.kind] = obj
	}
	return nil
}

// writeArtifacts stores every artifact the reply has, each admitted by the
// ledger as its one writer, and marks it written.
func (c *Coordinator) writeArtifacts(ctx context.Context, a *attempt, artifacts []artifact,
	reply uploadproto.Reply) ([]int64, error) {
	var written []int64
	for _, art := range artifacts {
		data, ok := reply.Sections[art.section]
		if !ok || len(data) == 0 {
			continue
		}
		obj := a.reserved[art.kind]
		sha := sha256.Sum256(data)
		admit := func(ctx context.Context) error { return database.BeginObjectWrite(ctx, c.db, a.hold, obj.ID) }
		putCtx, cancel := context.WithTimeout(ctx, putDeadline)
		err := c.store.Write(putCtx, c.store.Key(obj.ObjectKey), admit, bytes.NewReader(data), int64(len(data)), sha[:],
			art.contentType)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("storing %s: %w", art.kind, err)
		}
		if err := database.MarkObjectWritten(ctx, c.db, obj.ID, int64(len(data)), sha[:]); err != nil {
			return nil, fmt.Errorf("recording %s: %w", art.kind, err)
		}
		written = append(written, obj.ID)
	}
	return written, nil
}

// replyClass is the record error class of a reply with an error section.
func replyClass(reply uploadproto.Reply) (models.UploadErrorClass, bool) {
	data, failed := reply.Sections[uploadproto.SectionError]
	if !failed {
		return "", false
	}
	var answer struct {
		Class string `json:"class"`
	}
	class := models.UploadErrorClass("")
	if json.Unmarshal(data, &answer) == nil {
		class = models.UploadErrorClass(answer.Class)
	}
	if !parserClasses[class] {
		class = models.UploadErrorProcessingFailed
	}
	return class, true
}

// checkBook checks a successful reply: a non-empty FB2, and metadata that
// decodes as the gate's type, alone, and that the gate's normalization leaves
// as it is. The parser runs untrusted input; its answer is not trusted either.
func (c *Coordinator) checkBook(reply uploadproto.Reply, genres []string) (meta uploadgate.Metadata, fb2 []byte, ok bool) {
	fb2 = reply.Sections[uploadproto.SectionFB2]
	if len(fb2) == 0 {
		return meta, nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(reply.Sections[uploadproto.SectionMeta]))
	dec.DisallowUnknownFields()
	if dec.Decode(&meta) != nil {
		return meta, nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return meta, nil, false
	}
	allowed := make(map[string]bool, len(genres))
	for _, g := range genres {
		allowed[g] = true
	}
	normalized, errs := uploadgate.NormalizeMetadata(meta, uploadgate.DefaultLimits().Meta, allowed)
	if len(errs) > 0 {
		return meta, nil, false
	}
	// Compared as it travels: an empty list and no list are the same.
	before, errBefore := json.Marshal(meta)
	after, errAfter := json.Marshal(normalized)
	if errBefore != nil || errAfter != nil || !bytes.Equal(before, after) {
		return meta, nil, false
	}
	return meta, fb2, true
}

// parserFailed settles a parser call that brought no reply: an answer the
// parser will give again (a refused or oversized request, a reply over its
// caps) ends the stage with terminal; an outage, busy or a cut connection is
// retried.
func (c *Coordinator) parserFailed(ctx context.Context, a *attempt, err error,
	terminal func(context.Context, *attempt, models.UploadErrorClass) error) error {
	var status *StatusError
	switch {
	case errors.As(err, &status) && status.Code == http.StatusRequestEntityTooLarge:
		return terminal(ctx, a, models.UploadErrorTooLarge)
	case errors.As(err, &status) && status.Code >= 400 && status.Code < 500:
		return terminal(ctx, a, models.UploadErrorProcessingFailed)
	case errors.Is(err, uploadproto.ErrSectionTooLarge), errors.Is(err, uploadproto.ErrUnknownSection),
		errors.Is(err, uploadproto.ErrDuplicateSection):
		return terminal(ctx, a, models.UploadErrorProcessingFailed)
	}
	return c.retry(ctx, a, attemptParserUnavailable, err)
}

// failProcessing ends a processing record failed with class.
func (c *Coordinator) failProcessing(ctx context.Context, a *attempt, class models.UploadErrorClass) error {
	return database.CompleteProcessing(ctx, c.db, a.hold, &database.ProcessOutcome{Status: models.UploadFailed,
		ErrorClass: class})
}

// endSend ends a send that cannot succeed: back to its draft now, as an
// exhausted send does, without spending its other attempts.
func (c *Coordinator) endSend(ctx context.Context, a *attempt) error {
	_, err := database.FailUploadAttempt(ctx, c.db, a.hold, database.LeaseFailure{ErrorClass: attemptSendRefused,
		RetryAfter: retryBase, MaxAttempts: 1})
	return err
}

// retry records a transient failure: the attempt closes with class and the
// record waits retryBase × 2^(n-1); after its last attempt the stage ends.
func (c *Coordinator) retry(ctx context.Context, a *attempt, class string, cause error) error {
	logging.Warnf("Upload coordinator: upload %d attempt %d failed (%s): %v", a.upload.ID, a.hold.Attempt, class, cause)
	if errors.Is(cause, database.ErrLeaseLost) {
		return cause
	}
	n := max(a.upload.AttemptCount, 1)
	_, err := database.FailUploadAttempt(ctx, c.db, a.hold, database.LeaseFailure{ErrorClass: class,
		RetryAfter: retryBase << (n - 1), MaxAttempts: maxAttempts})
	return err
}

func digests(data []byte) (sha []byte, md5hex string) {
	s := sha256.Sum256(data)
	m := md5.Sum(data) // #nosec G401 -- the catalog's book identity
	return s[:], hex.EncodeToString(m[:])
}

// fullNames are the authors' names as the catalog writes them, in any word
// order: SimilarBooks compares their words.
func fullNames(people []models.UploadPerson) []string {
	var out []string
	for _, p := range people {
		name := strings.Join(strings.Fields(strings.Join([]string{p.Last, p.First, p.Middle}, " ")), " ")
		if name == "" {
			name = strings.TrimSpace(p.Nickname)
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}
