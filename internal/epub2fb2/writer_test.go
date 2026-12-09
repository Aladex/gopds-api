package epub2fb2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

// text builds a paragraph of plain text.
func text(s string) *Paragraph {
	return &Paragraph{Inline: []Inline{{Kind: InlineText, Text: s}}}
}

// titled builds a title of plain-text paragraphs.
func titled(lines ...string) *Title {
	t := &Title{}
	for _, l := range lines {
		t.Paragraphs = append(t.Paragraphs, text(l))
	}
	return t
}

// minimalBook is a complete, valid book with one section and one paragraph.
func minimalBook() *Book {
	return &Book{
		Description: Description{
			Genres:      []string{"prose_classic"},
			Authors:     []Person{{First: "Лев", Last: "Толстой"}},
			BookTitle:   "Война и мир",
			Lang:        "ru",
			DocID:       "6f1c2a52-9a35-4e0f-9b0e-2b1d6c1c1a11",
			ProgramUsed: "booksdump epub2fb2 1.0",
			DocDate:     time.Now(),
		},
		Body: []*Section{{Items: []Node{text("Текст.")}}},
	}
}

// writeBook shapes and writes b, failing the test on a writer error.
func writeBook(t *testing.T, b *Book) []byte {
	t.Helper()
	Shape(b)
	var buf bytes.Buffer
	if err := Write(&buf, b); err != nil {
		t.Fatalf("Write: %v", err)
	}
	return buf.Bytes()
}

// parseComplete runs the app's download-path parser over fb2.
func parseComplete(t *testing.T, fb2 []byte) (*converter.FB2Document, *parser.BookFile) {
	t.Helper()
	doc, meta, _, err := converter.ParseFB2CompleteLimited(context.Background(), fb2, true, converter.FB2ParseLimits{})
	if err != nil {
		t.Fatalf("ParseFB2CompleteLimited: %v", err)
	}
	return doc, meta
}

func TestWriteMinimalBookIsSchemaValid(t *testing.T) {
	fb2 := writeBook(t, minimalBook())
	validateXSD(t, fb2)

	// ParseFB2CompleteLimited leaves FB2Document.Title empty; the book title comes
	// back in the metadata it parses in the same pass.
	doc, complete := parseComplete(t, fb2)
	if complete.Title != "Война и мир" {
		t.Errorf("title = %q, want %q", complete.Title, "Война и мир")
	}
	sections := doc.Body.SubSections()
	if len(sections) != 1 {
		t.Fatalf("body sections = %d, want 1", len(sections))
	}
	paras := sections[0].Paragraphs()
	if len(paras) != 1 || paras[0].Text != "Текст." {
		t.Fatalf("paragraphs = %+v, want one «Текст.»", paras)
	}

	meta, err := parser.NewFB2Parser(true).Parse(bytes.NewReader(fb2))
	if err != nil {
		t.Fatalf("parser.Parse: %v", err)
	}
	if meta.Language != "ru" {
		t.Errorf("language = %q, want ru", meta.Language)
	}
	if want := []parser.Author{{Name: "Толстой Лев", Sortkey: "Толстой"}}; !reflect.DeepEqual(meta.Authors, want) {
		t.Errorf("authors = %+v, want %+v", meta.Authors, want)
	}
	if len(meta.Issues) != 0 {
		t.Errorf("issues = %v, want none", meta.Issues)
	}
}

func TestWriteEscapesText(t *testing.T) {
	const tricky = `a < b & "c" 'd'`
	b := minimalBook()
	b.Body[0].Items = []Node{text(tricky)}
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)

	doc, _ := parseComplete(t, fb2)
	paras := doc.Body.SubSections()[0].Paragraphs()
	if len(paras) != 1 || paras[0].Text != tricky {
		t.Fatalf("paragraph = %+v, want %q", paras, tricky)
	}
}

func TestWriteNoteLinkInTitle(t *testing.T) {
	b := minimalBook()
	b.Body[0].Title = &Title{Paragraphs: []*Paragraph{{Inline: []Inline{
		{Kind: InlineText, Text: "Глава"},
		{Kind: InlineNoteLink, Text: "1", Href: "#note-1"},
	}}}}
	b.NotesTitle = titled("Примечания")
	b.Notes = []*Section{{ID: "note-1", Title: titled("1"), Items: []Node{text("Сноска.")}}}
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)

	s := string(fb2)
	title := between(t, s, "<title>", "</title>", strings.Index(s, "<body>"))
	if !strings.Contains(title, `<a l:href="#note-1" type="note">1</a>`) {
		t.Errorf("section title %q lacks the note link", title)
	}
	if !strings.Contains(s, `<body name="notes">`) {
		t.Errorf("no notes body in\n%s", s)
	}
	if !strings.Contains(s, `<section id="note-1">`) {
		t.Errorf("no note section with id note-1 in\n%s", s)
	}
}

