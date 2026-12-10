package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/authornorm"
	"gopds-api/internal/requestmatch"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// A plain reader gets 404 on every moderation route, whatever the audience.
func TestModerationNeedsRole(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	plain, mod := w.plain("role-plain"), w.moderator("role-mod")
	id := w.file(plain, "Заявка для ролей", "", nil)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/moderation/requests"}, {http.MethodGet, modPath(id)},
		{http.MethodPost, modPath(id) + "/action"},
	} {
		if code, raw := w.call(plain, c.method, c.path, map[string]any{"action": "claim"}); code != http.StatusNotFound {
			t.Errorf("%s %s for a plain reader: %d %s, want 404", c.method, c.path, code, raw)
		}
	}
	if got := w.request(id); got.Status != models.RequestWaiting {
		t.Errorf("a plain reader changed the request: %s", got.Status)
	}
	out := w.want(http.StatusOK, mod, http.MethodGet, "/api/moderation/requests?state=open", nil)
	counts := out["counts"].(map[string]any)
	if counts["open"] != float64(1) || counts["closed"] != float64(0) || counts["queue"] != float64(0) {
		t.Errorf("counts %v", counts)
	}
	items := out["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["filer"].(map[string]any)["username"] != plain.login {
		t.Errorf("the moderator's list: %v", items)
	}
}

// The token still says moderator; the database no longer does. The action
// is refused and nothing changes.
func TestActionRechecksRole(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	plain, mod := w.plain("recheck-plain"), w.moderator("recheck-mod")
	id := w.file(plain, "Заявка для перепроверки", "", nil)
	if _, err := w.db.Exec(`UPDATE auth_user SET is_moderator = false WHERE id = ?`, mod.id); err != nil {
		t.Fatal(err)
	}
	if code, raw := w.call(mod, http.MethodPost, modPath(id)+"/action", map[string]any{"action": "claim"}); code != http.StatusNotFound {
		t.Errorf("a revoked moderator's claim: %d %s, want 404", code, raw)
	}
	if got := w.request(id); got.Status != models.RequestWaiting || got.ClaimedBy != nil {
		t.Errorf("the request changed: %s, claimed by %v", got.Status, got.ClaimedBy)
	}
}

// «Купили» when the catalog seems to hold the book: 409 with the book, then
// bought only when the moderator insists.
func TestBoughtLooksPresent(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	plain, mod := w.plain("bought-plain"), w.moderator("bought-mod")
	id := w.file(plain, "Град обреченный", "", nil)
	book := w.book("Град обреченный")
	w.want(http.StatusOK, mod, http.MethodPost, modPath(id)+"/action", map[string]any{"action": "claim"})

	out := w.want(http.StatusConflict, mod, http.MethodPost, modPath(id)+"/action", map[string]any{"action": "bought"})
	hits, _ := out["catalog"].([]any)
	if out["error"] != "looks_present" || len(hits) != 1 || hits[0].(map[string]any)["book_id"] != float64(book) {
		t.Fatalf("bought with the book in the catalog: %v", out)
	}
	if got := w.request(id); got.Status != models.RequestClaimed {
		t.Fatalf("after the refused bought: %s", got.Status)
	}
	out = w.want(http.StatusOK, mod, http.MethodPost, modPath(id)+"/action",
		map[string]any{"action": "bought", "force": true})
	if out["status"] != "bought" {
		t.Errorf("forced bought: %v", out)
	}
}

// statusFixture is a request brought to one status through the real
// transitions, with a proposal made while it was open and an open request
// to merge into.
type statusFixture struct {
	id, target uuid.UUID
	match      int64
}

func (w *requestsWorld) dbFile(filer int64, title string) *models.Request {
	w.t.Helper()
	key, ok := requestmatch.TitleKey(title)
	if !ok {
		key = ""
	}
	req, joined, err := database.CreateRequest(w.ctx, w.db, database.NewRequest{FilerID: filer, Title: title,
		Lang: "ru", TitleKey: key, SearchText: authornorm.SearchKey(title)}, 1_000_000)
	if err != nil || joined {
		w.t.Fatalf("filing %q: joined %v, %v", title, joined, err)
	}
	return req
}

var fixtureNo int

