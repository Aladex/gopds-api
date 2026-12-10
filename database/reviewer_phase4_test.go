package database

import (
	"context"
	"strings"
	"testing"

	"gopds-api/models"
)

func TestReviewerArchiveKindCannotHideUploadsBytes(t *testing.T) {
	w := newUploadWorld(t)
	reader := w.user("reviewer-archive-kind")
	up := w.receive(reader)
	hold := w.claimOne(models.UploadStageProcess, up.ID)
	store, server := newUploadStore(t)
	before := w.stored()
	q := pinnedQuotas
	q.RetainedBytesPerUser = before + 6
	for range 2 {
		obj, err := ReserveObject(w.ctx, w.db, hold, models.UploadObjectArchive, 6, q)
		if err != nil {
			return
		}
		admit := func(ctx context.Context) error { return BeginObjectWrite(ctx, w.db, hold, obj.ID) }
		if err := store.Write(w.ctx, store.Key(obj.ObjectKey), admit, strings.NewReader("hidden"), 6, sum("hidden"),
			"application/zip"); err != nil {
			t.Fatal(err)
		}
		if err := MarkObjectWritten(w.ctx, w.db, obj.ID, 6, sum("hidden")); err != nil {
			t.Fatal(err)
		}
	}
	after := w.stored()
	retained, err := UserBytesRetained(w.ctx, w.db, reader)
	if err != nil {
		t.Fatal(err)
	}
	if after != before+12 || retained != before+12 {
		t.Fatalf("archive kind hid uploads bytes: PUTs=%d ledger before=%d global after=%d retained=%d user limit=%d",
			len(server.Writes()), before, after, retained, q.RetainedBytesPerUser)
	}
}
