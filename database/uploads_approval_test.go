package database

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// approving brings a fresh record to approving.
func (w *uploadWorld) approving(uploader int64) *models.Upload {
	w.t.Helper()
	up := w.pending(uploader)
	if err := Decide(w.ctx, w.db, up.ID, w.user("mod-"+up.PublicID.String()[:8]), Verdict{Approve: true}); err != nil {
		w.t.Fatalf("approving: %v", err)
	}
	return w.get(up.ID)
}

// The archive is on the record, with its hash, and in the ledger as written
// by an admitted writer before any PUT; a resumed approval finds the same row,
// and other bytes are refused.
func TestRecordApprovalArchive(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("reader")
	up := w.approving(reader)
	zipSHA := sum("zip")
	id, err := RecordApprovalArchive(w.ctx, w.db, up.ID, zipSHA, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.get(up.ID); !bytes.Equal(got.ArchiveSHA256, zipSHA) || got.Status != models.UploadApproving {
		t.Fatalf("record after RecordApprovalArchive: %+v", got)
	}
	obj := &models.UploadObject{}
	if err = w.db.Model(obj).Where("id = ?", id).Select(); err != nil {
		t.Fatal(err)
	}
	if obj.Kind != models.UploadObjectArchive || obj.State != models.UploadObjectWriting || obj.WriteStartedAt == nil ||
		obj.ObjectKey != uploadstore.ArchiveName(up.PublicID) || obj.ReservedBytes != 4096 || obj.UploadID != up.ID {
		t.Fatalf("archive ledger row %+v", obj)
	}
	again, err := RecordApprovalArchive(w.ctx, w.db, up.ID, zipSHA, 4096)
	if err != nil || again != id {
		t.Fatalf("recording the same archive again = %d, %v; want %d", again, err, id)
	}
	// Other bytes of the same size while the first are still being written.
	if _, err = RecordApprovalArchive(w.ctx, w.db, up.ID, sum("other zip"), 4096); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("recording other bytes over a writing archive: %v", err)
	}
	if got := w.get(up.ID); !bytes.Equal(got.ArchiveSHA256, zipSHA) {
		t.Fatal("other bytes replaced the recorded archive hash while it was written")
	}
	if err = MarkObjectWritten(w.ctx, w.db, id, 4096, zipSHA); err != nil {
		t.Fatal(err)
	}
	if again, err = RecordApprovalArchive(w.ctx, w.db, up.ID, zipSHA, 4096); err != nil || again != id {
		t.Fatalf("recording a written archive again = %d, %v", again, err)
	}
	if _, err := RecordApprovalArchive(w.ctx, w.db, up.ID, sum("other zip"), 4096); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("recording other bytes: %v", err)
	}
	if got := w.get(up.ID); !bytes.Equal(got.ArchiveSHA256, zipSHA) {
		t.Fatal("other bytes replaced the recorded archive hash")
	}
	pending := w.pending(reader)
	if _, err := RecordApprovalArchive(w.ctx, w.db, pending.ID, zipSHA, 4096); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("recording an archive for a record not approving: %v", err)
	}
	var rows int
	if _, err := w.db.QueryOne(pg.Scan(&rows), `SELECT count(*) FROM book_upload_object WHERE kind = 'archive'`); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("%d archive rows, want 1", rows)
	}
}

