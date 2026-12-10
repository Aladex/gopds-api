// Package requestmail sends the book request mails from their outbox
// (book_request_mail; plan 2026-12-09-mom-buy, Task 4.3).
//
// A close writes one outbox row per reader in the transaction that decides.
// The mailer claims due rows under a lease, at most MailPerUserPerDay per
// reader a day, reads the request and the reader again, and sends only if the
// mail still applies: the request still has the status the mail reports, the
// reader is active and still votes (for a removed request, is its filer and
// still votes). A mail that no longer applies is marked sent without a word
// to the mail server. A failed send is retried with a growing delay, five
// attempts in all.
package requestmail

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/email"
	"gopds-api/internal/requesttext"
	"gopds-api/logging"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

const (
	// lease is how long a claimed row stays this mailer's until its turn;
	// each row's lease is renewed to sendLease just before it is sent.
	lease = 2 * time.Minute
	// sendLeaseMargin is the room a send lease leaves past the longest send,
	// for re-reading the row before and marking it sent after.
	sendLeaseMargin = time.Minute
	// claimLimit is the rows one claim takes.
	claimLimit = 20
	// maxAttempts is the sends a row gets.
	maxAttempts = 5
	// poll is how often the mailer looks for due rows.
	poll = 30 * time.Second

	firstRetry = time.Minute
	maxRetry   = time.Hour
	// maxReasonRunes bounds the reason a mail quotes.
	maxReasonRunes = 1000
)

// errorClassSMTP is the lease failure class of a send the server refused or
// never took.
const errorClassSMTP = "smtp"

// Sender sends one request mail; email.SendRequestNotice in production.
type Sender func(to, lang, kind, title, author, reason, url string) error

