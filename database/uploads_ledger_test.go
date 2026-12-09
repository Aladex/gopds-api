package database

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"
)

func TestCreateReservesTheOriginal(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("intake")
	in := newUpload(reader, 3*mib)
	other := w.receive(w.user("first-uploader"))
	in.SameFileUploadID = &other.ID
	up, obj, err := CreateUploadReceiving(w.ctx, w.db, in, pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	if up.Status != models.UploadReceiving || up.UploaderID == nil || *up.UploaderID != reader || !bytes.Equal(up.OriginalSHA256, in.SHA256) ||
		up.OriginalMD5 != in.MD5 || up.OriginalSize != in.Size || *up.SameFileUploadID != other.ID {
		t.Fatalf("created %+v", up)
	}
	if obj.UploadID != up.ID || obj.Kind != models.UploadObjectOriginal || obj.State != models.UploadObjectReserved ||
		obj.ReservedBytes != in.Size || obj.ObjectKey != uploadstore.ObjectName(up.PublicID, obj.Generation, models.UploadObjectOriginal) {
		t.Fatalf("reserved %+v", obj)
	}
	if retained, err := UserBytesRetained(w.ctx, w.db, reader); err != nil || retained != 3*mib {
		t.Fatalf("a reservation does not count: %d, %v", retained, err)
	}

	for _, bad := range []NewUpload{
		{UploaderID: reader, OriginalName: "x", Kind: "pdf", Size: 1, SHA256: sum("a"), MD5: "m"},
		{UploaderID: reader, OriginalName: "x", Kind: models.UploadKindFB2, Size: 0, SHA256: sum("a"), MD5: "m"},
		{UploaderID: reader, OriginalName: "x", Kind: models.UploadKindFB2, Size: 1, SHA256: []byte{1}, MD5: "m"},
		{UploaderID: reader, OriginalName: strings.Repeat("я", 200), Kind: models.UploadKindFB2, Size: 1, SHA256: sum("a"), MD5: "m"},
	} {
		if _, _, err := CreateUploadReceiving(w.ctx, w.db, &bad, pinnedQuotas); !errors.Is(err, ErrInvalidUpload) {
			t.Errorf("created %+v: %v", bad, err)
		}
	}
}

func TestFinishReceivingIsGuarded(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("receiver")
	in := newUpload(reader, mib)
	up, obj, err := CreateUploadReceiving(w.ctx, w.db, in, pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	second, secondObj, err := CreateUploadReceiving(w.ctx, w.db, newUpload(reader, mib), pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	if err := FinishReceiving(w.ctx, w.db, up.ID, secondObj.ID, in.SHA256, in.Size); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("finishing with another upload's object: %v", err)
	}
	if w.objectState(secondObj.ID) != models.UploadObjectReserved || w.status(second.ID) != models.UploadReceiving {
		t.Fatal("a refused finish changed something")
	}
	if err := FinishReceiving(w.ctx, w.db, up.ID, obj.ID, in.SHA256, in.Size); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("finishing an original no writer was admitted for: %v", err)
	}
	if err := BeginOriginalWrite(w.ctx, w.db, up.ID, obj.ID); err != nil {
		t.Fatal(err)
	}
	if err := BeginOriginalWrite(w.ctx, w.db, up.ID, obj.ID); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("a second writer admitted for the original: %v", err)
	}
	if err := BeginOriginalWrite(w.ctx, w.db, second.ID, obj.ID); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("another upload admitted to write this original: %v", err)
	}
	if err := FinishReceiving(w.ctx, w.db, up.ID, obj.ID, sum("other bytes"), in.Size); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("finishing with bytes that are not the received ones: %v", err)
	}
	if err := FinishReceiving(w.ctx, w.db, up.ID, obj.ID, in.SHA256, in.Size); err != nil {
		t.Fatal(err)
	}
	if err := FinishReceiving(w.ctx, w.db, up.ID, obj.ID, in.SHA256, in.Size); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("a second finish: %v", err)
	}
	if got := w.get(up.ID); got.Status != models.UploadProcessing || got.AttemptCount != 0 {
		t.Fatalf("received upload: %+v", got)
	}
	if w.objectState(obj.ID) != models.UploadObjectCommitted {
		t.Fatal("the original was not committed")
	}
}

