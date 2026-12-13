package epub2fb2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/parser"
	"gopds-api/models"
)

const testDocID = "0b8e3c3e-5a8f-4d55-9f6c-1d2e3f405060"

// descBase is a complete input: a title, one author with file-as, Russian.
func descBase() descInput {
	return descInput{
		Meta: opfMeta{
			Titles:    []string{"Война и мир"},
			Creators:  []opfCreator{{Name: "Лев Толстой", FileAs: "Толстой, Лев Николаевич", Role: "aut"}},
			Languages: []string{"ru"},
			Subjects:  []string{"Классика"},
		},
		BodyText: "Текст книги.",
		Now:      time.Now(),
		NewID:    func() string { return testDocID },
	}
}

// build runs buildDescription and returns the description and the report.
func build(t *testing.T, in *descInput) (Description, Report) {
	t.Helper()
	rep := &reportBuilder{}
	d, err := buildDescription(*in, rep)
	if err != nil {
		t.Fatalf("buildDescription: %v", err)
	}
	return d, rep.report()
}

// warnings returns the warnings with the code.
func warnings(r *Report, code string) []Warning {
	var out []Warning
	for _, w := range r.Warnings {
		if w.Code == code {
			out = append(out, w)
		}
	}
	return out
}

// paraText is the plain text of a paragraph.
func paraText(p *Paragraph) string {
	var b strings.Builder
	var walk func(in []Inline)
	walk = func(in []Inline) {
		for _, x := range in {
			b.WriteString(x.Text)
			walk(x.Children)
		}
	}
	walk(p.Inline)
	return b.String()
}

func TestDescriptionAuthorsAndTranslators(t *testing.T) {
	in := descBase()
	in.Meta.Creators = []opfCreator{
		{Name: "Лев Толстой", FileAs: "Толстой, Лев Николаевич", Role: "aut"},
		{Name: "Владимир Сорокин"},
		{Name: "Пётр Переводчиков", Role: "trl"},
		{Name: "Иван Художников", Role: "ill"},
	}
	in.Meta.Contributors = []opfCreator{{Name: "Анна Переводова", Role: "trl"}, {Name: "Без Роли"}}
	d, rep := build(t, &in)

	wantAuthors := []Person{
		{First: "Лев", Middle: "Николаевич", Last: "Толстой"},
		{First: "Владимир", Last: "Сорокин"},
	}
	if !reflect.DeepEqual(d.Authors, wantAuthors) {
		t.Errorf("authors = %+v, want %+v", d.Authors, wantAuthors)
	}
	wantTranslators := []Person{{First: "Пётр", Last: "Переводчиков"}, {First: "Анна", Last: "Переводова"}}
	if !reflect.DeepEqual(d.Translators, wantTranslators) {
		t.Errorf("translators = %+v, want %+v", d.Translators, wantTranslators)
	}
	var guessed []string
	for _, w := range warnings(&rep, WarnGuessedNameOrder) {
		guessed = append(guessed, w.Detail)
	}
	if want := []string{"Владимир Сорокин", "Пётр Переводчиков", "Анна Переводова"}; !reflect.DeepEqual(guessed, want) {
		t.Errorf("guessed_name_order details = %v, want %v", guessed, want)
	}
}

