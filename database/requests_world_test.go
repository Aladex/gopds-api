package database

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/internal/authornorm"
	"gopds-api/internal/requestmatch"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// requestWorld is one database of its own at the current migration, with the
// helpers the request tests share.
type requestWorld struct {
	t   *testing.T
	ctx context.Context
	db  *pg.DB
}

func newRequestWorld(t *testing.T) *requestWorld {
	t.Helper()
	return &requestWorld{t: t, ctx: context.Background(), db: uploadsTestDB(t)}
}

var requestLogins atomic.Int64

func (w *requestWorld) user(prefix string) int64 {
	return seedUser(w.t, w.db, fmt.Sprintf("%s-%d", prefix, requestLogins.Add(1)))
}

func (w *requestWorld) moderator(prefix string) int64 {
	w.t.Helper()
	id := w.user(prefix)
	if _, err := w.db.Exec(`UPDATE auth_user SET is_moderator = true WHERE id = ?`, id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// newRequest is what the form would send, its keys computed as the route
// will compute them.
func newRequest(filer int64, title, author, lang string) NewRequest {
	key, ok := requestmatch.TitleKey(title)
	if !ok {
		key = ""
	}
	return NewRequest{
		FilerID: filer, Title: title, Author: author, Lang: lang,
		TitleKey: key, SearchText: authornorm.SearchKey(title + " " + author),
	}
}

func (w *requestWorld) file(filer int64, title, author, lang string) *models.Request {
	w.t.Helper()
	req, joined, err := CreateRequest(w.ctx, w.db, newRequest(filer, title, author, lang), 10)
	if err != nil {
		w.t.Fatalf("filing %q: %v", title, err)
	}
	if joined {
		w.t.Fatalf("filing %q joined request %d", title, req.ID)
	}
	return req
}

func (w *requestWorld) vote(req *models.Request, user int64) {
	w.t.Helper()
	if _, err := Vote(w.ctx, w.db, req.PublicID, user, "", ""); err != nil {
		w.t.Fatalf("voting: %v", err)
	}
}

func (w *requestWorld) reload(req *models.Request) *models.Request {
	w.t.Helper()
	got, err := GetRequestByPublicID(w.ctx, w.db, req.PublicID)
	if err != nil {
		w.t.Fatalf("reloading request %d: %v", req.ID, err)
	}
	return got
}

var requestBookIDs atomic.Int64

// book inserts a catalog book from a library archive and returns its id. A hidden book is a
// duplicate hidden from the catalog.
func (w *requestWorld) book(title string, registered time.Time, visible bool) int64 {
	w.t.Helper()
	id := 1_900_000_000 + requestBookIDs.Add(1)
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		VALUES (?, ?, ?, 'fb2', ?, '', 'ru', ?, '', true, ?)`,
		id, fmt.Sprintf("%d.fb2", id), "lib.zip", registered, title, !visible); err != nil {
		w.t.Fatalf("inserting a catalog book: %v", err)
	}
	return id
}

func (w *requestWorld) count(query string, params ...interface{}) int {
	w.t.Helper()
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), query, params...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (w *requestWorld) events(req *models.Request, action string) int {
	return w.count(`SELECT count(*) FROM book_request_event WHERE request_id = ? AND action = ?`, req.ID, action)
}

func (w *requestWorld) mails(req *models.Request, kind models.RequestMailKind) []int64 {
	w.t.Helper()
	var users []int64
	if _, err := w.db.Query(&users, `SELECT user_id FROM book_request_mail WHERE request_id = ? AND kind = ?
		ORDER BY user_id`, req.ID, kind); err != nil {
		w.t.Fatal(err)
	}
	return users
}

// proposal inserts a pending match as the matcher will.
func (w *requestWorld) proposal(req *models.Request, book int64) int64 {
	w.t.Helper()
	inserted, err := InsertMatchProposal(w.ctx, w.db, req.ID, book, models.VerdictName)
	if err != nil || !inserted {
		w.t.Fatalf("proposing book %d: inserted %v, %v", book, inserted, err)
	}
	var id int64
	if _, err := w.db.QueryOne(pg.Scan(&id), `SELECT id FROM book_request_match WHERE request_id = ? AND book_id = ?`,
		req.ID, book); err != nil {
		w.t.Fatal(err)
	}
	return id
}
