package epub2fb2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

// bookDoc is one spine document of a test book.
type bookDoc struct {
	name, body string
}

// fullBookDocs is the test book: a cover page, an imprint, a contents
// page, two parts with three chapters, a poem, an epigraph with its author,
// a table and two notes. In EPUB 3 the note links and notes are typed; in
// EPUB 2 they are bare superscript links into a notes document headed
// «Примечания», the way older tools write them.
func fullBookDocs(epub3 bool) []bookDoc {
	ref := func(n int) string {
		if epub3 {
			return fmt.Sprintf(`<a epub:type="noteref" href="notes.xhtml#n%d">%d</a>`, n, n)
		}
		return fmt.Sprintf(`<sup><a href="notes.xhtml#n%d">%d</a></sup>`, n, n)
	}
	note := func(n int, text string) string {
		if epub3 {
			return fmt.Sprintf(`<aside epub:type="footnote" id="n%d"><p>%s</p></aside>`, n, text)
		}
		return fmt.Sprintf(`<p id="n%d">%s</p>`, n, text)
	}
	contents := `<h1>Содержание</h1>`
	for _, l := range []struct{ href, text string }{
		{"part1.xhtml", "Часть 1"}, {"ch1.xhtml", "Глава 1"}, {"ch2.xhtml", "Глава 2"},
		{"part2.xhtml", "Часть 2"}, {"ch3.xhtml", "Глава 3"},
	} {
		contents += `<p><a href="` + l.href + `">` + l.text + `</a></p>`
	}
	return []bookDoc{
		{"cover.xhtml", `<div><img src="images/cover.png" alt="Обложка"/></div>`},
		{"imprint.xhtml", `<p>© Иван Петров, текст.</p><p>ISBN 978-5-17-000000-0</p><p>Все права защищены.</p>`},
		{"contents.xhtml", contents},
		{"part1.xhtml", `<h1>Часть 1</h1>`},
		{"ch1.xhtml", `<h2>Глава 1</h2><div class="epigraph"><p>Слова эпиграфа.</p><p class="text-author">Автор эпиграфа</p></div>` +
			`<p>Текст первой главы` + ref(1) + `.</p>`},
		{"ch2.xhtml", `<h2>Глава 2</h2><div class="poem"><p>Строка первая</p><p>Строка вторая</p></div>` +
			`<table><tr><td>Левая ячейка</td><td>Правая ячейка</td></tr></table>`},
		{"part2.xhtml", `<h1>Часть 2</h1>`},
		{"ch3.xhtml", `<h2>Глава 3</h2><p>Текст третьей главы` + ref(2) + `.</p>`},
		{"notes.xhtml", `<h1>Примечания</h1>` + note(1, "Первая сноска.") + note(2, "Вторая сноска.")},
	}
}

// fullBookMetadata is the OPF metadata of the test book.
const fullBookMetadata = `<dc:identifier id="uid">urn:uuid:00000000-0000-4000-8000-000000000003</dc:identifier>
<dc:title>Полная книга</dc:title>
<dc:creator>Иван Петров</dc:creator>
<dc:language>ru</dc:language>
<dc:subject>Классика</dc:subject>
<dc:description>&lt;p&gt;Аннотация книги.&lt;/p&gt;</dc:description>`

