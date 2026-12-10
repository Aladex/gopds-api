package uploadmail

import (
	"bufio"
	"context"
	"crypto/sha256"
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
	"gopds-api/internal/scanfixture"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
	"github.com/spf13/viper"
)

// The SMTP test server and the message parser are requestmail's test
// helpers, copied: a test file of another package cannot be imported.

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
	cfg  config.UploadsConfig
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
		cfg: config.UploadsConfig{Audience: config.UploadsAudienceEveryone}}
	w.mod = w.user("mail-mod", "")
	if _, err := db.Exec(`UPDATE auth_user SET is_moderator = true WHERE id = ?`, w.mod); err != nil {
		t.Fatal(err)
	}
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

// pending is a sent upload of uploader's waiting for a verdict.
func (w *mailWorld) pending(uploader int64, title string) *models.Upload {
	w.t.Helper()
	sha := sha256.Sum256([]byte(uuid.NewString()))
	meta := models.UploadMetadata{Title: title, Lang: "ru", Genres: []string{"sf"}}
	up := &models.Upload{}
	if _, err := w.db.QueryOne(up, `INSERT INTO book_upload (uploader_id, status, original_name, kind, original_size,
			original_sha256, original_md5, converted_gen, sent_gen, sent_sha256, extracted_meta, edited_meta,
			final_meta, similar_books, sent_at)
		VALUES (?0, 'pending', 'book.epub', 'epub', 10, ?1, 'md5', nextval('book_upload_generation_seq'),
			nextval('book_upload_generation_seq'), ?1, ?2, ?2, ?2, '[]', now())
		RETURNING *`, uploader, sha[:], &meta); err != nil {
		w.t.Fatal(err)
	}
	return up
}

func (w *mailWorld) reject(up *models.Upload, reason string) {
	w.t.Helper()
	if err := database.Decide(w.ctx, w.db, up.ID, w.mod, database.Verdict{Reason: reason}); err != nil {
		w.t.Fatal(err)
	}
}

var books atomic.Int64

// approve publishes the upload as a new catalog book, or as a duplicate of
// one, and returns the book.
func (w *mailWorld) approve(up *models.Upload, status models.UploadStatus) int64 {
	w.t.Helper()
	if err := database.Decide(w.ctx, w.db, up.ID, w.mod, database.Verdict{Approve: true}); err != nil {
		w.t.Fatal(err)
	}
	id := 1_800_000_000 + books.Add(1)
	if _, err := w.db.Exec(`INSERT INTO opds_catalog_book
		(id, filename, path, format, registerdate, docdate, lang, title, annotation, approved, duplicate_hidden)
		VALUES (?, ?, 'lib.zip', 'fb2', now(), '', 'ru', 'книга', '', true, false)`,
		id, fmt.Sprintf("%d.fb2", id)); err != nil {
		w.t.Fatal(err)
	}
	out := database.ApprovalOutcome{Status: status, CatalogBookID: &id}
	if status == models.UploadApproved {
		sum := sha256.Sum256([]byte("archive"))
		out.ArchiveSHA256 = sum[:]
	}
	if err := database.FinishApproval(w.ctx, w.db, up.ID, out); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *mailWorld) mailer() *Mailer { return New(w.db, &w.cfg, projectURL+"/") }