func (w *requestsWorld) inStatus(status models.RequestStatus, filer, mod int64) statusFixture {
	w.t.Helper()
	fixtureNo++
	req := w.dbFile(filer, fmt.Sprintf("Матричная заявка %d %s", fixtureNo, status))
	target := w.dbFile(filer, fmt.Sprintf("Цель слияния %d", fixtureNo))
	proposed := w.book(fmt.Sprintf("Zyx proposal %d", fixtureNo))
	if _, err := database.InsertMatchProposal(w.ctx, w.db, req.ID, proposed, models.VerdictEntity); err != nil {
		w.t.Fatal(err)
	}
	var match int64
	if _, err := w.db.QueryOne(pg.Scan(&match), `SELECT id FROM book_request_match WHERE request_id = ?`, req.ID); err != nil {
		w.t.Fatal(err)
	}
	var err error
	switch status {
	case models.RequestWaiting:
	case models.RequestClaimed:
		err = database.Claim(w.ctx, w.db, req.PublicID, mod)
	case models.RequestBought:
		if err = database.Claim(w.ctx, w.db, req.PublicID, mod); err == nil {
			_, err = database.MarkBought(w.ctx, w.db, req.PublicID, mod, true, nil)
		}
	case models.RequestAppeared:
		err = database.LinkBook(w.ctx, w.db, req.PublicID, mod, w.book(fmt.Sprintf("Zyx linked %d", fixtureNo)),
			models.SourceCatalog)
	case models.RequestNotPossible:
		err = database.NotPossible(w.ctx, w.db, req.PublicID, mod, models.ReasonNoEbook, "")
	case models.RequestRemoved:
		err = database.Remove(w.ctx, w.db, req.PublicID, mod, models.ReasonNotABook, "")
	case models.RequestMerged:
		other := w.dbFile(filer, fmt.Sprintf("Поглотившая заявка %d", fixtureNo))
		err = database.Merge(w.ctx, w.db, req.PublicID, mod, other.PublicID)
	case models.RequestAbandoned:
		err = database.Unvote(w.ctx, w.db, req.PublicID, filer)
	}
	if err != nil {
		w.t.Fatalf("bringing a request to %s: %v", status, err)
	}
	if got := w.request(req.PublicID); got.Status != status {
		w.t.Fatalf("the fixture is %s, want %s", got.Status, status)
	}
	return statusFixture{id: req.PublicID, target: target.PublicID, match: match}
}

// Each action from each status: success exactly where Task 2.2's
// transitions allow it, 409 everywhere else.
func TestActionMatrix(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	filer, mod := w.plain("matrix-filer"), w.moderator("matrix-mod")
	open := []models.RequestStatus{models.RequestWaiting, models.RequestClaimed, models.RequestBought}
	allows := map[string][]models.RequestStatus{
		"claim":              {models.RequestWaiting},
		"release":            {models.RequestClaimed},
		"bought":             {models.RequestClaimed},
		"link":               open,
		"confirm_match":      open,
		"reject_match":       open,
		"not_possible":       open,
		"remove":             open,
		"merge":              open,
		"dismiss_complaints": models.RequestStatuses(),
	}
	actions := []string{"claim", "release", "bought", "link", "confirm_match", "reject_match", "not_possible",
		"remove", "merge", "dismiss_complaints"}
	for _, status := range models.RequestStatuses() {
		for _, action := range actions {
			f := w.inStatus(status, filer.id, mod.id)
			body := map[string]any{"action": action}
			switch action {
			case "bought":
				body["force"] = true
			case "link":
				body["book_id"], body["source"] = w.book(fmt.Sprintf("Zyx link target %d", fixtureNo)), "catalog"
			case "confirm_match", "reject_match":
				body["match_id"] = f.match
			case "not_possible":
				body["class"] = "no_ebook"
			case "remove":
				body["class"] = "not_a_book"
			case "merge":
				body["into"] = f.target.String()
			}
			code, raw := w.call(mod, http.MethodPost, modPath(f.id)+"/action", body)
			want := http.StatusConflict
			if slices.Contains(allows[action], status) {
				want = http.StatusOK
			}
			if code != want {
				t.Errorf("%s from %s: %d %s, want %d", action, status, code, raw, want)
			}
			if want == http.StatusConflict && !strings.Contains(string(raw), `"conflict"`) {
				t.Errorf("%s from %s: %s, want the conflict code", action, status, raw)
			}
		}
	}
}

