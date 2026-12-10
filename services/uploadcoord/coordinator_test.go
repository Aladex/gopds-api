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
	"net"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/scanfixture"
	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadproto"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

const (
	testGenre   = "prose_classic"
	testTimeout = 5 * time.Second
)

type env struct {
	t     *testing.T
	ctx   context.Context
	db    *pg.DB
	s3    *s3test.Server
	store *uploadstore.Store
	cfg   config.UploadsConfig
	user  int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := scanfixture.ScratchDB(t)
	s3 := s3test.New(t)
	e := &env{t: t, ctx: context.Background(), db: db, s3: s3,
		store: uploadstore.New(s3.WriterClient(testTimeout, uploadstore.Prefix), uploadstore.Prefix),
		cfg: config.UploadsConfig{Audience: config.UploadsAudienceEveryone, MaxUploadBytes: 64 << 20, DailyPerUser: 20,
			OutstandingPerUser: 20, RetainedBytesPerUser: 1 << 30, GlobalStoredBytes: 50 << 30, GlobalOutstanding: 500,
			GlobalConcurrentIntake: 4, IntakeReadTimeout: time.Minute, ParserURL: "http://parser.invalid",
			ParserConcurrency: 1, JobDeadline: time.Minute, DraftExpiry: 30 * 24 * time.Hour,
			ApprovalPollInterval: time.Minute}}
	e.exec(`INSERT INTO opds_catalog_genre (genre, title) VALUES (?, 'Классика') ON CONFLICT DO NOTHING`, testGenre)
	e.user = e.newUser("uploader")
	return e
}