func TestDescriptionLang(t *testing.T) {
	cases := map[string]string{
		"ru-RU": "ru", "rus": "ru", "EN": "en", "uk_UA": "uk", "ger": "de", "pt-BR": "pt",
		// Outside the languages the old table knew, in both ISO 639-2 forms.
		"por": "pt", "fin": "fi", "hun": "hu", "tur": "tr", "kor": "ko", "ara": "ar", "chi": "zh", "zho": "zh",
		"per": "fa", "fas": "fa", "arm": "hy", "hye": "hy", "geo": "ka", "kat": "ka", "wel": "cy", "cym": "cy",
		// A withdrawn two-letter code.
		"iw": "he",
	}
	for lang, want := range cases {
		in := descBase()
		in.Meta.Languages = []string{lang}
		d, rep := build(t, &in)
		if d.Lang != want {
			t.Errorf("lang %q → %q, want %q", lang, d.Lang, want)
		}
		if len(rep.Warnings) != 0 {
			t.Errorf("lang %q: warnings %+v, want none", lang, rep.Warnings)
		}
	}

	t.Run("three letters, no two-letter code", func(t *testing.T) {
		for _, lang := range []string{"ast", "chm", "AST"} {
			in := descBase()
			in.Meta.Languages = []string{lang}
			d, rep := build(t, &in)
			if want := strings.ToLower(lang); d.Lang != want {
				t.Errorf("lang %q → %q, want it kept", lang, d.Lang)
			}
			if w := warnings(&rep, WarnLangNoTwoLetter); len(w) != 1 || w[0].Detail != lang {
				t.Errorf("lang %q: warnings %+v, want one lang_no_two_letter naming it", lang, rep.Warnings)
			}
		}
	})
	t.Run("not a language code is no language", func(t *testing.T) {
		for _, lang := range []string{"xx", "russian", "r1", "und", "zxx", "qaa"} {
			in := descBase()
			in.Meta.Languages = []string{lang}
			in.BodyText = "Мой дядя самых честных правил."
			d, rep := build(t, &in)
			if d.Lang != "ru" || len(warnings(&rep, WarnLangGuessed)) != 1 {
				t.Errorf("lang %q with Cyrillic text → %q, warnings %+v; want ru and lang_guessed", lang, d.Lang, rep.Warnings)
			}
			in.BodyText = "It was a dark and stormy night."
			if _, err := buildDescription(in, &reportBuilder{}); !errors.Is(err, ErrNoLanguage) {
				t.Errorf("lang %q with Latin text: err = %v, want ErrNoLanguage", lang, err)
			}
		}
	})
	t.Run("a usable code after an unusable one", func(t *testing.T) {
		in := descBase()
		in.Meta.Languages = []string{"und", "por"}
		if d, _ := build(t, &in); d.Lang != "pt" {
			t.Errorf("lang = %q, want pt", d.Lang)
		}
	})
	t.Run("none, Cyrillic text", func(t *testing.T) {
		in := descBase()
		in.Meta.Languages = nil
		in.BodyText = "Мой дядя самых честных правил (Pushkin)."
		d, rep := build(t, &in)
		if d.Lang != "ru" {
			t.Errorf("lang = %q, want ru", d.Lang)
		}
		if len(warnings(&rep, WarnLangGuessed)) != 1 {
			t.Errorf("warnings = %+v, want one lang_guessed", rep.Warnings)
		}
	})
	t.Run("none, Latin text", func(t *testing.T) {
		in := descBase()
		in.Meta.Languages = nil
		in.BodyText = "It was a dark and stormy night (Ночь)."
		_, err := buildDescription(in, &reportBuilder{})
		if !errors.Is(err, ErrNoLanguage) {
			t.Fatalf("err = %v, want ErrNoLanguage", err)
		}
	})
}

// TestISO639Table checks the pinned ISO 639-2 list: it is the file
// data/SOURCE.md names, byte for byte, and every record of it that has a
// two-letter code maps to that code from its bibliographic and its
// terminology form alike. The records are read here independently of
// parseISO6392.
func TestISO639Table(t *testing.T) {
	sum := sha256.Sum256(iso6392Data)
	if got := hex.EncodeToString(sum[:]); got != iso6392SHA256 {
		t.Fatalf("embedded list sha256 = %s, want %s", got, iso6392SHA256)
	}
	source, err := os.ReadFile(filepath.Join("data", "SOURCE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), iso6392SHA256) {
		t.Errorf("data/SOURCE.md does not record sha256 %s", iso6392SHA256)
	}

	text := strings.TrimPrefix(string(iso6392Data), string([]rune{0xFEFF}))
	checked, twoLetter := 0, map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Split(strings.TrimSuffix(line, "\r"), "|")
		if len(fields) != 5 || fields[2] == "" {
			continue
		}
		two := fields[2]
		twoLetter[two] = true
		for _, three := range fields[:2] {
			if three == "" {
				continue
			}
			checked++
			if got, isTwo, ok := normalizeLang(three); !ok || !isTwo || got != two {
				t.Errorf("normalizeLang(%q) = %q, two-letter %v, ok %v; the list says %s", three, got, isTwo, ok, two)
			}
			if got, isTwo, ok := normalizeLang(strings.ToUpper(three)); !ok || !isTwo || got != two {
				t.Errorf("normalizeLang(%q) = %q, two-letter %v, ok %v; want %s", strings.ToUpper(three), got, isTwo, ok, two)
			}
		}
		if got, isTwo, ok := normalizeLang(two); !ok || !isTwo || got != two {
			t.Errorf("normalizeLang(%q) = %q, two-letter %v, ok %v; want it kept", two, got, isTwo, ok)
		}
	}
	// Sanity bounds of the list itself: 183 languages with a two-letter
	// code, 203 three-letter forms of them.
	if len(twoLetter) != 183 || checked != 203 {
		t.Errorf("list has %d two-letter codes and %d three-letter forms of them, want 183 and 203", len(twoLetter), checked)
	}
	if len(langs.twoLetter) != len(twoLetter) {
		t.Errorf("table has %d two-letter codes, the list %d", len(langs.twoLetter), len(twoLetter))
	}
}