func TestReserveObjectRespectsTheGlobalThreshold(t *testing.T) {
	w := newUploadWorld(t)
	up := w.receive(w.user("filling"))
	hold := w.claimOne(models.UploadStageProcess, up.ID)
	stored, err := GlobalBytesStored(w.ctx, w.db)
	if err != nil {
		t.Fatal(err)
	}
	q := pinnedQuotas
	q.GlobalStoredBytes = stored + 10
	if _, err := ReserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedFB2, 10, q); err != nil {
		t.Fatalf("a reservation up to the threshold: %v", err)
	}
	if _, err := ReserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedEPUB, 1, q); !errors.Is(err, ErrIntakeClosed) {
		t.Fatalf("a reservation past the threshold: %v", err)
	}
	if _, err := ReserveObject(w.ctx, w.db, hold, "../escape", 1, pinnedQuotas); !errors.Is(err, ErrInvalidUpload) {
		t.Fatalf("an unknown object kind: %v", err)
	}
}

// Derived artifacts count toward the uploader's retained bytes, so reserving
// them is held to that limit as intake is. (From the phase 3 review, S1.)
func TestDerivedReservationRespectsTheUploaderBudget(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("derived-budget")
	q := pinnedQuotas
	q.RetainedBytesPerUser = 10
	in := newUpload(reader, 5)
	up, obj, err := CreateUploadReceiving(w.ctx, w.db, in, q)
	if err != nil {
		t.Fatal(err)
	}
	if err = BeginOriginalWrite(w.ctx, w.db, up.ID, obj.ID); err != nil {
		t.Fatal(err)
	}
	if err = FinishReceiving(w.ctx, w.db, up.ID, obj.ID, in.SHA256, in.Size); err != nil {
		t.Fatal(err)
	}
	hold := w.claimOne(models.UploadStageProcess, up.ID)
	if _, err = ReserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedFB2, 20, q); !errors.Is(err, ErrQuotaBytes) {
		total, _ := UserBytesRetained(w.ctx, w.db, reader)
		t.Fatalf("a derived reservation past the uploader's budget: %v; retained %d of %d", err, total, q.RetainedBytesPerUser)
	}
	if _, err = ReserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedFB2, 5, q); err != nil {
		t.Fatalf("a derived reservation up to the uploader's budget: %v", err)
	}
	if total, err := UserBytesRetained(w.ctx, w.db, reader); err != nil || total != 10 {
		t.Fatalf("retained %d, %v; want exactly the budget", total, err)
	}
}

// writeWindow is the reconciler's write window in these tests.
const writeWindow = time.Hour

