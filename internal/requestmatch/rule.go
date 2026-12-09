// Package requestmatch decides whether a catalog book is the book a reader
// asked to buy. It is pure: the caller loads the request and the book.
//
// The rule follows the book variants rule (internal/bookvariants): the same
// normalised title, the same language and the same author. A request names
// its author in free text, so the author side is looser: a shared author
// entity is enough (a request names one author of a collective book), and
// without one the request's persons are compared with the words of the book's
// author line. False positives are acceptable: a moderator confirms every
// match before anyone is told.
package requestmatch

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopds-api/internal/authornorm"
	"gopds-api/internal/bookvariants"

	"github.com/google/uuid"
)

// Person is one person of a request's author line, as search-key words.
type Person struct {
	Tokens []string
}

var (
	// personSeparators split an author line into persons.
	personSeparators = regexp.MustCompile(`[,;&]`)
	// conjunction joins two persons. It needs white space on both sides, so
	// the initial in «И. Бунин» stays an initial.
	conjunction = regexp.MustCompile(`(?i)\s+(?:и|and)\s+`)
)

// minSurname is the fewest letters the longest word of a person must have:
// initials alone name no one.
const minSurname = 3

// Persons splits a free-text author line into persons. A person whose name
// stands for no one (bookvariants.IsPlaceholderAuthor) is dropped, and so is
// one with no word of at least three letters.
func Persons(author string) []Person {
	var out []Person
	for _, part := range personSeparators.Split(author, -1) {
		for _, name := range conjunction.Split(part, -1) {
			tokens := strings.Fields(authornorm.SearchKey(name))
			if len(tokens) == 0 || bookvariants.IsPlaceholderAuthor(name) || !hasSurname(tokens) {
				continue
			}
			out = append(out, Person{Tokens: tokens})
		}
	}
	return out
}

func hasSurname(tokens []string) bool {
	return slices.ContainsFunc(tokens, func(w string) bool { return utf8.RuneCountInString(w) >= minSurname })
}

// MatchesName reports whether the person is the name: every word of two or
// more letters is a word of the name, and every one-letter word (an initial)
// begins a word of the name. The name is folded as the request was, so a
// stored search key and a display name both work.
func (p Person) MatchesName(name string) bool {
	words := strings.Fields(authornorm.SearchKey(name))
	if len(words) == 0 || len(p.Tokens) == 0 {
		return false
	}
	for _, token := range p.Tokens {
		if utf8.RuneCountInString(token) == 1 {
			if !slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, token) }) {
				return false
			}
			continue
		}
		if !slices.Contains(words, token) {
			return false
		}
	}
	return true
}

// TitleKey is the card title key of the book variants rule, and whether the
// title may match at all (a junk or source-only title may not).
func TitleKey(title string) (key string, ok bool) {
	key, _, ok = bookvariants.NormalizeTitle(title)
	return key, ok
}

// Title-only gate: a request without an author matches on its title alone
// only when the title says enough, and the catalog holds it under one author
// set (Request.TitleAuthors). Starting values; the measurement on production
// data (cmd/request-match-report) confirms or changes them.
const (
	specificMinWords      = 2
	specificMinLongWord   = 4
	specificMinSingleWord = 8
)

// SpecificTitle reports whether a title key is specific enough to match
// without an author: two or more words with one of at least four letters,
// or one word of at least eight.
func SpecificTitle(key string) bool {
	words := strings.Fields(key)
	switch {
	case len(words) >= specificMinWords:
		return slices.ContainsFunc(words, func(w string) bool {
			return utf8.RuneCountInString(w) >= specificMinLongWord
		})
	case len(words) == 1:
		return utf8.RuneCountInString(words[0]) >= specificMinSingleWord
	}
	return false
}

// Request is what the rule reads of a request.
type Request struct {
	TitleKey  string
	Lang      string
	Persons   []Person
	EntityIDs []uuid.UUID
	// TitleAuthors are the distinct author sets of the visible catalog books
	// under the title key, in the request's language when it has one
	// (TitleAuthorSets), read when the rule runs. Only a request without
	// persons reads them; nil is unknown and gives no title-only verdict.
	TitleAuthors []AuthorSet
}

// NewRequest builds the rule's view of a request from its fields. A title
// that may not match gets an empty key, which matches nothing.
func NewRequest(title, author, lang string, entities []uuid.UUID) Request {
	key, ok := TitleKey(title)
	if !ok {
		key = ""
	}
	return Request{TitleKey: key, Lang: lang, Persons: Persons(author), EntityIDs: entities}
}

