package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gopds-api/config"
	"gopds-api/models"

	"github.com/google/uuid"
)

// publicKeys are every JSON key a public request response may carry
// (Global Constraints, «Who sees what»).
var publicKeys = []string{
	// envelopes
	"items", "counts", "waiting", "buying", "appeared", "catalog", "request", "open_own", "open_limit", "changed",
	"can_upload",
	// PublicRequestView
	"id", "title", "author", "voters", "status", "you_wait", "merged_into", "book_id", "source", "closed_at",
	"voters_at_close",
	// CatalogHitView
	"authors", "lang", "added",
}

// requestJSONKeys collects every object key in a JSON document, at any depth.
func requestJSONKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	var keys []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, inner := range x {
				keys = append(keys, k)
				walk(inner)
			}
		case []any:
			for _, inner := range x {
				walk(inner)
			}
		}
	}
	walk(doc)
	return keys
}

// Review Focus 3: nothing of who filed or voted, no link, comment or
// complaint leaks through any public endpoint, the merged-into target, the
// «Появились» tab and the form's check included.
func TestPublicViewsAreAllowlisted(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	w.cfg.NewPerDay = 10
	filer, voter, other, caller := w.plain("allow-filer"), w.plain("allow-voter"), w.plain("allow-other"),
		w.plain("allow-caller")
	mod := w.moderator("allow-mod")
	secrets := []string{filer.login, voter.login, other.login, mod.login,
		"https://shop.example/filer-link", "комментарий подавшего", "https://shop.example/voter-link",
		"комментарий голосующего", "заметка жалобщика", "причина снятия"}

	merged := w.file(filer, "Белая гвардия", "Михаил Булгаков",
		map[string]any{"link": "https://shop.example/filer-link", "comment": "комментарий подавшего"})
	w.want(http.StatusOK, voter, http.MethodPost, reqPath(merged, "/vote"),
		map[string]any{"link": "https://shop.example/voter-link", "comment": "комментарий голосующего"})
	w.want(http.StatusOK, voter, http.MethodPost, reqPath(merged, "/complaint"), map[string]any{"note": "заметка жалобщика"})
	target := w.file(other, "Гвардия белая", "", nil)
	w.want(http.StatusOK, mod, http.MethodPost, modPath(merged)+"/action",
		map[string]any{"action": "merge", "into": target.String()})

	book := w.book("Мастер и Маргарита")
	appeared := w.file(filer, "Мастер и Маргарита", "", map[string]any{"comment": "комментарий подавшего"})
	w.want(http.StatusOK, mod, http.MethodPost, modPath(appeared)+"/action",
		map[string]any{"action": "link", "book_id": book, "source": "catalog"})
	waiting := w.file(filer, "Собачье сердце", "", map[string]any{"link": "https://shop.example/filer-link"})
	// A linked upload stays the uploader's and the moderators' business.
	linkedUpload := w.upload(voter, "draft")
	w.want(http.StatusCreated, voter, http.MethodPost, reqPath(waiting, "/uploads"),
		map[string]any{"upload_id": linkedUpload})
	secrets = append(secrets, linkedUpload.String())
	buying := w.file(filer, "Роковые яйца", "", map[string]any{"comment": "комментарий подавшего"})
	w.want(http.StatusOK, mod, http.MethodPost, modPath(buying)+"/action", map[string]any{"action": "claim"})
	removed := w.file(filer, "Записки юного врача", "", nil)
	w.want(http.StatusOK, voter, http.MethodPost, reqPath(removed, "/vote"), nil)
	w.want(http.StatusOK, mod, http.MethodPost, modPath(removed)+"/action",
		map[string]any{"action": "remove", "class": "other", "text": "причина снятия"})

	type call struct{ method, path string }
	calls := []call{
		{http.MethodGet, "/api/requests?tab=waiting"}, {http.MethodGet, "/api/requests?tab=buying"},
		{http.MethodGet, "/api/requests?tab=appeared"}, {http.MethodGet, "/api/requests/summary"},
		{http.MethodGet, reqPath(merged, "")}, {http.MethodGet, reqPath(appeared, "")},
		{http.MethodGet, reqPath(target, "")}, {http.MethodGet, reqPath(waiting, "")},
		{http.MethodGet, reqPath(buying, "")},
		{http.MethodGet, "/api/requests/lookup?q=" + "белая"}, {http.MethodGet, "/api/requests/lookup?q=" + "собачье"},
		{http.MethodPost, "/api/requests/check"},
	}
	checks := []map[string]any{{"title": "Собачье сердце"}, {"title": "Мастер и Маргарита"},
		{"title": "Гвардия белая"}}
	seen := map[string]bool{}
	inspect := func(label string, raw []byte) {
		t.Helper()
		for _, k := range requestJSONKeys(t, raw) {
			seen[k] = true
			if !slices.Contains(publicKeys, k) {
				t.Errorf("%s: key %q is not public: %s", label, k, raw)
			}
		}
		for _, s := range secrets {
			if strings.Contains(string(raw), s) {
				t.Errorf("%s: the response carries %q: %s", label, s, raw)
			}
		}
	}
	for _, c := range calls {
		if c.method == http.MethodPost {
			for _, body := range checks {
				code, raw := w.call(caller, c.method, c.path, body)
				if code != http.StatusOK {
					t.Fatalf("check %v: %d %s", body, code, raw)
				}
				inspect(fmt.Sprintf("check %v", body), raw)
			}
			continue
		}
		code, raw := w.call(caller, c.method, c.path, nil)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, raw)
		}
		inspect(c.path, raw)
	}
	// The removed request is its voter's; even to them the public view says
	// nothing of why.
	code, raw := w.call(voter, http.MethodGet, reqPath(removed, ""), nil)
	if code != http.StatusOK {
		t.Fatalf("the voter's removed request: %d %s", code, raw)
	}
	inspect("removed, as its voter", raw)
	if code, _ := w.call(caller, http.MethodGet, reqPath(removed, ""), nil); code != http.StatusNotFound {
		t.Errorf("a removed request to a stranger: %d, want 404", code)
	}
	// The test reached what it guards: a merge target, an appeared book, the
	// check's catalog and its offered request.
	for _, k := range []string{"merged_into", "book_id", "source", "closed_at", "voters_at_close", "catalog",
		"authors", "added", "can_upload"} {
		if !seen[k] {
			t.Errorf("no response carried %q: the test does not reach it", k)
		}
	}
}