func (e *env) exec(query string, params ...interface{}) {
	e.t.Helper()
	if _, err := e.db.Exec(query, params...); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

func (e *env) newUser(login string) int64 {
	e.t.Helper()
	var id int64
	if _, err := e.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', ?, '', '', ? || '@example.test', false, now(), now(), true) RETURNING id`, login, login); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) quotas() database.Quotas {
	return database.Quotas{DailyPerUser: 20, OutstandingPerUser: 20, RetainedBytesPerUser: 1 << 30,
		GlobalStoredBytes: 50 << 30, GlobalOutstanding: 500}
}

func digest(data []byte) (sha []byte, md5hex string) {
	s := sha256.Sum256(data)
	m := md5.Sum(data) // #nosec G401 -- the catalog's book identity
	return s[:], hex.EncodeToString(m[:])
}

// receiving creates a record and reserves its original, as intake does
// before the body is stored.
func (e *env) receiving(data []byte) (*models.Upload, *models.UploadObject) {
	e.t.Helper()
	sha, sum := digest(data)
	up, obj, err := database.CreateUploadReceiving(e.ctx, e.db, &database.NewUpload{UploaderID: e.user,
		OriginalName: "book.fb2", Kind: models.UploadKindFB2, Size: int64(len(data)), SHA256: sha, MD5: sum}, e.quotas())
	if err != nil {
		e.t.Fatal(err)
	}
	return up, obj
}

// storeOriginal stores a receiving record's original as intake does.
func (e *env) storeOriginal(up *models.Upload, obj *models.UploadObject, data []byte) {
	e.t.Helper()
	sha, _ := digest(data)
	admit := func(ctx context.Context) error { return database.BeginOriginalWrite(ctx, e.db, up.ID, obj.ID) }
	if err := e.store.Write(e.ctx, e.store.Key(obj.ObjectKey), admit, bytes.NewReader(data), int64(len(data)), sha,
		"application/octet-stream"); err != nil {
		e.t.Fatal(err)
	}
}

// processing is a record whose original is stored and committed: ready for
// the coordinator.
func (e *env) processing(data []byte) *models.Upload {
	e.t.Helper()
	up, obj := e.receiving(data)
	e.storeOriginal(up, obj, data)
	sha, _ := digest(data)
	if err := database.FinishReceiving(e.ctx, e.db, up.ID, obj.ID, sha, int64(len(data))); err != nil {
		e.t.Fatal(err)
	}
	return e.upload(up.ID)
}

func (e *env) upload(id int64) *models.Upload {
	e.t.Helper()
	up := &models.Upload{}
	if err := e.db.Model(up).Where("id = ?", id).Select(); err != nil {
		e.t.Fatal(err)
	}
	return up
}

func (e *env) objects(id int64) []models.UploadObject {
	e.t.Helper()
	var out []models.UploadObject
	if err := e.db.Model(&out).Where("upload_id = ?", id).Order("id").Select(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) attempts(id int64) int {
	e.t.Helper()
	var n int
	if _, err := e.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM book_upload_attempt WHERE upload_id = ?`, id); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) coordinator(parser ParserClient) *Coordinator {
	return New(e.db, e.store, parser, &e.cfg)
}

// claim claims the one record ready for stage as c.
func (e *env) claim(c *Coordinator, stage models.UploadStage) database.LeaseClaim {
	e.t.Helper()
	claims, err := database.ClaimUploadWork(e.ctx, e.db, c.owner, stage, c.claimOptions())
	if err != nil || len(claims) != 1 {
		e.t.Fatalf("claiming %s work: %v, %v", stage, claims, err)
	}
	return claims[0]
}

// stubParser answers jobs with a function and records them.
type stubParser struct {
	mu    sync.Mutex
	calls []uploadproto.RequestHeader
	input [][]byte
	reply func(h *uploadproto.RequestHeader, input []byte) (uploadproto.Reply, error)
}

func (s *stubParser) Do(_ context.Context, h *uploadproto.RequestHeader, input []byte,
	_ uploadproto.ReplyCaps) (uploadproto.Reply, error) {
	s.mu.Lock()
	s.calls = append(s.calls, *h)
	s.input = append(s.input, input)
	s.mu.Unlock()
	return s.reply(h, input)
}

func replying(sections map[byte][]byte) *stubParser {
	return &stubParser{reply: func(*uploadproto.RequestHeader, []byte) (uploadproto.Reply, error) {
		return uploadproto.Reply{Sections: sections}, nil
	}}
}

// bookMeta is metadata the gate's normalization leaves unchanged.
func bookMeta(t *testing.T, title string) *models.UploadMetadata {
	t.Helper()
	m := models.UploadMetadata{Title: title, Authors: []models.UploadPerson{{First: "Михаил", Last: "Булгаков"}},
		Lang: "ru", Genres: []string{testGenre}}
	normalized, errs := uploadgate.NormalizeMetadata(m, uploadgate.DefaultLimits().Meta, map[string]bool{testGenre: true})
	if len(errs) > 0 || !sameMeta(&normalized, &m) {
		t.Fatalf("the fixture metadata is not normalized: %v %+v", errs, normalized)
	}
	return &m
}

// sameMeta compares metadata as it travels, in JSON: an empty list and no
// list are the same.
func sameMeta(a, b *models.UploadMetadata) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

func metaJSON(t *testing.T, m *models.UploadMetadata) []byte {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// bookReply is a full process reply.
func bookReply(t *testing.T, fb2 string, m *models.UploadMetadata) map[byte][]byte {
	return map[byte][]byte{
		uploadproto.SectionFB2:    []byte(fb2),
		uploadproto.SectionMeta:   metaJSON(t, m),
		uploadproto.SectionReport: []byte(`{"warnings":[]}`),
		uploadproto.SectionEPUB:   []byte("epub of " + fb2),
		uploadproto.SectionMOBI:   []byte("mobi of " + fb2),
	}
}

// objectOf is the record's ledger row of kind and generation.
func objectOf(objs []models.UploadObject, kind models.UploadObjectKind, gen int64) *models.UploadObject {
	for i := range objs {
		if objs[i].Kind == kind && (gen == 0 || objs[i].Generation == gen) {
			return &objs[i]
		}
	}
	return nil
}

func (e *env) stored(key string) []byte {
	e.t.Helper()
	data, _, ok := e.s3.Object(e.store.Key(key))
	if !ok {
		e.t.Fatalf("%s is not in the store", key)
	}
	return data
}

// A processed upload becomes a draft: its FB2, EPUB and MOBI are stored
// under its own keys and committed, the extracted metadata and similar
// catalog books are on the record, and the parser got the original with the
// catalog's genres.
func TestProcessToDraft(t *testing.T) {
	e := newEnv(t)
	similar := insertVisibleBook(t, e.db, "Мастер и Маргарита", "Булгаков Михаил", "other")
	original := []byte("<FictionBook>original</FictionBook>")
	up := e.processing(original)
	meta := bookMeta(t, "Мастер и Маргарита [СИ]")
	parser := replying(bookReply(t, "<FictionBook>canonical</FictionBook>", meta))
	c := e.coordinator(parser)
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	got := e.upload(up.ID)
	if got.Status != models.UploadDraft || got.ConvertedGen == nil {
		t.Fatalf("record %s, converted %v; want a draft", got.Status, got.ConvertedGen)
	}
	if got.ExtractedMeta == nil || !sameMeta(got.ExtractedMeta, meta) {
		t.Fatalf("extracted metadata %+v, want %+v", got.ExtractedMeta, meta)
	}
	if len(got.SimilarBooks) != 1 || got.SimilarBooks[0].BookID != similar {
		t.Fatalf("similar books %+v, want book %d", got.SimilarBooks, similar)
	}
	objs := e.objects(up.ID)
	for kind, want := range map[models.UploadObjectKind]string{
		models.UploadObjectConvertedFB2:  "<FictionBook>canonical</FictionBook>",
		models.UploadObjectConvertedEPUB: "epub of <FictionBook>canonical</FictionBook>",
		models.UploadObjectConvertedMOBI: "mobi of <FictionBook>canonical</FictionBook>",
	} {
		obj := objectOf(objs, kind, 0)
		if obj == nil || obj.State != models.UploadObjectCommitted {
			t.Fatalf("%s: %+v, want committed", kind, obj)
		}
		if data := e.stored(obj.ObjectKey); string(data) != want {
			t.Fatalf("%s holds %q", kind, data)
		}
		if obj.ObjectKey != uploadstore.ObjectName(up.PublicID, obj.Generation, kind) {
			t.Fatalf("%s is stored as %s", kind, obj.ObjectKey)
		}
	}
	if fb2 := objectOf(objs, models.UploadObjectConvertedFB2, 0); *got.ConvertedGen != fb2.Generation {
		t.Fatalf("the draft serves generation %d, its FB2 is %d", *got.ConvertedGen, fb2.Generation)
	}
	if len(parser.calls) != 1 {
		t.Fatalf("%d parser calls", len(parser.calls))
	}
	h := parser.calls[0]
	if h.Op != uploadproto.OpProcess || h.Kind != uploadproto.KindFB2 || !bytes.Equal(parser.input[0], original) {
		t.Fatalf("the parser got %+v with %q", h, parser.input[0])
	}
	if !reflect.DeepEqual(h.Genres, []string{testGenre}) {
		t.Fatalf("the parser got genres %v", h.Genres)
	}
	if e.attempts(up.ID) != 1 {
		t.Fatalf("%d attempts", e.attempts(up.ID))
	}
}

// insertVisibleBook is a visible catalog book by one author.
func insertVisibleBook(t *testing.T, db *pg.DB, title, author, sum string) int64 {
	t.Helper()
	var id, authorID int64
	if _, err := db.QueryOne(pg.Scan(&id), `INSERT INTO opds_catalog_book (filename, path, format, registerdate,
		docdate, lang, title, annotation, cover, approved, md5, duplicate_hidden)
		VALUES ('b.fb2', 'a.zip', 'fb2', now(), '', 'ru', ?, '', false, true, ?, false) RETURNING id`, title, sum); err != nil {
		t.Fatal(err)
	}
	if _, err := db.QueryOne(pg.Scan(&authorID), `INSERT INTO opds_catalog_author (full_name) VALUES (?) RETURNING id`,
		author); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO opds_catalog_bauthor (author_id, book_id) VALUES (?, ?)`, authorID, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// An FB2 whose bytes a visible catalog book has is a duplicate of it, and
// nothing is written for it.
func TestProcessDuplicate(t *testing.T) {
	e := newEnv(t)
	canonical := "<FictionBook>already in the catalog</FictionBook>"
	_, sum := digest([]byte(canonical))
	book := insertVisibleBook(t, e.db, "Другая книга", "Иванов Иван", sum)
	up := e.processing([]byte("original"))
	c := e.coordinator(replying(bookReply(t, canonical, bookMeta(t, "Книга"))))
	writesBefore := len(e.s3.Writes())
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	got := e.upload(up.ID)
	if got.Status != models.UploadDuplicate || got.CatalogBookID == nil || *got.CatalogBookID != book {
		t.Fatalf("record %s, catalog book %v; want a duplicate of %d", got.Status, got.CatalogBookID, book)
	}
	if writes := e.s3.Writes()[writesBefore:]; len(writes) != 0 {
		t.Fatalf("a duplicate wrote %v", writes)
	}
	for _, obj := range e.objects(up.ID) {
		if obj.Kind != models.UploadObjectOriginal && obj.State != models.UploadObjectReserved {
			t.Fatalf("a duplicate's %s is %s", obj.Kind, obj.State)
		}
	}
}

// The parser's error class ends the record failed with it, when it is one of
// the closed set; anything else is processing_failed.
func TestProcessParserErrorClass(t *testing.T) {
	for reply, want := range map[string]models.UploadErrorClass{
		`{"class":"drm"}`:           models.UploadErrorDRM,
		`{"class":"genre_missing"}`: models.UploadErrorGenreMissing,
		`{"class":"rm -rf"}`:        models.UploadErrorProcessingFailed,
		`{"class":"intake_lost"}`:   models.UploadErrorProcessingFailed,
		`not json`:                  models.UploadErrorProcessingFailed,
	} {
		t.Run(reply, func(t *testing.T) {
			e := newEnv(t)
			up := e.processing([]byte("original"))
			c := e.coordinator(replying(map[byte][]byte{uploadproto.SectionError: []byte(reply)}))
			if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
				t.Fatal(err)
			}
			got := e.upload(up.ID)
			if got.Status != models.UploadFailed || got.ErrorClass == nil || *got.ErrorClass != string(want) {
				t.Fatalf("record %s/%v, want failed/%s", got.Status, got.ErrorClass, want)
			}
		})
	}
}

// Metadata the gate would change, or an empty FB2, is not trusted: the
// record fails as processing_failed and nothing is written.
func TestProcessRefusesUnnormalizedMeta(t *testing.T) {
	tooMany := bookMeta(t, "Книга")
	for i := range 10 {
		tooMany.Authors = append(tooMany.Authors, models.UploadPerson{First: "Автор", Last: fmt.Sprintf("Номер%d", i)})
	}
	for name, sections := range map[string]map[byte][]byte{
		"eleven authors": bookReply(t, "<FictionBook/>", tooMany),
		"unknown field": func() map[byte][]byte {
			s := bookReply(t, "<FictionBook/>", bookMeta(t, "Книга"))
			s[uploadproto.SectionMeta] = []byte(`{"title":"Книга","lang":"ru","genres":["` + testGenre + `"],"script":"x"}`)
			return s
		}(),
		"empty fb2": func() map[byte][]byte {
			s := bookReply(t, "", bookMeta(t, "Книга"))
			s[uploadproto.SectionFB2] = nil
			return s
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			up := e.processing([]byte("original"))
			c := e.coordinator(replying(sections))
			writesBefore := len(e.s3.Writes())
			if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
				t.Fatal(err)
			}
			got := e.upload(up.ID)
			if got.Status != models.UploadFailed || got.ErrorClass == nil || *got.ErrorClass != string(models.UploadErrorProcessingFailed) {
				t.Fatalf("record %s/%v, want failed/processing_failed", got.Status, got.ErrorClass)
			}
			if writes := e.s3.Writes()[writesBefore:]; len(writes) != 0 {
				t.Fatalf("an untrusted reply wrote %v", writes)
			}
		})
	}
}