// The archive lives under the library's prefix, not the uploads one:
// reconciliation through the uploads store would find nothing there and
// release a row whose object exists, so it neither lists nor reconciles it.
func TestArchiveRowsStayOutOfUploadsReconciliation(t *testing.T) {
	w := newUploadWorld(t)
	up := w.approving(w.user("reader"))
	id, err := RecordApprovalArchive(w.ctx, w.db, up.ID, sum("zip"), 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.db.Exec(`UPDATE book_upload_object SET created_at = now() - interval '2 hours',
		write_started_at = now() - interval '2 hours' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	stale, err := StaleReservations(w.ctx, w.db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, obj := range stale {
		if obj.ID == id {
			t.Fatal("an archive row was listed for uploads reconciliation")
		}
	}
	server := s3test.New(t)
	store := uploadstore.New(server.WriterClient(time.Second, uploadstore.Prefix), uploadstore.Prefix)
	if got, err := ReconcileObject(w.ctx, w.db, store, id, time.Minute); err == nil {
		t.Fatalf("an archive row was reconciled through the uploads store: %s", got)
	}
	obj := &models.UploadObject{}
	if err := w.db.Model(obj).Where("id = ?", id).Select(); err != nil {
		t.Fatal(err)
	}
	if obj.State != models.UploadObjectWriting {
		t.Fatalf("archive row is %s, want writing", obj.State)
	}
}

func insertCatalogBook(t *testing.T, conn pg.DBI, path, filename, md5 string, approved, hidden bool) int64 {
	t.Helper()
	var id int64
	if _, err := conn.QueryOne(pg.Scan(&id), `INSERT INTO opds_catalog_book (filename, path, format, registerdate,
		docdate, lang, title, annotation, cover, approved, md5, duplicate_hidden)
		VALUES (?, ?, 'fb2', now(), '', 'ru', 'Книга', '', false, ?, ?, ?) RETURNING id`,
		filename, path, approved, md5, hidden); err != nil {
		t.Fatalf("inserting a catalog book: %v", err)
	}
	return id
}

// An entry is the archive, the file and the bytes together; a visible book is
// approved and not hidden as a duplicate.
func TestFindCatalogEntryAndVisibleBook(t *testing.T) {
	w := newUploadWorld(t)
	ctx := context.Background()
	entry := insertCatalogBook(t, w.db, "upload-a.zip", "a.fb2", "m1", true, false)
	insertCatalogBook(t, w.db, "upload-a.zip", "a.fb2", "m2", false, false)
	for _, c := range []struct {
		archive, file, md5 string
		want               int64
	}{
		{"upload-a.zip", "a.fb2", "m1", entry},
		{"upload-a.zip", "a.fb2", "m3", 0},
		{"upload-b.zip", "a.fb2", "m1", 0},
		{"upload-a.zip", "b.fb2", "m1", 0},
	} {
		got, ok, err := FindCatalogEntry(ctx, w.db, c.archive, c.file, c.md5)
		if err != nil || ok != (c.want != 0) || got != c.want {
			t.Errorf("FindCatalogEntry(%s, %s, %s) = %d, %v, %v; want %d", c.archive, c.file, c.md5, got, ok, err, c.want)
		}
	}
	insertCatalogBook(t, w.db, "lib.zip", "1.fb2", "hidden", true, true)
	insertCatalogBook(t, w.db, "lib.zip", "2.fb2", "unapproved", false, false)
	visible := insertCatalogBook(t, w.db, "lib.zip", "3.fb2", "visible", true, false)
	for md5, want := range map[string]int64{"hidden": 0, "unapproved": 0, "visible": visible, "none": 0} {
		got, ok, err := FindVisibleBookByMD5(ctx, w.db, md5)
		if err != nil || ok != (want != 0) || got != want {
			t.Errorf("FindVisibleBookByMD5(%s) = %d, %v, %v; want %d", md5, got, ok, err, want)
		}
	}
}

// A retried approval scans its archive again: the mark goes, nothing else.
func TestResetArchiveScanned(t *testing.T) {
	w := newUploadWorld(t)
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_catalog (cat_name, is_scanned, scanned_at, books_count, errors_count)
		VALUES ('upload-a.zip', true, now(), 0, 1), ('other.zip', true, now(), 5, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := ResetArchiveScanned(w.ctx, w.db, "upload-a.zip"); err != nil {
		t.Fatal(err)
	}
	if err := ResetArchiveScanned(w.ctx, w.db, "absent.zip"); err != nil {
		t.Fatalf("resetting an archive never scanned: %v", err)
	}
	var scanned []string
	if _, err := w.db.Query(&scanned, `SELECT cat_name FROM opds_catalog_catalog WHERE is_scanned ORDER BY cat_name`); err != nil {
		t.Fatal(err)
	}
	if len(scanned) != 1 || scanned[0] != "other.zip" {
		t.Fatalf("scanned archives %v, want only other.zip", scanned)
	}
}

// Every genre of the final metadata must already exist: an approval never
// adds one to the catalog.
func TestMissingUploadGenres(t *testing.T) {
	w := newUploadWorld(t)
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_genre (genre, title) VALUES ('prose_classic', 'Классика')`); err != nil {
		t.Fatal(err)
	}
	missing, err := MissingGenres(w.ctx, w.db, []string{"prose_classic", "made_up", "prose_classic", "also_made_up",
		"made_up"})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 2 || missing[0] != "also_made_up" || missing[1] != "made_up" {
		t.Fatalf("missing genres %v", missing)
	}
	if missing, err := MissingGenres(w.ctx, w.db, nil); err != nil || len(missing) != 0 {
		t.Fatalf("no genres: %v, %v", missing, err)
	}
}

// The quotas count what is under the uploads prefix. A published archive is
// in the library: it counts toward neither the uploader's retained bytes nor
// the global store, before or after the approval.
func TestArchiveRowsCountTowardNoQuota(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("reader")
	up := w.approving(reader)
	userBefore, err := UserBytesRetained(w.ctx, w.db, reader)
	if err != nil {
		t.Fatal(err)
	}
	globalBefore, err := GlobalBytesStored(w.ctx, w.db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := RecordApprovalArchive(w.ctx, w.db, up.ID, sum("zip"), 5*mib)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"writing", "written"} {
		if step == "written" {
			if err := MarkObjectWritten(w.ctx, w.db, id, 5*mib, sum("zip")); err != nil {
				t.Fatal(err)
			}
		}
		user, err := UserBytesRetained(w.ctx, w.db, reader)
		if err != nil {
			t.Fatal(err)
		}
		global, err := GlobalBytesStored(w.ctx, w.db)
		if err != nil {
			t.Fatal(err)
		}
		if user != userBefore || global != globalBefore {
			t.Fatalf("archive %s: user bytes %d → %d, global %d → %d", step, userBefore, user, globalBefore, global)
		}
	}
}