func TestDescriptionAnnotation(t *testing.T) {
	in := descBase()
	in.Meta.Description = `<p>Первый.</p><p>Второй &amp; <b>третий</b></p>`
	d, _ := build(t, &in)
	var got []string
	for _, p := range d.Annotation {
		got = append(got, paraText(p))
	}
	if want := []string{"Первый.", "Второй & третий"}; !reflect.DeepEqual(got, want) {
		t.Errorf("annotation = %q, want %q", got, want)
	}

	t.Run("plain text lines", func(t *testing.T) {
		in := descBase()
		in.Meta.Description = "Строка   одна.\n\nСтрока две."
		d, _ := build(t, &in)
		var got []string
		for _, p := range d.Annotation {
			got = append(got, paraText(p))
		}
		if want := []string{"Строка одна.", "Строка две."}; !reflect.DeepEqual(got, want) {
			t.Errorf("annotation = %q, want %q", got, want)
		}
	})
}

func TestDescriptionSeries(t *testing.T) {
	cases := []struct {
		index  string
		number int
		warn   bool
	}{{"3", 3, false}, {"2.0", 2, false}, {"2.5", 0, true}, {"", 0, false}, {"x", 0, true}}
	for _, c := range cases {
		in := descBase()
		in.Meta.Series, in.Meta.SeriesIndex = "Хроники", c.index
		d, rep := build(t, &in)
		if d.Sequence == nil || d.Sequence.Name != "Хроники" || d.Sequence.Number != c.number {
			t.Errorf("index %q: sequence = %+v, want Хроники #%d", c.index, d.Sequence, c.number)
		}
		if got := len(warnings(&rep, WarnSeriesIndex)) == 1; got != c.warn {
			t.Errorf("index %q: series_index warning = %v, want %v", c.index, got, c.warn)
		}
	}
	base := descBase()
	if d, _ := build(t, &base); d.Sequence != nil {
		t.Errorf("sequence = %+v without a series", d.Sequence)
	}
}

func TestDescriptionPublishInfo(t *testing.T) {
	for name, ids := range map[string][]opfIdentifier{
		"urn":    {{Value: "urn:uuid:1"}, {Value: "urn:isbn:9785170000000"}},
		"scheme": {{Value: "urn:uuid:1"}, {Scheme: "ISBN", Value: "9785170000000"}},
	} {
		t.Run(name, func(t *testing.T) {
			in := descBase()
			published := in.Now.AddDate(-25, 0, 0)
			in.Meta.Dates = []string{published.Format(time.DateOnly)}
			in.Meta.Publisher = "Издательство"
			in.Meta.Identifiers = ids
			d, _ := build(t, &in)
			// The file's own publication date is the edition's year, never the book's.
			if want := published.Format("2006"); d.Date != "" || d.PublishYear != want {
				t.Errorf("date = %q, year = %q, want no date and year %s", d.Date, d.PublishYear, want)
			}
			if d.ISBN != "9785170000000" {
				t.Errorf("isbn = %q", d.ISBN)
			}
			if d.Publisher != "Издательство" {
				t.Errorf("publisher = %q", d.Publisher)
			}
		})
	}
}

