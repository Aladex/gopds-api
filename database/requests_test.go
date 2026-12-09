package database

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// Review Focus 5: a double «Отправить заявку» (two tabs, a double tap) makes
// one request. The second call joins it as a vote, and the voters stay a
// count of the votes.
func TestCreateRequestTwiceIsOneRequest(t *testing.T) {
	w := newRequestWorld(t)
	for _, c := range []struct {
		name       string
		twoUsers   bool
		wantVoters int
	}{
		{"one user, two tabs", false, 1},
		{"two users at once", true, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			for round := range 10 {
				createTwiceRound(t, w, c.twoUsers, c.wantVoters, fmt.Sprintf("Оккульттрегер %s %d", c.name, round))
			}
		})
	}
}

func createTwiceRound(t *testing.T, w *requestWorld, twoUsers bool, wantVoters int, title string) {
	t.Helper()
	first := w.user("twice")
	second := first
	if twoUsers {
		second = w.user("twice-other")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]struct {
		req    *models.Request
		joined bool
		err    error
	}, 2)
	for i, filer := range []int64{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r := &results[i]
			r.req, r.joined, r.err = CreateRequest(w.ctx, w.db,
				newRequest(filer, title, "Алексей Сальников", "ru"), 10)
		}()
	}
	close(start)
	wg.Wait()
	joined := 0
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("create: %v", r.err)
		}
		if r.joined {
			joined++
		}
	}
	if joined != 1 || results[0].req.ID != results[1].req.ID {
		t.Fatalf("joined %d, ids %d and %d: want one request, joined once", joined,
			results[0].req.ID, results[1].req.ID)
	}
	got := w.reload(results[0].req)
	if got.Voters != wantVoters {
		t.Errorf("voters %d, want %d", got.Voters, wantVoters)
	}
	if n := w.count(`SELECT count(*) FROM book_request WHERE title = ?`, title); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	if n := w.events(got, "created"); n != 1 {
		t.Errorf("%d created events, want 1", n)
	}
}

// Review A-S1 and the identity policy: a create joins only an open request
// with the same title key, the same language and agreeing persons.
func TestCreateJoinNeedsSameLanguageAndAuthors(t *testing.T) {
	w := newRequestWorld(t)
	filer := w.user("join")
	guard := w.file(filer, "Белая гвардия", "Михаил Булгаков", "ru")

	create := func(title, author, lang string) (*models.Request, bool) {
		t.Helper()
		req, joined, err := CreateRequest(w.ctx, w.db, newRequest(w.user("joiner"), title, author, lang), 10)
		if err != nil {
			t.Fatalf("create %q / %q / %q: %v", title, author, lang, err)
		}
		return req, joined
	}
	expect := func(title, author, lang string, into *models.Request, wantJoin bool) {
		t.Helper()
		// A create kept out of into may still join another request filed
		// earlier in this test («Н. Булгаков» joins «Николай Булгаков»).
		req, joined := create(title, author, lang)
		if (wantJoin && (!joined || req.ID != into.ID)) || (!wantJoin && req.ID == into.ID) {
			t.Errorf("%q / %q / %q: joined %v into %d, want join %v into %d", title, author, lang, joined, req.ID,
				wantJoin, into.ID)
		}
	}

	expect("Белая гвардия", "Михаил Булгаков", "uk", guard, false)
	for _, same := range []string{"Михаил Булгаков", "М. Булгаков", "Булгаков"} {
		expect("Белая гвардия", same, "ru", guard, true)
	}
	for _, other := range []string{"Николай Булгаков", "Н. Булгаков"} {
		expect("Белая гвардия", other, "ru", guard, false)
	}

	master := w.file(filer, "Мастер и Маргарита", "Булгаков", "ru")
	expect("Мастер и Маргарита", "Михаил Булгаков", "ru", master, true)
	expect("Мастер и Маргарита", "Николай Булгаков", "ru", master, true)

	garden := w.file(filer, "Справочник садовода Сибири", "", "ru")
	expect("Справочник садовода Сибири", "Иван Петров", "ru", garden, false)
	expect("Справочник садовода Сибири", "", "ru", garden, true)
}

