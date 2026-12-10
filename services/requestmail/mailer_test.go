package requestmail

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/email"
	"gopds-api/internal/authornorm"
	"gopds-api/internal/requestmatch"
	"gopds-api/internal/scanfixture"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/spf13/viper"
)

// smtpServer is a plain SMTP server on loopback that takes every message
// and keeps it; refuseRcpt makes it refuse every recipient instead.
type smtpServer struct {
	ln         net.Listener
	mu         sync.Mutex
	messages   []sentMail
	refuseRcpt atomic.Bool
}

type sentMail struct {
	to  string
	raw []byte
}

func startSMTP(t *testing.T) *smtpServer {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &smtpServer{ln: ln}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *smtpServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(conn)
	say := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
	say("220 test ESMTP")
	var to string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			say("250 test")
		case strings.HasPrefix(cmd, "MAIL FROM"):
			say("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO"):
			if s.refuseRcpt.Load() {
				say("550 no such user")
				continue
			}
			to = strings.Trim(strings.TrimSpace(line)[len("RCPT TO:"):], "<>")
			say("250 OK")
		case cmd == "DATA":
			say("354 go on")
			var body strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				body.WriteString(strings.TrimPrefix(l, "."))
			}
			s.mu.Lock()
			s.messages = append(s.messages, sentMail{to: to, raw: []byte(body.String())})
			s.mu.Unlock()
			say("250 taken")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 OK")
		}
	}
}

func (s *smtpServer) sent() []sentMail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentMail(nil), s.messages...)
}

// parsedMail is a sent message's subject and its two parts.
type parsedMail struct {
	to, subject, text, html string
}

func parse(t *testing.T, m sentMail) parsedMail {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(string(m.raw)))
	if err != nil {
		t.Fatalf("reading a sent message: %v", err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	out := parsedMail{to: m.to, subject: subject}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := parts.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(p)
		body, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\r", "", "\n", "").Replace(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(p.Header.Get("Content-Type"), "text/html") {
			out.html = string(body)
		} else {
			out.text = string(body)
		}
	}
	return out
}

// mailWorld is a scratch database, the test server behind every send, and
// the configured language Russian.
type mailWorld struct {
	t    *testing.T
	ctx  context.Context
	db   *pg.DB
	smtp *smtpServer
	cfg  config.RequestsConfig
	mod  int64
}

const projectURL = "https://books.test"

func newMailWorld(t *testing.T) *mailWorld {
	t.Helper()
	db := scanfixture.ScratchDB(t)
	server := startSMTP(t)
	restore := email.UseMailConnection(func() (*smtp.Client, error) {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.ln.Addr().String())
		if err != nil {
			return nil, err
		}
		return smtp.NewClient(conn, "127.0.0.1")
	})
	previous := viper.GetString("email.language")
	viper.Set("email.language", "ru")
	t.Cleanup(func() {
		restore()
		viper.Set("email.language", previous)
	})
	w := &mailWorld{t: t, ctx: context.Background(), db: db, smtp: server,
		cfg: config.RequestsConfig{Audience: config.RequestsAudienceEveryone, MailPerUserPerDay: 5}}
	w.mod = w.user("mail-mod", "")
	return w
}

var logins atomic.Int64

// user creates an active account with an address and an interface
// language.
func (w *mailWorld) user(prefix, lang string) int64 {
	w.t.Helper()
	login := fmt.Sprintf("%s-%d", prefix, logins.Add(1))
	var id int64
	if _, err := w.db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, is_moderator, date_joined, last_login,
		 active, interface_lang)
		VALUES ('x', ?0, '', '', ?0 || '@example.test', false, false, now(), now(), true, ?1) RETURNING id`,
		login, lang); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *mailWorld) address(id int64) string {
	w.t.Helper()
	var a string
	if _, err := w.db.QueryOne(pg.Scan(&a), `SELECT email FROM auth_user WHERE id = ?`, id); err != nil {
		w.t.Fatal(err)
	}
	return a
}

// file files a request by filer, with more voters.
func (w *mailWorld) file(title, author string, filer int64, voters ...int64) *models.Request {
	w.t.Helper()
	key, ok := requestmatch.TitleKey(title)
	if !ok {
		key = ""
	}
	req, _, err := database.CreateRequest(w.ctx, w.db, database.NewRequest{FilerID: filer, Title: title,
		Author: author, Lang: "ru", TitleKey: key, SearchText: authornorm.SearchKey(title + " " + author)}, 10)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, v := range voters {
		if _, err := database.Vote(w.ctx, w.db, req.PublicID, v, "", ""); err != nil {
			w.t.Fatal(err)
		}
	}
	return req
}

var books atomic.Int64

// appear closes the request with a visible catalog book and returns it.
func (w *mailWorld) appear(req *models.Request) int64 {
	w.t.Helper()
	id := 1_700_000_000 + books.Add(1)
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		VALUES (?, ?, 'lib.zip', 'fb2', now(), '', 'ru', ?, '', true, false)`,
		id, fmt.Sprintf("%d.fb2", id), req.Title); err != nil {
		w.t.Fatal(err)
	}
	if err := database.LinkBook(w.ctx, w.db, req.PublicID, w.mod, id, models.SourceCatalog); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *mailWorld) mailer() *Mailer { return New(w.db, &w.cfg, projectURL+"/") }