// fullBookEPUB3 builds the test book as EPUB 3: a nav document outside
// the spine and the cover image marked with the cover-image property.
func fullBookEPUB3(t testing.TB) []byte {
	t.Helper()
	files := map[string][]byte{
		"META-INF/container.xml":  []byte(containerXML),
		"OEBPS/images/cover.png":  pngBytes(t, 6, 8),
		"OEBPS/nav.xhtml":         xhtmlDoc("Оглавление", `<nav epub:type="toc"><ol><li><a href="ch1.xhtml">Глава 1</a></li></ol></nav>`),
		"OEBPS/styles/style.css":  []byte("p { margin: 0 }"),
		"OEBPS/scripts/script.js": []byte("alert(1)"),
	}
	var manifest, spine strings.Builder
	for i, d := range fullBookDocs(true) {
		files["OEBPS/"+d.name] = xhtmlDoc("Книга", d.body)
		fmt.Fprintf(&manifest, `<item id="d%d" href="%s" media-type="application/xhtml+xml"/>`+"\n", i, d.name)
		fmt.Fprintf(&spine, `<itemref idref="d%d"/>`+"\n", i)
	}
	files["OEBPS/content.opf"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
` + fullBookMetadata + `
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="cover-img" href="images/cover.png" media-type="image/png" properties="cover-image"/>
<item id="css" href="styles/style.css" media-type="text/css"/>
` + manifest.String() + `</manifest>
<spine>
` + spine.String() + `</spine>
</package>`)
	return buildEPUB(t, files)
}

// fullBookEPUB2 builds the test book as EPUB 2: an NCX, the cover named
// by a meta, and a guide naming the cover page and the contents page.
func fullBookEPUB2(t testing.TB) []byte {
	t.Helper()
	files := map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/images/cover.png": pngBytes(t, 6, 8),
	}
	var manifest, spine, ncx strings.Builder
	for i, d := range fullBookDocs(false) {
		files["OEBPS/"+d.name] = xhtmlDoc("Книга", d.body)
		fmt.Fprintf(&manifest, `<item id="d%d" href="%s" media-type="application/xhtml+xml"/>`+"\n", i, d.name)
		fmt.Fprintf(&spine, `<itemref idref="d%d"/>`+"\n", i)
		fmt.Fprintf(&ncx, `<navPoint id="np%d" playOrder="%d"><navLabel><text>%s</text></navLabel><content src="%s"/></navPoint>`,
			i, i+1, d.name, d.name)
	}
	files["OEBPS/toc.ncx"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head></head>
<docTitle><text>Полная книга</text></docTitle><navMap>` + ncx.String() + `</navMap></ncx>`)
	files["OEBPS/content.opf"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
` + fullBookMetadata + `
<meta name="cover" content="cover-img"/>
</metadata>
<manifest>
<item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>
<item id="cover-img" href="images/cover.png" media-type="image/png"/>
` + manifest.String() + `</manifest>
<spine toc="ncx">
` + spine.String() + `</spine>
<guide>
<reference type="cover" href="cover.xhtml" title="Обложка"/>
<reference type="toc" href="contents.xhtml" title="Содержание"/>
</guide>
</package>`)
	return buildEPUB(t, files)
}

// convertBytes runs Convert over an EPUB held in memory.
func convertBytes(t testing.TB, data []byte, opts *Options) (*Result, error) {
	t.Helper()
	return Convert(context.Background(), bytes.NewReader(data), int64(len(data)), *opts)
}

// mustConvert converts and checks the result against the schema.
func mustConvert(t *testing.T, data []byte, opts *Options) *Result {
	t.Helper()
	res, err := convertBytes(t, data, opts)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	validateXSD(t, res.FB2)
	return res
}

// titleTree renders a parsed section tree by titles alone: Title[...] for
// a titled section, {...} for an untitled one.
func titleTree(s *converter.FB2BodySection) string {
	var parts []string
	for _, item := range s.Content {
		switch {
		case item.Section != nil && item.Section.Title == "":
			parts = append(parts, "{"+strings.Trim(titleTree(item.Section), "[]")+"}")
		case item.Section != nil:
			parts = append(parts, item.Section.Title+titleTree(item.Section))
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// paragraphKinds lists the kinds of a parsed tree's paragraphs, in order.
func paragraphKinds(s *converter.FB2BodySection) []string {
	var out []string
	for _, item := range s.Content {
		if item.Section != nil {
			out = append(out, paragraphKinds(item.Section)...)
		} else if item.Paragraph != nil {
			out = append(out, item.Paragraph.Kind)
		}
	}
	return out
}

// noteTexts are the texts of a parsed notes body, one string per note.
func noteTexts(doc *converter.FB2Document) []string {
	out := make([]string, 0, len(doc.Notes))
	for _, n := range doc.Notes {
		var b strings.Builder
		collectFB2Text(&b, n)
		out = append(out, strings.Join(strings.Fields(b.String()), " "))
	}
	return out
}

// assertFullBook checks what both versions of the test book must give.
func assertFullBook(t *testing.T, res *Result) {
	t.Helper()
	doc, meta := parseComplete(t, res.FB2)
	if got, want := titleTree(doc.Body), "[{}, Часть 1[Глава 1[], Глава 2[]], Часть 2[Глава 3[]]]"; got != want {
		t.Errorf("tree\n got %s\nwant %s", got, want)
	}
	front := warnings(&res.Report, WarnFrontMatter)
	if len(front) != 1 || front[0].Path != "OEBPS/imprint.xhtml" || front[0].SectionID != doc.Body.Content[0].Section.ID {
		t.Errorf("front matter = %+v, want the imprint section", front)
	}
	if got, want := noteTexts(doc), []string{"1 Первая сноска.", "2 Вторая сноска."}; !slices.Equal(got, want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
	kinds := paragraphKinds(doc.Body)
	for _, k := range []string{converter.ParagraphKindEpigraph, converter.ParagraphKindTextAuthor,
		converter.ParagraphKindPoemLine, converter.ParagraphKindTable} {
		if !slices.Contains(kinds, k) {
			t.Errorf("no %s paragraph in %q", k, kinds)
		}
	}
	if meta.Title != "Полная книга" || meta.Language != "ru" || meta.Annotation != "Аннотация книги." || len(meta.Cover) == 0 {
		t.Errorf("metadata = title %q, lang %q, annotation %q, cover %d bytes", meta.Title, meta.Language, meta.Annotation, len(meta.Cover))
	}
	if len(meta.Authors) != 1 || !strings.Contains(meta.Authors[0].Name, "Петров") {
		t.Errorf("authors = %+v", meta.Authors)
	}
	scan, err := parser.NewFB2Parser(true).Parse(bytes.NewReader(res.FB2))
	if err != nil || scan.Title != "Полная книга" || len(scan.Cover) == 0 || len(scan.Issues) != 0 {
		t.Errorf("scan parse = %+v, %v", scan, err)
	}
	r := res.Report
	if r.Coverage.MissingWords != 0 || r.Coverage.SourceWords == 0 {
		t.Errorf("coverage = %+v", r.Coverage)
	}
	contents := 0
	for _, d := range r.Dropped {
		if d.Kind == DropContentsPage {
			contents++
			if d.Path != "OEBPS/contents.xhtml" || d.Words != 6 {
				t.Errorf("contents page dropped as %+v", d)
			}
		}
	}
	if contents != 1 {
		t.Errorf("dropped = %+v, want the contents page", r.Dropped)
	}
	if r.Coverage.DroppedWords != 6 {
		t.Errorf("dropped words = %d, want the contents page's 6", r.Coverage.DroppedWords)
	}
	want := Counts{Sections: 6, Paragraphs: 6, Notes: 2, Images: 1, Poems: 1}
	if r.Counts != want {
		t.Errorf("counts = %+v, want %+v", r.Counts, want)
	}
}

func TestConvertFullBook(t *testing.T) {
	res := mustConvert(t, fullBookEPUB3(t), &Options{SourceName: "kniga.epub"})
	assertFullBook(t, res)
	if g := warnings(&res.Report, WarnGuessedNote); len(g) != 0 {
		t.Errorf("typed notes reported as guessed: %+v", g)
	}
	for _, d := range res.Report.Dropped {
		if d.Kind == DropCoverPage && (d.Path != "OEBPS/cover.xhtml" || d.Reason != reasonOPFCover) {
			t.Errorf("cover page dropped as %+v", d)
		}
	}
}

// TestConvertEPUB2: the same book as EPUB 2 gives the same tree and notes.
// Its note links are bare superscripts, so each note is reported as
// guessed.
func TestConvertEPUB2(t *testing.T) {
	res := mustConvert(t, fullBookEPUB2(t), &Options{})
	assertFullBook(t, res)
	g := warnings(&res.Report, WarnGuessedNote)
	first := Warning{Code: WarnGuessedNote, Path: "OEBPS/ch1.xhtml", SectionID: "note-1", Detail: "superscript link to OEBPS/notes.xhtml#n1"}
	if len(g) != 2 || g[0] != first {
		t.Errorf("guessed notes = %+v", g)
	}
}

// TestConvertGeneratorEPUB: a book through the app's own EPUB generator
// and back keeps its section titles and paragraphs.
func TestConvertGeneratorEPUB(t *testing.T) {
	src, err := testdataFile("nested_sections.fb2")
	if err != nil {
		t.Fatal(err)
	}
	doc, meta, _, err := converter.ParseFB2CompleteLimited(context.Background(), src, true, converter.FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := converter.NewEPUBGenerator().GenerateEPUB(doc, meta)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	epub, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	res := mustConvert(t, epub, &Options{})
	got, _ := parseComplete(t, res.FB2)
	skip := map[string]bool{}
	for _, w := range warnings(&res.Report, WarnFrontMatter) {
		skip[w.SectionID] = true
	}
	if a, b := outline(doc.Body, nil), outline(got.Body, skip); !slices.Equal(a, b) {
		t.Errorf("outline\n got %q\nwant %q", b, a)
	}
	if res.Report.Coverage.MissingWords != 0 {
		t.Errorf("coverage = %+v", res.Report.Coverage)
	}
}

// outline lists a parsed tree's titled sections and paragraph texts in
// order, leaving out the top-level sections named in skip.
func outline(s *converter.FB2BodySection, skip map[string]bool) []string {
	var out []string
	for _, item := range s.Content {
		switch {
		case item.Section != nil && skip[item.Section.ID]:
		case item.Section != nil:
			if item.Section.Title != "" {
				out = append(out, "# "+item.Section.Title)
			}
			out = append(out, outline(item.Section, nil)...)
		case item.Paragraph != nil:
			out = append(out, strings.Join(strings.Fields(item.Paragraph.Text), " "))
		}
	}
	return out
}

// TestConvertBareMetadata: a hand-made book with no title, creator or
// language still converts, with a warning for each fallback.
func TestConvertBareMetadata(t *testing.T) {
	files := minimalEPUB3(t, `<h1>Первая глава</h1><p>Простой русский текст без метаданных.</p>`)
	withOPF(files, `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">x</dc:identifier></metadata>
<manifest><item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="ch1"/></spine>
</package>`)
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	for _, code := range []string{WarnFallbackTitle, WarnFallbackAuthor, WarnLangGuessed, WarnFallbackGenre} {
		if len(warnings(&res.Report, code)) != 1 {
			t.Errorf("no %s warning in %+v", code, res.Report.Warnings)
		}
	}
	if _, meta := parseComplete(t, res.FB2); meta.Title != "Первая глава" || meta.Language != "ru" {
		t.Errorf("title %q, lang %q", meta.Title, meta.Language)
	}
}

func TestConvertNoText(t *testing.T) {
	files := minimalEPUB3(t, `<p><img src="a.png"/></p>`, `<div><img src="b.png"/></div>`)
	files["OEBPS/a.png"] = pngBytes(t, 3, 3)
	files["OEBPS/b.png"] = pngBytes(t, 4, 4)
	if _, err := convertBytes(t, buildEPUB(t, files), &Options{}); !errors.Is(err, ErrNoText) {
		t.Errorf("err = %v, want ErrNoText", err)
	}
}

func TestConvertFixedLayout(t *testing.T) {
	files := minimalEPUB3(t, `<p>Страница комикса с текстом.</p>`)
	withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), "</metadata>",
		`<meta property="rendition:layout">pre-paginated</meta></metadata>`, 1))
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	if len(warnings(&res.Report, WarnFixedLayout)) != 1 {
		t.Errorf("warnings = %+v", res.Report.Warnings)
	}
}

// TestConvertSkippedItemref: a spine item that names nothing or repeats
// one already read is reported.
func TestConvertSkippedItemref(t *testing.T) {
	files := minimalEPUB3(t, `<p>Текст главы.</p>`)
	withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), "</spine>",
		`<itemref idref="ch1"/><itemref idref="missing"/></spine>`, 1))
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	if w := warnings(&res.Report, WarnSkippedItemref); len(w) != 2 || w[0].Detail != "ch1" || w[1].Detail != "missing" {
		t.Errorf("warnings = %+v", res.Report.Warnings)
	}
}

func TestConvertDeterministic(t *testing.T) {
	now := time.Now()
	opts := Options{Now: func() time.Time { return now }, NewID: func() string { return "fixed-id" }}
	data := fullBookEPUB3(t)
	a := mustConvert(t, data, &opts)
	b := mustConvert(t, data, &opts)
	if !bytes.Equal(a.FB2, b.FB2) {
		t.Error("two runs wrote different FB2")
	}
	if !bytes.Contains(a.FB2, []byte("<id>fixed-id</id>")) {
		t.Error("NewID not used")
	}
}

func TestConvertCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	data := fullBookEPUB3(t)
	if _, err := Convert(ctx, bytes.NewReader(data), int64(len(data)), Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// TestConvertCancelledLate: a cancellation during the conversion is seen
// at the next phase boundary, also when no parser polls the context again
// before the end.
func TestConvertCancelledLate(t *testing.T) {
	data := buildEPUB(t, minimalEPUB3(t, `<p>Текст книги.</p>`))
	t.Run("while the description is built", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The FB2 is not written once the context is done.
		written := false
		corruptOutputForTest = func(b []byte) []byte { written = true; return b }
		defer func() { corruptOutputForTest = nil }()
		_, err := Convert(ctx, bytes.NewReader(data), int64(len(data)), Options{NewID: func() string { cancel(); return "id" }})
		if !errors.Is(err, context.Canceled) || written {
			t.Errorf("err = %v, want context.Canceled; written %v", err, written)
		}
	})
	t.Run("after the FB2 is written", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		corruptOutputForTest = func(b []byte) []byte { cancel(); return b }
		defer func() { corruptOutputForTest = nil }()
		if _, err := Convert(ctx, bytes.NewReader(data), int64(len(data)), Options{}); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestConvertOutputLimit(t *testing.T) {
	_, err := convertBytes(t, fullBookEPUB3(t), &Options{Limits: Limits{MaxOutputBytes: 1024}})
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}

// TestConvertMissingTextWarns: text lost on the way is found by the
// coverage check and reported, and the book still converts.
func TestConvertMissingTextWarns(t *testing.T) {
	dropNodeForTest = func(n Node) bool {
		p, ok := n.(*Paragraph)
		return ok && plainText(p.Inline) == "Пропавшее слово"
	}
	t.Cleanup(func() { dropNodeForTest = nil })
	files := minimalEPUB3(t, `<h1>Глава</h1><p>Обычный текст.</p><p>Пропавшее слово</p>`)
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	w := warnings(&res.Report, WarnTextMissing)
	if len(w) != 1 || !strings.Contains(w[0].Detail, "пропавшее") || !strings.Contains(w[0].Detail, "слово") {
		t.Errorf("warnings = %+v", res.Report.Warnings)
	}
	if c := res.Report.Coverage; c.MissingWords != 2 || !slices.Equal(c.MissingSample, []string{"пропавшее", "слово"}) {
		t.Errorf("coverage = %+v", c)
	}
}

// TestConvertCoverageOfWrittenText: the coverage check reads the FB2 as
// written, and words the converter makes up, such as a note's title, are
// no proof that a source word was kept.
func TestConvertCoverageOfWrittenText(t *testing.T) {
	t.Run("a note title credits no source word", func(t *testing.T) {
		dropNodeForTest = func(n Node) bool {
			p, ok := n.(*Paragraph)
			return ok && plainText(p.Inline) == "Потерянное"
		}
		t.Cleanup(func() { dropNodeForTest = nil })
		files := minimalEPUB3(t, `<h1>Глава</h1><p>Потерянное</p><p>Текст <a epub:type="noteref" href="#n">Потерянное</a>.</p>`+
			`<aside epub:type="footnote" id="n"><p>Пояснение.</p></aside>`)
		res := mustConvert(t, buildEPUB(t, files), &Options{})
		if c := res.Report.Coverage; c.MissingWords != 1 || !slices.Equal(c.MissingSample, []string{"потерянное"}) {
			t.Errorf("coverage = %+v", c)
		}
	})
	t.Run("a title from the table of contents credits no source word", func(t *testing.T) {
		dropNodeForTest = func(n Node) bool {
			p, ok := n.(*Paragraph)
			return ok && plainText(p.Inline) == "Глава"
		}
		t.Cleanup(func() { dropNodeForTest = nil })
		res := mustConvert(t, buildEPUB(t, minimalEPUB3(t, `<p>Глава</p><p>Текст.</p>`)), &Options{})
		if c := res.Report.Coverage; c.MissingWords != 1 || len(warnings(&res.Report, WarnTOCTitles)) != 1 {
			t.Errorf("coverage = %+v, warnings %+v", c, res.Report.Warnings)
		}
	})
	t.Run("text lost from the written FB2", func(t *testing.T) {
		corruptOutputForTest = func(b []byte) []byte { return bytes.Replace(b, []byte("Исчезающее слово"), nil, 1) }
		t.Cleanup(func() { corruptOutputForTest = nil })
		files := minimalEPUB3(t, `<h1>Глава</h1><p>Исчезающее слово</p><p>Текст.</p>`)
		res := mustConvert(t, buildEPUB(t, files), &Options{})
		if c := res.Report.Coverage; c.MissingWords != 2 || len(warnings(&res.Report, WarnTextMissing)) != 1 {
			t.Errorf("coverage = %+v, warnings %+v", c, res.Report.Warnings)
		}
	})
}

// TestConvertCoverCaseAlias is the reviewer's case through Convert: the
// OPF names cover.png, the cover page COVER.PNG. The cover page is the
// cover, not a body section, and the image is one binary.
func TestConvertCoverCaseAlias(t *testing.T) {
	files := minimalEPUB3(t, `<p><img src="COVER.PNG"/></p>`, `<h1>Глава</h1><p>Текст главы.</p>`)
	files["OEBPS/cover.png"] = pngBytes(t, 2, 2)
	withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), "</manifest>",
		`<item id="cover" href="cover.png" media-type="image/png" properties="cover-image"/></manifest>`, 1))
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	doc, meta := parseComplete(t, res.FB2)
	if got := titleTree(doc.Body); got != "[Глава[]]" {
		t.Errorf("tree = %s", got)
	}
	if len(meta.Cover) == 0 || len(doc.Binary) != 1 || res.Report.Counts.Images != 1 {
		t.Errorf("cover %d bytes, binaries %d, counts %+v", len(meta.Cover), len(doc.Binary), res.Report.Counts)
	}
}

// TestConvertReportsGuessedCover: with no OPF cover, a first page holding
// one image is taken as the cover, and the report says so.
func TestConvertReportsGuessedCover(t *testing.T) {
	files := minimalEPUB3(t, `<p><img src="front.png"/></p>`, `<h1>Глава</h1><p>Текст главы.</p>`)
	files["OEBPS/front.png"] = pngBytes(t, 2, 2)
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	want := Dropped{Kind: DropCoverPage, Path: "OEBPS/ch1.xhtml", Reason: reasonFirstImagePage}
	if !slices.Contains(res.Report.Dropped, want) {
		t.Errorf("dropped = %+v, want %+v", res.Report.Dropped, want)
	}
}

// TestSelfCheck: output the app's parsers cannot read, or read with
// issues, fails the conversion.
func TestSelfCheck(t *testing.T) {
	good := writeBook(t, minimalBook())
	if err := selfCheck(context.Background(), good); err != nil {
		t.Fatalf("valid book: %v", err)
	}
	bad := map[string][]byte{
		"not FB2": []byte(`<?xml version="1.0"?><html><body>x</body></html>`),
		// Only the scanner's parser trips over a mismatched end tag.
		"mismatched tag": bytes.Replace(good, []byte("<p>Текст.</p>"), []byte("<p>Текст.</section>"), 1),
		"cover not base64": []byte(strings.NewReplacer(
			"</title-info>", `<coverpage><image xmlns:l="http://www.w3.org/1999/xlink" l:href="#c.png"/></coverpage></title-info>`,
			"</FictionBook>", `<binary id="c.png" content-type="image/png">@@ not base64 @@</binary></FictionBook>`,
		).Replace(string(good))),
	}
	for name, fb2 := range bad {
		if err := selfCheck(context.Background(), fb2); !errors.Is(err, ErrSelfCheck) {
			t.Errorf("%s: err = %v, want ErrSelfCheck", name, err)
		}
	}
}

// TestConvertNonLinear: a linear="no" document comes after the linear
// ones and is reported.
func TestConvertNonLinear(t *testing.T) {
	files := minimalEPUB3(t, `<h1>Приложение</h1><p>Справка.</p>`, `<h1>Глава</h1><p>Текст.</p>`)
	withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), `<itemref idref="ch1"/>`, `<itemref idref="ch1" linear="no"/>`, 1))
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	doc, _ := parseComplete(t, res.FB2)
	if got := titleTree(doc.Body); got != "[Глава[], Приложение[]]" {
		t.Errorf("tree = %s", got)
	}
	if w := warnings(&res.Report, WarnBackMatter); len(w) != 1 || w[0].Path != "OEBPS/ch1.xhtml" {
		t.Errorf("warnings = %+v", res.Report.Warnings)
	}
}

// TestConvertNotesLandmark: a guide entry marks the notes document, so
// bare superscript links into it are notes; a link spelled with another
// case still reaches its note.
func TestConvertNotesLandmark(t *testing.T) {
	files := minimalEPUB2(t, `<h1>Глава</h1><p>Раз<sup><a href="CH2.XHTML#n1">1</a></sup> и два<sup><a href="ch2.xhtml#n2">2</a></sup>.</p>`,
		`<p id="n1">Первая сноска.</p><p id="n2">Вторая сноска.</p>`)
	withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), "</package>",
		`<guide><reference type="notes" href="ch2.xhtml" title="Сноски"/></guide></package>`, 1))
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	doc, _ := parseComplete(t, res.FB2)
	if got := noteTexts(doc); !slices.Equal(got, []string{"1 Первая сноска.", "2 Вторая сноска."}) {
		t.Errorf("notes = %q (warnings %+v)", got, res.Report.Warnings)
	}
}

// TestConvertSkipsNonXHTMLSpineItem: an image in the spine is not read as
// text.
func TestConvertSkipsNonXHTMLSpineItem(t *testing.T) {
	files := minimalEPUB3(t, `<h1>Глава</h1><p>Текст.</p>`)
	files["OEBPS/page.png"] = pngBytes(t, 4, 4)
	withOPF(files, strings.NewReplacer(
		"</manifest>", `<item id="pg" href="page.png" media-type="image/png"/></manifest>`,
		"</spine>", `<itemref idref="pg"/></spine>`).Replace(string(files["OEBPS/content.opf"])))
	res := mustConvert(t, buildEPUB(t, files), &Options{})
	w := warnings(&res.Report, WarnSkippedItemref)
	if len(w) != 1 || w[0].Path != "OEBPS/page.png" || res.Report.Coverage.SourceWords != 2 {
		t.Errorf("warnings = %+v, coverage %+v", res.Report.Warnings, res.Report.Coverage)
	}
}

// TestConvertFailsSelfCheck: output the app's parsers cannot read is
// refused, not returned.
func TestConvertFailsSelfCheck(t *testing.T) {
	corruptOutputForTest = func(fb2 []byte) []byte {
		return bytes.Replace(fb2, []byte("</p>"), []byte("</section>"), 1)
	}
	t.Cleanup(func() { corruptOutputForTest = nil })
	if _, err := convertBytes(t, fullBookEPUB3(t), &Options{}); !errors.Is(err, ErrSelfCheck) {
		t.Errorf("err = %v, want ErrSelfCheck", err)
	}
}
