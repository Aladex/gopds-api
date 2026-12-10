package api

import (
	"fmt"
	"net/http"
	"testing"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/services/requestmatcher"

	"github.com/go-pg/pg/v10"
)

// bookIn inserts a visible catalog book of the given language with its
// author line, as the scan does: the book and its mark in one transaction,
// so a matcher pass sees it.
func (w *requestsWorld) bookIn(title, author, lang string) int64 {
	w.t.Helper()
	id := 1_800_000_000 + requestBookIDs.Add(1)
	if err := w.db.RunInTransaction(w.ctx, func(tx *pg.Tx) error {
		if _, err := tx.Exec(`INSERT INTO opds_catalog_book
			(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
			VALUES (?, ?, 'lib.zip', 'fb2', now(), '', ?, ?, '', true, false)`,
			id, fmt.Sprintf("%d.fb2", id), lang, title); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO book_author_display
			(book_id, position, display, sort_key, search_key, source, credit_id)
			VALUES (?, 0, ?, ?, public.search_normalize(?), 'layer', ?)`, id, author, author, author, id*10); err != nil {
			return err
		}
		return database.MarkBookVariantsDirty(w.ctx, tx, id)
	}); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// catalogIDs is the book ids a check answer offers.
func catalogIDs(out map[string]any) []int64 {
	hits, _ := out["catalog"].([]any)
	ids := make([]int64, 0, len(hits))
	for _, hit := range hits {
		if id, ok := hit.(map[string]any)["book_id"].(float64); ok {
			ids = append(ids, int64(id))
		}
	}
	return ids
}

// The request's language is the form's (dogfood 10.12): a Russian reader
// asking for an English book says so, and the check, the filing and the
// matcher all work in that language. Without one the reader's books
// language stands, as before; a code that is no language is refused.
func TestRequestLanguageComesFromTheForm(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r := w.plain("lang-reader")
	flatland := w.bookIn("Flatland", "Edwin A. Abbott", "en")

	t.Run("the check looks in the form's language", func(t *testing.T) {
		out := w.want(http.StatusOK, r, http.MethodPost, "/api/requests/check",
			map[string]any{"title": "Flatland", "lang": "en"})
		if ids := catalogIDs(out); len(ids) != 1 || ids[0] != flatland {
			t.Errorf("an English check offered %v, want the English book %d", ids, flatland)
		}
		out = w.want(http.StatusOK, r, http.MethodPost, "/api/requests/check", map[string]any{"title": "Flatland"})
		if ids := catalogIDs(out); len(ids) != 0 {
			t.Errorf("a check without a language looked beyond the reader's ru: %v", ids)
		}
	})

	t.Run("a filing without a language keeps the reader's", func(t *testing.T) {
		id := w.file(r, "Пикник на обочине", "", nil)
		if got := w.request(id).Lang; got != "ru" {
			t.Errorf("lang = %q, want the reader's ru", got)
		}
	})

	// Review 10.12: «Показать на всех языках» stores the catalog filter
	// "all" as the books language, which is no language to buy a book in.
	t.Run("a reader of all languages files in a concrete one", func(t *testing.T) {
		for _, c := range []struct{ books, iface, want string }{
			{"all", "en", "en"},
			{"all", "", "ru"},
			{"", "en", "en"},
			// A concrete books language still comes first.
			{"uk", "en", "uk"},
		} {
			all := w.account("lang-all", false, c.books)
			if _, err := w.db.Exec(`UPDATE auth_user SET interface_lang = ? WHERE id = ?`, c.iface, all.id); err != nil {
				t.Fatal(err)
			}
			w.want(http.StatusOK, all, http.MethodPost, "/api/requests/check",
				map[string]any{"title": "Пикник на обочине"})
			id := w.file(all, fmt.Sprintf("Улитка на склоне %s-%s", c.books, c.iface), "", nil)
			if got := w.request(id).Lang; got != c.want {
				t.Errorf("books %q, interface %q: lang = %q, want %q", c.books, c.iface, got, c.want)
			}
		}
	})

	t.Run("a code that is no language is refused", func(t *testing.T) {
		for _, code := range []string{"xx", "english", "e", "all"} {
			for _, path := range []string{"/api/requests/check", "/api/requests"} {
				out := w.want(http.StatusUnprocessableEntity, r, http.MethodPost, path,
					map[string]any{"title": "Flatland", "lang": code})
				fields, _ := out["fields"].(map[string]any)
				if fields["lang"] == nil {
					t.Errorf("%s with lang %q: %v, want a lang field error", path, code, out)
				}
			}
		}
	})

	t.Run("an English filing is matched by a pass", func(t *testing.T) {
		id := w.file(r, "Flatland", "", map[string]any{"lang": "en"})
		req := w.request(id)
		res, err := requestmatcher.New(w.db, &w.cfg).RunOnce(w.ctx)
		if err != nil || res.Held {
			t.Fatalf("pass: %+v, %v", res, err)
		}
		// Before the language check: the match is what the reader needs.
		if n := w.count(`SELECT count(*) FROM book_request_match WHERE request_id = ? AND book_id = ?`,
			req.ID, flatland); n != 1 {
			t.Errorf("matches of the English request with the English book: %d, want 1", n)
		}
		if req.Lang != "en" {
			t.Errorf("lang = %q, want en", req.Lang)
		}
	})
}