// age moves a ledger row's write back past the write window and ends its
// upload's lease, as the reconciler would find a writer that died.
func (w *uploadWorld) age(objectID, uploadID int64) {
	w.t.Helper()
	if _, err := w.db.Exec(`UPDATE book_upload_object
		SET write_started_at = write_started_at - interval '2 hours', created_at = created_at - interval '2 hours'
		WHERE id = ?`, objectID); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE book_upload SET lease_expires_at = now() - interval '1 second'
		WHERE id = ? AND lease_expires_at IS NOT NULL`, uploadID); err != nil {
		w.t.Fatal(err)
	}
}

func (w *uploadWorld) stored() int64 {
	w.t.Helper()
	n, err := GlobalBytesStored(w.ctx, w.db)
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

func newUploadStore(t *testing.T) (*uploadstore.Store, *s3test.Server) {
	t.Helper()
	server := s3test.New(t)
	return uploadstore.New(server.WriterClient(2*time.Second, uploadstore.Prefix), uploadstore.Prefix), server
}

// A reservation is released only when no PUT can still land: a reserved one
// once its writer can no longer be admitted, a writing one only after its
// writer is gone and its write window has passed. (Phase 3 review, B2.)
func TestReleaseWaitsForEveryPossibleWriter(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("release-rules")
	w.receive(reader)
	t0 := w.serverInstant()
	owner := NewLeaseOwner()
	claims, err := claimUploadWork(w.ctx, w.db, owner, models.UploadStageProcess, testLease, &t0)
	if err != nil || len(claims) != 1 {
		t.Fatalf("claim %v: %v", claims, err)
	}
	hold := NewUploadHold(owner, claims[0])
	unwritten, err := reserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedFB2, 7, pinnedQuotas, &t0)
	if err != nil {
		t.Fatal(err)
	}
	writing, err := reserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedEPUB, 11, pinnedQuotas, &t0)
	if err != nil {
		t.Fatal(err)
	}
	if err = beginObjectWrite(w.ctx, w.db, hold, writing.ID, &t0); err != nil {
		t.Fatal(err)
	}

	// While the attempt holds its lease, neither can go: its writer is alive.
	for _, id := range []int64{unwritten.ID, writing.ID} {
		if err = releaseObject(w.ctx, w.db, id, writeWindow, &t0); !errors.Is(err, ErrWriteMayLand) {
			t.Fatalf("released object %d under a live attempt: %v", id, err)
		}
	}
	// The lease has run out: the never-admitted reservation goes, and its
	// writer can no longer be admitted; the writing one stays inside its
	// window.
	expired := t0.Add(2 * time.Minute)
	if err = releaseObject(w.ctx, w.db, unwritten.ID, writeWindow, &expired); err != nil {
		t.Fatalf("releasing a reservation no writer was admitted for: %v", err)
	}
	if err = beginObjectWrite(w.ctx, w.db, hold, unwritten.ID, &t0); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("a writer admitted for a released reservation: %v", err)
	}
	if err = releaseObject(w.ctx, w.db, writing.ID, writeWindow, &expired); !errors.Is(err, ErrWriteMayLand) {
		t.Fatalf("released a write inside its window: %v", err)
	}
	if got := w.objectState(writing.ID); got != models.UploadObjectWriting {
		t.Fatalf("the writing object is %s", got)
	}
	afterWindow := t0.Add(writeWindow + time.Second)
	if err = releaseObject(w.ctx, w.db, writing.ID, writeWindow, &afterWindow); err != nil {
		t.Fatalf("releasing a write past its window with its writer gone: %v", err)
	}
	if err = releaseObject(w.ctx, w.db, writing.ID, writeWindow, &afterWindow); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("releasing twice: %v", err)
	}
	if err = ReleaseObject(w.ctx, w.db, writing.ID, 0); !errors.Is(err, ErrInvalidUpload) {
		t.Fatalf("no write window: %v", err)
	}
	// The original is admitted while its record receives and stays charged
	// until the record has left receiving.
	in := newUpload(reader, 3)
	rec, original, err := CreateUploadReceiving(w.ctx, w.db, in, pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReleaseObject(w.ctx, w.db, original.ID, writeWindow); !errors.Is(err, ErrWriteMayLand) {
		t.Fatalf("released the original of a record still receiving: %v", err)
	}
	if _, err := w.db.Exec(`UPDATE book_upload SET status = 'failed', error_class = 'intake_lost', finished_at = now()
		WHERE id = ?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseObject(w.ctx, w.db, original.ID, writeWindow); err != nil {
		t.Fatalf("releasing the original of a record that left receiving: %v", err)
	}
	if err := BeginOriginalWrite(w.ctx, w.db, rec.ID, original.ID); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("a writer admitted for a released original: %v", err)
	}
}

