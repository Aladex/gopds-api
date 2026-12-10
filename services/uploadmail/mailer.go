// Package uploadmail sends the upload decision mails from their outbox
// (book_upload_mail; plan 2026-12-09-user-uploads, Task 7.4).
//
// A verdict or an approval outcome writes one outbox row in the statement
// that decides. The mailer claims due rows under a lease, renews each row's
// lease past the longest send right before sending it, reads the upload and
// its uploader again, and sends only if the mail still applies: the upload
// still has the decided status and its uploader exists and is active. A mail
// that no longer applies is marked sent without a word to the mail server. A
// failed send is retried with a growing delay, five attempts in all.
//
// The shape is requestmail's; the two stay separate packages because their
// outboxes, rules and wording differ (the request mailer caps mails per
// reader a day, this one sends one mail per decision).
package uploadmail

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
	// maxReasonRunes bounds the reason a mail quotes (the verdict route's
	// own limit).
	maxReasonRunes = 1000
)

// errorClassSMTP is the lease failure class of a send the server refused or
// never took.
const errorClassSMTP = "smtp"

// Sender sends one decision mail; email.SendUploadDecision in production.
type Sender func(to, lang, kind, title, reason, url string) error

// Mailer drains the upload decision outbox.
type Mailer struct {
	db         *pg.DB
	cfg        *config.UploadsConfig
	projectURL string
	send       Sender
	owner      string

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// New builds a mailer that sends through email.SendUploadDecision and links
// to projectURL.
func New(db *pg.DB, cfg *config.UploadsConfig, projectURL string) *Mailer {
	return &Mailer{db: db, cfg: cfg, projectURL: strings.TrimRight(projectURL, "/"), send: email.SendUploadDecision,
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

// Start runs the mailer until Stop, while uploads are on.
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
				logging.Errorf("upload mailer: run failed: %v", err)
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
	rows, err := database.ClaimUploadMail(ctx, m.db, m.owner,
		database.LeaseClaimOptions{Limit: claimLimit, Lease: lease, MaxAttempts: maxAttempts})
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
		held, err := database.RenewUploadMailLeases(ctx, m.db, m.owner, ids[i:], sendLease())
		if err != nil {
			return res, err
		}
		if !held[rows[i].ID] {
			logging.Warnf("upload mailer: mail %d was taken by another mailer before its turn", rows[i].ID)
			res.Lost++
			continue
		}
		m.deliver(ctx, &rows[i], &res)
	}
	return res, nil
}

// deliver re-reads one row's context and sends it, skips it, or schedules
// its retry.
func (m *Mailer) deliver(ctx context.Context, row *models.UploadMail, res *Result) {
	mc, err := database.GetUploadMailContext(ctx, m.db, row)
	if err != nil {
		logging.Errorf("upload mailer: mail %d: %v", row.ID, err)
		m.fail(ctx, row, res)
		return
	}
	if !mc.Applies {
		if markErr := database.MarkUploadMailSent(ctx, m.db, row.ID, m.owner); markErr != nil {
			logging.Warnf("upload mailer: skipping mail %d: %v", row.ID, markErr)
			return
		}
		res.Skipped++
		return
	}
	err = m.send(mc.Email, readerLanguage(mc.InterfaceLang), kindName(row.Kind), titleOf(mc.Upload),
		reasonOf(mc.Upload), m.url(row.Kind, mc.Upload))
	if err != nil {
		logging.Warnf("upload mailer: mail %d not sent: %s", row.ID, email.FailureClass(err))
		m.fail(ctx, row, res)
		return
	}
	if err := database.MarkUploadMailSent(ctx, m.db, row.ID, m.owner); err != nil {
		// Sent, but the lease ran out first; another mailer may send it
		// again (bounded at-least-once, accepted by the plan).
		logging.Warnf("upload mailer: mail %d sent but not marked: %v", row.ID, err)
	}
	res.Sent++
}

// fail gives the row back with its retry delay.
func (m *Mailer) fail(ctx context.Context, row *models.UploadMail, res *Result) {
	res.Failed++
	last, err := database.FailUploadMail(ctx, m.db, row.ID, m.owner, database.LeaseFailure{
		ErrorClass: errorClassSMTP, RetryAfter: retryAfter(row.AttemptCount), MaxAttempts: maxAttempts})
	if err != nil {
		logging.Warnf("upload mailer: scheduling the retry of mail %d: %v", row.ID, err)
		return
	}
	if last {
		logging.Errorf("upload mailer: mail %d failed its last attempt and stays unsent", row.ID)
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

// readerLanguage is the uploader's interface language when the emails are
// written in it, else "" for the configured one.
func readerLanguage(lang string) string {
	if lang == email.LanguageRU || lang == email.LanguageEN {
		return lang
	}
	return ""
}

func kindName(kind models.UploadMailKind) string {
	switch kind {
	case models.UploadMailApproved:
		return email.KindUploadApproved
	case models.UploadMailRejected:
		return email.KindUploadRejected
	case models.UploadMailDuplicate:
		return email.KindUploadDuplicate
	}
	return string(kind)
}

// titleOf is the title the uploader knows the book by: the one it was
// published or decided under, else the file's name. One line, no control
// characters.
func titleOf(up *models.Upload) string {
	for _, meta := range []*models.UploadMetadata{up.FinalMeta, up.EditedMeta, up.ExtractedMeta} {
		if meta != nil {
			if t := requesttext.OneLine(meta.Title); t != "" {
				return t
			}
		}
	}
	return requesttext.OneLine(up.OriginalName)
}

// reasonOf is the moderator's reason, without control characters.
func reasonOf(up *models.Upload) string {
	if up.DecisionReason == nil {
		return ""
	}
	text, err := requesttext.Note(*up.DecisionReason, maxReasonRunes)
	if err != nil {
		return ""
	}
	return text
}

// url is where the mail's button goes: the catalog book of an accepted or
// duplicate upload, the uploader's uploads otherwise. Built here, never
// from stored text.
func (m *Mailer) url(kind models.UploadMailKind, up *models.Upload) string {
	if kind != models.UploadMailRejected && up.CatalogBookID != nil {
		return fmt.Sprintf("%s/books/book/%d", m.projectURL, *up.CatalogBookID)
	}
	return m.projectURL + "/uploads"
}
