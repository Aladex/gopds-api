//go:build linux

package uploadparser

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/go-pg/pg/v10"

	"gopds-api/database"
	"gopds-api/internal/scanfixture"
	"gopds-api/internal/uploadproto"
	"gopds-api/models"
)

func TestProcessFailureClassPersists(t *testing.T) {
	db := scanfixture.ScratchDB(t)
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = "" })
	h := opsRequest(uploadproto.KindFB2, opsLimits(t))
	h.Genres = nil
	reply := postOps(t, s, h, []byte(opsFB2("Title", "Safe text")))
	var x struct {
		Class string `json:"class"`
	}
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil {
		t.Fatal(err)
	}
	var userID int64
	if _, err := db.QueryOne(pg.Scan(&userID), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', 'genre-missing', '', '', 'genre-missing@example.test', false, now(), now(), true) RETURNING id`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	in := &database.NewUpload{
		UploaderID: userID, OriginalName: "genre.fb2", Kind: models.UploadKindFB2,
		Size: 1024, SHA256: make([]byte, 32), MD5: "0123456789abcdef0123456789abcdef",
	}
	quotas := database.Quotas{DailyPerUser: 20, OutstandingPerUser: 20,
		RetainedBytesPerUser: 1 << 30, GlobalStoredBytes: 50 << 30, GlobalOutstanding: 500}
	up, object, err := database.CreateUploadReceiving(ctx, db, in, quotas)
	if err != nil {
		t.Fatal(err)
	}
	if beginErr := database.BeginOriginalWrite(ctx, db, up.ID, object.ID); beginErr != nil {
		t.Fatal(beginErr)
	}
	if finishErr := database.FinishReceiving(ctx, db, up.ID, object.ID, in.SHA256, in.Size); finishErr != nil {
		t.Fatal(finishErr)
	}
	owner := database.NewLeaseOwner()
	claims, err := database.ClaimUploadWork(ctx, db, owner, models.UploadStageProcess,
		database.LeaseClaimOptions{Limit: 1, Lease: time.Minute, MaxAttempts: 3})
	if err != nil || len(claims) != 1 {
		t.Fatalf("claims = %+v, err = %v", claims, err)
	}
	hold := database.NewUploadHold(owner, claims[0])
	if err := database.CompleteProcessing(ctx, db, hold, &database.ProcessOutcome{
		Status: models.UploadFailed, ErrorClass: models.UploadErrorClass(x.Class),
	}); err != nil {
		t.Fatalf("persisting process failure: %v", err)
	}
	if x.Class != string(models.UploadErrorGenreMissing) {
		t.Fatalf("process class = %q, want genre_missing", x.Class)
	}
	stored := &models.Upload{}
	if err := db.ModelContext(ctx, stored).Where("id = ?", up.ID).Select(); err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.UploadFailed || stored.ErrorClass == nil || *stored.ErrorClass != string(models.UploadErrorGenreMissing) {
		t.Fatalf("stored outcome = status %q, class %v", stored.Status, stored.ErrorClass)
	}
}
