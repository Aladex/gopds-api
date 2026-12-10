// Package requesttext cleans what a reader types into a book request: the
// title, the author, a shop link, a comment and a complaint note. Everything
// is stripped of every control and format character (Unicode Cc and Cf),
// brought to NFC and bounded in runes. Nothing here
// trusts the text; it is rendered as text wherever it is shown.
package requesttext

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Errors of the cleaners. The API maps them to field codes.
var (
	ErrEmpty   = errors.New("empty after cleaning")
	ErrTooLong = errors.New("too long")
	ErrBadLink = errors.New("not an http or https link with a host")
)

// Bounds in runes, counted after cleaning.
const (
	MaxTitle   = 300
	MaxAuthor  = 200
	MaxLink    = 500
	MaxComment = 1000
)

// scrub drops every control (Cc) and format (Cf) character, then brings s to
// NFC: a format character dropped between a letter and its mark lets them
// compose. White space becomes a plain space, so words stay apart, except a
// line feed when keepLines is set, the one control character a comment or a
// note keeps. Every other format character goes too, zero-width joiners
// included: a request names a book in words, and no title needs an invisible
// character to be found.
func scrub(s string, keepLines bool) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' && keepLines:
			b.WriteRune('\n')
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.In(r, unicode.Cc, unicode.Cf), r == utf8.RuneError:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(b.String())
}

// line is s scrubbed to one line with single spaces between words.
func line(s string) string {
	return strings.Join(strings.Fields(scrub(s, false)), " ")
}

// OneLine is s with every control and format character dropped and its
// words on one line, single-spaced: how stored request text is quoted
// outside the site, in a mail.
func OneLine(s string) string { return line(s) }

func hasLetterOrDigit(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

func bounded(s string, limit int) (string, error) {
	if utf8.RuneCountInString(s) > limit {
		return "", ErrTooLong
	}
	return s, nil
}

// Title is the request's required title: one line holding a letter or a digit.
func Title(s string) (string, error) {
	t := line(s)
	if !hasLetterOrDigit(t) {
		return "", ErrEmpty
	}
	return bounded(t, MaxTitle)
}

// Author is the optional author line. A line without a letter or a digit
// names no one and comes back empty.
func Author(s string) (string, error) {
	a := line(s)
	if !hasLetterOrDigit(a) {
		return "", nil
	}
	return bounded(a, MaxAuthor)
}

// Link is the optional shop link: an absolute http or https URL with a host
// and no white space inside. The server never fetches it.
func Link(s string) (string, error) {
	l := strings.TrimSpace(scrub(s, false))
	if l == "" {
		return "", nil
	}
	if utf8.RuneCountInString(l) > MaxLink {
		return "", ErrTooLong
	}
	if strings.ContainsRune(l, ' ') {
		return "", ErrBadLink
	}
	u, err := url.Parse(l)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return "", ErrBadLink
	}
	return l, nil
}

// Comment is the optional comment: lines kept, each with single spaces, and
// at most one empty line in a row.
func Comment(s string) (string, error) {
	return multiline(s, MaxComment)
}

// Note is a short free text such as a complaint or a moderator's reason,
// cleaned as a comment and bounded by limit runes.
func Note(s string, limit int) (string, error) {
	return multiline(s, limit)
}

func multiline(s string, limit int) (string, error) {
	var lines []string
	blank := false
	for _, l := range strings.Split(scrub(s, true), "\n") {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			blank = len(lines) > 0
			continue
		}
		if blank {
			lines = append(lines, "")
			blank = false
		}
		lines = append(lines, l)
	}
	return bounded(strings.Join(lines, "\n"), limit)
}
