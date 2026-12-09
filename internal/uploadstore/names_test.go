package uploadstore

import (
	"regexp"
	"strings"
	"testing"

	"gopds-api/models"

	"github.com/google/uuid"
)

// Every name is built from an upload's uuid, a generation and a closed kind:
// there is no parameter through which metadata, a file name or anything the
// parser said could reach a key.
func TestObjectKeyShape(t *testing.T) {
	id := uuid.New()
	shape := regexp.MustCompile(`^uploads/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/[0-9]+/[a-z_0-9]+$`)
	for _, kind := range models.UploadObjectKinds() {
		key := ObjectKey(Prefix, id, 42, kind)
		if !shape.MatchString(key) {
			t.Errorf("%s: key %q has the wrong shape", kind, key)
		}
		if want := "uploads/" + id.String() + "/42/" + string(kind); key != want {
			t.Errorf("key %q, want %q", key, want)
		}
		if ObjectName(id, 42, kind) != strings.TrimPrefix(key, Prefix) {
			t.Errorf("%s: the ledger name is not the key below the prefix", kind)
		}
	}
	if a, b := ObjectName(id, 1, models.UploadObjectOriginal), ObjectName(id, 2, models.UploadObjectOriginal); a == b {
		t.Error("two generations share a name")
	}
	for _, bad := range []models.UploadObjectKind{"", "../original", "original/../../x", "Original"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("kind %q built a name", bad)
				}
			}()
			ObjectName(id, 1, bad)
		}()
	}
	for _, gen := range []int64{0, -1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("generation %d built a name", gen)
				}
			}()
			ObjectName(id, gen, models.UploadObjectOriginal)
		}()
	}
	if got := ArchiveName(id); got != "upload-"+id.String()+".zip" {
		t.Errorf("ArchiveName = %q", got)
	}
	if got := ArchiveEntry(id); got != id.String()+".fb2" {
		t.Errorf("ArchiveEntry = %q", got)
	}
}
