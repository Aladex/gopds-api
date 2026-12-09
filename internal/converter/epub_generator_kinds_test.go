package converter

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// epubFromFB2 parses an FB2 document the way downloads do and returns the
// generated EPUB's files by name.
func epubFromFB2(t *testing.T, fb2 string) map[string]string {
	t.Helper()
	doc, meta, _, err := ParseFB2CompleteLimited(context.Background(), []byte(fb2), true, FB2ParseLimits{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rc, err := NewEPUBGenerator().GenerateEPUB(doc, meta)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		files[f.Name] = string(b)
	}
	return files
}

// xhtmlDoc is one parsed XHTML file: its ids, its links and its text.
type xhtmlDoc struct {
	ids   map[string]bool
	links []string
	text  string
	tags  map[string]int
}

// parseXHTML reads an XHTML file with the strict XML parser, so a file that
// is not well-formed fails the test, and collects what the checks need.
func parseXHTML(t *testing.T, name, content string) xhtmlDoc {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(content))
	d.Strict = true
	out := xhtmlDoc{ids: map[string]bool{}, tags: map[string]int{}}
	var text strings.Builder
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s is not well-formed XML: %v", name, err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			out.tags[tok.Name.Local]++
			for _, a := range tok.Attr {
				if a.Name.Local == "id" {
					if out.ids[a.Value] {
						t.Errorf("%s: id %q is written twice", name, a.Value)
					}
					out.ids[a.Value] = true
				}
				if tok.Name.Local == "a" && a.Name.Local == "href" {
					out.links = append(out.links, a.Value)
				}
			}
			text.WriteByte(' ')
		case xml.EndElement:
			text.WriteByte(' ')
		case xml.CharData:
			text.Write(tok)
		}
	}
	out.text = strings.Join(strings.Fields(text.String()), " ")
	return out
}

// epubDocs parses every XHTML file of the EPUB.
func epubDocs(t *testing.T, files map[string]string) map[string]xhtmlDoc {
	t.Helper()
	docs := map[string]xhtmlDoc{}
	for name, content := range files {
		if strings.HasSuffix(name, ".xhtml") {
			docs[name] = parseXHTML(t, name, content)
		}
	}
	return docs
}

// deadLinks lists the links of the EPUB that lead to no file or to no id in
// their file. A reader decodes a fragment's percent escapes before it looks
// the id up, and so does this check: a fragment that does not decode is
// dead. Links with a scheme leave the book and are not followed.
func deadLinks(docs map[string]xhtmlDoc) []string {
	var dead []string
	for name, d := range docs {
		for _, href := range d.links {
			if strings.Contains(href, ":") {
				continue
			}
			target, id, err := linkTarget(name, href)
			td, ok := docs[target]
			if err != nil || !ok || id != "" && !td.ids[id] {
				dead = append(dead, name+" -> "+href)
			}
		}
	}
	return dead
}

// linkTarget is the file a link of the file name leads to and the decoded
// id it names there.
func linkTarget(name, href string) (file, id string, err error) {
	file, frag, _ := strings.Cut(href, "#")
	target := name
	if file != "" {
		target = path.Join(path.Dir(name), file)
	}
	id, err = url.PathUnescape(frag)
	return target, id, err
}

// followedLink is a link of a chapter, in document order: its own text and
// the text of what it leads to.
type followedLink struct {
	label, target string
}

// followLinks follows every link of the chapter files to the element its
// fragment names. The target's text is the element's own text; for an
// empty anchor, which the generator writes before a heading or paragraph,
// it is the text of the next element.
func followLinks(t *testing.T, files map[string]string) []followedLink {
	t.Helper()
	trees := map[string]*html.Node{}
	for name, content := range files {
		if strings.HasSuffix(name, ".xhtml") {
			root, err := html.Parse(strings.NewReader(content))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			trees[name] = root
		}
	}
	var out []followedLink
	for _, name := range sortedNames(files) {
		if !strings.HasPrefix(path.Base(name), "index") {
			continue
		}
		for _, a := range findAll(trees[name], func(n *html.Node) bool { return n.Data == "a" && attr(n, "href") != "" }) {
			href := attr(a, "href")
			if strings.Contains(href, ":") {
				continue
			}
			file, id, err := linkTarget(name, href)
			if err != nil {
				t.Fatalf("%s: %q does not decode: %v", name, href, err)
			}
			hits := findAll(trees[file], func(n *html.Node) bool { return attr(n, "id") == id })
			if len(hits) != 1 {
				t.Fatalf("%s: %q leads to %d elements", name, href, len(hits))
			}
			target := hits[0]
			if target.Data == "a" && target.FirstChild == nil {
				for target = target.NextSibling; target != nil && target.Type != html.ElementNode; target = target.NextSibling {
				}
			}
			out = append(out, followedLink{label: nodeText(a), target: nodeText(target)})
		}
	}
	return out
}

func sortedNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func findAll(n *html.Node, match func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	if n == nil {
		return nil
	}
	if n.Type == html.ElementNode && match(n) {
		out = append(out, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, findAll(c, match)...)
	}
	return out
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// nodeText is the text of a node, with a space at every element boundary,
// collapsed.
func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			b.WriteByte(' ')
			walk(c)
			b.WriteByte(' ')
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// wantLinks compares the followed links with the wanted label and target
// text pairs, in order.
func wantLinks(t *testing.T, got []followedLink, want ...string) {
	t.Helper()
	if len(got)*2 != len(want) {
		t.Errorf("followed %d links, want %d: %q", len(got), len(want)/2, got)
		return
	}
	for i, l := range got {
		if l.label != want[2*i] || l.target != want[2*i+1] {
			t.Errorf("link %d: %q leads to %q, want %q leading to %q", i, l.label, l.target, want[2*i], want[2*i+1])
		}
	}
}

// chapterText is the text of the chapter files, in name order.
func chapterText(docs map[string]xhtmlDoc) string {
	var b strings.Builder
	for _, name := range sortedKeys(docs) {
		if strings.HasPrefix(path.Base(name), "index") {
			b.WriteString(docs[name].text)
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func sortedKeys(m map[string]xhtmlDoc) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// countTag counts an element over the chapter files.
func countTag(docs map[string]xhtmlDoc, tag string) int {
	n := 0
	for name, d := range docs {
		if strings.HasPrefix(path.Base(name), "index") {
			n += d.tags[tag]
		}
	}
	return n
}

const fb2Head = `<?xml version="1.0" encoding="UTF-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">
<description><title-info><genre>prose</genre><author><first-name>Имя</first-name><last-name>Автор</last-name></author>
<book-title>Книга</book-title><lang>ru</lang></title-info></description>
`

// A table carries no text of its own: its words are in its cells. The
// generator dropped every table, because it returned on empty content before
// it looked at the kind. A book made only of tables came out empty.
func TestGenerateEPUB_TablesAreWritten(t *testing.T) {
	fb2 := fb2Head + `<body>
<section><title><p>Глава</p></title>
<p>Перед таблицей.</p>
<table>
<tr><th>Оригинал</th><th>Перевод</th></tr>
<tr><td>Князь <emphasis>Мышкин</emphasis></td><td>Prince <emphasis>Myshkin</emphasis></td></tr>
<tr><td><p>Первая строка</p><p>вторая строка</p></td><td>Second &amp; last</td></tr>
</table>
<p>После таблицы.</p>
</section>
<section><title><p>Только таблица</p></title>
<table><tr><td>Одинокая ячейка</td></tr></table>
</section>
</body></FictionBook>`
	docs := epubDocs(t, epubFromFB2(t, fb2))
	if got := countTag(docs, "table"); got != 2 {
		t.Errorf("tables written: %d, want 2", got)
	}
	if got := countTag(docs, "tr"); got != 4 {
		t.Errorf("rows written: %d, want 4", got)
	}
	if got := countTag(docs, "th"); got != 2 {
		t.Errorf("header cells written: %d, want 2", got)
	}
	text := chapterText(docs)
	for _, want := range []string{
		"Перед таблицей.", "Оригинал", "Перевод", "Князь Мышкин", "Prince Myshkin",
		"Первая строка вторая строка", "Second & last", "После таблицы.", "Одинокая ячейка",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("chapter text lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "Перед таблицей. Оригинал") || !strings.Contains(text, "Second & last После таблицы.") {
		t.Errorf("the table is not in its place between the paragraphs:\n%s", text)
	}
}

// The stylesheet styles table cells for an e-ink screen: a plain border
// around every cell, padding, the text at the top left of its cell.
func TestGenerateEPUB_TableStyle(t *testing.T) {
	css := buildStyleCSS()
	rule := func(selector string) string {
		i := strings.Index(css, selector+" {")
		if i < 0 {
			t.Fatalf("no rule for %q in the stylesheet", selector)
		}
		end := strings.Index(css[i:], "}")
		return css[i : i+end]
	}
	cells := rule("table.table td,\ntable.table th")
	for _, want := range []string{"border: 1px solid #000", "padding:", "vertical-align: top", "text-align: left", "text-indent: 0"} {
		if !strings.Contains(cells, want) {
			t.Errorf("cell rule lacks %q:\n%s", want, cells)
		}
	}
	if table := rule("table.table"); !strings.Contains(table, "border-collapse: collapse") {
		t.Errorf("table rule lacks border-collapse:\n%s", table)
	}
}

// Kinds with no text of their own besides tables: an empty line between
// paragraphs, stanza breaks of a poem, an image whose binary is missing.
func TestGenerateEPUB_TextlessKindsAreWritten(t *testing.T) {
	fb2 := fb2Head + `<body>
<section><title><p>Глава</p></title>
<p>Абзац до.</p>
<empty-line/>
<p>Абзац после.</p>
<poem><stanza><v>Строфа один</v></stanza><stanza><v>Строфа два</v></stanza></poem>
<image l:href="#missing.jpg"/>
</section>
</body></FictionBook>`
	files := epubFromFB2(t, fb2)
	docs := epubDocs(t, files)
	var chapter string
	for name, content := range files {
		if strings.HasPrefix(path.Base(name), "index") {
			chapter += content
		}
	}
	before := strings.Index(chapter, "Абзац до.")
	empty := strings.Index(chapter, `<div class="emptyline"></div>`)
	after := strings.Index(chapter, "Абзац после.")
	if empty < 0 || before > empty || empty > after {
		t.Errorf("the empty line is not written between its paragraphs:\n%s", chapter)
	}
	if !strings.Contains(chapter, "Строфа один</p>\n  </div>\n  <div class=\"stanza\">\n    <p>Строфа два") {
		t.Errorf("the stanza break is not written:\n%s", chapter)
	}
	if !strings.Contains(chapter, imagePlaceholderHTML) {
		t.Errorf("the image paragraph is not written:\n%s", chapter)
	}
	if dead := deadLinks(docs); len(dead) > 0 {
		t.Errorf("dead links: %q", dead)
	}
}

// Notes bodies often group their notes: a section «Примечания» and a
// section «Комментарии», each holding the notes as subsections. Only the
// top-level sections used to be written and registered, so every grouped
// note lost its text and every link to it pointed at an anchor that was
// never written.
func TestGenerateEPUB_NestedNotesAreWrittenAndLinked(t *testing.T) {
	fb2 := fb2Head + `<body>
<section id="ch1"><title><p>Глава</p></title>
<p>Текст<a l:href="#n_1" type="note">[1]</a> и комментарий<a l:href="#c_1"><sup>{1}</sup></a>.</p>
<p>Ещё<a l:href="#n_2" type="note">[2]</a>, абзац сноски<a l:href="#c_1p">*</a>, третья группа<a l:href="#d_1">†</a>
и номер<a l:href="#1">1</a>.</p>
</section>
</body>
<body name="notes">
<section><title><p>Примечания</p></title>
<section id="n_1"><title><p>1</p></title><p>Первое примечание <a l:href="#ch1">к главе</a>.</p></section>
<section id="n_2"><title><p>2</p></title><p>Второе примечание.</p></section>
</section>
<section><title><p>Комментарии</p></title>
<p>Вступление к комментариям.</p>
<section id="c_1"><title><p>1</p></title><p id="c_1p">Первый комментарий.</p></section>
</section>
</body>
<body name="notes">
<section id="d_1"><title><p>†</p></title><p>Из второго тела сносок.</p></section>
<section id="1"><title><p>№</p></title><p>Сноска с номером вместо имени.</p></section>
</body></FictionBook>`
	files := epubFromFB2(t, fb2)
	docs := epubDocs(t, files)
	// The groups are headed as groups, the notes are numbered as notes.
	page := files["OEBPS/notes.xhtml"]
	for _, want := range []string{`<p class="notegroup">Примечания</p>`, `<p class="notegroup">Комментарии</p>`, `<p class="notenum">1</p>`} {
		if !strings.Contains(page, want) {
			t.Errorf("notes page lacks %s", want)
		}
	}
	notes, ok := docs["OEBPS/notes.xhtml"]
	if !ok {
		t.Fatal("no notes page")
	}
	// Every note and group text, each once, in the order of the source.
	const wantNotes = "Notes Примечания Примечания 1 Первое примечание к главе . 2 Второе примечание. " +
		"Комментарии Вступление к комментариям. 1 Первый комментарий. " +
		"† Из второго тела сносок. № Сноска с номером вместо имени."
	if notes.text != wantNotes {
		t.Errorf("notes page text:\n%s\nwant:\n%s", notes.text, wantNotes)
	}
	// Every reference leads to its own note, or to the paragraph it names.
	wantLinks(t, followLinks(t, files),
		"[1]", "1 Первое примечание к главе .",
		"{1}", "1 Первый комментарий.",
		"[2]", "2 Второе примечание.",
		"*", "Первый комментарий.",
		"†", "† Из второго тела сносок.",
		"1", "№ Сноска с номером вместо имени.",
	)
	if dead := deadLinks(docs); len(dead) > 0 {
		t.Errorf("dead links: %q", dead)
	}
	var chapterLinks []string
	for name, d := range docs {
		if strings.HasPrefix(path.Base(name), "index") {
			chapterLinks = append(chapterLinks, d.links...)
		}
	}
	if len(chapterLinks) != 6 {
		t.Errorf("links in the chapter: %q, want all 6 kept", chapterLinks)
	}
	for _, href := range chapterLinks {
		if !strings.HasPrefix(href, "notes.xhtml#") {
			t.Errorf("link %q does not lead to the notes page", href)
		}
	}
}

// A link to an id the book does not hold, or to a file outside the book,
// cannot be followed: the generator writes its text without the link, as
// the online reader does. A web or mail link leaves the book and stays; a
// link with any other scheme is unwrapped too.
func TestGenerateEPUB_UnresolvableLinksAreUnwrapped(t *testing.T) {
	fb2 := fb2Head + `<body>
<section id="s1"><title><p id="t1">Глава</p></title>
<p>Сноска<a l:href="#n_404" type="note">[404]</a>, ссылка<a l:href="#nowhere">куда-то</a>,
заголовок<a l:href="#t1">выше</a>, файл<a l:href="other.fb2#x">рядом</a>,
сайт<a l:href="https://example.org/">снаружи</a>, скрипт<a l:href="javascript:alert(1)">тут</a>
и глава<a l:href="#s1">эта</a>.</p>
</section>
</body>
<body name="notes"><section id="n_1"><title><p>1</p></title><p>Примечание.</p></section></body></FictionBook>`
	docs := epubDocs(t, epubFromFB2(t, fb2))
	if dead := deadLinks(docs); len(dead) > 0 {
		t.Errorf("dead links: %q", dead)
	}
	text := chapterText(docs)
	for _, want := range []string{"[404]", "куда-то", "выше", "рядом", "снаружи", "тут", "эта"} {
		if !strings.Contains(text, want) {
			t.Errorf("the text of a link went away: %q:\n%s", want, text)
		}
	}
	var links []string
	for name, d := range docs {
		if strings.HasPrefix(path.Base(name), "index") {
			links = append(links, d.links...)
		}
	}
	want := map[string]bool{"https://example.org/": true, "index001.xhtml#s1": true}
	if len(links) != len(want) {
		t.Errorf("links kept: %q, want %v", links, want)
	}
	for _, l := range links {
		if !want[l] {
			t.Errorf("link %q is kept", l)
		}
	}
}

// A generated note anchor is note-<id>, and a source paragraph on the notes
// page may carry that very id. Every id the page will hold is reserved
// before the anchors are allocated, so the generated anchor takes a suffix
// and each reference still leads to its own note.
func TestGenerateEPUB_NoteAnchorsDoNotCollideWithParagraphIDs(t *testing.T) {
	fb2 := fb2Head + `<body>
<section><title><p>Глава</p></title>
<p>Сноска<a type="note" l:href="#n">[1]</a>, абзац<a l:href="#note-n">[абзац]</a>, раньше<a type="note" l:href="#earlier">[0]</a>,
позже<a type="note" l:href="#m">[2]</a>, его абзац<a l:href="#note-m">[абзац 2]</a> и группа<a l:href="#note-1">[группа]</a>.</p>
</section>
</body>
<body name="notes">
<section><title><p>Примечания</p></title>
<section id="earlier"><title><p>Первое</p></title><p id="note-n">Другое примечание.</p><p id="note-n-2">Ещё одно.</p></section>
<section id="n"><title><p>1</p></title><p>Настоящее примечание.</p></section>
<section id="m"><title><p>2</p></title><p>Второе настоящее.</p></section>
<section id="later"><title><p>Позднее</p></title><p id="note-m">Абзац с чужим именем.</p><p id="note-1">Абзац с именем группы.</p></section>
</section>
</body></FictionBook>`
	files := epubFromFB2(t, fb2)
	docs := epubDocs(t, files) // fails on an id written twice
	if dead := deadLinks(docs); len(dead) > 0 {
		t.Errorf("dead links: %q", dead)
	}
	wantLinks(t, followLinks(t, files),
		"[1]", "1 Настоящее примечание.",
		"[абзац]", "Другое примечание.",
		"[0]", "Первое Другое примечание. Ещё одно.",
		"[2]", "2 Второе настоящее.",
		"[абзац 2]", "Абзац с чужим именем.",
		"[группа]", "Абзац с именем группы.",
	)
}

// A fragment may be percent-encoded, and that is how a non-ASCII id is
// usually spelt in a link. The fragment is decoded to look the id up, case
// kept; an id that holds a '%' itself is still found as written. The link
// is written so that a reader decodes it back to the id.
func TestGenerateEPUB_EncodedFragmentsResolve(t *testing.T) {
	fb2 := fb2Head + `<body>
<section id="chapter"><title><p>Глава</p></title>
<p id="para">Читать <a l:href="#chap%74er">главу</a>, <a l:href="#p%61ra">абзац</a>,
<a l:href="#%D0%B3%D0%BB%D0%B0%D0%B2%D0%B0">вторую</a>, <a l:href="#глава">её же</a>,
<a l:href="#Big%5FOne">большой</a>, <a l:href="#50%25">проценты</a>, <a l:href="#50%">сырые</a>,
<a l:href="#a%20b">пробел</a>, <a type="note" l:href="#%D1%81%D0%BD1">сноску</a>.</p>
</section>
<section id="глава"><title><p>Вторая</p></title>
<p id="Big_One">Большой.</p><p id="big_one">Маленький.</p><p id="50%">Пятьдесят.</p><p id="a b">С пробелом.</p>
</section>
</body>
<body name="notes"><section id="сн1"><title><p>1</p></title><p>Примечание.</p></section></body></FictionBook>`
	files := epubFromFB2(t, fb2)
	docs := epubDocs(t, files)
	if dead := deadLinks(docs); len(dead) > 0 {
		t.Errorf("dead links: %q", dead)
	}
	para := "Читать главу , абзац , вторую , её же , большой , проценты , сырые , пробел , сноску ."
	wantLinks(t, followLinks(t, files),
		"главу", "Глава",
		"абзац", para,
		"вторую", "Вторая",
		"её же", "Вторая",
		"большой", "Большой.",
		"проценты", "Пятьдесят.",
		"сырые", "Пятьдесят.",
		"пробел", "С пробелом.",
		"сноску", "1 Примечание.",
	)
}