// A delayed PUT against a reconciler, through the real ledger and the signed
// S3 test endpoint: in every order, bytes in the store end up charged once.
// (Ported from the phase 3 review, B2.)
func TestReleasedReservationStillCountsALatePut(t *testing.T) {
	ctx := context.Background()
	body := "late bytes that must remain charged"
	size := int64(len(body))

	// reserved, admitted and reconciled at will.
	setup := func(t *testing.T) (*uploadWorld, *uploadstore.Store, *s3test.Server, *models.UploadObject, UploadHold, string) {
		w := newUploadWorld(t)
		up := w.receive(w.user("late-put"))
		hold := w.claimOne(models.UploadStageProcess, up.ID)
		obj, err := ReserveObject(w.ctx, w.db, hold, models.UploadObjectConvertedFB2, size, pinnedQuotas)
		if err != nil {
			t.Fatal(err)
		}
		store, server := newUploadStore(t)
		key := store.Key(obj.ObjectKey)
		return w, store, server, obj, hold, key
	}
	admit := func(w *uploadWorld, hold UploadHold, id int64) uploadstore.Admit {
		return func(ctx context.Context) error { return BeginObjectWrite(ctx, w.db, hold, id) }
	}
	reconcile := func(t *testing.T, w *uploadWorld, store *uploadstore.Store, id int64, want ObjectReconciliation) {
		t.Helper()
		got, err := ReconcileObject(ctx, w.db, store, id, writeWindow)
		if err != nil || got != want {
			t.Fatalf("reconciliation %q, %v; want %q", got, err, want)
		}
	}

	t.Run("stored before the database heard of it", func(t *testing.T) {
		w, store, _, obj, hold, key := setup(t)
		if err := store.Write(ctx, key, admit(w, hold, obj.ID), strings.NewReader(body), size, sum(body), "application/xml"); err != nil {
			t.Fatal(err)
		}
		// The writer stalls before MarkObjectWritten; its lease runs out.
		w.age(obj.ID, hold.ID)
		before := w.stored()
		reconcile(t, w, store, obj.ID, ObjectFoundWritten)
		if err := MarkObjectWritten(ctx, w.db, obj.ID, size, sum(body)); err != nil {
			t.Fatalf("the writer's late acknowledgement of the same bytes: %v", err)
		}
		if err := MarkObjectWritten(ctx, w.db, obj.ID, size, sum("other")); !errors.Is(err, ErrUploadConflict) {
			t.Fatalf("acknowledging other bytes: %v", err)
		}
		if after := w.stored(); after != before || w.objectState(obj.ID) != models.UploadObjectWritten {
			t.Fatalf("stored %d → %d bytes, state %s; want one charge, written", before, after, w.objectState(obj.ID))
		}
	})
	t.Run("in flight while the reconciler looks", func(t *testing.T) {
		w, store, server, obj, hold, key := setup(t)
		if err := BeginObjectWrite(ctx, w.db, hold, obj.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := w.db.Exec(`UPDATE book_upload SET lease_expires_at = now() - interval '1 second' WHERE id = ?`, hold.ID); err != nil {
			t.Fatal(err)
		}
		before := w.stored()
		reconcile(t, w, store, obj.ID, ObjectKept)
		if after := w.stored(); after != before {
			t.Fatalf("a write that may land stopped counting: %d → %d", before, after)
		}
		server.Put(key, []byte(body)) // the PUT lands now
		reconcile(t, w, store, obj.ID, ObjectFoundWritten)
		if after := w.stored(); after != before {
			t.Fatalf("the landed write is charged %d → %d", before, after)
		}
	})
	t.Run("lands after the release", func(t *testing.T) {
		w, store, server, obj, hold, key := setup(t)
		if err := BeginObjectWrite(ctx, w.db, hold, obj.ID); err != nil {
			t.Fatal(err)
		}
		w.age(obj.ID, hold.ID)
		before := w.stored()
		reconcile(t, w, store, obj.ID, ObjectReleased)
		if released := w.stored(); released != before-size {
			t.Fatalf("a released reservation still counts: %d → %d", before, released)
		}
		reconcile(t, w, store, obj.ID, ObjectAbsent)
		server.Put(key, []byte(body)) // the delayed PUT lands after all
		if err := MarkObjectWritten(ctx, w.db, obj.ID, size, sum(body)); err != nil {
			t.Fatalf("the late writer's acknowledgement: %v", err)
		}
		if after := w.stored(); after != before || w.objectState(obj.ID) != models.UploadObjectWritten {
			t.Fatalf("stored %d after the late PUT, want %d charged again; state %s", after, before, w.objectState(obj.ID))
		}
	})
	t.Run("lands after the release, writer silent", func(t *testing.T) {
		w, store, server, obj, hold, key := setup(t)
		if err := BeginObjectWrite(ctx, w.db, hold, obj.ID); err != nil {
			t.Fatal(err)
		}
		w.age(obj.ID, hold.ID)
		before := w.stored()
		reconcile(t, w, store, obj.ID, ObjectReleased)
		server.Put(key, []byte(body))
		reconcile(t, w, store, obj.ID, ObjectFoundWritten)
		if after := w.stored(); after != before {
			t.Fatalf("an object found under a released row is not charged again: %d, want %d", after, before)
		}
	})
	t.Run("a reservation no writer was admitted for", func(t *testing.T) {
		w, store, server, obj, hold, key := setup(t)
		w.age(obj.ID, hold.ID)
		reconcile(t, w, store, obj.ID, ObjectReleased)
		// Released before any admission, so no PUT may follow.
		err := store.Write(ctx, key, admit(w, hold, obj.ID), strings.NewReader(body), size, sum(body), "application/xml")
		if !errors.Is(err, uploadstore.ErrNotAdmitted) || server.Requests() != 1 {
			t.Fatalf("a write after the release: %v, %d requests (want only the reconciler's HEAD and none more)",
				err, server.Requests())
		}
	})
}

// One writer per key: B2 does not document a create-only PUT, so the ledger
// admits one writer per object and refuses every other before any request,
// one after the other or at once. (Ported from the phase 3 review, B3.)
func TestTypedObjectCannotBeOverwritten(t *testing.T) {
	ctx := context.Background()
	first, second := "reviewed content", "different bytes"
	t.Run("one after the other", func(t *testing.T) {
		w := newUploadWorld(t)
		up := w.receive(w.user("overwrite-seq"))
		hold := w.claimOne(models.UploadStageProcess, up.ID)
		obj, err := ReserveObject(ctx, w.db, hold, models.UploadObjectConvertedFB2, 16, pinnedQuotas)
		if err != nil {
			t.Fatal(err)
		}
		store, server := newUploadStore(t)
		key := store.Key(obj.ObjectKey)
		admit := func(ctx context.Context) error { return BeginObjectWrite(ctx, w.db, hold, obj.ID) }
		if err = store.Write(ctx, key, admit, strings.NewReader(first), int64(len(first)), sum(first), "application/xml"); err != nil {
			t.Fatal(err)
		}
		writes := len(server.Writes())
		err = store.Write(ctx, key, admit, strings.NewReader(second), int64(len(second)), sum(second), "application/xml")
		if !errors.Is(err, uploadstore.ErrNotAdmitted) {
			t.Fatalf("a second write of the key: %v", err)
		}
		if stored, _, _ := server.Object(key); string(stored) != first || len(server.Writes()) != writes {
			t.Fatalf("the key holds %q after %d writes", stored, len(server.Writes()))
		}
	})
	t.Run("at once", func(t *testing.T) {
		w := newUploadWorld(t)
		up := w.receive(w.user("overwrite-race"))
		hold := w.claimOne(models.UploadStageProcess, up.ID)
		obj, err := ReserveObject(ctx, w.db, hold, models.UploadObjectConvertedFB2, 16, pinnedQuotas)
		if err != nil {
			t.Fatal(err)
		}
		store, server := newUploadStore(t)
		key := store.Key(obj.ObjectKey)
		admit := func(ctx context.Context) error { return BeginObjectWrite(ctx, w.db, hold, obj.ID) }
		start := make(chan struct{})
		results := make(map[string]error)
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, body := range []string{first, second} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := store.Write(ctx, key, admit, strings.NewReader(body), int64(len(body)), sum(body), "application/xml")
				mu.Lock()
				results[body] = err
				mu.Unlock()
			}()
		}
		close(start)
		wg.Wait()
		var winner string
		for body, err := range results {
			switch {
			case err == nil && winner == "":
				winner = body
			case err == nil:
				t.Fatalf("both writers wrote: %v", results)
			case !errors.Is(err, uploadstore.ErrNotAdmitted):
				t.Fatalf("writer of %q: %v", body, err)
			}
		}
		if stored, _, _ := server.Object(key); winner == "" || string(stored) != winner || len(server.Writes()) != 1 {
			t.Fatalf("winner %q, the key holds %q after %d writes", winner, stored, len(server.Writes()))
		}
	})
}

