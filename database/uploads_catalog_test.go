package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// catalogBook inserts a book with its authors, approved and visible unless
// told otherwise.
type catalogBook struct {
	title    string
	authors  []string
	lang     string
	approved bool
	hidden   bool
	md5      string
}

func insertSimilarCandidate(t *testing.T, conn pg.DBI, b *catalogBook) int64 {
	t.Helper()
	if b.lang == "" {
		b.lang = "ru"
	}
	if b.md5 == "" {
		b.md5 = strings.Repeat("0", 32)
	}
	var id int64
	if _, err := conn.QueryOne(pg.Scan(&id), `INSERT INTO opds_catalog_book (filename, path, format, registerdate,
		docdate, lang, title, annotation, cover, approved, md5, duplicate_hidden)
		VALUES ('b.fb2', 'a.zip', 'fb2', now(), '', ?, ?, '', false, ?, ?, ?) RETURNING id`,
		b.lang, b.title, b.approved, b.md5, b.hidden); err != nil {
		t.Fatalf("inserting a catalog book: %v", err)
	}
	for _, name := range b.authors {
		var author int64
		if _, err := conn.QueryOne(pg.Scan(&author), `INSERT INTO opds_catalog_author (full_name) VALUES (?) RETURNING id`,
			name); err != nil {
			t.Fatalf("inserting an author: %v", err)
		}
		if _, err := conn.Exec(`INSERT INTO opds_catalog_bauthor (author_id, book_id) VALUES (?, ?)`, author, id); err != nil {
			t.Fatalf("linking an author: %v", err)
		}
	}
	return id
}

// similarIDs is what SimilarBooks finds for «Мастер и Маргарита» by authors.
func similarIDs(t *testing.T, conn pg.DBI, authors []string) []int64 {
	t.Helper()
	books, err := SimilarBooks(context.Background(), conn, "Мастер и Маргарита", authors, 10)
	if err != nil {
		t.Fatalf("SimilarBooks: %v", err)
	}
	ids := make([]int64, 0, len(books))
	for _, b := range books {
		ids = append(ids, b.BookID)
	}
	return ids
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// An upload titled with a trailing source tag matches the catalog book
// without it, by the same author written in another order; newer books come
// first, and the result carries the book's title, authors and language.
func TestSimilarBooksMatchesTagsAndOrder(t *testing.T) {
	w := newUploadWorld(t)
	older := insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита",
		authors: []string{"Булгаков Михаил"}, approved: true})
	newer := insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита [ЛитРес]",
		authors: []string{"Булгаков Михаил"}, approved: true})
	// Prefix candidates whose title key differs: round brackets are text.
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита (сборник)",
		authors: []string{"Булгаков Михаил"}, approved: true})
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита. Белая гвардия",
		authors: []string{"Булгаков Михаил"}, approved: true})
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Собачье сердце",
		authors: []string{"Булгаков Михаил"}, approved: true})

	books, err := SimilarBooks(context.Background(), w.db, "Мастер и Маргарита [СИ]", []string{"Михаил Булгаков"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, b := range books {
		ids = append(ids, b.BookID)
	}
	if !sameIDs(ids, []int64{newer, older}) {
		t.Fatalf("similar books %v, want %v (newest first)", ids, []int64{newer, older})
	}
	want := models.SimilarBook{BookID: older, Title: "Мастер и Маргарита", Authors: "Булгаков Михаил", Lang: "ru"}
	if books[1] != want {
		t.Fatalf("similar book %+v, want %+v", books[1], want)
	}
	if got := similarIDs(t, w.db, []string{"Михаил Булгаков"}); len(got) != 2 {
		t.Fatalf("the bare title found %v", got)
	}
}

// A title alone is not enough: some author must be shared.
func TestSimilarBooksNeedsSharedAuthor(t *testing.T) {
	w := newUploadWorld(t)
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита", authors: []string{"Булгаков Михаил"}, approved: true})
	if got := similarIDs(t, w.db, []string{"Иванов Иван"}); len(got) != 0 {
		t.Fatalf("a book of another author was similar: %v", got)
	}
	if got := similarIDs(t, w.db, nil); len(got) != 0 {
		t.Fatalf("an upload without authors had similar books: %v", got)
	}
	shared := insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита",
		authors: []string{"Иванов Иван", "Петров Пётр"}, approved: true})
	if got := similarIDs(t, w.db, []string{"Петров Пётр"}); !sameIDs(got, []int64{shared}) {
		t.Fatalf("one shared author of two: %v, want %v", got, []int64{shared})
	}
}

// Only books readers see: a hidden duplicate and an unapproved book are not
// similar.
func TestSimilarBooksVisibleOnly(t *testing.T) {
	w := newUploadWorld(t)
	visible := insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита", authors: []string{"Булгаков Михаил"},
		approved: true})
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита", authors: []string{"Булгаков Михаил"},
		approved: true, hidden: true})
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита", authors: []string{"Булгаков Михаил"}})
	if got := similarIDs(t, w.db, []string{"Булгаков Михаил"}); !sameIDs(got, []int64{visible}) {
		t.Fatalf("similar books %v, want only the visible %d", got, visible)
	}

	ctx := context.Background()
	for _, md5 := range []string{"hidden", "unapproved", "visible"} {
		insertSimilarCandidate(t, w.db, &catalogBook{title: md5, approved: md5 != "unapproved", hidden: md5 == "hidden", md5: md5})
	}
	for md5, want := range map[string]bool{"hidden": false, "unapproved": false, "visible": true} {
		if _, ok, err := VisibleBookByMD5(ctx, w.db, md5); err != nil || ok != want {
			t.Fatalf("VisibleBookByMD5(%s) = %v, %v; want %v", md5, ok, err, want)
		}
	}
}

