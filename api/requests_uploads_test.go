package api

import (
	"net/http"
	"testing"

	"gopds-api/config"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// upload inserts an upload of the reader's in the given status and returns
// its public id. A status from pending on carries a sent generation, as the
// schema asks.
func (w *requestsWorld) upload(r *reader, status string) uuid.UUID {
	w.t.Helper()
	var id uuid.UUID
	if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO book_upload
		(uploader_id, status, original_name, kind, original_size, original_sha256, original_md5, sent_gen)
		VALUES (?0, ?1, 'book.fb2', 'fb2', 1, sha256(gen_random_uuid()::text::bytea), 'md5',
			CASE WHEN ?1 = 'pending' THEN 1 END)
		RETURNING public_id`, r.id, status); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// «У меня есть файл»: a reader links their own draft to an open request;
// another reader's upload is not found, a sent one is frozen, a second link
// of the same upload conflicts, and the route needs the CSRF pair.
func TestLinkUploadRoute(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	filer, uploader, stranger := w.plain("link-filer"), w.plain("link-uploader"), w.plain("link-stranger")
	id := w.file(filer, "Заявка с файлом", "", nil)
	draft := w.upload(uploader, "draft")
	path := reqPath(id, "/uploads")

	if code, raw := w.send(uploader, http.MethodPost, path, map[string]any{"upload_id": draft}, false); code != http.StatusForbidden {
		t.Errorf("without the CSRF pair: %d %s, want 403", code, raw)
	}
	out := w.want(http.StatusNotFound, stranger, http.MethodPost, path, map[string]any{"upload_id": draft})
	if out[jsonKeyError] != codeNotFound {
		t.Errorf("another reader's upload: %v", out)
	}
	w.want(http.StatusNotFound, uploader, http.MethodPost, path, map[string]any{"upload_id": "not-a-uuid"})
	w.want(http.StatusNotFound, uploader, http.MethodPost, reqPath(uuid.New(), "/uploads"),
		map[string]any{"upload_id": draft})

	out = w.want(http.StatusCreated, uploader, http.MethodPost, path, map[string]any{"upload_id": draft})
	if out[jsonKeyResult] != resultLinked {
		t.Errorf("the link: %v", out)
	}
	if n := w.count(`SELECT count(*) FROM book_request_upload l JOIN book_upload u ON u.id = l.upload_id
		WHERE u.public_id = ?`, draft); n != 1 {
		t.Errorf("%d link rows, want 1", n)
	}
	out = w.want(http.StatusConflict, uploader, http.MethodPost, path, map[string]any{"upload_id": draft})
	if out[jsonKeyError] != codeConflict {
		t.Errorf("the same upload again: %v", out)
	}
	out = w.want(http.StatusConflict, uploader, http.MethodPost, path,
		map[string]any{"upload_id": w.upload(uploader, "pending")})
	if out[jsonKeyError] != codeUploadSent {
		t.Errorf("a sent upload: %v", out)
	}
}