// Reconciliation of stale rows: reserved and writing rows past their age are
// listed; one the store has becomes written and counts for good, one it does
// not have is released once no writer can land it any more.
func TestStaleReservationsResolve(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("reconciled")
	absentUp, absent, err := CreateUploadReceiving(w.ctx, w.db, newUpload(reader, 5*mib), pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	presentUp, present, err := CreateUploadReceiving(w.ctx, w.db, newUpload(reader, 7*mib), pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	if err = BeginOriginalWrite(w.ctx, w.db, presentUp.ID, present.ID); err != nil {
		t.Fatal(err)
	}
	if fresh, freshErr := StaleReservations(w.ctx, w.db, time.Hour); freshErr != nil || len(fresh) != 0 {
		t.Fatalf("fresh reservations reported stale: %+v, %v", fresh, freshErr)
	}
	if _, err = w.db.Exec(`UPDATE book_upload_object SET created_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	stale, err := StaleReservations(w.ctx, w.db, time.Hour)
	if err != nil || len(stale) != 2 {
		t.Fatalf("StaleReservations = %+v, %v; want the reserved and the writing one", stale, err)
	}
	if receiving, recvErr := StaleReceiving(w.ctx, w.db, time.Hour); recvErr != nil || len(receiving) != 0 {
		t.Fatalf("records created now reported stale: %d, %v", len(receiving), recvErr)
	}

	// The absent one's intake died: its record leaves receiving first.
	if _, err = w.db.Exec(`UPDATE book_upload SET status = 'failed', error_class = 'intake_lost', finished_at = now()
		WHERE id = ?`, absentUp.ID); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseObject(w.ctx, w.db, absent.ID, writeWindow); err != nil {
		t.Fatal(err)
	}
	if err := ResolveObjectWritten(w.ctx, w.db, present.ID, 7*mib, sum("found")); err != nil {
		t.Fatal(err)
	}
	if retained, err := UserBytesRetained(w.ctx, w.db, reader); err != nil || retained != 7*mib {
		t.Fatalf("retained %d, %v; want the written 7 MiB only", retained, err)
	}
	if err := ReleaseObject(w.ctx, w.db, present.ID, writeWindow); !errors.Is(err, ErrUploadConflict) {
		t.Fatalf("released a written object: %v", err)
	}
	if stale, err := StaleReservations(w.ctx, w.db, time.Hour); err != nil || len(stale) != 0 {
		t.Fatalf("resolved reservations still stale: %+v, %v", stale, err)
	}
}

func TestStaleReceivingListsOldIntake(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("slow-intake")
	old, _, err := CreateUploadReceiving(w.ctx, w.db, newUpload(reader, mib), pinnedQuotas)
	if err != nil {
		t.Fatal(err)
	}
	w.receive(reader)
	if _, err = w.db.Exec(`UPDATE book_upload SET created_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	stale, err := StaleReceiving(w.ctx, w.db, time.Hour)
	if err != nil || len(stale) != 1 || stale[0].ID != old.ID {
		t.Fatalf("StaleReceiving = %d rows, %v; want the one still receiving", len(stale), err)
	}
}