func (w *mailWorld) unsent() int {
	w.t.Helper()
	var n int
	if _, err := w.db.QueryOne(pg.Scan(&n), `SELECT count(*) FROM book_upload_mail WHERE sent_at IS NULL`); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *mailWorld) run() Result {
	w.t.Helper()
	res, err := w.mailer().RunOnce(w.ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

// The title and the reason are text in the HTML part, never markup.
func TestUploadMailEscapes(t *testing.T) {
	w := newMailWorld(t)
	uploader := w.user("escape", "")
	w.reject(w.pending(uploader, "<script>alert(1)</script>\x07"), `"><img src=x onerror=alert(3)>`)
	w.run()
	sent := w.smtp.sent()
	if len(sent) != 1 {
		t.Fatalf("%d mails sent, want 1", len(sent))
	}
	m := parse(t, sent[0])
	for _, raw := range []string{"<script>", "<img", `"><`, "\x07"} {
		if strings.Contains(m.html, raw) {
			t.Errorf("the HTML part carries %q unescaped", raw)
		}
	}
	for _, escaped := range []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;img", "onerror=alert(3)"} {
		if !strings.Contains(m.html, escaped) {
			t.Errorf("the HTML part lacks %q: the text did not arrive escaped", escaped)
		}
	}
	if !strings.Contains(m.text, `"><img src=x onerror=alert(3)>`) {
		t.Errorf("the text part lost the reason: %q", m.text)
	}
	if strings.Contains(m.subject, "\x07") {
		t.Errorf("a control character reached the subject: %q", m.subject)
	}
	if !strings.Contains(m.html, projectURL+"/uploads") {
		t.Errorf("a rejection does not link the uploads page: %s", m.text)
	}
}

// Two mailers race for one decision: the server takes one message, and a
// later run finds nothing to send.
func TestUploadMailOncePerDecision(t *testing.T) {
	w := newMailWorld(t)
	book := w.approve(w.pending(w.user("once", ""), "Одно письмо"), models.UploadApproved)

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
	sent := w.smtp.sent()
	if len(sent) != 1 {
		t.Fatalf("%d messages reached the server, want 1", len(sent))
	}
	if results[0].Sent+results[1].Sent != 1 || results[0].Claimed+results[1].Claimed != 1 {
		t.Errorf("results %+v", results)
	}
	if p := parse(t, sent[0]); !strings.Contains(p.html, fmt.Sprintf("%s/books/book/%d", projectURL, book)) {
		t.Errorf("the approval does not link the book: %s", p.text)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
	if res := w.run(); res.Claimed != 0 {
		t.Errorf("a later run: %+v", res)
	}
}

// The uploader's interface language wins; without one, the configured one.
func TestUploadMailUsesUserLanguage(t *testing.T) {
	w := newMailWorld(t)
	en, ru, none := w.user("lang-en", "en"), w.user("lang-ru", "ru"), w.user("lang-none", "")
	w.approve(w.pending(en, "English one"), models.UploadDuplicate)
	w.reject(w.pending(ru, "Русская"), "Плохой скан")
	w.approve(w.pending(none, "Без языка"), models.UploadApproved)
	if res := w.run(); res.Sent != 3 {
		t.Fatalf("result %+v, want 3 sent", res)
	}
	got := map[string]parsedMail{}
	for _, m := range w.smtp.sent() {
		got[m.to] = parse(t, m)
	}
	for _, c := range []struct {
		to                int64
		subject, contains string
	}{
		{en, "“English one”", "already"},
		{ru, "«Русская»", "Плохой скан"},
		{none, "«Без языка»", "библиотек"},
	} {
		m, ok := got[w.address(c.to)]
		if !ok {
			t.Errorf("no mail to %s", w.address(c.to))
			continue
		}
		if !strings.Contains(m.subject, c.subject) || !strings.Contains(m.text, c.contains) {
			t.Errorf("mail to %s: subject %q, text %q; want %q and %q", m.to, m.subject, m.text, c.subject,
				c.contains)
		}
	}
}

// A decision whose uploader is gone, or no longer active, or whose upload
// is no longer in the decided status, is marked done without a word to the
// server.
func TestUploadMailSkipsDeletedAccount(t *testing.T) {
	w := newMailWorld(t)
	gone, inactive, stays := w.user("gone", ""), w.user("inactive", ""), w.user("stays", "")
	w.reject(w.pending(gone, "Удалённый"), "Причина")
	w.reject(w.pending(inactive, "Неактивный"), "Причина")
	w.reject(w.pending(stays, "Остался"), "Причина")
	if _, err := w.db.Exec(`UPDATE book_upload SET uploader_id = NULL WHERE uploader_id = ?`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE auth_user SET active = false WHERE id = ?`, inactive); err != nil {
		t.Fatal(err)
	}
	res := w.run()
	sent := w.smtp.sent()
	if len(sent) != 1 || sent[0].to != w.address(stays) {
		var to []string
		for _, m := range sent {
			to = append(to, m.to)
		}
		t.Errorf("mails went to %v, want only %s", to, w.address(stays))
	}
	if res.Sent != 1 || res.Skipped != 2 {
		t.Errorf("result %+v, want 1 sent and 2 skipped", res)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}

// A refused send is retried later, not lost and not repeated at once.
func TestUploadMailRetriesARefusedSend(t *testing.T) {
	w := newMailWorld(t)
	w.reject(w.pending(w.user("refused", ""), "Отказ"), "Причина")
	w.smtp.refuseRcpt.Store(true)
	if res := w.run(); res.Failed != 1 || res.Sent != 0 {
		t.Fatalf("result %+v, want 1 failed", res)
	}
	var next time.Time
	if _, err := w.db.QueryOne(pg.Scan(&next), `SELECT next_attempt_at FROM book_upload_mail`); err != nil {
		t.Fatal(err)
	}
	if time.Until(next) < 30*time.Second {
		t.Errorf("the retry is due in %v, want about a minute", time.Until(next))
	}
	if n := w.unsent(); n != 1 {
		t.Errorf("%d rows unsent, want the refused one", n)
	}
}

// A mail whose kind is not the upload's status (none is written today, but
// the outbox does not forbid one) is skipped at send time, not mailed.
func TestUploadMailSkipsAMismatchedKind(t *testing.T) {
	w := newMailWorld(t)
	up := w.pending(w.user("mismatch", ""), "Не та весть")
	w.approve(up, models.UploadDuplicate)
	for _, kind := range []string{"approved", "rejected"} {
		if _, err := w.db.Exec(`INSERT INTO book_upload_mail (upload_id, kind) VALUES (?, ?)`, up.ID, kind); err != nil {
			t.Fatal(err)
		}
	}
	res := w.run()
	sent := w.smtp.sent()
	if len(sent) != 1 || !strings.Contains(parse(t, sent[0]).subject, "уже есть") {
		t.Errorf("%d mails sent, want the duplicate notice only", len(sent))
	}
	if res.Sent != 1 || res.Skipped != 2 {
		t.Errorf("result %+v, want 1 sent and 2 skipped", res)
	}
}

// slowSend is a send longer than the claim's lease but within the longest
// send, which only a renewed lease outlives.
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
	m.send = func(to, lang, kind, title, reason, url string) error {
		first.Do(func() {
			close(begun)
			<-gate
		})
		return original(to, lang, kind, title, reason, url)
	}
	return begun, release
}

// age moves every unsent row's lease back by d, as if d had passed.
func (w *mailWorld) age(d time.Duration) {
	w.t.Helper()
	if _, err := w.db.Exec(`UPDATE book_upload_mail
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
// its row: a second mailer meanwhile does not send it again. (Ported from
// requestmail's TestRequestMailLeaseOutlivesASlowSend.)
func TestUploadMailLeaseOutlivesASlowSend(t *testing.T) {
	w := newMailWorld(t)
	w.reject(w.pending(w.user("slow-uploader", ""), "Медленный почтовый сервер"), "Не та книга")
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

	if got := len(w.smtp.sent()); got != 1 {
		t.Errorf("one row reached the server %d times, want 1", got)
	}
	if second.Claimed != 0 || firstRes.Sent != 1 {
		t.Errorf("second mailer %+v, first %+v; want the first to keep and send the row", second, firstRes)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}

// A slow send early in a claimed batch does not let the later rows age out
// behind it: the first mailer keeps and sends its whole batch, and every row
// reaches the server once. (Ported from requestmail's
// TestRequestMailBatchOutlivesASlowSend and the phase 7 review's slow-batch
// control.)
func TestUploadMailBatchOutlivesASlowSend(t *testing.T) {
	w := newMailWorld(t)
	a, b := w.user("batch-a", ""), w.user("batch-b", "")
	w.reject(w.pending(a, "Пачка за медленной отправкой"), "Не та книга")
	w.reject(w.pending(b, "Вторая в пачке"), "Тоже не та")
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
	if len(per) != 2 || per[w.address(a)] != 1 || per[w.address(b)] != 1 {
		t.Errorf("messages per uploader %v, want one each", per)
	}
	if n := w.unsent(); n != 0 {
		t.Errorf("%d rows left unsent", n)
	}
}