// Of two open requests a create agrees with, it joins the oldest.
func TestCreateJoinsTheOldestAgreeingRequest(t *testing.T) {
	w := newRequestWorld(t)
	filer := w.user("oldest")
	broad := w.file(filer, "Записки юного врача", "Булгаков", "ru")
	// A create would have joined the broad request, so a second open request
	// under the same key and language exists only after an edit: filed in
	// another language, then moved.
	other := w.file(filer, "Записки юного врача", "Михаил Булгаков", "uk")
	if _, err := w.db.Exec(`UPDATE book_request SET lang = 'ru' WHERE id = ?`, other.ID); err != nil {
		t.Fatal(err)
	}
	req, joined, err := CreateRequest(w.ctx, w.db, newRequest(w.user("oldest-joiner"), "Записки юного врача",
		"Михаил Булгаков", "ru"), 10)
	if err != nil || !joined || req.ID != broad.ID {
		t.Fatalf("joined %v into %d (%v), want the oldest, %d", joined, req.ID, err, broad.ID)
	}
}

func TestOpenLimit(t *testing.T) {
	w := newRequestWorld(t)
	filer := w.user("limit")
	var filed []*models.Request
	for i := range 10 {
		filed = append(filed, w.file(filer, fmt.Sprintf("Книга номер %d", i), "", "ru"))
	}
	_, _, err := CreateRequest(w.ctx, w.db, newRequest(filer, "Одиннадцатая книга", "", "ru"), 10)
	if !errors.Is(err, ErrOpenLimit) {
		t.Fatalf("the 11th create: %v, want ErrOpenLimit", err)
	}
	// Votes do not count: joining another reader's request still succeeds.
	foreign := w.file(w.user("limit-other"), "Чужая книга", "", "ru")
	req, joined, err := CreateRequest(w.ctx, w.db, newRequest(filer, "Чужая книга", "", "ru"), 10)
	if err != nil || !joined || req.ID != foreign.ID {
		t.Fatalf("joining at the limit: %v, joined %v", err, joined)
	}
	if _, err := Vote(w.ctx, w.db, foreign.PublicID, filer, "", "с голосом"); err != nil {
		t.Fatalf("voting at the limit: %v", err)
	}
	// A request closed as appeared frees a slot.
	mod := w.moderator("limit-mod")
	book := w.book("Книга номер 0", time.Now().Add(-time.Hour), true)
	if err := LinkBook(w.ctx, w.db, filed[0].PublicID, mod, book, models.SourceCatalog); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateRequest(w.ctx, w.db, newRequest(filer, "Одиннадцатая книга", "", "ru"), 10); err != nil {
		t.Fatalf("after a close: %v", err)
	}
	if n, err := OwnOpenCount(w.ctx, w.db, filer); err != nil || n != 10 {
		t.Errorf("open own %d (%v), want 10", n, err)
	}
}