// A parser that keeps answering 503 is retried with a growing backoff and
// the record fails after its third attempt.
func TestProcessRetriesThenFails(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	parser := &stubParser{reply: func(*uploadproto.RequestHeader, []byte) (uploadproto.Reply, error) {
		return uploadproto.Reply{}, &StatusError{Code: http.StatusServiceUnavailable}
	}}
	c := e.coordinator(parser)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		before := time.Now()
		if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
			t.Fatal(err)
		}
		got := e.upload(up.ID)
		if attempt < maxAttempts {
			wait := retryBase << (attempt - 1)
			if got.Status != models.UploadProcessing || got.NextAttemptAt.Before(before.Add(wait-time.Second)) ||
				got.NextAttemptAt.After(time.Now().Add(wait+time.Second)) {
				t.Fatalf("after attempt %d: %s, next attempt in %v; want processing in %v", attempt, got.Status,
					time.Until(got.NextAttemptAt), wait)
			}
			e.exec(`UPDATE book_upload SET next_attempt_at = clock_timestamp() WHERE id = ?`, up.ID)
		}
	}
	got := e.upload(up.ID)
	if got.Status != models.UploadFailed || got.ErrorClass == nil || *got.ErrorClass != string(models.UploadErrorProcessingFailed) {
		t.Fatalf("record %s/%v, want failed/processing_failed", got.Status, got.ErrorClass)
	}
	if n := e.attempts(up.ID); n != maxAttempts || len(parser.calls) != maxAttempts {
		t.Fatalf("%d attempts, %d parser calls; want %d", n, len(parser.calls), maxAttempts)
	}
}