func TestWriteEpigraphsAndPoem(t *testing.T) {
	b := minimalBook()
	b.Body[0].Title = titled("Глава")
	b.Body[0].Items = []Node{
		&Epigraph{Items: []Node{text("Первый эпиграф.")}},
		&Epigraph{Items: []Node{text("Второй эпиграф.")}, TextAuthors: []*Paragraph{text("Автор")}},
		&Poem{
			Title: titled("Стихотворение"),
			Stanzas: []*Stanza{
				{Lines: [][]Inline{{{Kind: InlineText, Text: "Строка один"}}, {{Kind: InlineText, Text: "Строка два"}}}},
				{Lines: [][]Inline{{{Kind: InlineText, Text: "Строка три"}}}},
			},
		},
	}
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)

	s := string(fb2)
	for elem, want := range map[string]int{"<epigraph>": 2, "<text-author>": 1, "<poem>": 1, "<poem><title>": 1, "<stanza>": 2, "<v>": 3} {
		if got := strings.Count(s, elem); got != want {
			t.Errorf("count of %s = %d, want %d", elem, got, want)
		}
	}
}

func TestWriteCoverBinaryFirst(t *testing.T) {
	b := minimalBook()
	b.Description.CoverID = "cover.jpg"
	b.Binaries = []Binary{
		{ID: "img1.png", ContentType: "image/png", Data: []byte("png")},
		{ID: "cover.jpg", ContentType: "image/jpeg", Data: []byte("jpg")},
	}
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)

	s := string(fb2)
	first := strings.Index(s, "<binary ")
	if first < 0 {
		t.Fatalf("no binary in\n%s", s)
	}
	end := strings.Index(s[first:], ">")
	if tag := s[first : first+end]; !strings.Contains(tag, `id="cover.jpg"`) {
		t.Errorf("first binary tag %q, want the cover", tag)
	}
	if strings.Count(s, "<binary ") != 2 {
		t.Errorf("binaries = %d, want 2", strings.Count(s, "<binary "))
	}
	if !strings.Contains(s, `<coverpage><image l:href="#cover.jpg"/></coverpage>`) &&
		!strings.Contains(s, `<coverpage><image l:href="#cover.jpg"></image></coverpage>`) {
		t.Errorf("no coverpage pointing at the cover in\n%s", s)
	}
}

func TestWriteRejectsIncompleteDescription(t *testing.T) {
	cases := map[string]func(d *Description){
		"no genre":  func(d *Description) { d.Genres = nil },
		"no author": func(d *Description) { d.Authors = nil },
		"no lang":   func(d *Description) { d.Lang = "" },
		"no title":  func(d *Description) { d.BookTitle = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := minimalBook()
			mutate(&b.Description)
			Shape(b)
			err := Write(&bytes.Buffer{}, b)
			if !errors.Is(err, ErrIncompleteDescription) {
				t.Fatalf("err = %v, want ErrIncompleteDescription", err)
			}
		})
	}
}

func TestWriteRejectsDuplicateIDs(t *testing.T) {
	b := minimalBook()
	b.Notes = []*Section{
		{ID: "note-1", Title: titled("1"), Items: []Node{text("Один.")}},
		{ID: "note-1", Title: titled("2"), Items: []Node{text("Два.")}},
	}
	Shape(b)
	err := Write(&bytes.Buffer{}, b)
	if !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("err = %v, want ErrDuplicateID", err)
	}
}

// between returns the text between the first open and close markers found
// at or after from.
func between(t *testing.T, s, openTag, closeTag string, from int) string {
	t.Helper()
	if from < 0 {
		t.Fatalf("start marker not found in\n%s", s)
	}
	i := strings.Index(s[from:], openTag)
	if i < 0 {
		t.Fatalf("%s not found in\n%s", openTag, s)
	}
	start := from + i + len(openTag)
	j := strings.Index(s[start:], closeTag)
	if j < 0 {
		t.Fatalf("%s not found in\n%s", closeTag, s)
	}
	return s[start : start+j]
}

// readAuthors returns the authors the app reads from fb2, through the
// download path's parser and through the scanner's metadata parser.
func readAuthors(t *testing.T, fb2 []byte) (complete, scan []parser.Author) {
	t.Helper()
	_, meta := parseComplete(t, fb2)
	plain, err := parser.NewFB2Parser(true).Parse(bytes.NewReader(fb2))
	if err != nil {
		t.Fatalf("parser.Parse: %v", err)
	}
	if len(plain.Issues) != 0 {
		t.Fatalf("parser issues: %v", plain.Issues)
	}
	return meta.Authors, plain.Authors
}