// Off: every route answers 404 to anyone, a moderator included, the
// moderation routes too. The routes are read from the router, so a route
// added later is covered without editing this list.
func TestRequestsAudienceOff(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceOff)
	mod := w.moderator("off-mod")
	routes := w.router.Routes()
	if len(routes) != 15 {
		t.Fatalf("%d request routes registered, want 15: %v", len(routes), routes)
	}
	id := uuid.New().String()
	for _, r := range routes {
		p := strings.ReplaceAll(r.Path, ":id", id)
		code, raw := w.call(mod, r.Method, p, map[string]any{"title": "Что-нибудь", "action": "claim"})
		if code != http.StatusNotFound || !strings.Contains(string(raw), "not_found") {
			t.Errorf("%s %s while off: %d %s, want 404 not_found", r.Method, r.Path, code, raw)
		}
	}
}

// Moderators only: a plain reader gets 404 on every route, a moderator gets
// the section.
func TestRequestsAudienceModerators(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceModerators)
	plain, mod := w.plain("aud-plain"), w.moderator("aud-mod")
	id := uuid.New().String()
	for _, r := range w.router.Routes() {
		p := strings.ReplaceAll(r.Path, ":id", id)
		if code, raw := w.call(plain, r.Method, p, map[string]any{"title": "Что-нибудь"}); code != http.StatusNotFound {
			t.Errorf("%s %s for a plain reader: %d %s, want 404", r.Method, r.Path, code, raw)
		}
	}
	out := w.want(http.StatusOK, mod, http.MethodGet, "/api/requests/summary", nil)
	if out["open_limit"] != float64(10) || out["can_upload"] != true {
		t.Errorf("a moderator's summary: %v", out)
	}
	w.want(http.StatusOK, mod, http.MethodGet, "/api/requests?tab=waiting", nil)
	w.file(mod, "Заявка модератора", "", nil)
	w.want(http.StatusOK, mod, http.MethodGet, "/api/moderation/requests", nil)
}

