package email

import (
	"errors"
	"strings"
	"testing"
)

// Every request email, in both languages, names the book in its subject and
// its message and has every part the template shows.
func TestRequestNoticesAreComplete(t *testing.T) {
	setConfig(t, map[string]string{"email.language": "ru"})
	for _, lang := range []string{LanguageRU, LanguageEN} {
		for _, kind := range []string{KindRequestAppeared, KindRequestNotPossible, KindRequestRemoved} {
			data, err := requestNotice("reader@example.test", lang, kind, "Оккульттрегер", "Алексей Сальников",
				"Причина-текст", "https://books.test/x")
			if err != nil {
				t.Fatalf("%s %s: %v", lang, kind, err)
			}
			for name, value := range map[string]string{"subject": data.Subject, "title": data.Title,
				"message": data.Message, "button": data.Button, "thanks": data.Thanks,
				"link fallback": data.LinkFallback, "footer": data.Footer} {
				if strings.TrimSpace(value) == "" {
					t.Errorf("%s %s: no %s", lang, kind, name)
				}
				if strings.Contains(value, "%!") {
					t.Errorf("%s %s: a broken format in the %s: %q", lang, kind, name, value)
				}
			}
			if !strings.Contains(data.Subject, "Оккульттрегер") || !strings.Contains(data.Message, "Оккульттрегер") ||
				!strings.Contains(data.Message, "Алексей Сальников") {
				t.Errorf("%s %s does not name the book: %q / %q", lang, kind, data.Subject, data.Message)
			}
			if wantReason := kind != KindRequestAppeared; strings.Contains(data.Message, "Причина-текст") != wantReason {
				t.Errorf("%s %s: reason in %q", lang, kind, data.Message)
			}
			if data.Warning != "" {
				t.Errorf("%s %s carries a caution: %q", lang, kind, data.Warning)
			}
			if data.URL != "https://books.test/x" || data.Email != "reader@example.test" {
				t.Errorf("%s %s: url %q, to %q", lang, kind, data.URL, data.Email)
			}
		}
	}
	if _, err := requestNotice("a@b.test", "ru", "request_unknown", "t", "", "", "u"); !errors.Is(err, ErrUnknownNoticeKind) {
		t.Errorf("an unknown kind: %v", err)
	}
}

// The reader's language when the emails have it, else the configured one.
func TestRequestNoticeLanguage(t *testing.T) {
	setConfig(t, map[string]string{"email.language": "ru"})
	padded := " EN\t" // a stored language is trimmed and lowercased
	for lang, want := range map[string]string{"en": "Your book is here: “Т”", padded: "Your book is here: “Т”",
		"ru": "Книга появилась: «Т»", "": "Книга появилась: «Т»", "de": "Книга появилась: «Т»"} {
		data, err := requestNotice("a@b.test", lang, KindRequestAppeared, "Т", "", "", "u")
		if err != nil || data.Subject != want {
			t.Errorf("language %q: %q, %v; want %q", lang, data.Subject, err, want)
		}
	}
	if got := RequestReasonPhrase("en", "region"); !strings.HasPrefix(got, "It isn't sold") {
		t.Errorf("an English reason: %q", got)
	}
	if got := RequestReasonPhrase("", "no_ebook"); !strings.HasPrefix(got, "Электронной версии") {
		t.Errorf("the configured language's reason: %q", got)
	}
	if got := RequestReasonPhrase("ru", "other"); got != "" {
		t.Errorf("other has no phrase of its own: %q", got)
	}
}