// The candidate query is a prefix lookup on the normalized title index.
func TestSimilarBooksUsesIndex(t *testing.T) {
	w := newUploadWorld(t)
	insertSimilarCandidate(t, w.db, &catalogBook{title: "Мастер и Маргарита", authors: []string{"Булгаков Михаил"}, approved: true})
	err := w.db.RunInTransaction(context.Background(), func(tx *pg.Tx) error {
		if _, err := tx.Exec(`SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		var plan []string
		if _, err := tx.Query(&plan, `EXPLAIN `+similarCandidatesQuery, similarCandidateParams("Мастер и Маргарита [СИ]")...); err != nil {
			return err
		}
		if !strings.Contains(strings.Join(plan, "\n"), "idx_book_title_search_norm_pattern") {
			t.Errorf("the candidate query does not use the title pattern index:\n%s", strings.Join(plan, "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Intake that never stored its original fails as intake_lost: only from
// receiving, once.
func TestFailLostReceivingIsGuarded(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("lost")
	draft := w.draft(reader)
	lost, _, err := CreateUploadReceiving(w.ctx, w.db, newUpload(reader, mib), pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	processing := w.receive(reader)
	if err := FailLostReceiving(w.ctx, w.db, processing.ID); !errors.Is(err, ErrUploadConflict) ||
		w.status(processing.ID) != models.UploadProcessing {
		t.Fatalf("a processing record was failed as lost intake: %v", err)
	}
	if err := FailLostReceiving(w.ctx, w.db, lost.ID); err != nil {
		t.Fatal(err)
	}
	got := w.get(lost.ID)
	if got.Status != models.UploadFailed || got.ErrorClass == nil || *got.ErrorClass != string(models.UploadErrorIntakeLost) ||
		got.FinishedAt == nil {
		t.Fatalf("a lost intake is %s/%v", got.Status, got.ErrorClass)
	}
	if err := FailLostReceiving(w.ctx, w.db, lost.ID); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("failing it again: %v", err)
	}
	if err := FailLostReceiving(w.ctx, w.db, draft.ID); !errors.Is(err, ErrUploadConflict) || w.status(draft.ID) != models.UploadDraft {
		t.Fatalf("a draft was failed as lost intake: %v, %s", err, w.status(draft.ID))
	}
}

// Released ledger rows are found by their object names; others are not.
func TestReleasedObjectsByKey(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("ledger")
	released := w.receive(reader)
	kept := w.receive(reader)
	var releasedObj, keptObj models.UploadObject
	if err := w.db.Model(&releasedObj).Where("upload_id = ?", released.ID).Select(); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Model(&keptObj).Where("upload_id = ?", kept.ID).Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE book_upload_object SET state = 'released' WHERE id = ?`, releasedObj.ID); err != nil {
		t.Fatal(err)
	}
	ids, err := ReleasedObjectsByKey(w.ctx, w.db, []string{releasedObj.ObjectKey, keptObj.ObjectKey, "not/a/key"})
	if err != nil || !sameIDs(ids, []int64{releasedObj.ID}) {
		t.Fatalf("released rows %v, %v; want %d", ids, err, releasedObj.ID)
	}
	if ids, err := ReleasedObjectsByKey(w.ctx, w.db, nil); err != nil || len(ids) != 0 {
		t.Fatalf("no keys: %v, %v", ids, err)
	}
}

// The pre-check answers what an upload of size would meet, without creating
// anything: intake runs it before reading a body.
func TestCheckUploadAdmission(t *testing.T) {
	w := newUploadWorld(t)
	u := w.user("precheck")
	q := pinnedQuotas
	if err := CheckUploadAdmission(w.ctx, w.db, u, q, mib); err != nil {
		t.Fatalf("an empty account: %v", err)
	}
	q.RetainedBytesPerUser = mib - 1
	if err := CheckUploadAdmission(w.ctx, w.db, u, q, mib); !errors.Is(err, ErrQuotaBytes) {
		t.Fatalf("bytes over the account: %v", err)
	}
	q = pinnedQuotas
	q.GlobalStoredBytes = mib - 1
	if err := CheckUploadAdmission(w.ctx, w.db, u, q, mib); !errors.Is(err, ErrIntakeClosed) {
		t.Fatalf("bytes over the store: %v", err)
	}
	for range 2 {
		w.insertUploadAt(u, models.UploadDraft, time.Hour)
	}
	q = pinnedQuotas
	q.OutstandingPerUser = 2
	if err := CheckUploadAdmission(w.ctx, w.db, u, q, mib); !errors.Is(err, ErrQuotaOutstanding) {
		t.Fatalf("outstanding: %v", err)
	}
	q = pinnedQuotas
	q.DailyPerUser = 2
	if err := CheckUploadAdmission(w.ctx, w.db, u, q, mib); !errors.Is(err, ErrQuotaDaily) {
		t.Fatalf("daily: %v", err)
	}
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM book_upload WHERE uploader_id = ?`, u); err != nil || n != 2 {
		t.Fatalf("the pre-check created records: %d, %v", n, err)
	}
	if err := CheckUploadAdmission(w.ctx, w.db, u, Quotas{}, mib); !errors.Is(err, ErrInvalidUpload) {
		t.Fatalf("no quotas: %v", err)
	}
}