func (w *mailWorld) unsent() int {
	w.t.Helper()
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM book_request_mail WHERE sent_at IS NULL`); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// The title and the reason are text in the HTML part, never markup.
func TestRequestMailEscapes(t *testing.T) {
	w := newMailWorld(t)
	filer := w.user("escape-filer", "")
	req := w.file(`<script>alert(1)</script>`, `"><img src=x onerror=alert(2)>`, filer)
	if err := database.NotPossible(w.ctx, w.db, req.PublicID, w.mod, models.ReasonOther,
		`"><img src=x onerror=alert(3)>`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.mailer().RunOnce(w.ctx); err != nil {
		t.Fatal(err)
	}
	sent := w.smtp.sent()
	if len(sent) != 1 {
		t.Fatalf("%d mails sent, want 1", len(sent))
	}
	m := parse(t, sent[0])
	for _, raw := range []string{"<script>", "<img", `"><`} {
		if strings.Contains(m.html, raw) {
			t.Errorf("the HTML part carries %q unescaped", raw)
		}
	}
	for _, escaped := range []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "onerror=alert(3)", "&lt;img"} {
		if !strings.Contains(m.html, escaped) {
			t.Errorf("the HTML part lacks %q: the text did not arrive escaped", escaped)
		}
	}
	if !strings.Contains(m.text, `"><img src=x onerror=alert(3)>`) {
		t.Errorf("the text part lost the reason: %q", m.text)
	}
}

// Two mailers race for one row: the server takes one message.
func TestRequestMailOncePerRow(t *testing.T) {
	w := newMailWorld(t)
	filer := w.user("once-filer", "")
	w.appear(w.file("Заявка на одно письмо", "", filer))

	var wg sync.WaitGroup
	results := make([]Result, 2)
	for i := range results {
		m := w.mailer()
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := m.RunOnce(w.ctx)
			if err != nil {
				t.Error(err)
			}
			results[i] = res
		}()
	}
	wg.Wait()
	if sent := w.smtp.sent(); len(sent) != 1 {
		t.Fatalf("%d messages reached the server, want 1", len(sent))
	}
	if results[0].Sent+results[1].Sent != 1 || results[0].Claimed+results[1].Claimed != 1 {
		t.Errorf("results %+v", results)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
	// A later run finds nothing to send.
	if res, err := w.mailer().RunOnce(w.ctx); err != nil || res.Claimed != 0 {
		t.Errorf("a later run: %+v, %v", res, err)
	}
}

