// Package uploadstore names and stores the objects of user uploads.
//
// Names come only from the constructors in this file, over an upload's
// public uuid, a generation from book_upload_generation_seq and a closed
// object kind: never from metadata, a file name or a parser's reply.
package uploadstore

import (
	"fmt"
	"strconv"

	"gopds-api/models"

	"github.com/google/uuid"
)

// Prefix is where upload objects live in the bucket by default, and the only
// prefix the uploads key may write (config uploads.storage.prefix).
const Prefix = models.UploadObjectPrefix

// ObjectName is an object's name below the uploads prefix:
// <uuid>/<generation>/<kind>. The ledger (book_upload_object.object_key)
// stores this name. A kind outside the closed set or a generation that did
// not come from the sequence is a programming error and panics.
func ObjectName(publicID uuid.UUID, generation int64, kind models.UploadObjectKind) string {
	if !kind.Valid() {
		panic(fmt.Sprintf("uploadstore: object kind %q is not one of the closed set", kind))
	}
	if generation <= 0 {
		panic(fmt.Sprintf("uploadstore: generation %d did not come from the sequence", generation))
	}
	return publicID.String() + "/" + strconv.FormatInt(generation, 10) + "/" + string(kind)
}

// ObjectKey is the object's full key in the bucket.
func ObjectKey(prefix string, publicID uuid.UUID, generation int64, kind models.UploadObjectKind) string {
	return prefix + ObjectName(publicID, generation, kind)
}

// ArchiveName is the catalog archive an approved upload is published as.
func ArchiveName(publicID uuid.UUID) string { return "upload-" + publicID.String() + ".zip" }

// ArchiveEntry is the one FB2 inside that archive.
func ArchiveEntry(publicID uuid.UUID) string { return publicID.String() + ".fb2" }
