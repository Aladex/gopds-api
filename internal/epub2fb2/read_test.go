package epub2fb2

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/text/encoding/charmap"

	"gopds-api/internal/converter"
)

// docPath is the archive path the test documents are read as.
const docPath = "OEBPS/ch1.xhtml"

// testImages are the archive files the test documents' images point at.
func testImages(t testing.TB) map[string][]byte {
	return map[string][]byte{
		"OEBPS/img/a.png":   pngBytes(t, 4, 3),
		"OEBPS/img/b.jpg":   jpegBytes(t, 5, 2),
		"OEBPS/cover.png":   pngBytes(t, 6, 8),
		"OEBPS/img/bad.png": []byte("not an image at all"),
	}
}

// newTestContext is a read context over testImages with no notes.
func newTestContext(t testing.TB) *readContext {
	files := testImages(t)
	rep := &reportBuilder{}
	return &readContext{
		Lim:   DefaultLimits(),
		Notes: noNotes{},
		Images: newImageStore(func(p string) ([]byte, error) {
			if b, ok := files[p]; ok {
				return b, nil
			}
			return nil, errors.New("no such file")
		}, rep),
		Rep: rep,
	}
}

// readBody reads body markup as the document docPath.
func readBody(t *testing.T, rc *readContext, body string) docFlow {
	t.Helper()
	f, err := readDocument(docPath, xhtmlDoc("Глава", body), rc)
	if err != nil {
		t.Fatalf("readDocument: %v", err)
	}
	return f
}

