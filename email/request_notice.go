package email

import (
	"errors"
	"fmt"
	"net/smtp"
	"strings"
)

// The book request emails («Мам, купи», plan 2026-12-09-mom-buy, Task 4.3):
// a requested book appeared, it cannot be bought, or a request was removed.
// They go through the one notification template like the account emails;
// the title, the author and the reason are plain text the template escapes.

// The kinds of request email.
const (
	KindRequestAppeared    = "request_appeared"
	KindRequestNotPossible = "request_not_possible"
	KindRequestRemoved     = "request_removed"
)

// ErrUnknownNoticeKind is a request email kind this package does not write.
var ErrUnknownNoticeKind = errors.New("email: unknown request notice kind")

// noticeLanguage is the reader's language when it is one the emails are
// written in, else the configured one.
func noticeLanguage(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == LanguageRU || lang == LanguageEN {
		return lang
	}
	return language()
}

// quotedTitle puts a title in the language's quotation marks.
func quotedTitle(lang, title string) string {
	if lang == LanguageEN {
		return "“" + title + "”"
	}
	return "«" + title + "»"
}

// bookLine names a book in a sentence: «Title» — Author, or «Title».
func bookLine(lang, title, author string) string {
	if author == "" {
		return quotedTitle(lang, title)
	}
	return quotedTitle(lang, title) + " — " + author
}

// The footers of the emails to every voter.
const (
	footerWaitingRU = "Вы получили это письмо, потому что ждали эту книгу на %[3]s."
	footerWaitingEN = "You received this email because you were waiting for this book on %[3]s."
)

// noticeWording is one kind of request email in one language. subject,
// message and footer are formats over the quoted title (%[1]s), the book
// line (%[2]s) and the product name (%[3]s); mine says whether the button
// leads to the reader's requests rather than to the book.
type noticeWording struct {
	subject, title, message, footer string
	mine                            bool
}

// noticeLanguageParts are the parts of a request email that depend only on
// the language.
type noticeLanguageParts struct {
	openBook, myRequests, thanks, linkFallback string
	kinds                                      map[string]noticeWording
}

// requestWordings is every request email in both languages. The subject
// names the book, so a reader sees which request it is about before opening
// it.
var requestWordings = map[string]noticeLanguageParts{
	LanguageRU: {openBook: "Открыть книгу", myRequests: "Мои заявки", thanks: "С уважением, команда %s",
		linkFallback: linkFallbackRU, kinds: map[string]noticeWording{
			KindRequestAppeared: {subject: "Книга появилась: %[1]s", title: "Книга, которую вы ждали, появилась",
				message: "Теперь в библиотеке: %[2]s.",
				footer:  footerWaitingRU},
			KindRequestNotPossible: {subject: "Не получится купить: %[1]s", title: "Эту книгу не получится купить",
				message: "Заявку на %[2]s закрыли: купить электронную версию не получится.",
				footer:  footerWaitingRU, mine: true},
			KindRequestRemoved: {subject: "Заявка снята: %[1]s", title: "Вашу заявку сняли",
				message: "Модератор снял вашу заявку на %[2]s.",
				footer:  "Вы получили это письмо, потому что оставили эту заявку на %[3]s.", mine: true},
		}},
	LanguageEN: {openBook: "Open the book", myRequests: "My requests", thanks: "Best regards, the %s team",
		linkFallback: linkFallbackEN, kinds: map[string]noticeWording{
			KindRequestAppeared: {subject: "Your book is here: %[1]s", title: "The book you were waiting for is here",
				message: "Now in the library: %[2]s.",
				footer:  footerWaitingEN},
			KindRequestNotPossible: {subject: "We can't buy %[1]s", title: "This book can't be bought",
				message: "The request for %[2]s was closed: the ebook can't be bought.",
				footer:  footerWaitingEN, mine: true},
			KindRequestRemoved: {subject: "Your request was removed: %[1]s", title: "Your request was removed",
				message: "A moderator removed your request for %[2]s.",
				footer:  "You received this email because you filed this request on %[3]s.", mine: true},
		}},
}

// requestTexts is the wording of one request email.
func requestTexts(lang, kind, title, author, product string) (texts, bool) {
	parts, ok := requestWordings[lang]
	if !ok {
		return texts{}, false
	}
	w, ok := parts.kinds[kind]
	if !ok {
		return texts{}, false
	}
	quoted, book := quotedTitle(lang, title), bookLine(lang, title, author)
	button := parts.openBook
	if w.mine {
		button = parts.myRequests
	}
	return texts{Subject: fmt.Sprintf(w.subject, quoted, book, product), Title: w.title,
		Message: fmt.Sprintf(w.message, quoted, book, product), Button: button,
		Thanks: fmt.Sprintf(parts.thanks, product), LinkFallback: parts.linkFallback,
		Footer: fmt.Sprintf(w.footer, quoted, book, product)}, true
}

// reasonPhrases say each closing reason class in words, Russian then
// English, for a reason given without a text.
var reasonPhrases = map[string][2]string{
	"no_ebook":      {"Электронной версии нет.", "There is no ebook."},
	"region":        {"В нашем регионе её не продают.", "It isn't sold in our region."},
	"too_expensive": {"Слишком дорого.", "It costs too much."},
	"not_a_book":    {"Это не книга.", "This isn't a book."},
	"duplicate":     {"Такая заявка уже есть.", "The same request is already there."},
	"rude_or_ad":    {"Грубость или реклама.", "Rudeness or an ad."},
	"banned":        {"Эту книгу нельзя выкладывать.", "This book can't be published here."},
}

// RequestReasonPhrase says a closing reason class in the reader's language,
// or "" for a class without a phrase (other, which always has a text).
func RequestReasonPhrase(lang, class string) string {
	phrases, ok := reasonPhrases[class]
	if !ok {
		return ""
	}
	if noticeLanguage(lang) == LanguageEN {
		return phrases[1]
	}
	return phrases[0]
}

// reasonLabel introduces the reason of a closing email.
var reasonLabel = map[string]string{LanguageRU: "Причина: ", LanguageEN: "Reason: "}

// requestNotice composes one request email. The reason of a closing email
// follows the message as plain text, which the template escapes.
func requestNotice(to, lang, kind, title, author, reason, url string) (*SendType, error) {
	lang = noticeLanguage(lang)
	wording, ok := requestTexts(lang, kind, title, author, productName())
	if !ok {
		return nil, ErrUnknownNoticeKind
	}
	if reason = strings.TrimSpace(reason); kind != KindRequestAppeared && reason != "" {
		wording.Message += " " + reasonLabel[lang] + reason
	}
	data := &SendType{Email: to, URL: url}
	wording.apply(data)
	return data, nil
}

// SendRequestNotice mails one request outcome to one reader. lang is the
// reader's interface language, or anything else for the configured one;
// url is built by the caller from the project's own address.
func SendRequestNotice(to, lang, kind, title, author, reason, url string) error {
	data, err := requestNotice(to, lang, kind, title, author, reason, url)
	if err != nil {
		return err
	}
	return sendEmail(data, notificationTemplate)
}

// UseMailConnection points every send at dial until the returned function
// restores the previous connection. For tests of other packages that need a
// mail server of their own.
func UseMailConnection(dial func() (*smtp.Client, error)) (restore func()) {
	previous := mailConnection
	mailConnection = dial
	return func() { mailConnection = previous }
}