// assertAuthors checks the names both app parsers read from fb2.
func assertAuthors(t *testing.T, fb2 []byte, want []parser.Author) {
	t.Helper()
	complete, scan := readAuthors(t, fb2)
	if !reflect.DeepEqual(complete, want) {
		t.Errorf("ParseFB2CompleteLimited authors = %+v, want %+v", complete, want)
	}
	if !reflect.DeepEqual(scan, want) {
		t.Errorf("parser.Parse authors = %+v, want %+v", scan, want)
	}
}

// The app reads an author as «Фамилия Имя» with the last name as sort key
// and leaves middle-name out. A name kept whole sits in last-name, and the
// empty first-name beside it must not let the next author's first name
// slide onto it.
func TestWriteAuthorNamesReadBack(t *testing.T) {
	var (
		tolstoy = Person{First: "Лев", Middle: "Николаевич", Last: "Толстой"}
		sorokin = Person{First: "Владимир", Last: "Сорокин"}
		doyle   = Person{Last: "Arthur Conan Doyle"}
		homer   = Person{Last: "Гомер"}
		avicena = Person{Last: "Абу Али ибн Сина"}

		tolstoyRead = parser.Author{Name: "Толстой Лев", Sortkey: "Толстой"}
		sorokinRead = parser.Author{Name: "Сорокин Владимир", Sortkey: "Сорокин"}
		doyleRead   = parser.Author{Name: "Arthur Conan Doyle", Sortkey: "Arthur Conan Doyle"}
		homerRead   = parser.Author{Name: "Гомер", Sortkey: "Гомер"}
		avicenaRead = parser.Author{Name: "Абу Али ибн Сина", Sortkey: "Абу Али ибн Сина"}
	)
	cases := []struct {
		name    string
		authors []Person
		want    []parser.Author
	}{
		{"unsplit before split", []Person{doyle, tolstoy}, []parser.Author{doyleRead, tolstoyRead}},
		{"unsplit between split", []Person{tolstoy, homer, sorokin}, []parser.Author{tolstoyRead, homerRead, sorokinRead}},
		{"unsplit after split", []Person{tolstoy, avicena}, []parser.Author{tolstoyRead, avicenaRead}},
		{"two unsplit in a row", []Person{homer, doyle, sorokin}, []parser.Author{homerRead, doyleRead, sorokinRead}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := minimalBook()
			b.Description.Authors = c.authors
			fb2 := writeBook(t, b)
			validateXSD(t, fb2)
			assertAuthors(t, fb2, c.want)
		})
	}
}

// TestWriteRejectsInvalidDescriptionValues writes a shaped book whose
// description carries values the schema rejects: Write must refuse them
// itself rather than rely on the metadata mapper never producing them.
func TestWriteRejectsInvalidDescriptionValues(t *testing.T) {
	now := time.Now()
	refused := map[string]func(d *Description){
		"genre outside the enumeration": func(d *Description) { d.Genres = []string{"prose_classic", "Fiction"} },
		"year zero":                     func(d *Description) { d.PublishYear = strings.Repeat("0", 4) },
		"three-digit year":              func(d *Description) { d.PublishYear = now.Format("2006")[1:] },
		"year with letters":             func(d *Description) { d.PublishYear = now.Format("2006")[:2] + "xx" },
		"year with a leading zero":      func(d *Description) { d.PublishYear = "0" + now.Format("2006") },
		"signed year":                   func(d *Description) { d.PublishYear = "+" + now.Format("2006") },
	}
	for name, mutate := range refused {
		t.Run(name, func(t *testing.T) {
			b := minimalBook()
			mutate(&b.Description)
			Shape(b)
			if err := Write(&bytes.Buffer{}, b); !errors.Is(err, ErrIncompleteDescription) {
				t.Fatalf("err = %v, want ErrIncompleteDescription", err)
			}
		})
	}

	accepted := map[string]func(d *Description){
		"future year":      func(d *Description) { d.PublishYear = now.AddDate(3, 0, 0).Format("2006") },
		"early year":       func(d *Description) { d.PublishYear = fmt.Sprintf("%04d", now.Year()%1000) },
		"two schema codes": func(d *Description) { d.Genres = []string{"sf", fallbackGenre} },
	}
	for name, mutate := range accepted {
		t.Run(name, func(t *testing.T) {
			b := minimalBook()
			mutate(&b.Description)
			validateXSD(t, writeBook(t, b))
		})
	}
}