// The limit holds under concurrency: one reader one short of it files two
// different books at once, and exactly one gets through.
func TestOpenLimitUnderConcurrency(t *testing.T) {
	w := newRequestWorld(t)
	for round := range 10 {
		filer := w.user("limit-race")
		for i := range 9 {
			w.file(filer, fmt.Sprintf("Раунд %d книга %d", round, i), "", "ru")
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, _, errs[i] = CreateRequest(w.ctx, w.db,
					newRequest(filer, fmt.Sprintf("Раунд %d последняя %d", round, i), "", "ru"), 10)
			}()
		}
		close(start)
		wg.Wait()
		limited := 0
		for _, err := range errs {
			switch {
			case errors.Is(err, ErrOpenLimit):
				limited++
			case err != nil:
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if n, _ := OwnOpenCount(w.ctx, w.db, filer); n != 10 || limited != 1 {
			t.Fatalf("round %d: %d open, %d refused; want 10 and 1", round, n, limited)
		}
	}
}

// The filer's create records what they saw in the form's check and sent
// anyway, as info pairs that are never proposed.
func TestCreateRecordsSawBooksAsInfo(t *testing.T) {
	w := newRequestWorld(t)
	seen := w.book("Сто лет одиночества", time.Now().Add(-time.Hour), true)
	in := newRequest(w.user("saw"), "Сто лет одиночества", "Габриэль Гарсиа Маркес", "ru")
	in.SawBookIDs = []int64{seen}
	req, _, err := CreateRequest(w.ctx, w.db, in, 10)
	if err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM book_request_match WHERE request_id = ? AND book_id = ?
		AND state = 'info' AND verdict = 'user_saw'`, req.ID, seen); n != 1 {
		t.Fatalf("%d info rows, want 1", n)
	}
	if inserted, err := InsertMatchProposal(w.ctx, w.db, req.ID, seen, models.VerdictName); err != nil || inserted {
		t.Errorf("proposing a seen book: inserted %v, %v; want the info pair kept", inserted, err)
	}
}

func TestVoteKeepsTextAndCounts(t *testing.T) {
	w := newRequestWorld(t)
	req := w.file(w.user("vote"), "Вино из одуванчиков", "Рэй Брэдбери", "ru")
	reader := w.user("vote-reader")
	if _, err := Vote(w.ctx, w.db, req.PublicID, reader, "https://example.test/a", "очень нужно"); err != nil {
		t.Fatal(err)
	}
	if _, err := Vote(w.ctx, w.db, req.PublicID, reader, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Vote(w.ctx, w.db, req.PublicID, reader, "", "уже не так нужно"); err != nil {
		t.Fatal(err)
	}
	var link, comment string
	if _, err := w.db.QueryOne(pg.Scan(&link, &comment), `SELECT link, comment FROM book_request_vote
		WHERE request_id = ? AND user_id = ?`, req.ID, reader); err != nil {
		t.Fatal(err)
	}
	if link != "https://example.test/a" || comment != "уже не так нужно" {
		t.Errorf("link %q, comment %q: an empty field must keep, a given one replace", link, comment)
	}
	if got := w.reload(req); got.Voters != 2 {
		t.Errorf("voters %d after three votes of one reader and the filer's, want 2", got.Voters)
	}
}

// The last voter of a waiting request leaves: it is abandoned, silently.
func TestUnvoteLastAbandons(t *testing.T) {
	w := newRequestWorld(t)
	filer, reader := w.user("unvote"), w.user("unvote-reader")
	req := w.file(filer, "Пикник на обочине", "Стругацкие", "ru")
	w.vote(req, reader)
	if err := Unvote(w.ctx, w.db, req.PublicID, filer); err != nil {
		t.Fatal(err)
	}
	if got := w.reload(req); got.Status != models.RequestWaiting || got.Voters != 1 {
		t.Fatalf("after one of two leaves: %s with %d voters", got.Status, got.Voters)
	}
	if err := Unvote(w.ctx, w.db, req.PublicID, reader); err != nil {
		t.Fatal(err)
	}
	got := w.reload(req)
	if got.Status != models.RequestAbandoned || got.Voters != 0 || got.ClosedAt == nil {
		t.Fatalf("after the last leaves: %s, %d voters, closed %v", got.Status, got.Voters, got.ClosedAt)
	}
	if n := w.count(`SELECT count(*) FROM book_request_mail WHERE request_id = ?`, req.ID); n != 0 {
		t.Errorf("%d mails for an abandoned request, want none", n)
	}
	if w.events(got, "abandoned") != 1 {
		t.Error("no abandoned event")
	}
	if err := Unvote(w.ctx, w.db, req.PublicID, reader); !errors.Is(err, ErrRequestConflict) {
		t.Errorf("unvoting a closed request: %v, want ErrRequestConflict", err)
	}
}

// A request a moderator claimed stays when its last voter leaves (Q7).
func TestUnvoteClaimedStays(t *testing.T) {
	w := newRequestWorld(t)
	filer := w.user("claimed-stays")
	req := w.file(filer, "Град обреченный", "Стругацкие", "ru")
	if err := Claim(w.ctx, w.db, req.PublicID, w.moderator("claimed-stays-mod")); err != nil {
		t.Fatal(err)
	}
	if err := Unvote(w.ctx, w.db, req.PublicID, filer); err != nil {
		t.Fatal(err)
	}
	if got := w.reload(req); got.Status != models.RequestClaimed || got.Voters != 0 {
		t.Fatalf("%s with %d voters, want claimed with 0", got.Status, got.Voters)
	}
}

func TestComplainRecounts(t *testing.T) {
	w := newRequestWorld(t)
	req := w.file(w.user("complain"), "Странная заявка", "", "ru")
	a, b := w.user("complainer"), w.user("complainer")
	for _, u := range []int64{a, a, b} {
		if err := Complain(w.ctx, w.db, req.PublicID, u, "реклама"); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.reload(req); got.OpenComplaints != 2 {
		t.Fatalf("open complaints %d, want 2", got.OpenComplaints)
	}
	mod := w.moderator("complain-mod")
	if err := DismissComplaints(w.ctx, w.db, req.PublicID, mod); err != nil {
		t.Fatal(err)
	}
	if got := w.reload(req); got.OpenComplaints != 0 {
		t.Fatalf("open complaints %d after dismissal", got.OpenComplaints)
	}
	if err := Complain(w.ctx, w.db, req.PublicID, a, "снова"); err != nil {
		t.Fatal(err)
	}
	if got := w.reload(req); got.OpenComplaints != 1 {
		t.Errorf("a complaint after dismissal: %d open, want 1", got.OpenComplaints)
	}
}

func TestRequestListings(t *testing.T) {
	w := newRequestWorld(t)
	reader, other := w.user("list"), w.user("list-other")
	mod := w.moderator("list-mod")
	one := w.file(reader, "Первая книга", "", "ru")
	two := w.file(other, "Вторая книга", "", "ru")
	w.vote(two, w.user("list-third"))
	three := w.file(other, "Третья книга", "", "ru")
	if err := Claim(w.ctx, w.db, three.PublicID, mod); err != nil {
		t.Fatal(err)
	}
	four := w.file(other, "Четвёртая книга", "", "ru")
	if err := LinkBook(w.ctx, w.db, four.PublicID, mod, w.book("Четвёртая книга", time.Now(), true),
		models.SourceFree); err != nil {
		t.Fatal(err)
	}

	waiting, err := ListPublicRequests(w.ctx, w.db, "waiting", reader, Page{}, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(waiting) != 2 || waiting[0].Request.ID != two.ID || waiting[1].Request.ID != one.ID ||
		!waiting[1].Voted || waiting[0].Voted {
		t.Errorf("waiting tab: %+v, want two (2 voters) then one (voted)", ids(waiting))
	}
	buying, err := ListPublicRequests(w.ctx, w.db, "buying", reader, Page{}, 30*24*time.Hour)
	if err != nil || len(buying) != 1 || buying[0].Request.ID != three.ID {
		t.Errorf("buying tab: %v %v", ids(buying), err)
	}
	appeared, err := ListPublicRequests(w.ctx, w.db, "appeared", reader, Page{}, 30*24*time.Hour)
	if err != nil || len(appeared) != 1 || appeared[0].Request.ID != four.ID {
		t.Errorf("appeared tab: %v %v", ids(appeared), err)
	}
	if _, err = w.db.Exec(`UPDATE book_request SET closed_at = now() - interval '31 days' WHERE id = ?`,
		four.ID); err != nil {
		t.Fatal(err)
	}
	counts, err := PublicTabCounts(w.ctx, w.db, 30*24*time.Hour)
	if err != nil || counts != (TabCounts{Waiting: 2, Buying: 1, Appeared: 0}) {
		t.Errorf("tab counts %+v (%v), want 2/1/0", counts, err)
	}
	if _, err = ListPublicRequests(w.ctx, w.db, "everything", reader, Page{}, time.Hour); !errors.Is(err,
		ErrInvalidRequest) {
		t.Errorf("an unknown tab: %v", err)
	}

	// The reader's own list: what they filed or vote on, open first, with
	// what changed since they last looked.
	w.vote(three, reader)
	if err = MarkOwnSeen(w.ctx, w.db, reader); err != nil {
		t.Fatal(err)
	}
	if err = LinkBook(w.ctx, w.db, three.PublicID, mod, w.book("Третья книга", time.Now(), true),
		models.SourceCatalog); err != nil {
		t.Fatal(err)
	}
	own, err := ListOwnRequests(w.ctx, w.db, reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 2 || own[0].Request.ID != one.ID || own[1].Request.ID != three.ID {
		t.Fatalf("own list %v, want one (open) then three", ownIDs(own))
	}
	if own[0].ChangedSince || !own[1].ChangedSince || !own[0].Filed || own[1].Filed {
		t.Errorf("own flags: %+v", own)
	}
}

func ids(items []RequestListItem) []int64 {
	out := make([]int64, 0, len(items))
	for i := range items {
		out = append(out, items[i].Request.ID)
	}
	return out
}

func ownIDs(items []OwnRequestItem) []int64 {
	out := make([]int64, 0, len(items))
	for i := range items {
		out = append(out, items[i].Request.ID)
	}
	return out
}