// TestDescriptionPublicationDate keeps every date whose year is a valid
// gYear, however far from today, and drops with a warning only the
// placeholder year e-book managers write for an unknown date and values
// that are no date. Every date is computed from one anchor.
func TestDescriptionPublicationDate(t *testing.T) {
	now := time.Now()
	year := func(t time.Time) string { return fmt.Sprintf("%04d", t.Year()) }
	future := now.AddDate(3, 0, 0)
	early := now.AddDate(-(now.Year() - now.Year()%1000), 0, 0) // a year below 1000
	placeholder := calibrePlaceholderYear + now.Format("-01-02T15:04:05Z07:00")
	garbage := "около " + year(now)

	kept := map[string]struct {
		dates []string
		want  string
	}{
		"future year":                  {[]string{future.Format(time.RFC3339)}, year(future)},
		"year alone":                   {[]string{year(now)}, year(now)},
		"year and month":               {[]string{now.Format("2006-01")}, year(now)},
		"year below 1000":              {[]string{early.Format(time.DateOnly)}, year(early)},
		"the date after a dropped one": {[]string{placeholder, now.Format(time.DateOnly)}, year(now)},
	}
	for name, c := range kept {
		t.Run(name, func(t *testing.T) {
			in := descBase()
			in.Now = now
			in.Meta.Dates = c.dates
			d, rep := build(t, &in)
			if d.Date != "" || d.PublishYear != c.want {
				t.Errorf("date = %q, year = %q, want no date and year %s", d.Date, d.PublishYear, c.want)
			}
			if len(c.dates) == 1 && len(rep.Warnings) != 0 {
				t.Errorf("warnings = %+v, want none", rep.Warnings)
			}
		})
	}

	dropped := map[string]string{
		"placeholder":       placeholder,
		"placeholder year":  calibrePlaceholderYear,
		"no date":           garbage,
		"year zero":         strings.Repeat("0", 4) + now.Format("-01-02"),
		"three-digit year":  year(now)[1:],
		"run-on digits":     year(now) + now.Format("0102"),
		"leading zero":      "0" + year(now),
		"year then a slash": year(now) + now.Format("/01/02"),
	}
	for name, date := range dropped {
		t.Run(name, func(t *testing.T) {
			in := descBase()
			in.Now = now
			in.Meta.Dates = []string{date}
			d, rep := build(t, &in)
			if d.Date != "" || d.PublishYear != "" {
				t.Errorf("date = %q, year = %q, want none", d.Date, d.PublishYear)
			}
			if w := warnings(&rep, WarnDateDropped); len(w) != 1 || w[0].Detail != date {
				t.Errorf("warnings = %+v, want one date_dropped carrying %q", rep.Warnings, date)
			}
		})
	}
}

func TestDescriptionDocumentInfo(t *testing.T) {
	in := descBase()
	in.Now = time.Now().Add(-36 * time.Hour)
	d, _ := build(t, &in)
	if !d.DocDate.Equal(in.Now) {
		t.Errorf("doc date = %v, want %v", d.DocDate, in.Now)
	}
	if d.DocID != testDocID {
		t.Errorf("doc id = %q", d.DocID)
	}
	if d.ProgramUsed != "booksdump epub2fb2 "+ProgramVersion || ProgramVersion != "1.0" {
		t.Errorf("program used = %q", d.ProgramUsed)
	}
}

func TestDescriptionFallbacks(t *testing.T) {
	t.Run("title", func(t *testing.T) {
		cases := []struct{ source, heading, want string }{
			{"books/Берлин, Аденауэрплатц.epub", "Глава 1", "Берлин, Аденауэрплатц"},
			{"", "Глава 1", "Глава 1"},
			{"", "", "Без названия"},
		}
		for _, c := range cases {
			in := descBase()
			in.Meta.Titles = nil
			in.SourceName, in.FirstHeading = c.source, c.heading
			d, rep := build(t, &in)
			if d.BookTitle != c.want {
				t.Errorf("title = %q, want %q", d.BookTitle, c.want)
			}
			if len(warnings(&rep, WarnFallbackTitle)) != 1 {
				t.Errorf("warnings = %+v, want one fallback_title", rep.Warnings)
			}
		}
	})
	t.Run("author", func(t *testing.T) {
		in := descBase()
		in.Meta.Creators = []opfCreator{{Name: "Иван Художников", Role: "ill"}}
		d, rep := build(t, &in)
		if want := []Person{{Last: models.UnknownAuthorName}}; !reflect.DeepEqual(d.Authors, want) {
			t.Errorf("authors = %+v, want %+v", d.Authors, want)
		}
		if len(warnings(&rep, WarnFallbackAuthor)) != 1 {
			t.Errorf("warnings = %+v, want one fallback_author", rep.Warnings)
		}
	})
	t.Run("genre", func(t *testing.T) {
		in := descBase()
		in.Meta.Subjects = []string{"Квантовая гастрономия"}
		d, rep := build(t, &in)
		if !reflect.DeepEqual(d.Genres, []string{fallbackGenre}) {
			t.Errorf("genres = %v, want [%s]", d.Genres, fallbackGenre)
		}
		if len(warnings(&rep, WarnFallbackGenre)) != 1 || len(warnings(&rep, WarnUnmappedSubject)) != 1 {
			t.Errorf("warnings = %+v, want fallback_genre and unmapped_subject", rep.Warnings)
		}
	})
}