func TestReadDocumentBlocks(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string
	}{
		{"p", `<p>Текст абзаца.</p>`, []string{"p:Текст абзаца."}},
		{"br-split", `<p>a<br/>b</p>`, []string{"p:a", "p:b"}},
		{"br-in-emphasis", `<p><i>a<br/>b</i> c</p>`, []string{"p:<i>a</i>", "p:<i>b</i> c"}},
		{"loose-text", `Текст <b>жирный</b><p>абзац</p>`, []string{"p:Текст <b>жирный</b>", "p:абзац"}},
		{"div-inline", `<div>Просто <em>текст</em></div>`, []string{"p:Просто <i>текст</i>"}},
		{"div-blocks", `<div><p>один</p><div><p>два</p></div></div>`, []string{"p:один", "p:два"}},
		{"unknown-element", `<chapter-body><p>один</p></chapter-body><custom>два</custom>`, []string{"p:один", "p:два"}},
		{"inline-wrapping-blocks", `<span><p>один</p><p>два</p></span>`, []string{"p:один", "p:два"}},
		{"blockquote", `<blockquote><p>цитата</p><p class="text-author">Автор</p></blockquote>`,
			[]string{"cite{p:цитата|author:Автор}"}},
		{"cite-generator", `<p class="cite">раз</p><p class="cite">два</p><p class="text-author">Автор</p><p>дальше</p>`,
			[]string{"cite{p:раз;p:два|author:Автор}", "p:дальше"}},
		// The generator writes an FB2 cite holding only an author line as a
		// lone text-author paragraph.
		{"lone-text-author", `<p>Предисловие.</p><p class="text-author">Автор</p><p class="text-author">Город</p><p>дальше</p>`,
			[]string{"p:Предисловие.", "cite{|author:Автор;Город}", "p:дальше"}},
		{"text-author-after-wrapped-quote", `<div><blockquote><p>цитата</p></blockquote></div><p class="text-author">Автор</p>`,
			[]string{"cite{p:цитата|author:Автор}"}},
		{"epigraph-class", `<div class="epigraph"><p>Эпиграф.</p><p class="text-author">Пушкин</p></div>`,
			[]string{"epigraph{p:Эпиграф.|author:Пушкин}"}},
		{"epigraph-epubtype", `<blockquote epub:type="epigraph"><p>Эпиграф.</p></blockquote><p class="text-author">Пушкин</p>`,
			[]string{"epigraph{p:Эпиграф.|author:Пушкин}"}},
		{"epigraph-generator", `<p class="epigraph">раз</p><p class="epigraph">два</p><p class="text-author">Автор</p>`,
			[]string{"epigraph{p:раз;p:два|author:Автор}"}},
		{"poem-generator", `<div class="poem"><div class="stanza"><p class="poem-line">Строка 1</p><p class="poem-line">Строка 2</p></div>` +
			`<div class="stanza"><p>Строка 3</p></div></div>`,
			[]string{"poem{stanza:[Строка 1/Строка 2];stanza:[Строка 3]}"}},
		{"poem-title-heading", `<div class="poem"><h3>Название</h3><p>Строка</p><p class="text-author">Автор</p></div>`,
			[]string{"poem{title:Название;stanza:[Строка]|author:Автор}"}},
		{"poem-title-class", `<div class="poem"><p class="title">Название</p><div class="stanza"><p>Строка</p></div></div>`,
			[]string{"poem{title:Название;stanza:[Строка]}"}},
		{"poem-class-guess", `<p class="Стихи">Раз</p><p class="Стихи">Два</p><p class="Стихи"></p><p class="Стихи">Три</p><p>Проза</p>`,
			[]string{"poem{stanza:[Раз/Два];stanza:[Три]}", "p:Проза"}},
		{"poem-paragraph-stanzas", `<div class="poem"><p>Раз<br/>Два</p><p>Три<br/>Четыре</p></div>` +
			`<div class="poem"><p>Пять</p><p>Шесть</p></div>`,
			[]string{"poem{stanza:[Раз/Два];stanza:[Три/Четыре]}", "poem{stanza:[Пять/Шесть]}"}},
		{"poem-br", `<p class="verse">Раз<br/>Два<br/><br/>Три</p>`, []string{"poem{stanza:[Раз/Два];stanza:[Три]}"}},
		{"heading-multiline", `<h1>ЧАСТЬ<br/>ПЕРВАЯ</h1>`, []string{"h1:ЧАСТЬ;ПЕРВАЯ"}},
		{"heading-blank-line", `<h1>ЧАСТЬ<br/><br/>ПЕРВАЯ</h1>`, []string{"h1:ЧАСТЬ;;ПЕРВАЯ"}},
		{"dinkus", `<p>* * *</p><p>***</p><p>⁂</p>`, []string{"subtitle:* * *", "subtitle:***", "subtitle:⁂"}},
		{"subtitle-class", `<p class="subtitle">Подзаголовок</p>`, []string{"subtitle:Подзаголовок"}},
		{"hr", `<p>a</p><hr/><p>b</p>`, []string{"p:a", "empty", "p:b"}},
		{"empty-p", `<p>a</p><p></p><p>&nbsp;</p><p> </p><div class="emptyline"></div><p>b</p>`, []string{"p:a", "empty", "p:b"}},
		{"empty-div-is-nothing", `<p>a</p><div></div><p>b</p>`, []string{"p:a", "p:b"}},
		{"table", `<table><caption>Таблица</caption><thead><tr><th>Имя</th><th>Год</th></tr></thead>` +
			`<tbody><tr><td colspan="2">Пусто <b>совсем</b></td></tr><tr><td rowspan="2"><p>один</p><p>два</p></td></tr></tbody></table>`,
			[]string{"p:Таблица", "table{th:Имя|th:Год;td colspan=2:Пусто <b>совсем</b>;td rowspan=2:один два}"}},
		{"img-block", `<p><img src="img/a.png" alt="картинка"/></p><div class="image"><img src="img/b.jpg"/></div>`,
			[]string{"image:#img1.png", "image:#img2.jpg"}},
		{"img-inline", `<p>Текст <img src="img/a.png"/> дальше</p>`, []string{"p:Текст <img #img1.png> дальше"}},
		{"img-same-twice", `<p><img src="img/a.png"/></p><p><img src="../OEBPS/img/a.png"/></p>`,
			[]string{"image:#img1.png", "image:#img1.png"}},
		{"svg-image", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 4 3">` +
			`<image width="4" height="3" xlink:href="img/a.png"/></svg>`, []string{"image:#img1.png"}},
		{"list-ul", `<ul><li>один</li><li>два</li></ul>`, []string{"p:• один", "p:• два"}},
		{"list-ol", `<ol><li>один</li><li>два</li></ol><ol start="7"><li><p>семь</p><p>ещё</p></li></ol>`,
			[]string{"p:1. один", "p:2. два", "p:7. семь", "p:ещё"}},
		{"list-nested", `<ul><li>один<ul><li>вложенный</li></ul></li></ul>`, []string{"p:• один", "p:• вложенный"}},
		{"dl", `<dl><dt>Термин</dt><dd>Определение</dd></dl>`, []string{"p:<b>Термин</b>", "p:Определение"}},
		{"pre", "<pre>строка 1\n  строка 2\n\nстрока 3</pre>",
			[]string{"p:<code>строка 1</code>", "p:<code>  строка 2</code>", "empty", "p:<code>строка 3</code>"}},
		{"figure", `<figure><img src="img/a.png"/><figcaption>Подпись</figcaption></figure>`, []string{"image:#img1.png", "p:Подпись"}},
		{"aside-not-note", `<aside><p>Врезка</p></aside>`, []string{"cite{p:Врезка}"}},
		{"script-style", `<p>Слово</p><script>var x = "скрипт";</script><style>p{}</style><noscript>нет</noscript>`,
			[]string{"p:Слово"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc := newTestContext(t)
			f := readBody(t, rc, c.body)
			if got := dumpFlow(&f); !reflect.DeepEqual(got, c.want) {
				t.Errorf("flow\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// TestReadEmptyLineClass: an element of an empty-line class is an empty
// line only when it holds nothing; one with text keeps its text.
func TestReadEmptyLineClass(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`<p class="empty-line"></p>`, "empty"},
		{`<p class="empty-line">&#160;</p>`, "empty"},
		{`<p class="empty-line">Потерянное</p>`, "p:Потерянное"},
		{`<div class="empty-line"><p>Абзац</p></div>`, "p:Абзац"},
		{`<p class="empty-line"><img src="img/a.png"/></p>`, "image:#img1.png"},
	} {
		f := readBody(t, newTestContext(t), c.body)
		if got := dumpFlow(&f); !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%s: flow %q, want %q", c.body, got, c.want)
		}
	}
}

func TestReadDocumentBlockReports(t *testing.T) {
	t.Run("remote image", func(t *testing.T) {
		rc := newTestContext(t)
		f := readBody(t, rc, `<p><img src="https://example.com/a.png"/></p><p>текст</p>`)
		if got := dumpFlow(&f); !reflect.DeepEqual(got, []string{"p:текст"}) {
			t.Errorf("flow = %q", got)
		}
		want := []Dropped{{Kind: DropImage, Path: "https://example.com/a.png", Reason: "remote"}}
		if got := rc.Rep.report().Dropped; !reflect.DeepEqual(got, want) {
			t.Errorf("dropped = %+v, want %+v", got, want)
		}
	})
	t.Run("guessed poem", func(t *testing.T) {
		rc := newTestContext(t)
		readBody(t, rc, `<p class="Стихи">Раз</p><p class="Стихи">Два</p>`)
		rep := rc.Rep.report()
		if w := warnings(&rep, WarnGuessedPoem); len(w) != 1 || w[0].Path != docPath {
			t.Errorf("warnings = %+v, want one guessed_poem for %s", rep.Warnings, docPath)
		}
	})
	t.Run("script and style are not words", func(t *testing.T) {
		rc := newTestContext(t)
		f := readBody(t, rc, `<p>Слово</p><script>var скрипт;</script><style>p{}</style><noscript>нет</noscript>`)
		if f.Words != 1 {
			t.Errorf("words = %d, want 1", f.Words)
		}
	})
}

func TestReadDocumentClassHeadings(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string
	}{
		{"classes", `<div class="title"><p>Глава 1</p></div><p>текст</p><p class="title2">Раздел</p><div class="title3"><p>Пункт</p></div>` +
			`<p class="title6">Мелко</p>`,
			[]string{"h1:Глава 1", "p:текст", "h2:Раздел", "h3:Пункт", "h6:Мелко"}},
		{"title block of two lines", `<div class="title1"><p>Часть 1</p><p>Начало</p></div>`, []string{"h1:Часть 1;Начало"}},
		{"h-tags", `<h1>Глава 1</h1><p>текст</p><h2>Раздел</h2><h3>Пункт</h3>`, []string{"h1:Глава 1", "p:текст", "h2:Раздел", "h3:Пункт"}},
		{"part on a section", `<section epub:type="part"><h1>Часть первая</h1><p>вступление</p></section>`,
			[]string{"h1 part:Часть первая", "p:вступление"}},
		{"part on the heading", `<h2 epub:type="part">Часть вторая</h2><h3>Глава</h3>`, []string{"h2 part:Часть вторая", "h3:Глава"}},
		{"heading without text", `<h2></h2><p>текст</p>`, []string{"p:текст"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := readBody(t, newTestContext(t), c.body)
			if got := dumpFlow(&f); !reflect.DeepEqual(got, c.want) {
				t.Errorf("flow\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// stubNotes resolves note links to fixed ids and calls the elements with
// the listed ids note bodies.
type stubNotes struct {
	ids    map[string]string // "path#fragment" -> note id
	bodies map[string]bool   // element ids that are note bodies
}

func (s stubNotes) NoteFor(doc, href string) (string, bool) {
	target, frag, external, err := resolveRef(doc, href)
	if err != nil || external {
		return "", false
	}
	id, ok := s.ids[target+"#"+frag]
	return id, ok
}

func (s stubNotes) IsNoteBody(n *html.Node) bool { return s.bodies[attr(n, "id")] }

func TestReadDocumentNoteLinks(t *testing.T) {
	rc := newTestContext(t)
	rc.Notes = stubNotes{ids: map[string]string{docPath + "#n1": "note-1"}, bodies: map[string]bool{"n1": true}}
	f := readBody(t, rc, `<h2>Глава<a href="#n1">*</a></h2><p>Текст<sup><a href="ch1.xhtml#n1">1</a></sup> и <a href="#other">ссылка</a></p>`+
		`<aside id="n1"><p>Примечание</p></aside>`)
	want := []string{"h2:Глава<note #note-1>*</note>", "p:Текст<sup><note #note-1>1</note></sup> и ссылка"}
	if got := dumpFlow(&f); !reflect.DeepEqual(got, want) {
		t.Errorf("flow\n got %q\nwant %q", got, want)
	}
	if f.Words != 4 {
		t.Errorf("words = %d, want 4: the note body is not this document's text", f.Words)
	}
}

func TestReadDocumentAnchors(t *testing.T) {
	f := readBody(t, newTestContext(t), `<h1 id="top">Глава</h1><p id="a">один</p><div id="b"><p>два <span id="c">три</span></p></div>`+
		`<p><a name="old"></a>четыре</p><a id="end"></a>`)
	var got [][]string
	for _, it := range f.Items {
		got = append(got, it.Anchors)
	}
	p := docPath + "#"
	want := [][]string{{p + "top"}, {p + "a"}, {p + "b", p + "c"}, {p + "old"}, {p + "end"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("anchors\n got %q\nwant %q", got, want)
	}
	if last := f.Items[len(f.Items)-1]; last.Node != nil || last.Heading != nil {
		t.Errorf("the trailing anchors should stand alone, got %+v", last)
	}
}

func TestReadDocumentStats(t *testing.T) {
	rc := newTestContext(t)
	f := readBody(t, rc, `<p>Раз два, три 123.</p><p><a href="ch2.xhtml">Четыре пять</a> <a href="https://x.org">шесть</a></p>`)
	if f.Words != 6 || f.InternalLinkWords != 2 || f.ImageOnly != "" {
		t.Errorf("words %d, internal link words %d, image only %q; want 6, 2, none", f.Words, f.InternalLinkWords, f.ImageOnly)
	}
	if f.Path != docPath || !f.Linear {
		t.Errorf("path %q linear %v", f.Path, f.Linear)
	}
	f = readBody(t, rc, `<div class="cover"><img src="img/a.png" alt="Обложка"/></div>`)
	if f.ImageOnly != "OEBPS/img/a.png" {
		t.Errorf("image only = %q", f.ImageOnly)
	}
	f = readBody(t, rc, `<p><img src="img/a.png"/></p><p><img src="img/b.jpg"/></p>`)
	if f.ImageOnly != "" {
		t.Errorf("two images: image only = %q, want none", f.ImageOnly)
	}
	if got := wordTokens("Ёлка, ёлка! I'm 42-й"); !reflect.DeepEqual(got, []string{"ёлка", "ёлка", "i", "m", "й"}) {
		t.Errorf("wordTokens = %q", got)
	}
}

func TestReadDocumentCharsetCP1251(t *testing.T) {
	enc := func(s string) []byte {
		b, err := charmap.Windows1251.NewEncoder().Bytes([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	body := `<body><p>Привет, мир</p></body></html>`
	docs := map[string][]byte{
		"xml prolog": enc(`<?xml version="1.0" encoding="windows-1251"?>` +
			`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>x</title></head>` + body),
		"meta charset":             enc(`<html xmlns="http://www.w3.org/1999/xhtml"><head><meta charset="windows-1251"/></head>` + body),
		"meta http-equiv":          enc(`<html><head><meta http-equiv="Content-Type" content="text/html; charset=windows-1251"/></head>` + body),
		"utf-8 bom":                append([]byte("\uFEFF"), []byte(`<html><head></head>`+body)...),
		"utf-8 declared otherwise": []byte(`<?xml version="1.0" encoding="windows-1251"?><html><head></head>` + body),
	}
	for name, data := range docs {
		t.Run(name, func(t *testing.T) {
			f, err := readDocument(docPath, data, newTestContext(t))
			if err != nil {
				t.Fatal(err)
			}
			if got := dumpFlow(&f); !reflect.DeepEqual(got, []string{"p:Привет, мир"}) {
				t.Errorf("flow = %q", got)
			}
		})
	}
}

// TestDecodeDocument pins the decoding order: a byte order mark, then
// valid UTF-8, then the prolog's encoding, then a meta charset.
func TestDecodeDocument(t *testing.T) {
	cp := func(s string) []byte {
		b, err := charmap.Windows1251.NewEncoder().Bytes([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	koi := func(s string) []byte {
		b, err := charmap.KOI8R.NewEncoder().Bytes([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cases := map[string][]byte{
		"prolog":                 cp(`<?xml version="1.0" encoding="windows-1251"?><p>Привет</p>`),
		"prolog wins over meta":  koi(`<?xml version="1.0" encoding="koi8-r"?><meta charset="windows-1251"/><p>Привет</p>`),
		"meta":                   cp(`<meta charset="windows-1251"/><p>Привет</p>`),
		"utf-8 whatever it says": []byte(`<?xml version="1.0" encoding="koi8-r"?><p>Привет</p>`),
	}
	for name, data := range cases {
		if got := string(decodeDocument(data)); !strings.Contains(got, "<p>Привет</p>") {
			t.Errorf("%s: decoded %q", name, got)
		}
	}
}

func TestReadDocumentDepthLimit(t *testing.T) {
	rc := newTestContext(t)
	deep := xhtmlDoc("x", strings.Repeat("<div>", 2000)+"текст"+strings.Repeat("</div>", 2000))
	if _, err := readDocument(docPath, deep, rc); !errors.Is(err, ErrTooLarge) {
		t.Errorf("2000 nested divs: err = %v, want ErrTooLarge", err)
	}
	rc.Lim.MaxHTMLDepth = 8
	six := strings.Repeat("<div>", 6) + "<p>x</p>" + strings.Repeat("</div>", 6)
	if _, err := readDocument(docPath, xhtmlDoc("x", six), rc); !errors.Is(err, ErrTooLarge) {
		t.Errorf("depth past the configured limit: err = %v, want ErrTooLarge", err)
	}
	rc = newTestContext(t)
	data := xhtmlDoc("x", "<p>"+strings.Repeat("слово ", 100)+"</p>")
	rc.Lim.MaxDocumentBytes = int64(len(data) - 1)
	if _, err := readDocument(docPath, data, rc); !errors.Is(err, ErrTooLarge) {
		t.Errorf("document past MaxDocumentBytes: err = %v, want ErrTooLarge", err)
	}
	rc.Lim.MaxDocumentBytes = int64(len(data))
	if _, err := readDocument(docPath, data, rc); err != nil {
		t.Errorf("document at MaxDocumentBytes: err = %v", err)
	}
	rc = newTestContext(t)
	rc.Images = newImageStore(func(string) ([]byte, error) { return nil, ErrTooLarge }, rc.Rep)
	if _, err := readDocument(docPath, xhtmlDoc("x", `<p>текст <img src="img/a.png"/></p>`), rc); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an image past the archive budget: err = %v, want ErrTooLarge", err)
	}
}

// TestReadDocumentWritesValidFB2 puts every block case into one section,
// writes it and reads it back: the output is schema-valid and the app's
// download-path parser reads back every word of the source text, in order.
// TestReadDocumentSubfolder reads a document below the package folder:
// image sources, links and anchors resolve against its own path.
func TestReadDocumentSubfolder(t *testing.T) {
	const path = "OEBPS/text/part1/ch2.xhtml"
	rc := newTestContext(t)
	rc.Notes = stubNotes{ids: map[string]string{"OEBPS/text/notes.xhtml#n1": "note-1"}}
	f, err := readDocument(path, xhtmlDoc("x", `<p id="a">Текст<a href="../notes.xhtml#n1">1</a> <img src="../../img/a.png"/></p>`+
		`<p><img src="../../../../etc/passwd"/>дальше</p>`), rc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p:Текст<note #note-1>1</note> <img #img1.png>", "p:дальше"}
	if got := dumpFlow(&f); !reflect.DeepEqual(got, want) {
		t.Errorf("flow\n got %q\nwant %q", got, want)
	}
	if got := f.Items[0].Anchors; !reflect.DeepEqual(got, []string{path + "#a"}) {
		t.Errorf("anchors = %q", got)
	}
	if d := rc.Rep.report().Dropped; len(d) != 1 || d[0].Kind != DropImage || !strings.Contains(d[0].Reason, "unsafe") {
		t.Errorf("dropped = %+v, want the image outside the archive", d)
	}
}

// intrawordMarkup sets parts of words in other faces: the words stay
// whole.
const intrawordMarkup = `<p>anti<em>matter</em> inter<strong>national</strong></p>`

// TestOrderedOracleJoinsInlineText: the oracles of the ordered check read
// words across inline markup, the way a reader sees them, and part them
// only at blocks and line breaks.
func TestOrderedOracleJoinsInlineText(t *testing.T) {
	if got, want := sourceWords(t, intrawordMarkup+`<p>one<br/>two</p><p>three</p>`),
		[]string{"antimatter", "international", "one", "two", "three"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sourceWords = %q, want %q", got, want)
	}
	fb2 := []byte(`<FictionBook><body><section><p>anti<emphasis>matter</emphasis> inter<strong>national</strong></p>` +
		`<p>one</p><p>two</p></section></body><body name="notes"><section><p>note</p></section></body></FictionBook>`)
	if got, want := fb2BodyWords(t, fb2), []string{"antimatter", "international", "one", "two"}; !reflect.DeepEqual(got, want) {
		t.Errorf("fb2BodyWords = %q, want %q", got, want)
	}
}

// TestReadDocumentWritesInOrder reads a document with every block kind,
// writes it, and compares the words of the written main body, in the order
// the XML holds them, with the source's words in their order. It looks at
// the writer's own output, before any parser's representation.
func TestReadDocumentWritesInOrder(t *testing.T) {
	body := readerShowcase +
		`<div class="poem"><p class="epigraph">Эпиграф стиха</p><p class="text-author">Пушкин</p><p>Строка стиха</p></div>` +
		`<div class="poem"><p class="date">Весной</p><p>Первый стих</p></div>` +
		`<div class="poem"><p>Раз</p><p class="text-author">Не конец</p><p>Два</p><p class="text-author">Автор стиха</p></div>` +
		intrawordMarkup
	rc := newTestContext(t)
	f := readBody(t, rc, body)
	b := minimalBook()
	b.Body = buildBody([]docFlow{f}, nil, nil, "", rc.Rep).Sections
	b.Binaries = rc.Images.Binaries()
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)
	if got, want := fb2BodyWords(t, fb2), sourceWords(t, body); !reflect.DeepEqual(got, want) {
		t.Errorf("written words out of source order\n got %q\nwant %q", got, want)
	}
}

// fb2InlineElements are the FB2 elements inside a line of text; every
// other element starts or ends one. The list is the oracle's own, not the
// writer's.
var fb2InlineElements = fieldSet("strong emphasis strikethrough sup sub code a style")

// fb2BodyWords returns the words of the first body of an FB2 document in
// the order its XML holds them. Text is joined across inline elements and
// parted at every other element, so a word split by markup stays one word
// and a space the writer adds inside a word shows.
func fb2BodyWords(t *testing.T, fb2 []byte) []string {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(fb2))
	var text strings.Builder
	depth, bodies := 0, 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return wordTokens(text.String())
		}
		if err != nil {
			t.Fatal(err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if tok.Name.Local == "body" {
				bodies++
			}
			if bodies == 1 {
				depth++
				if !fb2InlineElements[tok.Name.Local] {
					text.WriteByte(' ')
				}
			}
		case xml.EndElement:
			if bodies == 1 {
				depth--
				if !fb2InlineElements[tok.Name.Local] {
					text.WriteByte(' ')
				}
				if depth == 0 {
					bodies++
				}
			}
		case xml.CharData:
			if bodies == 1 && depth > 0 {
				text.Write(tok)
			}
		}
	}
}

// readerShowcase is markup with every block kind the reader maps.
const readerShowcase = `<p>Первый <b>жирный</b> и <i>курсив</i> <a href="https://example.com">ссылка</a> x<sup>2</sup>.</p>` +
	`<blockquote><p>Цитата</p><p class="text-author">Автор цитаты</p></blockquote>` +
	`<div class="epigraph"><p>Эпиграф</p><p class="text-author">Автор эпиграфа</p></div>` +
	`<div class="poem"><h3>Стихотворение</h3><div class="stanza"><p>Строка один</p><p>Строка два</p></div></div>` +
	`<p>* * *</p><hr/><table><tr><th>Имя</th></tr><tr><td colspan="2">Ячейка</td></tr></table>` +
	`<ul><li>Пункт списка</li></ul><dl><dt>Термин</dt><dd>Определение</dd></dl><pre>код программы</pre>` +
	`<figure><img src="img/a.png"/><figcaption>Подпись рисунка</figcaption></figure><p>Конец <img src="img/b.jpg"/> текста</p>`

// TestReadDocumentWritesValidFB2 is the compatibility check with the app's
// parsers: both read the written document, and the download parser gives
// back every word. It compares multisets: that parser places a late
// epigraph's own section after the poem it precedes, so it cannot show
// order. TestReadDocumentWritesInOrder checks order on the written XML.
func TestReadDocumentWritesValidFB2(t *testing.T) {
	body := readerShowcase
	rc := newTestContext(t)
	f := readBody(t, rc, body)
	var items []Node
	for _, it := range f.Items {
		if it.Node != nil {
			items = append(items, it.Node)
		}
	}
	b := minimalBook()
	b.Body = []*Section{{Items: items}}
	b.Binaries = rc.Images.Binaries()
	Shape(b)
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)
	doc, _ := parseComplete(t, fb2)
	var text strings.Builder
	collectFB2Text(&text, doc.Body)
	got, want := wordTokens(text.String()), sourceWords(t, body)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("words read back\n got %q\nwant %q", got, want)
	}
	// The scanner's parser reads the same document without issues.
	if _, scan := readAuthors(t, fb2); len(scan) != 1 {
		t.Errorf("parser.Parse authors = %+v", scan)
	}
	if len(doc.Binary) != 2 {
		t.Errorf("binaries read back = %d, want 2", len(doc.Binary))
	}
}

// htmlLineElements are the HTML elements that start or end a line of
// text, and br; text is joined across every other element. The list is the
// oracle's own, not the reader's.
var htmlLineElements = fieldSet("p div h1 h2 h3 h4 h5 h6 blockquote ul ol li dl dt dd table tr td th pre hr br " +
	"figure figcaption section aside body")

// fieldSet is the set of the space-separated names in s.
func fieldSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, f := range strings.Fields(s) {
		set[f] = true
	}
	return set
}

// sourceWords returns the words of body markup as a reader sees them:
// text joined across inline markup, parted at blocks and line breaks.
func sourceWords(t *testing.T, body string) []string {
	t.Helper()
	root, err := html.Parse(bytes.NewReader([]byte("<body>" + body + "</body>")))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		line := n.Type == html.ElementNode && htmlLineElements[n.Data]
		if line {
			text.WriteByte(' ')
		}
		if n.Type == html.TextNode {
			text.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if line {
			text.WriteByte(' ')
		}
	}
	walk(root)
	return wordTokens(text.String())
}

// collectFB2Text appends the titles and paragraph texts of a parsed section
// tree in document order.
func collectFB2Text(b *strings.Builder, s *converter.FB2BodySection) {
	if s == nil {
		return
	}
	b.WriteString(s.Title + "\n")
	for _, item := range s.Content {
		switch {
		case item.Section != nil:
			collectFB2Text(b, item.Section)
		case item.Paragraph != nil && item.Paragraph.Table != nil:
			for _, row := range item.Paragraph.Table.Rows {
				for _, cell := range row {
					b.WriteString(cell.Text + "\n")
				}
			}
		case item.Paragraph != nil:
			b.WriteString(item.Paragraph.Text + "\n")
		}
	}
}

// TestReadDocumentPre: preformatted text keeps its whitespace; br is a
// line boundary; skipped elements and note bodies stay out; a note link
// stays a note link.
func TestReadDocumentPre(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string
		words      int
	}{
		{"br", `<pre>alpha<br/>beta</pre>`, []string{"p:<code>alpha</code>", "p:<code>beta</code>"}, 2},
		{"script skipped", `<pre>alpha<script>maliciousword</script> beta</pre>`, []string{"p:<code>alpha beta</code>"}, 2},
		{"whitespace", "<pre>  indented\n\tx = y</pre>", []string{"p:<code>  indented</code>", "p:<code>\tx = y</code>"}, 3},
		{"blank line", "<pre>one\n\n\ntwo\n</pre>", []string{"p:<code>one</code>", "empty", "p:<code>two</code>"}, 2},
		{"markup kept as text", `<pre><b>bold</b> &lt;script&gt;code</pre>`, []string{"p:<code>bold <script>code</code>"}, 3},
		{"note link", `<pre>call<a href="notes.xhtml#n1">1</a> done</pre>`, []string{"p:<code>call<note #note-1>1</note> done</code>"}, 2},
		{"note body", `<pre>keep<span id="nb">gone</span></pre>`, []string{"p:<code>keep</code>"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := newTestContext(t)
			rc.Notes = stubNotes{ids: map[string]string{"OEBPS/notes.xhtml#n1": "note-1"}, bodies: map[string]bool{"nb": true}}
			f := readBody(t, rc, tc.body)
			if got := dumpFlow(&f); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("flow\n got %q\nwant %q", got, tc.want)
			}
			if f.Words != tc.words {
				t.Errorf("words = %d, want %d", f.Words, tc.words)
			}
		})
	}
}

// TestReadDocumentPoemOrder: a poem's text keeps its source order. An
// author line or a date becomes the poem's field only where FB2 puts it,
// at the end; anywhere else it stays a line of verse where it stands.
func TestReadDocumentPoemOrder(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"epigraph author once",
			`<div class="poem"><p class="epigraph">Эпиграф</p><p class="text-author">Пушкин</p><p>Строка стиха</p></div>`,
			"poem{epigraph{p:Эпиграф|author:Пушкин};stanza:[Строка стиха]}"},
		{"date before verse",
			`<div class="poem"><p class="date">Весной</p><p>Первый стих</p></div>`,
			"poem{stanza:[Весной/Первый стих]}"},
		{"author between verses",
			`<div class="poem"><p>Раз</p><p class="text-author">Не конец</p><p>Два</p>` +
				`<p class="text-author">Автор</p><p class="date">Осень</p></div>`,
			"poem{stanza:[Раз/Не конец/Два]|author:Автор|date:Осень}"},
		{"date before the author",
			`<div class="poem"><p>Раз</p><p class="date">Осень</p><p class="text-author">Автор</p></div>`,
			"poem{stanza:[Раз/Осень]|author:Автор}"},
		{"author at the end of the last stanza",
			`<div class="poem"><div class="stanza"><p>Раз</p><p class="text-author">Автор</p></div></div>`,
			"poem{stanza:[Раз]|author:Автор}"},
		{"author at the end of an inner stanza",
			`<div class="poem"><div class="stanza"><p>Раз</p><p class="text-author">Голос</p></div><div class="stanza"><p>Два</p></div></div>`,
			"poem{stanza:[Раз/Голос];stanza:[Два]}"},
		{"author before a line without letters",
			`<div class="poem"><p>Раз</p><p class="text-author">Автор</p><p>1812</p><p class="empty-line"></p></div>`,
			"poem{stanza:[Раз/Автор/1812]}"},
		{"trailing authors after a guessed poem",
			`<p class="poem">Раз</p><p class="poem">Два</p><p class="text-author">Автор</p>`,
			"poem{stanza:[Раз/Два]|author:Автор}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := readBody(t, newTestContext(t), tc.body)
			if got := dumpFlow(&f); !reflect.DeepEqual(got, []string{tc.want}) {
				t.Errorf("flow\n got %q\nwant %q", got, []string{tc.want})
			}
			// The tree's text, in the order FB2 writes a poem, is the
			// source text in its order, each word once.
			if got, want := wordTokens(docText(&f)), sourceWords(t, tc.body); !reflect.DeepEqual(got, want) {
				t.Errorf("words\n got %q\nwant %q", got, want)
			}
			if f.Words != len(sourceWords(t, tc.body)) {
				t.Errorf("reader words = %d, want %d", f.Words, len(sourceWords(t, tc.body)))
			}
		})
	}
}

// entriesOf is a package's entry resolution over a fixed set of names:
// the exact name first, else one that differs only in case.
func entriesOf(names ...string) entryFunc {
	exact := map[string]bool{}
	folded := map[string]string{}
	for _, n := range names {
		exact[n] = true
		if _, dup := folded[strings.ToLower(n)]; !dup {
			folded[strings.ToLower(n)] = n
		}
	}
	return func(p string) string {
		if exact[p] {
			return p
		}
		return folded[strings.ToLower(p)]
	}
}

// TestReadDocumentReferencesNameEntries: an image reference names the
// archive entry it reaches, so one image is one binary and a cover page
// spelled differently from the OPF is still the cover page.
func TestReadDocumentReferencesNameEntries(t *testing.T) {
	t.Run("one binary for one entry", func(t *testing.T) {
		rc := newTestContext(t)
		rc.Entry = entriesOf("OEBPS/img/a.png")
		f := readBody(t, rc, `<p><img src="img/A.PNG"/> и <img src="IMG/a.png"/></p>`)
		if got := dumpFlow(&f); !reflect.DeepEqual(got, []string{"p:<img #img1.png> и <img #img1.png>"}) {
			t.Errorf("flow = %q", got)
		}
		if bins := rc.Images.Binaries(); len(bins) != 1 {
			t.Errorf("binaries = %d, want 1", len(bins))
		}
	})
	t.Run("distinct entries stay apart", func(t *testing.T) {
		rc := newTestContext(t)
		rc.Entry = entriesOf("OEBPS/img/a.png", "OEBPS/img/A.png")
		rc.Images = newImageStore(func(p string) ([]byte, error) { return pngBytes(t, 3, 3), nil }, rc.Rep)
		f := readBody(t, rc, `<p><img src="img/a.png"/><img src="img/A.png"/></p>`)
		if got := dumpFlow(&f); !reflect.DeepEqual(got, []string{"image:#img1.png", "image:#img2.png"}) {
			t.Errorf("flow = %q", got)
		}
	})
	// The reviewer's case: the OPF names cover.png, the cover page COVER.PNG.
	t.Run("cover page alias", func(t *testing.T) {
		files := minimalEPUB3(t, `<p><img src="COVER.PNG"/></p>`, `<h1>Глава</h1><p>Текст.</p>`)
		files["OEBPS/cover.png"] = pngBytes(t, 2, 2)
		withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), "</manifest>",
			`<item id="cover" href="cover.png" media-type="image/png" properties="cover-image"/></manifest>`, 1))
		pkg, err := openBytes(buildEPUB(t, files), DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		rc := newTestContext(t)
		rc.Images, rc.CoverPath, rc.Entry = newImageStore(pkg.ReadFile, rc.Rep), pkg.CoverImagePath, pkg.entry
		var docs []docFlow
		for _, it := range pkg.Spine {
			data, err := pkg.ReadFile(it.Path)
			if err != nil {
				t.Fatal(err)
			}
			f, err := readDocument(it.Path, data, rc)
			if err != nil {
				t.Fatal(err)
			}
			docs = append(docs, f)
		}
		res := buildBody(docs, pkg.TOC, pkg.Landmarks, rc.CoverPath, rc.Rep)
		assertTree(t, res.Sections, []string{"section(Глава){p:Текст.}"})
		if bins := rc.Images.Binaries(); len(bins) != 1 || bins[0].ID != "cover.png" {
			t.Errorf("binaries = %+v, want the cover only", bins)
		}
	})
}