// Book is what the rule reads of a catalog book: its title and language,
// whether readers see it, the entities of its author line and the search
// keys of that line's names.
type Book struct {
	ID        int64
	Title     string
	Lang      string
	Visible   bool
	EntityIDs []uuid.UUID
	NameKeys  []string
}

// Verdict is why a book matched a request, or VerdictNone.
type Verdict string

// The verdicts.
const (
	VerdictNone      Verdict = ""
	VerdictEntity    Verdict = "entity"
	VerdictName      Verdict = "name"
	VerdictTitleOnly Verdict = "title_only"
)

// Match decides whether the book is the requested one, and by what: a shared
// entity, a person of the request named on the book, or, for a request
// without persons, a specific title the catalog holds under one author set
// that the book belongs to.
func Match(r *Request, b *Book) Verdict {
	if !b.Visible || r.TitleKey == "" {
		return VerdictNone
	}
	if key, ok := TitleKey(b.Title); !ok || key != r.TitleKey {
		return VerdictNone
	}
	if !SameLanguage(r.Lang, b.Lang) {
		return VerdictNone
	}
	if slices.ContainsFunc(r.EntityIDs, func(id uuid.UUID) bool { return slices.Contains(b.EntityIDs, id) }) {
		return VerdictEntity
	}
	for _, p := range r.Persons {
		if slices.ContainsFunc(b.NameKeys, p.MatchesName) {
			return VerdictName
		}
	}
	if len(r.Persons) == 0 && SpecificTitle(r.TitleKey) && unambiguousTitle(r, b) {
		return VerdictTitleOnly
	}
	return VerdictNone
}

// SameLanguage is false only when both sides name a language and they differ.
func SameLanguage(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	return a == "" || b == "" || a == b
}

// AuthorSet is a book's authors as the title-only rule compares them: the
// distinct entities of its author line and the distinct folded names. A set
// with neither is unknown and equals no other.
type AuthorSet struct {
	entities string
	names    string
}

// AuthorSetOf is the book's author set.
func AuthorSetOf(b *Book) AuthorSet {
	ids := make([]string, 0, len(b.EntityIDs))
	for _, id := range b.EntityIDs {
		ids = append(ids, id.String())
	}
	names := make([]string, 0, len(b.NameKeys))
	for _, n := range b.NameKeys {
		if key := strings.Join(strings.Fields(authornorm.SearchKey(n)), " "); key != "" {
			names = append(names, key)
		}
	}
	return AuthorSet{entities: canonicalSet(ids), names: canonicalSet(names)}
}

// canonicalSet is the distinct values, sorted and joined.
func canonicalSet(values []string) string {
	slices.Sort(values)
	return strings.Join(slices.Compact(values), "\n")
}

// DistinctAuthorSets is the distinct sets among the given ones. When every
// set has entities, entities decide (two namesakes are two authors, one
// author under two spellings is one); otherwise the names decide, and the
// sets returned carry their names only, so that comparing one with another
// book again goes by names. An unknown set is distinct from every other.
func DistinctAuthorSets(sets []AuthorSet) []AuthorSet {
	byEntities := len(sets) > 0 && !slices.ContainsFunc(sets, func(s AuthorSet) bool { return s.entities == "" })
	var out []AuthorSet
	seen := map[string]bool{}
	for _, s := range sets {
		key := s.entities
		if !byEntities {
			s.entities = ""
			key = s.names
		}
		if key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, s)
	}
	return out
}

// TitleAuthorSets is the distinct author sets of the visible books with the
// request's title key, in its language when it has one: what the title-only
// rule reads of the catalog. The caller passes every such book it holds; a
// partial list makes a title look unambiguous when it is not.
func TitleAuthorSets(r *Request, books []Book) []AuthorSet {
	if r.TitleKey == "" {
		return nil
	}
	var sets []AuthorSet
	for i := range books {
		b := &books[i]
		if !b.Visible || !SameLanguage(r.Lang, b.Lang) {
			continue
		}
		if key, ok := TitleKey(b.Title); !ok || key != r.TitleKey {
			continue
		}
		sets = append(sets, AuthorSetOf(b))
	}
	return DistinctAuthorSets(sets)
}

// SameAuthors reports whether two books have one author set.
func SameAuthors(a, b *Book) bool {
	return len(DistinctAuthorSets([]AuthorSet{AuthorSetOf(a), AuthorSetOf(b)})) == 1
}

// unambiguousTitle is whether the catalog holds the request's title under
// one author set, and the book is by that set: a book the sets were read
// without (they are stale) gets no title-only verdict.
func unambiguousTitle(r *Request, b *Book) bool {
	return len(r.TitleAuthors) == 1 &&
		len(DistinctAuthorSets([]AuthorSet{r.TitleAuthors[0], AuthorSetOf(b)})) == 1
}