// TestDescriptionWritesValidFB2 writes descriptions built from sparse and
// full metadata: each must be schema-valid, and the app must read back the
// title and every author's name, an unsplit name ahead of a split one too.
func TestDescriptionWritesValidFB2(t *testing.T) {
	full := descBase()
	full.Meta.Creators = []opfCreator{
		{Name: "Arthur Conan Doyle"},
		{Name: "Лев Толстой", FileAs: "Толстой, Лев Николаевич", Role: "aut"},
		{Name: "Гомер"},
		{Name: "Владимир Сорокин"},
		{Name: "Пётр Переводчиков", Role: "trl"},
	}
	full.Meta.Description = "<p>Аннотация &amp; ещё.</p>"
	full.Meta.Series, full.Meta.SeriesIndex = "Хроники", "2"
	full.Meta.Dates = []string{full.Now.Format("2006")}
	full.Meta.Publisher = "Издательство"
	full.Meta.Identifiers = []opfIdentifier{{Scheme: "ISBN", Value: "978-5-17-000000-0"}}
	sparse := descBase()
	sparse.Meta = opfMeta{}
	sparse.BodyText = "Текст."

	cases := []struct {
		name    string
		in      descInput
		authors []parser.Author
	}{
		{"full", full, []parser.Author{
			{Name: "Arthur Conan Doyle", Sortkey: "Arthur Conan Doyle"},
			{Name: "Толстой Лев", Sortkey: "Толстой"},
			{Name: "Гомер", Sortkey: "Гомер"},
			{Name: "Сорокин Владимир", Sortkey: "Сорокин"},
		}},
		{"sparse", sparse, []parser.Author{{Name: models.UnknownAuthorName, Sortkey: models.UnknownAuthorName}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, _ := build(t, &c.in)
			b := &Book{Description: d, Body: []*Section{{Items: []Node{text("Текст.")}}}}
			fb2 := writeBook(t, b)
			validateXSD(t, fb2)
			meta, err := parser.NewFB2Parser(false).Parse(bytes.NewReader(fb2))
			if err != nil {
				t.Fatalf("parser.Parse: %v", err)
			}
			if meta.Title != d.BookTitle || len(meta.Issues) != 0 {
				t.Errorf("parsed title %q, issues %v; want %q", meta.Title, meta.Issues, d.BookTitle)
			}
			assertAuthors(t, fb2, c.authors)
		})
	}
}

// TestDescriptionOriginalPublication gives the book its own year only from
// a date the EPUB marks as the original publication; the file's publication
// date stays the edition's year. Dates are computed from one anchor.
func TestDescriptionOriginalPublication(t *testing.T) {
	now := time.Now()
	edition := now.AddDate(-5, 0, 0)
	original := now.AddDate(-160, 0, 0)

	in := descBase()
	in.Now = now
	in.Meta.Dates = []string{edition.Format(time.DateOnly)}
	in.Meta.OriginalDates = []string{original.Format("2006")}
	d, rep := build(t, &in)
	if d.Date != original.Format("2006") || d.PublishYear != edition.Format("2006") {
		t.Errorf("date = %q, year = %q, want date %s and year %s",
			d.Date, d.PublishYear, original.Format("2006"), edition.Format("2006"))
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %+v, want none", rep.Warnings)
	}

	t.Run("an original date that names no year", func(t *testing.T) {
		in := descBase()
		in.Now = now
		garbage := "около " + original.Format("2006")
		in.Meta.OriginalDates = []string{garbage}
		d, rep := build(t, &in)
		if d.Date != "" || d.PublishYear != "" {
			t.Errorf("date = %q, year = %q, want none", d.Date, d.PublishYear)
		}
		if w := warnings(&rep, WarnDateDropped); len(w) != 1 || w[0].Detail != garbage {
			t.Errorf("warnings = %+v, want one date_dropped carrying %q", rep.Warnings, garbage)
		}
	})
}
