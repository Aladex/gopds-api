package requesttext

import (
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanStripsControls(t *testing.T) {
	got, err := Title("Книга\u202Eгилк\u0000")
	require.NoError(t, err)
	assert.Equal(t, "Книгагилк", got)

	for _, r := range []rune{'\u200E', '\u200F', '\u202A', '\u202B', '\u202C', '\u202D', '\u202E',
		'\u2066', '\u2067', '\u2068', '\u2069', '\u061C', '\uFEFF', '\u0007', '\u007F'} {
		got, err := Title("Ок" + string(r) + "но")
		require.NoError(t, err, "%U", r)
		assert.Equal(t, "Окно", got, "%U must be stripped", r)
	}
}

func TestCleanCollapsesWhiteSpace(t *testing.T) {
	got, err := Title("  Мастер \t и\n\nМаргарита  ")
	require.NoError(t, err)
	assert.Equal(t, "Мастер и Маргарита", got)

	got, err = Author(" Михаил\u00A0 Булгаков ")
	require.NoError(t, err)
	assert.Equal(t, "Михаил Булгаков", got)
}

func TestCleanBounds(t *testing.T) {
	_, err := Title(strings.Repeat("я", 301))
	assert.ErrorIs(t, err, ErrTooLong)
	got, err := Title(strings.Repeat("я", 300))
	require.NoError(t, err)
	assert.Equal(t, 300, len([]rune(got)))

	_, err = Title("   ")
	assert.ErrorIs(t, err, ErrEmpty)
	_, err = Title("…")
	assert.ErrorIs(t, err, ErrEmpty, "a title needs a letter or a digit")
	_, err = Title("\u202E\u0000")
	assert.ErrorIs(t, err, ErrEmpty)

	_, err = Author(strings.Repeat("б", 201))
	assert.ErrorIs(t, err, ErrTooLong)
	_, err = Comment(strings.Repeat("в", 1001))
	assert.ErrorIs(t, err, ErrTooLong)
	_, err = Note(strings.Repeat("г", 301), 300)
	assert.ErrorIs(t, err, ErrTooLong)
	_, err = Link("https://example.com/" + strings.Repeat("a", 500))
	assert.ErrorIs(t, err, ErrTooLong)
}

func TestCleanOptionalFieldsMayBeEmpty(t *testing.T) {
	for name, clean := range map[string]func(string) (string, error){
		"author": Author, "link": Link, "comment": Comment,
	} {
		got, err := clean("  \u202E ")
		require.NoError(t, err, name)
		assert.Empty(t, got, name)
	}
	got, err := Author("…")
	require.NoError(t, err)
	assert.Empty(t, got, "an author of punctuation alone names no one")
}

func TestCleanNFC(t *testing.T) {
	got, err := Title("Мои\u0306 дом")
	require.NoError(t, err)
	assert.Equal(t, "Мой дом", got)
}

func TestCleanLink(t *testing.T) {
	got, err := Link(" https://www.ozon.ru/x ")
	require.NoError(t, err)
	assert.Equal(t, "https://www.ozon.ru/x", got)

	got, err = Link("http://ozon.ru/product/1?a=b")
	require.NoError(t, err)
	assert.Equal(t, "http://ozon.ru/product/1?a=b", got)

	for _, bad := range []string{
		"javascript:alert(1)", "ftp://example.com/x", "https://", "ozon.ru/x", "//ozon.ru/x",
		"data:text/html,<b>x</b>", "https://exa mple.com/", "https://example.com/a b",
	} {
		_, err := Link(bad)
		assert.ErrorIs(t, err, ErrBadLink, bad)
	}
}

func TestCleanCommentKeepsLines(t *testing.T) {
	got, err := Comment(" Если можно,\r\n  издание 2023 года.\n\n\n\nСпасибо \u0000 ")
	require.NoError(t, err)
	assert.Equal(t, "Если можно,\nиздание 2023 года.\n\nСпасибо", got)
}

// eachRune calls fn with every rune of the range table.
func eachRune(table *unicode.RangeTable, fn func(rune)) {
	for _, r16 := range table.R16 {
		for r := rune(r16.Lo); r <= rune(r16.Hi); r += rune(r16.Stride) {
			fn(r)
		}
	}
	for _, r32 := range table.R32 {
		for r := rune(r32.Lo); r <= rune(r32.Hi); r += rune(r32.Stride) {
			fn(r)
		}
	}
}

// TestCleanDropsEveryControlAndFormatCharacter walks the whole of Unicode's
// Cc and Cf, as the standard library's tables hold them, through every
// cleaner. The only one kept is the line break of a comment or a note; white
// space controls become a space, so words do not run together.
func TestCleanDropsEveryControlAndFormatCharacter(t *testing.T) {
	cleaners := map[string]func(string) (string, error){
		"title": Title, "author": Author, "comment": Comment,
		"note": func(s string) (string, error) { return Note(s, MaxComment) },
		"link": func(s string) (string, error) { return Link("https://example.test/" + s) },
	}
	multiline := map[string]bool{"comment": true, "note": true}
	leaked := 0
	check := func(r rune) {
		for name, clean := range cleaners {
			got, err := clean("Alpha" + string(r) + "beta")
			if err != nil {
				continue
			}
			bad := strings.IndexFunc(got, func(c rune) bool {
				if c == '\n' && multiline[name] {
					return false
				}
				return unicode.In(c, unicode.Cc, unicode.Cf)
			})
			if bad >= 0 {
				if leaked < 10 {
					t.Errorf("%s kept %U: %q", name, r, got)
				}
				leaked++
			}
		}
	}
	eachRune(unicode.Cc, check)
	eachRune(unicode.Cf, check)
	assert.Zero(t, leaked, "cleaner and character pairs that kept a Cc or Cf character")

	got, err := Title("Alpha\u00ADbeta")
	require.NoError(t, err)
	assert.Equal(t, "Alphabeta", got, "a soft hyphen goes")
	got, err = Title("Alpha\tbeta")
	require.NoError(t, err)
	assert.Equal(t, "Alpha beta", got, "a tab keeps the words apart")
	got, err = Comment("Alpha\u0085beta\ngamma")
	require.NoError(t, err)
	assert.Equal(t, "Alpha beta\ngamma", got, "only the line feed stays a line break")
}

func TestCleanNFCAfterDropping(t *testing.T) {
	got, err := Title("Кафе\u0301 e\u00AD\u0301")
	require.NoError(t, err)
	assert.Equal(t, "Кафе\u0301 \u00E9", got, "a dropped format character between a letter and its mark: NFC after")
	long := strings.Repeat("e\u00AD\u0301", MaxTitle)
	got, err = Title(long)
	require.NoError(t, err, "bounded after cleaning: %d letters with marks fold to %d runes", MaxTitle, MaxTitle)
	assert.Equal(t, MaxTitle, len([]rune(got)))
	_, err = Title(long + "e")
	assert.ErrorIs(t, err, ErrTooLong)
}