// An attempt whose lease ran out after its artifact PUTs, at the last step
// before completion (a crash there, as the review put it), cannot complete:
// a new coordinator reclaims the record, repeats the parser step by design,
// and the record takes its generation. The old attempt's three objects stay
// written, counted and in the store; they are never committed, never what
// the record serves or sends on, and the sweeper leaves them alone. Nothing
// is deleted from the store, so the charge is one committed set plus them.
func TestProcessStaleAttemptWritesDeadGeneration(t *testing.T) {
	e := newEnv(t)
	original := []byte("original")
	up := e.processing(original)
	parserA := replying(bookReply(t, "<FictionBook>A</FictionBook>", bookMeta(t, "Книга")))
	parserB := replying(bookReply(t, "<FictionBook>B</FictionBook>", bookMeta(t, "Книга")))
	a := e.coordinator(parserA)
	b := e.coordinator(parserB)
	claimA := e.claim(a, models.UploadStageProcess)
	a.beforeComplete = func() {
		e.exec(`UPDATE book_upload SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE id = ?`, up.ID)
		if err := b.ProcessOne(e.ctx, e.claim(b, models.UploadStageProcess)); err != nil {
			t.Errorf("the new attempt: %v", err)
		}
	}
	if err := a.ProcessOne(e.ctx, claimA); !errors.Is(err, database.ErrLeaseLost) {
		t.Fatalf("the stale attempt ended with %v, want ErrLeaseLost", err)
	}
	got := e.upload(up.ID)
	objs := e.objects(up.ID)
	bFB2 := objectOf(objs, models.UploadObjectConvertedFB2, *got.ConvertedGen)
	if got.Status != models.UploadDraft || bFB2 == nil || bFB2.AttemptNo == nil || *bFB2.AttemptNo == claimA.AttemptNo {
		t.Fatalf("record %s serves %+v; want B's draft", got.Status, bFB2)
	}
	if string(e.stored(bFB2.ObjectKey)) != "<FictionBook>B</FictionBook>" {
		t.Fatal("the draft does not serve B's bytes")
	}
	if len(parserA.calls) != 1 || len(parserB.calls) != 1 {
		t.Fatalf("parser jobs: A %d, B %d; the reclaimed attempt repeats the step once", len(parserA.calls),
			len(parserB.calls))
	}
	// One committed set, the new attempt's, and the dead three written.
	deadSet := func() map[int64]models.UploadObject {
		dead := map[int64]models.UploadObject{}
		committed := map[models.UploadObjectKind]int{}
		for _, obj := range e.objects(up.ID) {
			switch {
			case obj.Kind == models.UploadObjectOriginal:
			case obj.AttemptNo != nil && *obj.AttemptNo == claimA.AttemptNo:
				if obj.State != models.UploadObjectWritten {
					t.Fatalf("A's %s is %s, want written", obj.Kind, obj.State)
				}
				dead[obj.ID] = obj
			case obj.State == models.UploadObjectCommitted:
				committed[obj.Kind]++
			default:
				t.Fatalf("an object outside both sets: %s %s", obj.Kind, obj.State)
			}
		}
		for _, kind := range []models.UploadObjectKind{models.UploadObjectConvertedFB2, models.UploadObjectConvertedEPUB,
			models.UploadObjectConvertedMOBI} {
			if committed[kind] != 1 {
				t.Fatalf("%d committed %s, want one set", committed[kind], kind)
			}
		}
		if len(dead) != 3 {
			t.Fatalf("%d objects of the stale attempt, want 3", len(dead))
		}
		return dead
	}
	dead := deadSet()
	var deadBytes int64
	for _, obj := range dead {
		if obj.Size == nil || int64(len(e.stored(obj.ObjectKey))) != *obj.Size {
			t.Fatalf("A's %s is not in the store as recorded", obj.Kind)
		}
		deadBytes += *obj.Size
	}
	setBytes := int64(len("<FictionBook>B</FictionBook>") + len("epub of <FictionBook>B</FictionBook>") +
		len("mobi of <FictionBook>B</FictionBook>"))
	charge := func() int64 {
		n, err := database.UserBytesRetained(e.ctx, e.db, e.user)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got, want := charge(), int64(len(original))+setBytes+deadBytes; got != want {
		t.Fatalf("the uploader is charged %d bytes, want the original, one set and the dead three: %d", got, want)
	}

	// The sweeper, long after, leaves the dead generation as it is.
	e.exec(`UPDATE book_upload_object SET created_at = clock_timestamp() - interval '1 day',
		write_started_at = clock_timestamp() - interval '1 day' WHERE upload_id = ?`, up.ID)
	if err := b.sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	if after := deadSet(); len(after) != len(dead) {
		t.Fatal("the sweep changed the dead generation")
	}
	if err := b.reconcileReleased(e.ctx); err != nil {
		t.Fatal(err)
	}
	if after := deadSet(); len(after) != len(dead) {
		t.Fatal("the released-object reconciliation changed the dead generation")
	}
	if got, want := charge(), int64(len(original))+setBytes+deadBytes; got != want {
		t.Fatalf("after the sweep the uploader is charged %d bytes, want %d", got, want)
	}

	// What the record sends on is the new attempt's FB2, never the dead one.
	edited := bookMeta(t, "Книга")
	if err := database.RequestSend(e.ctx, e.db, up.ID, e.user, edited, false); err != nil {
		t.Fatal(err)
	}
	sender := replying(bookReply(t, "<FictionBook>sent</FictionBook>", edited))
	b.parser = sender
	if err := b.SendOne(e.ctx, e.claim(b, models.UploadStageSend)); err != nil {
		t.Fatal(err)
	}
	if len(sender.input) != 1 || string(sender.input[0]) != "<FictionBook>B</FictionBook>" {
		t.Fatalf("the send read %q, want B's FB2", sender.input)
	}
	sentRec := e.upload(up.ID)
	if sentRec.Status != models.UploadPending || sentRec.ConvertedGen == nil || *sentRec.ConvertedGen != *got.ConvertedGen {
		t.Fatalf("after the send: %s at generation %v", sentRec.Status, sentRec.ConvertedGen)
	}
	for _, obj := range e.objects(up.ID) {
		if _, isDead := dead[obj.ID]; isDead && obj.State != models.UploadObjectWritten {
			t.Fatalf("A's %s became %s", obj.Kind, obj.State)
		}
	}
}

// A sent draft goes to pending with the parser's FB2 of its edits, read from
// the draft's converted FB2.
func TestSendToPending(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	c := e.coordinator(replying(bookReply(t, "<FictionBook>draft</FictionBook>", bookMeta(t, "Книга"))))
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	edited := bookMeta(t, "Исправленное название")
	if err := database.RequestSend(e.ctx, e.db, up.ID, e.user, edited, false); err != nil {
		t.Fatal(err)
	}
	sent := "<FictionBook>sent</FictionBook>"
	parser := replying(bookReply(t, sent, edited))
	c.parser = parser
	if err := c.SendOne(e.ctx, e.claim(c, models.UploadStageSend)); err != nil {
		t.Fatal(err)
	}
	got := e.upload(up.ID)
	sha, sum := digest([]byte(sent))
	if got.Status != models.UploadPending || got.SentGen == nil || !bytes.Equal(got.SentSHA256, sha) ||
		got.ServedMD5 == nil || *got.ServedMD5 != sum {
		t.Fatalf("record %s, sent %v; want pending with the sent FB2", got.Status, got.SentGen)
	}
	if got.FinalMeta == nil || !sameMeta(got.FinalMeta, edited) {
		t.Fatalf("final metadata %+v", got.FinalMeta)
	}
	sentObj := objectOf(e.objects(up.ID), models.UploadObjectSentFB2, *got.SentGen)
	if sentObj == nil || sentObj.State != models.UploadObjectCommitted || string(e.stored(sentObj.ObjectKey)) != sent {
		t.Fatalf("the sent FB2 is %+v", sentObj)
	}
	h := parser.calls[0]
	var edits models.UploadMetadata
	if err := json.Unmarshal(h.Edits, &edits); err != nil || h.Op != uploadproto.OpSend || !sameMeta(&edits, edited) {
		t.Fatalf("the parser got %+v (%v)", h, err)
	}
	if string(parser.input[0]) != "<FictionBook>draft</FictionBook>" {
		t.Fatalf("the send read %q", parser.input[0])
	}
}

// A refused connect at the coordinator's start is retried inside the parser
// client: the job runs once, on its first attempt. After the window a
// refusal is one failed attempt.
func TestParserClientRetriesRefusedAtStart(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	addr := freeAddr(t)
	client := newHTTPParserClient("http://"+addr, 10*time.Second)
	client.refusedWindow, client.retryEvery = 20*time.Second, 100*time.Millisecond
	var jobs atomic.Int64
	reply := encodeReply(t, bookReply(t, "<FictionBook>late</FictionBook>", bookMeta(t, "Книга")))
	go func() {
		time.Sleep(time.Second)
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
		if err != nil {
			t.Errorf("listening late: %v", err)
			return
		}
		serveOn(t, ln, replyServer(reply, &jobs))
	}()
	c := e.coordinator(client)
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	if got := e.upload(up.ID); got.Status != models.UploadDraft || e.attempts(up.ID) != 1 || jobs.Load() != 1 {
		t.Fatalf("record %s after %d attempts and %d jobs; want a draft after one of each", got.Status,
			e.attempts(up.ID), jobs.Load())
	}

	second := e.processing([]byte("another original"))
	late := newHTTPParserClient("http://"+freeAddr(t), 10*time.Second)
	late.started = time.Now().Add(-refusedConnectWindow)
	c = e.coordinator(late)
	// Past the window a refusal is one failed attempt at once, not a wait.
	bounded, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := c.ProcessOne(bounded, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("a refusal past the window was retried for %v", elapsed)
	}
	got := e.upload(second.ID)
	if got.Status != models.UploadProcessing || got.AttemptCount != 1 || !got.NextAttemptAt.After(time.Now()) {
		t.Fatalf("after a refusal past the window: %s, %d attempts, next %v", got.Status, got.AttemptCount, got.NextAttemptAt)
	}
}

// A record left receiving whose original reached the store is finished and
// goes on to processing.
func TestSweeperFinishesReceiving(t *testing.T) {
	e := newEnv(t)
	data := []byte("stored but not finished")
	up, obj := e.receiving(data)
	e.storeOriginal(up, obj, data)
	fresh, _ := e.receiving([]byte("still being received"))
	e.exec(`UPDATE book_upload SET created_at = clock_timestamp() - interval '16 minutes' WHERE id = ?`, up.ID)
	if err := e.coordinator(replying(nil)).sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.upload(up.ID); got.Status != models.UploadProcessing {
		t.Fatalf("the stored intake is %s, want processing", got.Status)
	}
	if orig := objectOf(e.objects(up.ID), models.UploadObjectOriginal, 0); orig.State != models.UploadObjectCommitted {
		t.Fatalf("its original is %s", orig.State)
	}
	if got := e.upload(fresh.ID); got.Status != models.UploadReceiving {
		t.Fatalf("a fresh intake is %s", got.Status)
	}
}

// A record left receiving without its original fails as intake_lost, and
// its reservation stops counting once no PUT can land.
func TestSweeperFailsLostReceiving(t *testing.T) {
	e := newEnv(t)
	up, _ := e.receiving([]byte("never stored"))
	e.exec(`UPDATE book_upload SET created_at = clock_timestamp() - interval '16 minutes' WHERE id = ?`, up.ID)
	if err := e.coordinator(replying(nil)).sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	got := e.upload(up.ID)
	if got.Status != models.UploadFailed || got.ErrorClass == nil || *got.ErrorClass != string(models.UploadErrorIntakeLost) ||
		got.FinishedAt == nil {
		t.Fatalf("record %s/%v, want failed/intake_lost", got.Status, got.ErrorClass)
	}
	if orig := objectOf(e.objects(up.ID), models.UploadObjectOriginal, 0); orig.State != models.UploadObjectReleased {
		t.Fatalf("its original is %s, want released", orig.State)
	}
}

// A draft left alone for over 30 days is withdrawn as expired.
func TestDraftExpires(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	c := e.coordinator(replying(bookReply(t, "<FictionBook/>", bookMeta(t, "Книга"))))
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	recent := e.processing([]byte("recent"))
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE book_upload SET created_at = clock_timestamp() - interval '31 days',
		updated_at = clock_timestamp() - interval '31 days' WHERE id = ?`, up.ID)
	if err := c.sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	got := e.upload(up.ID)
	if got.Status != models.UploadWithdrawn || got.ErrorClass == nil || *got.ErrorClass != string(models.UploadErrorExpired) {
		t.Fatalf("an old draft is %s/%v, want withdrawn/expired", got.Status, got.ErrorClass)
	}
	if got := e.upload(recent.ID); got.Status != models.UploadDraft {
		t.Fatalf("a recent draft is %s", got.Status)
	}
}

// Stale reservations are reconciled, and the daily pass charges a late PUT
// that landed under a released row.
func TestSweeperReconcilesReservations(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	c := e.coordinator(replying(map[byte][]byte{uploadproto.SectionError: []byte(`{"class":"drm"}`)}))
	if err := c.ProcessOne(e.ctx, e.claim(c, models.UploadStageProcess)); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE book_upload_object SET created_at = clock_timestamp() - interval '16 minutes' WHERE upload_id = ?`, up.ID)
	if err := c.sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	var released *models.UploadObject
	for _, obj := range e.objects(up.ID) {
		if obj.Kind == models.UploadObjectOriginal {
			continue
		}
		if obj.State != models.UploadObjectReleased {
			t.Fatalf("a failed attempt's unused %s is %s, want released", obj.Kind, obj.State)
		}
		released = &obj
	}
	if released == nil {
		t.Fatal("the attempt reserved nothing")
	}
	late := []byte("a late PUT")
	e.s3.Put(e.store.Key(released.ObjectKey), late)
	if err := c.reconcileReleased(e.ctx); err != nil {
		t.Fatal(err)
	}
	obj := objectOf(e.objects(up.ID), released.Kind, released.Generation)
	if obj.State != models.UploadObjectWritten || obj.Size == nil || *obj.Size != int64(len(late)) {
		t.Fatalf("the late object's row is %s/%v, want written", obj.State, obj.Size)
	}
}

// With uploads off the coordinator claims nothing.
func TestRunOffClaimsNothing(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	e.cfg.Audience = config.UploadsAudienceOff
	parser := replying(bookReply(t, "<FictionBook/>", bookMeta(t, "Книга")))
	c := e.coordinator(parser)
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.upload(up.ID); got.Status != models.UploadProcessing || got.AttemptCount != 0 || len(parser.calls) != 0 {
		t.Fatalf("uploads off: record %s after %d attempts and %d parser calls", got.Status, got.AttemptCount,
			len(parser.calls))
	}
}

// With uploads on, Run claims and processes what is ready.
func TestRunProcessesReadyWork(t *testing.T) {
	e := newEnv(t)
	up := e.processing([]byte("original"))
	c := e.coordinator(replying(bookReply(t, "<FictionBook/>", bookMeta(t, "Книга"))))
	c.poll = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for e.upload(up.ID).Status != models.UploadDraft {
		if time.Now().After(deadline) {
			t.Fatalf("Run left the record %s", e.upload(up.ID).Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