// A voter who is gone by the time of sending gets nothing; the row is done.
func TestRequestMailSkipsWithdrawn(t *testing.T) {
	w := newMailWorld(t)
	filer, stays, leaves := w.user("skip-filer", ""), w.user("skip-stays", ""), w.user("skip-leaves", "")
	req := w.file("Заявка с ушедшим", "", filer, stays, leaves)
	book := w.appear(req)
	if _, err := w.db.Exec(`DELETE FROM book_request_vote WHERE request_id = ? AND user_id = ?`, req.ID, leaves); err != nil {
		t.Fatal(err)
	}
	inactive := w.user("skip-inactive", "")
	other := w.file("Заявка неактивного", "", inactive)
	w.appear(other)
	if _, err := w.db.Exec(`UPDATE auth_user SET active = false WHERE id = ?`, inactive); err != nil {
		t.Fatal(err)
	}

	res, err := w.mailer().RunOnce(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range w.smtp.sent() {
		got[m.to] = true
		p := parse(t, m)
		if !strings.Contains(p.html, fmt.Sprintf("%s/books/book/%d", projectURL, book)) {
			t.Errorf("the appeared mail does not link the book: %s", p.text)
		}
	}
	if len(got) != 2 || !got[w.address(filer)] || !got[w.address(stays)] {
		t.Errorf("mails went to %v, want the filer and the voter who stayed", got)
	}
	if res.Sent != 2 || res.Skipped != 2 {
		t.Errorf("result %+v, want 2 sent and 2 skipped", res)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}

// A removed request is the filer's business only: a removed row queued for a
// voter (none is written today, but the outbox does not forbid one) is
// skipped at send time, not mailed.
func TestRequestMailRemovedOnlyToTheFiler(t *testing.T) {
	w := newMailWorld(t)
	filer, voter := w.user("removed-filer", ""), w.user("removed-voter", "")
	req := w.file("Снятая заявка", "", filer, voter)
	if err := database.Remove(w.ctx, w.db, req.PublicID, w.mod, models.ReasonOther, "Не книга"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`INSERT INTO book_request_mail (request_id, user_id, kind) VALUES (?, ?, 'removed')`,
		req.ID, voter); err != nil {
		t.Fatal(err)
	}
	res, err := w.mailer().RunOnce(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	sent := w.smtp.sent()
	if len(sent) != 1 || sent[0].to != w.address(filer) {
		var to []string
		for _, m := range sent {
			to = append(to, m.to)
		}
		t.Errorf("removed mails went to %v, want the filer only", to)
	}
	if res.Sent != 1 || res.Skipped != 1 {
		t.Errorf("result %+v, want 1 sent and 1 skipped", res)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}

// The reader's interface language wins; without one, the configured one.
func TestRequestMailUsesUserLanguage(t *testing.T) {
	w := newMailWorld(t)
	english, none, other := w.user("lang-en", "en"), w.user("lang-none", ""), w.user("lang-de", "de")
	w.appear(w.file("Оккульттрегер", "Алексей Сальников", english, none, other))
	if _, err := w.mailer().RunOnce(w.ctx); err != nil {
		t.Fatal(err)
	}
	subjects := map[string]string{}
	for _, m := range w.smtp.sent() {
		subjects[m.to] = parse(t, m).subject
	}
	if got := subjects[w.address(english)]; got != "Your book is here: “Оккульттрегер”" {
		t.Errorf("the English reader's subject: %q", got)
	}
	for _, id := range []int64{none, other} {
		if got := subjects[w.address(id)]; got != "Книга появилась: «Оккульттрегер»" {
			t.Errorf("reader %d's subject: %q, want the configured Russian", id, got)
		}
	}
}

// Each kind says what happened and names the book; the closing ones give
// the reason and send to the reader's own requests.
func TestRequestMailWording(t *testing.T) {
	w := newMailWorld(t)
	filer, voter := w.user("word-filer", ""), w.user("word-voter", "")
	w.appear(w.file("Оккульттрегер", "Алексей Сальников", filer))
	impossible := w.file("Град обреченный", "", filer, voter)
	if err := database.NotPossible(w.ctx, w.db, impossible.PublicID, w.mod, models.ReasonNoEbook, ""); err != nil {
		t.Fatal(err)
	}
	removed := w.file("Не книга вовсе", "", filer, voter)
	if err := database.Remove(w.ctx, w.db, removed.PublicID, w.mod, models.ReasonOther, "Это реклама магазина"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.mailer().RunOnce(w.ctx); err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, m := range w.smtp.sent() {
		p := parse(t, m)
		subjects = append(subjects, p.subject)
		switch {
		case strings.HasPrefix(p.subject, "Книга появилась"):
			if !strings.Contains(p.text, "«Оккульттрегер» — Алексей Сальников") {
				t.Errorf("the appeared mail: %q", p.text)
			}
		case strings.HasPrefix(p.subject, "Не получится купить"):
			if !strings.Contains(p.text, "Электронной версии нет.") || !strings.Contains(p.text, projectURL+"/requests/mine") {
				t.Errorf("the not possible mail: %q", p.text)
			}
		case strings.HasPrefix(p.subject, "Заявка снята"):
			if m.to != w.address(filer) || !strings.Contains(p.text, "Это реклама магазина") {
				t.Errorf("the removed mail to %s: %q", m.to, p.text)
			}
		}
	}
	want := map[string]int{"Книга появилась: «Оккульттрегер»": 1, "Не получится купить: «Град обреченный»": 2,
		"Заявка снята: «Не книга вовсе»": 1}
	got := map[string]int{}
	for _, s := range subjects {
		got[s]++
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("subjects %v, want %v", got, want)
	}
}

// A refused send is retried later, not lost and not marked sent.
func TestRequestMailRetriesAFailedSend(t *testing.T) {
	w := newMailWorld(t)
	filer := w.user("retry-filer", "")
	w.appear(w.file("Заявка с отказом сервера", "", filer))
	w.smtp.refuseRcpt.Store(true)
	res, err := w.mailer().RunOnce(w.ctx)
	if err != nil || res.Failed != 1 || res.Sent != 0 {
		t.Fatalf("a refused send: %+v, %v", res, err)
	}
	var attempts int
	var later bool
	if _, err := w.db.QueryOne(pg.Scan(&attempts, &later), `SELECT attempt_count, next_attempt_at > now()
		FROM book_request_mail`); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !later || w.unsent() != 1 {
		t.Errorf("after the refusal: %d attempts, retry later %v, %d unsent", attempts, later, w.unsent())
	}
	if res, _ := w.mailer().RunOnce(w.ctx); res.Claimed != 0 {
		t.Errorf("the row was claimed again before its retry time: %+v", res)
	}
	for i := 1; i < 10; i++ {
		if got := retryAfter(i); got < firstRetry || got > maxRetry {
			t.Errorf("retry after attempt %d: %s", i, got)
		}
	}
}

// slowSend is how long the tests below pretend one send ran: past the claim's
// lease, within the longest send the mail package allows.
func slowSend(t *testing.T) time.Duration {
	t.Helper()
	d := (lease + email.LongestSend()) / 2
	if d <= lease || d >= email.LongestSend() {
		t.Fatalf("no send can outlast the claim lease %v within %v", lease, email.LongestSend())
	}
	return d
}

// blockFirstSend makes m's first send wait until the returned release is
// called; started is closed when it begins.
func blockFirstSend(t *testing.T, m *Mailer) (started <-chan struct{}, release func()) {
	t.Helper()
	begun, gate := make(chan struct{}), make(chan struct{})
	var first, once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	original := m.send
	m.send = func(to, lang, kind, title, author, reason, url string) error {
		first.Do(func() {
			close(begun)
			<-gate
		})
		return original(to, lang, kind, title, author, reason, url)
	}
	return begun, release
}

// age moves every unsent row's lease back by d, as if d had passed.
func (w *mailWorld) age(d time.Duration) {
	w.t.Helper()
	if _, err := w.db.Exec(`UPDATE book_request_mail
		SET lease_expires_at = lease_expires_at - ? * interval '1 microsecond'
		WHERE sent_at IS NULL AND lease_expires_at IS NOT NULL`, d.Microseconds()); err != nil {
		w.t.Fatal(err)
	}
}

// runAside runs m once in the background; wait returns its result.
func runAside(t *testing.T, ctx context.Context, m *Mailer) (wait func() Result) {
	t.Helper()
	type outcome struct {
		res Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := m.RunOnce(ctx)
		done <- outcome{res, err}
	}()
	return func() Result {
		o := <-done
		if o.err != nil {
			t.Fatal(o.err)
		}
		return o.res
	}
}

// awaitStart waits for a blocked send to begin.
func awaitStart(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the first mailer never began its send")
	}
}

// A send slower than the claim's lease, but within the longest send, keeps
// its row: a second mailer meanwhile does not send it again. (Ported from the
// Phase 4 review's TestReviewLeaseExpiresDuringSend.)
func TestRequestMailLeaseOutlivesASlowSend(t *testing.T) {
	w := newMailWorld(t)
	filer := w.user("slow-filer", "")
	w.appear(w.file("Медленный почтовый сервер", "", filer))
	first := w.mailer()
	started, release := blockFirstSend(t, first)
	wait := runAside(t, w.ctx, first)
	awaitStart(t, started)

	w.age(slowSend(t))
	res, err := w.mailer().RunOnce(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	firstRes := wait()

	if got := len(w.smtp.sent()); got != 1 {
		t.Errorf("one row reached the server %d times, want 1", got)
	}
	if res.Claimed != 0 || firstRes.Sent != 1 {
		t.Errorf("second mailer %+v, first %+v; want the first to keep and send the row", res, firstRes)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}

// A slow send early in a claimed batch does not let the later rows age out
// behind it: the first mailer keeps and sends its whole batch, and every row
// reaches the server once.
func TestRequestMailBatchOutlivesASlowSend(t *testing.T) {
	w := newMailWorld(t)
	filer, voter := w.user("batch-filer", ""), w.user("batch-voter", "")
	w.appear(w.file("Пачка за медленной отправкой", "", filer, voter))
	first := w.mailer()
	started, release := blockFirstSend(t, first)
	wait := runAside(t, w.ctx, first)
	awaitStart(t, started)

	w.age(slowSend(t))
	second, err := w.mailer().RunOnce(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	firstRes := wait()
	if second.Claimed != 0 || firstRes.Sent != 2 || firstRes.Lost != 0 {
		t.Errorf("second mailer %+v, first %+v; want the first to keep its whole batch", second, firstRes)
	}

	per := map[string]int{}
	for _, m := range w.smtp.sent() {
		per[m.to]++
	}
	if len(per) != 2 || per[w.address(filer)] != 1 || per[w.address(voter)] != 1 {
		t.Errorf("messages per reader %v, want one each for the filer and the voter", per)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}
