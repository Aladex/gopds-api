package email

import (
	"errors"
	"fmt"
	"strings"
)

// The upload decision emails (plan 2026-12-09-user-uploads, Task 7.4): an
// uploaded book was accepted, was already in the library, or was not
// accepted. They share the request emails' language rule, quotation marks
// and reason label and go through the same notification template; the title
// and the reason are plain text the template escapes. The wording sits apart
// from the request emails so neither feature's text changes with the other.

// The kinds of upload decision email.
const (
	KindUploadApproved  = "upload_approved"
	KindUploadRejected  = "upload_rejected"
	KindUploadDuplicate = "upload_duplicate"
)

// ErrUnknownUploadKind is an upload email kind this package does not write.
var ErrUnknownUploadKind = errors.New("email: unknown upload decision kind")

// The button and the signature the upload and the request emails share.
const (
	openBookRU = "Открыть книгу"
	openBookEN = "Open the book"
	thanksRU   = "С уважением, команда %s"
	thanksEN   = "Best regards, the %s team"
)

// uploadWording is one kind of upload email in one language. subject,
// message and footer are formats over the quoted title (%[1]s) and the
// product name (%[2]s); mine says the button leads to the uploader's
// uploads rather than to the book.
type uploadWording struct {
	subject, title, message string
	mine                    bool
}

// uploadLanguageParts are the parts of an upload email that depend only on
// the language.
type uploadLanguageParts struct {
	openBook, myUploads, thanks, footer, linkFallback string
	kinds                                             map[string]uploadWording
}

var uploadWordings = map[string]uploadLanguageParts{
	LanguageRU: {openBook: openBookRU, myUploads: "Мои загрузки", thanks: thanksRU,
		footer:       "Вы получили это письмо, потому что загрузили эту книгу на %[2]s.",
		linkFallback: linkFallbackRU,
		kinds: map[string]uploadWording{
			KindUploadApproved: {subject: "Книга принята: %[1]s", title: "Вашу книгу приняли",
				message: "%[1]s теперь в библиотеке. Спасибо!"},
			KindUploadDuplicate: {subject: "Книга уже есть: %[1]s", title: "Эта книга уже есть в библиотеке",
				message: "%[1]s уже есть в библиотеке, поэтому второй экземпляр не добавлен. Спасибо!"},
			KindUploadRejected: {subject: "Книгу не приняли: %[1]s", title: "Вашу книгу не приняли",
				message: "Модератор не принял %[1]s.", mine: true},
		}},
	LanguageEN: {openBook: openBookEN, myUploads: "My uploads", thanks: thanksEN,
		footer:       "You received this email because you uploaded this book to %[2]s.",
		linkFallback: linkFallbackEN,
		kinds: map[string]uploadWording{
			KindUploadApproved: {subject: "Your book was accepted: %[1]s", title: "Your book was accepted",
				message: "%[1]s is now in the library. Thank you!"},
			KindUploadDuplicate: {subject: "This book is already here: %[1]s",
				title:   "This book is already in the library",
				message: "%[1]s is already in the library, so a second copy was not added. Thank you!"},
			KindUploadRejected: {subject: "Your book was not accepted: %[1]s", title: "Your book was not accepted",
				message: "A moderator did not accept %[1]s.", mine: true},
		}},
}

// uploadNotice composes one upload decision email. The reason of a rejection
// follows the message as plain text, which the template escapes.
func uploadNotice(to, lang, kind, title, reason, url string) (*SendType, error) {
	lang = noticeLanguage(lang)
	parts := uploadWordings[lang]
	w, ok := parts.kinds[kind]
	if !ok {
		return nil, ErrUnknownUploadKind
	}
	product := productName()
	quoted := quotedTitle(lang, title)
	button := parts.openBook
	if w.mine {
		button = parts.myUploads
	}
	wording := texts{Subject: fmt.Sprintf(w.subject, quoted, product), Title: w.title,
		Message: fmt.Sprintf(w.message, quoted, product), Button: button,
		Thanks: fmt.Sprintf(parts.thanks, product), LinkFallback: parts.linkFallback,
		Footer: fmt.Sprintf(parts.footer, quoted, product)}
	if reason = strings.TrimSpace(reason); kind == KindUploadRejected && reason != "" {
		wording.Message += " " + reasonLabel[lang] + reason
	}
	data := &SendType{Email: to, URL: url}
	wording.apply(data)
	return data, nil
}

// SendUploadDecision mails one upload decision to its uploader. lang is the
// uploader's interface language, or anything else for the configured one;
// url is built by the caller from the project's own address.
func SendUploadDecision(to, lang, kind, title, reason, url string) error {
	data, err := uploadNotice(to, lang, kind, title, reason, url)
	if err != nil {
		return err
	}
	return sendEmail(data, notificationTemplate)
}
