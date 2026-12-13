package epub2fb2

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"

	"gopds-api/models"
)

// ProgramVersion is the converter's version, written into document-info.
const ProgramVersion = "1.0"

// programName names the converter in document-info.
const programName = "booksdump epub2fb2"

// untitled is the book title of last resort.
const untitled = "Без названия"

// guessedLang is the language of a book that names none but is written in
// Cyrillic: the library is Russian.
const guessedLang = "ru"

// calibrePlaceholderYear is the year the most common e-book manager writes
// into a date it does not know (0101-01-01T00:00:00+00:00): no book carries
// it as a real publication year.
const calibrePlaceholderYear = "0101"

// maxSeriesNumber bounds a series index; a larger one is not a position.
const maxSeriesNumber = 100_000

// MARC relator codes of the creator roles the converter reads.
const (
	roleAuthor     = "aut"
	roleTranslator = "trl"
)

// descInput is everything the description is built from: the OPF metadata
// and what the conversion learned of the book.
type descInput struct {
	Meta         opfMeta
	CoverID      string
	SourceName   string // the uploaded file's name, for a missing title
	FirstHeading string // the book's first heading, for a missing title
	BodyText     string // the book's text, for a missing language
	Now          time.Time
	NewID        func() string
}

// buildDescription maps OPF metadata to the FB2 description. Every required
// field the EPUB lacks gets a fallback with a warning; only a missing
// language that the text cannot supply is an error.
//
//nolint:gocritic // the input is passed by value as the plan's interface fixes it; it is built once a book
func buildDescription(in descInput, rep *reportBuilder) (Description, error) {
	m := &in.Meta
	d := Description{
		BookTitle:   bookTitle(&in, rep),
		Annotation:  annotationParagraphs(m.Description),
		CoverID:     in.CoverID,
		Publisher:   m.Publisher,
		ISBN:        findISBN(m.Identifiers),
		DocID:       in.NewID(),
		ProgramUsed: programName + " " + ProgramVersion,
		DocDate:     in.Now,
	}

	lang, err := bookLang(m.Languages, in.BodyText, rep)
	if err != nil {
		return Description{}, err
	}
	d.Lang = lang

	d.Authors, d.Translators = people(m, rep)
	if len(d.Authors) == 0 {
		d.Authors = []Person{{Last: models.UnknownAuthorName}}
		rep.warn(WarnFallbackAuthor, "", "", "no creator with an author role")
	}

	codes, unmapped := mapSubjects(m.Subjects)
	for _, s := range unmapped {
		rep.warn(WarnUnmappedSubject, "", "", s)
	}
	if len(codes) == 0 {
		codes = []string{fallbackGenre}
		rep.warn(WarnFallbackGenre, "", "", fallbackGenre)
	}
	d.Genres = codes

	// A date of this file's publication is its edition's year, which FB2
	// keeps in publish-info; the book's own date (title-info) comes only from
	// a date the EPUB marks as the original publication, and is otherwise
	// left for whoever knows it.
	d.PublishYear = publicationYear(m.Dates, rep)
	d.Date = publicationYear(m.OriginalDates, rep)
	d.Sequence = sequence(m.Series, m.SeriesIndex, rep)
	return d, nil
}