// Mailer drains the request outbox.
type Mailer struct {
	db         *pg.DB
	cfg        *config.RequestsConfig
	projectURL string
	send       Sender
	owner      string

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// New builds a mailer that sends through email.SendRequestNotice and links
// to projectURL.
func New(db *pg.DB, cfg *config.RequestsConfig, projectURL string) *Mailer {
	return &Mailer{db: db, cfg: cfg, projectURL: strings.TrimRight(projectURL, "/"), send: email.SendRequestNotice,
		owner: database.NewLeaseOwner()}
}

// sendLease is the lease a row holds from its renewal to its mark: longer
// than any send the mail package lets run.
func sendLease() time.Duration { return email.LongestSend() + sendLeaseMargin }

// Result counts what one run did with the rows it claimed. Lost rows were
// claimed by another mailer while they waited their turn; they are its now.
type Result struct {
	Claimed, Sent, Skipped, Failed, Lost int
}

// Start runs the mailer until Stop, while requests are on.
func (m *Mailer) Start(ctx context.Context) {
	if !m.cfg.Enabled() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return
	}
	ctx, m.cancel = context.WithCancel(ctx)
	m.done = make(chan struct{})
	go func() {
		defer close(m.done)
		for {
			if _, err := m.RunOnce(ctx); err != nil && ctx.Err() == nil {
				logging.Errorf("request mailer: run failed: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(poll):
			}
		}
	}()
}

// Stop ends the mailer and waits for the run in progress.
func (m *Mailer) Stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel = nil
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// RunOnce claims the due rows and handles each.
func (m *Mailer) RunOnce(ctx context.Context) (Result, error) {
	rows, err := database.ClaimRequestMail(ctx, m.db, m.owner,
		database.LeaseClaimOptions{Limit: claimLimit, Lease: lease, MaxAttempts: maxAttempts}, m.cfg.MailPerUserPerDay)
	if err != nil {
		return Result{}, err
	}
	res := Result{Claimed: len(rows)}
	ids := make([]int64, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	for i := range rows {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		// Renew this row and the ones still waiting behind it, so neither
		// this send nor the sends before a row can outlast its lease.
		held, err := database.RenewRequestMailLeases(ctx, m.db, m.owner, ids[i:], sendLease())
		if err != nil {
			return res, err
		}
		if !held[rows[i].ID] {
			logging.Warnf("request mailer: mail %d was taken by another mailer before its turn", rows[i].ID)
			res.Lost++
			continue
		}
		m.deliver(ctx, &rows[i], &res)
	}
	return res, nil
}

// deliver re-reads one row's context and sends it, skips it, or schedules
// its retry.
func (m *Mailer) deliver(ctx context.Context, row *models.RequestMail, res *Result) {
	mc, err := database.GetRequestMailContext(ctx, m.db, row)
	if err != nil {
		logging.Errorf("request mailer: mail %d: %v", row.ID, err)
		m.fail(ctx, row, res)
		return
	}
	if !mc.Applies {
		if markErr := database.MarkRequestMailSent(ctx, m.db, row.ID, m.owner); markErr != nil {
			logging.Warnf("request mailer: skipping mail %d: %v", row.ID, markErr)
			return
		}
		res.Skipped++
		return
	}
	lang := readerLanguage(mc.InterfaceLang)
	err = m.send(mc.Email, lang, kindName(row.Kind), requesttext.OneLine(mc.Title), requesttext.OneLine(mc.Author),
		reasonOf(mc, lang), m.url(row.Kind, mc))
	if err != nil {
		logging.Warnf("request mailer: mail %d not sent: %s", row.ID, email.FailureClass(err))
		m.fail(ctx, row, res)
		return
	}
	if err := database.MarkRequestMailSent(ctx, m.db, row.ID, m.owner); err != nil {
		// Sent, but the lease ran out first. The lease was renewed past the
		// longest send just before it, so this needs the process to stall
		// longer than that lease after the send began; another mailer may
		// then send it again.
		logging.Warnf("request mailer: mail %d sent but not marked: %v", row.ID, err)
	}
	res.Sent++
}

// fail gives the row back with its retry delay.
func (m *Mailer) fail(ctx context.Context, row *models.RequestMail, res *Result) {
	res.Failed++
	last, err := database.FailRequestMail(ctx, m.db, row.ID, m.owner, database.LeaseFailure{
		ErrorClass: errorClassSMTP, RetryAfter: retryAfter(row.AttemptCount), MaxAttempts: maxAttempts})
	if err != nil {
		logging.Warnf("request mailer: scheduling the retry of mail %d: %v", row.ID, err)
		return
	}
	if last {
		logging.Errorf("request mailer: mail %d failed its last attempt and stays unsent", row.ID)
	}
}

// retryAfter doubles from a minute up to an hour.
func retryAfter(attempts int) time.Duration {
	d := firstRetry
	for i := 1; i < attempts && d < maxRetry; i++ {
		d *= 2
	}
	return min(d, maxRetry)
}

// readerLanguage is the reader's interface language when the emails are
// written in it, else "" for the configured one.
func readerLanguage(lang string) string {
	if lang == email.LanguageRU || lang == email.LanguageEN {
		return lang
	}
	return ""
}

func kindName(kind models.RequestMailKind) string {
	switch kind {
	case models.RequestMailAppeared:
		return email.KindRequestAppeared
	case models.RequestMailNotPossible:
		return email.KindRequestNotPossible
	case models.RequestMailRemoved:
		return email.KindRequestRemoved
	}
	return string(kind)
}

// reasonOf is the reason a closing mail quotes: the moderator's text, or the
// class in words.
func reasonOf(mc *database.RequestMailContext, lang string) string {
	if mc.ReasonText != nil {
		if text, err := requesttext.Note(*mc.ReasonText, maxReasonRunes); err == nil && text != "" {
			return text
		}
	}
	if mc.ReasonClass != nil {
		return email.RequestReasonPhrase(lang, string(*mc.ReasonClass))
	}
	return ""
}

// url is where the mail's button goes: the book of an appeared request, the
// reader's own requests otherwise. Built here, never from stored text.
func (m *Mailer) url(kind models.RequestMailKind, mc *database.RequestMailContext) string {
	if kind == models.RequestMailAppeared && mc.BookID != nil {
		return fmt.Sprintf("%s/books/book/%d", m.projectURL, *mc.BookID)
	}
	return m.projectURL + "/requests/mine"
}