// The reason class other needs words; whitespace is not words.
func TestOtherNeedsText(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	plain, mod := w.plain("other-plain"), w.moderator("other-mod")
	for _, action := range []string{"not_possible", "remove"} {
		id := w.file(plain, "Заявка без причины "+action, "", nil)
		for _, text := range []string{"", "   \n\u200b "} {
			out := w.want(http.StatusUnprocessableEntity, mod, http.MethodPost, modPath(id)+"/action",
				map[string]any{"action": action, "class": "other", "text": text})
			if out["error"] != "text_required" {
				t.Errorf("%s with other and %q: %v", action, text, out)
			}
		}
		if got := w.request(id); got.Status != models.RequestWaiting {
			t.Fatalf("%s without a text closed the request: %s", action, got.Status)
		}
		out := w.want(http.StatusOK, mod, http.MethodPost, modPath(id)+"/action",
			map[string]any{"action": action, "class": "other", "text": "Своя причина"})
		if out["reason_text"] != "Своя причина" || out["reason_class"] != "other" {
			t.Errorf("%s with a text: %v", action, out)
		}
	}
}

// A moderator sees who wants the book and what they wrote.
func TestModerationViewHasVotes(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	filer, voter, mod := w.plain("view-filer"), w.plain("view-voter"), w.moderator("view-mod")
	id := w.file(filer, "Заявка с голосами", "Автор Заявки",
		map[string]any{"link": "https://shop.example/a", "comment": "комментарий подавшего"})
	w.want(http.StatusOK, voter, http.MethodPost, reqPath(id, "/vote"),
		map[string]any{"link": "https://shop.example/b", "comment": "комментарий голосующего"})
	w.want(http.StatusOK, voter, http.MethodPost, reqPath(id, "/complaint"), map[string]any{"note": "жалоба"})

	out := w.want(http.StatusOK, mod, http.MethodGet, modPath(id), nil)
	votes := out["votes"].([]any)
	if len(votes) != 2 {
		t.Fatalf("votes %v", votes)
	}
	want := map[string][2]string{filer.login: {"https://shop.example/a", "комментарий подавшего"},
		voter.login: {"https://shop.example/b", "комментарий голосующего"}}
	for _, v := range votes {
		m := v.(map[string]any)
		exp, ok := want[fmt.Sprint(m["username"])]
		if !ok || m["link"] != exp[0] || m["comment"] != exp[1] {
			t.Errorf("vote %v", m)
		}
	}
	if f := out["filer"].(map[string]any); f["username"] != filer.login || f["id"] != float64(filer.id) {
		t.Errorf("filer %v", f)
	}
	complaints := out["complaints"].([]any)
	if len(complaints) != 1 || complaints[0].(map[string]any)["username"] != voter.login ||
		complaints[0].(map[string]any)["note"] != "жалоба" {
		t.Errorf("complaints %v", complaints)
	}
	if out["lang"] != "ru" || out["open_complaints"] != float64(1) {
		t.Errorf("lang %v, open complaints %v", out["lang"], out["open_complaints"])
	}
	events := out["events"].([]any)
	if len(events) == 0 || events[0].(map[string]any)["action"] != "created" ||
		events[0].(map[string]any)["actor"] != filer.login {
		t.Errorf("events %v", events)
	}
}

// A proposal is decided through its own request's route only: another
// request's proposal through it is unknown, and nothing changes.
func TestActionMatchBelongsToTheRequest(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	filer, mod := w.plain("own-match-filer"), w.moderator("own-match-mod")
	mine := w.inStatus(models.RequestWaiting, filer.id, mod.id)
	other := w.inStatus(models.RequestWaiting, filer.id, mod.id)
	for _, action := range []string{"confirm_match", "reject_match"} {
		code, raw := w.call(mod, http.MethodPost, modPath(mine.id)+"/action",
			map[string]any{"action": action, "match_id": other.match})
		if code != http.StatusNotFound {
			t.Errorf("%s of another request's proposal: %d %s, want 404", action, code, raw)
		}
	}
	if got := w.request(other.id); got.Status != models.RequestWaiting {
		t.Errorf("the other request: %s", got.Status)
	}
	if n := w.count(`SELECT count(*) FROM book_request_match WHERE id = ? AND state = 'pending'`, other.match); n != 1 {
		t.Errorf("the other request's proposal is no longer pending")
	}
}