// Three new requests a day; the fourth is refused with when to come back,
// and writes nothing.
func TestCreateDailyLimit(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r := w.plain("daily")
	for i := 0; i < 3; i++ {
		w.file(r, fmt.Sprintf("Дневная заявка номер %d", i+1), "", nil)
	}
	out := w.want(http.StatusTooManyRequests, r, http.MethodPost, "/api/requests",
		map[string]any{"title": "Четвёртая заявка дня"})
	if out["error"] != "daily_limit" {
		t.Errorf("the fourth: %v, want daily_limit", out)
	}
	if after, _ := out["retry_after"].(float64); after <= 0 {
		t.Errorf("retry_after %v, want a positive wait", out["retry_after"])
	}
	if n := w.count(`SELECT count(*) FROM book_request WHERE filer_id = ?`, r.id); n != 3 {
		t.Errorf("%d requests written, want 3", n)
	}
}

// The limiter's store down: the create is refused, not let through.
func TestCreateRedisDownFailsClosed(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r := w.plain("redis-down")
	w.limiter.Close()
	out := w.want(http.StatusServiceUnavailable, r, http.MethodPost, "/api/requests",
		map[string]any{"title": "Заявка без лимитера"})
	if out["error"] != "unavailable" {
		t.Errorf("%v, want unavailable", out)
	}
	if n := w.count(`SELECT count(*) FROM book_request`); n != 0 {
		t.Errorf("%d requests written while the limiter was down", n)
	}
}

// A create that turns out a vote gives its day slot back.
func TestCreateJoinedGivesReservationBack(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r, other := w.plain("joined"), w.plain("joined-other")
	first := w.file(r, "Пикник на обочине", "", nil)
	for i := 0; i < 2; i++ {
		out := w.want(http.StatusOK, r, http.MethodPost, "/api/requests", map[string]any{"title": "Пикник на обочине"})
		if out["result"] != "joined" || requestID(t, out) != first {
			t.Fatalf("the same title again: %v, want joined to %s", out, first)
		}
	}
	out := w.want(http.StatusOK, other, http.MethodPost, "/api/requests", map[string]any{"title": "Пикник на обочине"})
	if out["result"] != "joined" {
		t.Fatalf("another reader's same title: %v, want joined", out)
	}
	w.file(r, "Трудно быть богом", "", nil)
	w.file(r, "Улитка на склоне", "", nil)
	w.want(http.StatusTooManyRequests, r, http.MethodPost, "/api/requests", map[string]any{"title": "Жук в муравейнике"})
	if got := w.request(first); got.Voters != 2 {
		t.Errorf("the joined request has %d voters, want 2", got.Voters)
	}
}

// Every mutation needs the CSRF pair.
func TestCreateCSRF(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r := w.plain("csrf")
	if code, raw := w.send(r, http.MethodPost, "/api/requests", map[string]any{"title": "Без токена"}, false); code != http.StatusForbidden {
		t.Errorf("a create without CSRF: %d %s, want 403", code, raw)
	}
	if n := w.count(`SELECT count(*) FROM book_request`); n != 0 {
		t.Errorf("%d requests written without CSRF", n)
	}
	id := w.file(r, "С токеном", "", nil)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, reqPath(id, "/vote")}, {http.MethodDelete, reqPath(id, "/vote")},
		{http.MethodPost, reqPath(id, "/complaint")}, {http.MethodPost, "/api/requests/mine/seen"},
		{http.MethodPost, "/api/requests/check"},
	} {
		if code, _ := w.send(r, c.method, c.path, map[string]any{"title": "С токеном"}, false); code != http.StatusForbidden {
			t.Errorf("%s %s without CSRF: %d, want 403", c.method, c.path, code)
		}
	}
}