// bookTitle is the OPF title, else the source file's name without its
// extension, else the first heading, else «Без названия».
func bookTitle(in *descInput, rep *reportBuilder) string {
	for _, t := range in.Meta.Titles {
		if t = collapse(t); t != "" {
			return t
		}
	}
	base := path.Base(strings.ReplaceAll(in.SourceName, `\`, "/"))
	base = collapse(strings.TrimSuffix(base, path.Ext(base)))
	if base == "." || base == "/" {
		base = ""
	}
	switch heading := collapse(in.FirstHeading); {
	case base != "":
		rep.warn(WarnFallbackTitle, "", "", "source name: "+base)
		return base
	case heading != "":
		rep.warn(WarnFallbackTitle, "", "", "first heading: "+heading)
		return heading
	default:
		rep.warn(WarnFallbackTitle, "", "", "none found")
		return untitled
	}
}

// people splits creators into authors and translators. A creator with the
// author role or no role is an author; a creator or contributor with the
// translator role is a translator; every other role is left out.
func people(m *opfMeta, rep *reportBuilder) (authors, translators []Person) {
	add := func(c opfCreator, to *[]Person) {
		p, guessed := splitName(c.Name, c.FileAs)
		if guessed {
			rep.warn(WarnGuessedNameOrder, "", "", collapse(c.Name))
		}
		*to = append(*to, p)
	}
	for _, c := range m.Creators {
		switch c.Role {
		case roleAuthor, "":
			add(c, &authors)
		case roleTranslator:
			add(c, &translators)
		}
	}
	for _, c := range m.Contributors {
		if c.Role == roleTranslator {
			add(c, &translators)
		}
	}
	return authors, translators
}

// bookLang is the first dc:language that names a language, as FB2 wants
// it: the two-letter code, or, for a language without one, its three-letter
// code with a warning. A value that names no language counts as missing.
// With none, the language is Russian when the text is mostly Cyrillic, else
// ErrNoLanguage.
func bookLang(languages []string, body string, rep *reportBuilder) (string, error) {
	for _, l := range languages {
		code, twoLetter, ok := normalizeLang(l)
		if !ok {
			continue
		}
		if !twoLetter {
			rep.warn(WarnLangNoTwoLetter, "", "", l)
		}
		return code, nil
	}
	if mostlyCyrillic(body) {
		rep.warn(WarnLangGuessed, "", "", guessedLang+" from the Cyrillic text")
		return guessedLang, nil
	}
	return "", fmt.Errorf("%w: no dc:language names a language and the text is not Cyrillic", ErrNoLanguage)
}

// mostlyCyrillic reports whether more than half of the text's letters are
// Cyrillic.
func mostlyCyrillic(s string) bool {
	letters, cyrillic := 0, 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
			if unicode.Is(unicode.Cyrillic, r) {
				cyrillic++
			}
		}
	}
	return letters > 0 && cyrillic*2 > letters
}

// blockTags end a paragraph of the annotation.
var blockTags = map[string]bool{
	elP: true, elDiv: true, elBR: true, elLI: true, elBlockquote: true, elH1: true, elH2: true, elH3: true,
	elH4: true, elH5: true, elH6: true, elTR: true, elDD: true, elDT: true,
}

// annotationParagraphs turns dc:description into plain paragraphs. Markup
// is read with a tokenizer, so no tree is built and depth does not matter:
// block tags end a paragraph, other tags are dropped with their text kept.
// A description without tags is split at its line breaks.
func annotationParagraphs(desc string) []*Paragraph {
	var paras []string
	var cur strings.Builder
	flush := func() {
		if t := collapse(cur.String()); t != "" {
			paras = append(paras, t)
		}
		cur.Reset()
	}
	sawTag := false
	z := html.NewTokenizer(strings.NewReader(desc))
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		switch tt {
		case html.TextToken:
			cur.Write(z.Text())
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			sawTag = true
			name, _ := z.TagName()
			if blockTags[string(name)] {
				flush()
			}
		case html.CommentToken, html.DoctypeToken, html.ErrorToken:
		}
	}
	flush()
	if !sawTag && len(paras) == 1 {
		paras = nil
		for _, line := range strings.Split(desc, "\n") {
			if t := collapse(html.UnescapeString(line)); t != "" {
				paras = append(paras, t)
			}
		}
	}
	out := make([]*Paragraph, 0, len(paras))
	for _, p := range paras {
		out = append(out, &Paragraph{Inline: []Inline{{Kind: InlineText, Text: p}}})
	}
	return out
}

// isbnWord is the identifier scheme of an ISBN, and the word that marks
// one in a book's text.
const isbnWord = "isbn"

// isbnRe matches the urn:isbn: prefix.
var isbnRe = regexp.MustCompile(`(?i)^urn:isbn:`)

// findISBN returns the first identifier that is an ISBN, by its scheme or
// its urn:isbn: prefix. ONIX identifier types 02 and 15 are ISBN-10 and -13.
func findISBN(ids []opfIdentifier) string {
	for _, id := range ids {
		scheme := strings.ToLower(strings.TrimSpace(id.Scheme))
		value := strings.TrimSpace(id.Value)
		switch {
		case isbnRe.MatchString(value):
			return strings.TrimSpace(isbnRe.ReplaceAllString(value, ""))
		case scheme == isbnWord || scheme == "02" || scheme == "15":
			return value
		}
	}
	return ""
}

// publicationYear returns the year of the first date that names one; each
// date before it that names none is dropped with a warning carrying it.
//
// The policy: keep any valid four-digit W3CDTF year, in the future or
// before 1000 alike. dc:date is a W3CDTF date, so its year is its first
// four digits, followed by nothing or by a hyphen and the rest of the date.
// Only the e-book manager's placeholder year and values that are not such a
// date are dropped. Extended (five or more digits), signed and time-zoned
// years are valid gYears but do not occur in OPF dates; they are dropped
// as not a date.
func publicationYear(dates []string, rep *reportBuilder) string {
	for _, d := range dates {
		year, rest := d, ""
		if len(d) > yearDigits {
			year, rest = d[:yearDigits], d[yearDigits:]
		}
		if (rest == "" || rest[0] == '-') && year != calibrePlaceholderYear && isGYear(year) {
			return year
		}
		rep.warn(WarnDateDropped, "", "", d)
	}
	return ""
}

// sequence maps the series and its index. An index that is not a whole
// number is dropped with a warning, keeping the series.
func sequence(name, index string, rep *reportBuilder) *Sequence {
	name = collapse(name)
	if name == "" {
		return nil
	}
	s := &Sequence{Name: name}
	index = strings.TrimSpace(index)
	if index == "" {
		return s
	}
	f, err := strconv.ParseFloat(index, 64)
	if err != nil || f < 0 || f > maxSeriesNumber || f != float64(int(f)) {
		rep.warn(WarnSeriesIndex, "", "", index)
		return s
	}
	s.Number = int(f)
	return s
}