// A seen book is recorded only if the filer's last check showed it.
func TestSawBookIDsMustComeFromCheck(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r, other := w.plain("saw"), w.plain("saw-other")
	shown := w.book("Понедельник начинается в субботу")
	notShown := w.book("Обитаемый остров")

	out := w.want(http.StatusOK, other, http.MethodPost, "/api/requests/check", map[string]any{"title": "Обитаемый остров"})
	if hits, _ := out["catalog"].([]any); len(hits) != 1 {
		t.Fatalf("another reader's check: %v", out)
	}
	out = w.want(http.StatusOK, r, http.MethodPost, "/api/requests/check",
		map[string]any{"title": "Понедельник начинается в субботу"})
	hits, _ := out["catalog"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["book_id"] != float64(shown) {
		t.Fatalf("the check: %v, want book %d", out, shown)
	}
	id := w.file(r, "Понедельник начинается в субботу", "",
		map[string]any{"saw_book_ids": []int64{shown, notShown}})
	var info []int64
	if _, err := w.db.Query(&info, `SELECT book_id FROM book_request_match WHERE request_id = ? AND state = 'info'
		ORDER BY book_id`, w.request(id).ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info, []int64{shown}) {
		t.Errorf("information pairs %v, want only the shown book %d", info, shown)
	}
}

// The check offers the request a create would join, and only that one:
// another language or an author against an authorless request is a new
// request (review 09.12, A-S1).
func TestCheckOffersOnlyAJoinableRequest(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	filer, ru, uk := w.plain("join-filer"), w.plain("join-ru"), w.account("join-uk", false, "uk")
	guard := w.file(filer, "Белая гвардия", "Михаил Булгаков", nil)
	garden := w.file(filer, "Справочник садовода Сибири", "", nil)

	offered := func(r *reader, title, author string) string {
		t.Helper()
		out := w.want(http.StatusOK, r, http.MethodPost, "/api/requests/check",
			map[string]any{"title": title, "author": author})
		req, _ := out["request"].(map[string]any)
		if req == nil {
			return ""
		}
		return fmt.Sprint(req["id"])
	}
	if got := offered(uk, "Белая гвардия", "Михаил Булгаков"); got != "" {
		t.Errorf("a uk reader was offered the ru request %s", got)
	}
	if got := offered(ru, "Белая гвардия", "Булгаков"); got != guard.String() {
		t.Errorf("a ru reader naming the surname: offered %q, want %s", got, guard)
	}
	if got := offered(ru, "Белая гвардия", "Николай Булгаков"); got != "" {
		t.Errorf("another first name was offered %s", got)
	}
	if got := offered(ru, "Справочник садовода Сибири", "Иван Петров"); got != "" {
		t.Errorf("an author against an authorless request was offered %s", got)
	}
	if got := offered(ru, "Справочник садовода Сибири", ""); got != garden.String() {
		t.Errorf("an authorless check: offered %q, want %s", got, garden)
	}
}

// The reason text of a removed request reaches its filer only; of a not
// possible one, every owner (Q10).
func TestRemovedReasonOnlyForFiler(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	filer, voter, mod := w.plain("reason-filer"), w.plain("reason-voter"), w.moderator("reason-mod")
	removed := w.file(filer, "Снятая заявка", "", nil)
	impossible := w.file(filer, "Невозможная заявка", "", nil)
	for _, id := range []uuid.UUID{removed, impossible} {
		w.want(http.StatusOK, voter, http.MethodPost, reqPath(id, "/vote"), nil)
	}
	w.want(http.StatusOK, mod, http.MethodPost, modPath(removed)+"/action",
		map[string]any{"action": "remove", "class": "other", "text": "Текст снятия"})
	w.want(http.StatusOK, mod, http.MethodPost, modPath(impossible)+"/action",
		map[string]any{"action": "not_possible", "class": "no_ebook", "text": "Текст невозможности"})

	mine := func(r *reader) map[string]map[string]any {
		t.Helper()
		out := w.want(http.StatusOK, r, http.MethodGet, "/api/requests/mine", nil)
		items := map[string]map[string]any{}
		for _, it := range out["items"].([]any) {
			m := it.(map[string]any)
			items[fmt.Sprint(m["id"])] = m
		}
		return items
	}
	asFiler, asVoter := mine(filer), mine(voter)
	if got := asFiler[removed.String()]; got["reason_text"] != "Текст снятия" || got["reason_class"] != "other" ||
		got["filed_by_you"] != true {
		t.Errorf("the filer's removed request: %v", got)
	}
	if got := asVoter[removed.String()]; got["reason_class"] != "other" || got["reason_text"] != nil {
		t.Errorf("a voter's removed request: %v, want the class without the text", got)
	}
	for who, items := range map[string]map[string]map[string]any{"filer": asFiler, "voter": asVoter} {
		if got := items[impossible.String()]; got["reason_text"] != "Текст невозможности" ||
			got["reason_class"] != "no_ebook" {
			t.Errorf("the %s's not possible request: %v", who, got)
		}
	}
}

// The search card's lookup: every query word starts a word of the title or
// author, one of them a title word.
func TestLookupMatchesSearchCard(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r := w.plain("lookup")
	occult := w.file(r, "Оккульттрегер", "Алексей Сальников", nil)
	berlin := w.file(r, "Берлин, весна", "Владимир Сорокин", nil)
	w.file(r, "Мюнхенский дневник", "", nil)

	found := func(q string) []string {
		t.Helper()
		out := w.want(http.StatusOK, r, http.MethodGet, "/api/requests/lookup?q="+q, nil)
		var ids []string
		for _, it := range out["items"].([]any) {
			ids = append(ids, fmt.Sprint(it.(map[string]any)["id"]))
		}
		return ids
	}
	for _, c := range []struct {
		q    string
		want []string
	}{
		{"оккульттрегер", []string{occult.String()}},
		{"сорокин%20берлин", []string{berlin.String()}},
		{"берлин%20мюнхен", nil},
		{"сорокин", nil},
		{"сальников%20оккульт", []string{occult.String()}},
	} {
		if got := found(c.q); !slices.Equal(got, c.want) {
			t.Errorf("lookup %q: %v, want %v", c.q, got, c.want)
		}
	}
	out := w.want(http.StatusOK, r, http.MethodGet, "/api/requests/lookup?q=оккульттрегер", nil)
	if out["items"].([]any)[0].(map[string]any)["you_wait"] != true {
		t.Errorf("the filer's own request does not say they wait: %v", out)
	}
}

// A status change after the owner last looked lights the badge; looking
// clears it.
func TestOwnerChangedBadge(t *testing.T) {
	w := newRequestsWorld(t, config.RequestsAudienceEveryone)
	r, mod := w.plain("badge"), w.moderator("badge-mod")
	id := w.file(r, "Заявка с бейджем", "", nil)
	changed := func() (float64, any) {
		t.Helper()
		sum := w.want(http.StatusOK, r, http.MethodGet, "/api/requests/summary", nil)
		mine := w.want(http.StatusOK, r, http.MethodGet, "/api/requests/mine", nil)
		return sum["changed"].(float64), mine["items"].([]any)[0].(map[string]any)["changed"]
	}
	if n, item := changed(); n != 0 || item != false {
		t.Fatalf("right after filing: summary %v, item %v", n, item)
	}
	w.want(http.StatusOK, mod, http.MethodPost, modPath(id)+"/action", map[string]any{"action": "claim"})
	if n, item := changed(); n != 1 || item != true {
		t.Errorf("after the claim: summary %v, item %v; want 1 and true", n, item)
	}
	w.want(http.StatusOK, r, http.MethodPost, "/api/requests/mine/seen", nil)
	if n, item := changed(); n != 0 || item != false {
		t.Errorf("after looking: summary %v, item %v; want 0 and false", n, item)
	}
	if got := w.request(id); got.Status != models.RequestClaimed {
		t.Errorf("status %s", got.Status)
	}
}

// The lookup's word rule on its own.
func TestLookupWordRule(t *testing.T) {
	req := &models.Request{Title: "Берлин, весна", SearchText: "берлин весна владимир сорокин"}
	for q, want := range map[string]bool{
		"берлин": true, "Сорокин Берлин": true, "бер": true, "сорокин": false, "берлин мюнхен": false,
		"б": false, "": false, "весна в": true,
	} {
		if got := lookupMatches(lookupWords(q), req); got != want {
			t.Errorf("%q: %v, want %v", q, got, want)
		}
	}
}
