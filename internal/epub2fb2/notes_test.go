package epub2fb2

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"gopds-api/internal/converter"
)

const (
	ch1Path   = "OEBPS/ch1.xhtml"
	notesPath = "OEBPS/notes.xhtml"
)

// srcDoc is one spine document of a notes test.
type srcDoc struct{ path, body string }

// notesRun is what a notes test reads back: the body flows of the
// documents that are not notes documents, the notes and the report.
type notesRun struct {
	ix    *noteIndex
	flows map[string][]string
	title *Title
	notes []*Section
	rep   Report
}

// readNotes parses the documents once, collects the notes, reads the body
// documents with the index as resolver and builds the note sections.
func readNotes(t *testing.T, docs ...srcDoc) notesRun {
	t.Helper()
	return readNotesWith(t, notesOpts{}, docs...)
}

// notesOpts are the package facts a notes test sets: landmarks and the
// documents outside the linear reading order.
type notesOpts struct {
	landmarks map[string][]string
	nonLinear map[string]bool
	entry     entryFunc
}

func readNotesWith(t *testing.T, o notesOpts, docs ...srcDoc) notesRun {
	t.Helper()
	roots := map[string]*html.Node{}
	spine := make([]spineItem, 0, len(docs))
	for _, d := range docs {
		root, err := parseDocument(d.path, xhtmlDoc("x", d.body), Limits{})
		if err != nil {
			t.Fatalf("%s: %v", d.path, err)
		}
		roots[d.path] = root
		spine = append(spine, spineItem{Path: d.path, MediaType: "application/xhtml+xml", Linear: !o.nonLinear[d.path]})
	}
	rc := newTestContext(t)
	rc.Entry = o.entry
	ix := collectNotes(roots, spine, o.landmarks, o.entry)
	rc.Notes = ix
	run := notesRun{ix: ix, flows: map[string][]string{}}
	for _, it := range spine {
		if ix.IsNotesDocument(it.Path) {
			continue
		}
		f, err := readTree(it.Path, roots[it.Path], rc)
		if err != nil {
			t.Fatalf("%s: %v", it.Path, err)
		}
		run.flows[it.Path] = dumpFlow(&f)
	}
	run.title, run.notes = ix.Sections(rc)
	run.rep = rc.Rep.report()
	return run
}

func (r *notesRun) assertNotes(t *testing.T, want ...string) {
	t.Helper()
	if got := dumpSections(r.notes); len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
		t.Errorf("notes\n got %q\nwant %q", got, want)
	}
	for i, s := range r.notes {
		if want := "note-" + strconv.Itoa(i+1); s.ID != want {
			t.Errorf("note %d id = %q, want %q", i, s.ID, want)
		}
	}
}

func (r *notesRun) assertFlow(t *testing.T, path string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	got := r.flows[path]
	if got == nil {
		got = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s flow\n got %q\nwant %q", path, got, want)
	}
}

func TestNotesEpubType(t *testing.T) {
	r := readNotes(t, srcDoc{ch1Path, `<p>Текст<a epub:type="noteref" href="#fn1">1</a>.</p>` +
		`<aside epub:type="footnote" id="fn1"><p>Сноска.</p></aside><p>Дальше.</p>`})
	r.assertFlow(t, ch1Path, "p:Текст<note #note-1>1</note>.", "p:Дальше.")
	r.assertNotes(t, "section(1){p:Сноска.}")
	if r.title != nil || r.ix.IsNotesDocument(ch1Path) {
		t.Errorf("title %+v, notes document %v", r.title, r.ix.IsNotesDocument(ch1Path))
	}

	t.Run("role doc-noteref and an endnote target", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>Текст<a role="doc-noteref" href="#e1">*</a>.</p>` +
			`<section epub:type="footnotes"><div epub:type="endnote" id="e1"><p>Сноска.</p><p>Вторая строка.</p></div></section>`})
		r.assertFlow(t, ch1Path, "p:Текст<note #note-1>*</note>.")
		r.assertNotes(t, "section(*){p:Сноска.;p:Вторая строка.}")
	})
	t.Run("a chapter with a footnotes section is not a notes document", func(t *testing.T) {
		for name, body := range map[string]string{
			"footnotes last": `<p>Текст<a epub:type="noteref" href="#e1">1</a>.</p>` +
				`<section epub:type="footnotes"><p id="e1">Сноска.</p></section>`,
			"footnotes first": `<section epub:type="footnotes"><p id="e1">Сноска.</p></section>` +
				`<p>Текст<a epub:type="noteref" href="#e1">1</a>.</p>`,
		} {
			r := readNotes(t, srcDoc{ch1Path, body})
			if r.ix.IsNotesDocument(ch1Path) {
				t.Errorf("%s: the chapter is a notes document", name)
			}
			r.assertFlow(t, ch1Path, "p:Текст<note #note-1>1</note>.")
		}
	})
	t.Run("a plain link to an aside or a footnote", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>Раз<a href="#a1">один</a>, два<a href="#f2">два</a>.</p>` +
			`<aside id="a1"><p>Первая.</p></aside><div><p epub:type="footnote" id="f2">Вторая.</p></div>`})
		r.assertFlow(t, ch1Path, "p:Раз<note #note-1>один</note>, два<note #note-2>два</note>.")
		r.assertNotes(t, "section(один){p:Первая.}", "section(два){p:Вторая.}")
	})
}

func TestNotesEndnotesDocument(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз<a href="notes.xhtml#e2">2</a> и два<a href="notes.xhtml#e1">1</a>.</p>` +
			`<p><a href="notes.xhtml#top">К примечаниям</a></p>`},
		srcDoc{notesPath, `<section epub:type="endnotes"><h1 id="top">Примечания</h1><ol>` +
			`<li id="e1"><p>Первое.</p></li><li id="e2"><p>Второе.</p></li></ol></section>`})
	r.assertFlow(t, ch1Path, "p:Раз<note #note-1>2</note> и два<note #note-2>1</note>.", "p:К примечаниям")
	r.assertNotes(t, "section(2){p:Второе.}", "section(1){p:Первое.}")
	if r.title == nil || dumpParas(r.title.Paragraphs) != "Примечания" {
		t.Errorf("title = %+v, want Примечания", r.title)
	}
	if !r.ix.IsNotesDocument(notesPath) || r.ix.IsNotesDocument(ch1Path) {
		t.Errorf("notes documents: notes %v, ch1 %v", r.ix.IsNotesDocument(notesPath), r.ix.IsNotesDocument(ch1Path))
	}
	if len(r.rep.Dropped) != 0 || len(r.rep.Warnings) != 0 {
		t.Errorf("report = %+v", r.rep)
	}

	t.Run("an unreferenced note is reported, not lost", func(t *testing.T) {
		r := readNotes(t,
			srcDoc{ch1Path, `<p>Раз<a href="notes.xhtml#e1">1</a>.</p>`},
			srcDoc{notesPath, `<section epub:type="endnotes"><h1>Примечания</h1><ol>` +
				`<li id="e1"><p>Первое.</p></li><li id="e2"><p>Никто не ссылается.</p></li></ol></section>`})
		r.assertNotes(t, "section(1){p:Первое.}")
		want := []Dropped{{Kind: DropUnreferencedNote, Path: notesPath, Words: 3, Reason: "text outside any referenced note"}}
		if !reflect.DeepEqual(r.rep.Dropped, want) {
			t.Errorf("dropped = %+v, want %+v", r.rep.Dropped, want)
		}
	})
	t.Run("a notes document nobody links to stays in the body", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>Текст.</p>`},
			srcDoc{notesPath, `<section epub:type="endnotes"><ol><li id="e1"><p>Первое.</p></li></ol></section>`})
		if r.ix.IsNotesDocument(notesPath) {
			t.Error("an unreferenced notes document is skipped")
		}
		r.assertFlow(t, notesPath, "p:1. Первое.")
	})
}

func TestNotesListItems(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Слово<a id="r1" href="notes.xhtml#n1"><sup>1</sup></a>.</p>`},
		srcDoc{notesPath, `<h1>Примечания</h1><ol><li id="n1">Текст. <a href="ch1.xhtml#r1">↩</a></li></ol>`})
	r.assertFlow(t, ch1Path, "p:Слово<note #note-1><sup>1</sup></note>.")
	r.assertNotes(t, "section(1){p:Текст.}")
	// Only the heading is left outside the note: the document is a notes
	// document, its heading the notes title.
	r.assertFlow(t, notesPath)
	if r.title == nil || nodeText(r.title) != "Примечания " {
		t.Errorf("notes title = %+v", r.title)
	}
	if d := r.rep.Dropped; len(d) != 1 || d[0].Kind != DropBacklink || d[0].Path != notesPath {
		t.Errorf("dropped = %+v, want one backlink", d)
	}
}

func TestNotesInlineAnchorTwoParagraphs(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз<a epub:type="noteref" href="notes.xhtml#n2">2</a>, два<a epub:type="noteref" href="notes.xhtml#n3">3</a>.</p>`},
		srcDoc{notesPath, `<h1>Примечания</h1><p><a id="n2"/>Первый.</p><p>Второй.</p><p><a id="n3"/>Другая.</p>` +
			`<h2>Не примечание</h2><p>Текст.</p>`})
	r.assertNotes(t, "section(2){p:Первый.;p:Второй.}", "section(3){p:Другая.}")
	r.assertFlow(t, notesPath, "h1:Примечания", "h2:Не примечание", "p:Текст.")
}

// TestNotesInlineAnchorBeforeOtherElements: an anchor that opens a note is
// still the start of that note when more elements follow it in the
// paragraph: the link back after it, then formatting. Each note ends at the
// next anchor instead of the first note taking the whole list.
func TestNotesInlineAnchorBeforeOtherElements(t *testing.T) {
	ref := func(n string) string {
		return `<sup><a id="r` + n + `"/><a href="notes.xhtml#n` + n + `">` + n + `</a></sup>`
	}
	entry := func(n, text string) string {
		return `<p><a id="n` + n + `"/><a href="ch1.xhtml#r` + n + `">` + n + `.</a> ` + text + `</p>`
	}
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз` + ref("1") + `, два` + ref("2") + `, три` + ref("3") + `.</p>`},
		srcDoc{notesPath, `<h2><a id="page_406"></a>Notes</h2>` + entry("1", `Автор, <i>Книга</i>, с. 1.`) +
			`<p>Ещё абзац <i>первой</i>.</p>` + entry("2", `Вторая, <i>Труд</i>.`) + entry("3", `Третья.`)})
	r.assertFlow(t, ch1Path, "p:Раз<sup><note #note-1>1</note></sup>, два<sup><note #note-2>2</note></sup>, три<sup><note #note-3>3</note></sup>.")
	r.assertNotes(t,
		"section(1){p:1. Автор, <i>Книга</i>, с. 1.;p:Ещё абзац <i>первой</i>.}",
		"section(2){p:2. Вторая, <i>Труд</i>.}",
		"section(3){p:3. Третья.}")
}

func TestNotesSupHeuristic(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Текст<sup><a href="notes.xhtml#x">[3]</a></sup>, ` +
			`<a href="notes.xhtml#y">длинная ссылка</a>, <sup><a href="notes.xhtml#z">12345</a></sup>, <a href="notes.xhtml#w">5</a>.</p>`},
		srcDoc{notesPath, `<h1>Примечания</h1><p id="x">Сноска три.</p><p>Не сноска.</p>` +
			`<p id="y">Глава.</p><p id="z">Раздел.</p><p id="w">Пункт.</p>`})
	r.assertFlow(t, ch1Path, "p:Текст<sup><note #note-1>[3]</note></sup>, длинная ссылка, <sup>12345</sup>, 5.")
	r.assertNotes(t, "section(3){p:Сноска три.}")
	r.assertFlow(t, notesPath, "h1:Примечания", "p:Не сноска.", "p:Глава.", "p:Раздел.", "p:Пункт.")

	t.Run("a link back to a reference is not a note", func(t *testing.T) {
		r := readNotes(t,
			srcDoc{ch1Path, `<p>Текст<sup><a id="r1" href="notes.xhtml#x">1</a></sup>.</p>`},
			srcDoc{notesPath, `<h1>Примечания</h1><p id="x"><sup><a href="ch1.xhtml#r1">1</a></sup> Сноска.</p>`})
		r.assertNotes(t, "section(1){p:Сноска.}")
		r.assertFlow(t, ch1Path, "p:Текст<sup><note #note-1>1</note></sup>.")
	})
}

func TestNotesSameTargetTwice(t *testing.T) {
	r := readNotes(t, srcDoc{ch1Path, `<p>Раз<a epub:type="noteref" href="#fn">1</a>, два<a epub:type="noteref" href="#fn">1</a>.</p>` +
		`<aside id="fn"><p>Одна сноска.</p></aside>`})
	r.assertFlow(t, ch1Path, "p:Раз<note #note-1>1</note>, два<note #note-1>1</note>.")
	r.assertNotes(t, "section(1){p:Одна сноска.}")
}

func TestNotesMissingTarget(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Текст<a epub:type="noteref" href="notes.xhtml#nope">1</a>, <sup><a href="gone.xhtml#a">2</a></sup>, ` +
			`<a href="notes.xhtml#nothing">глава</a>.</p>`},
		srcDoc{notesPath, `<p id="n1">Сноска.</p>`})
	r.assertFlow(t, ch1Path, "p:Текст1, <sup>2</sup>, глава.")
	r.assertNotes(t)
	w := warnings(&r.rep, WarnUnresolvedNote)
	if len(w) != 2 || w[0].Path != ch1Path ||
		!strings.Contains(w[0].Detail, "notes.xhtml#nope") || !strings.Contains(w[1].Detail, "gone.xhtml#a") {
		t.Errorf("warnings = %+v, want two unresolved notes", w)
	}
}

func TestNotesBacklinkTexts(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз<a epub:type="noteref" href="notes.xhtml#n1">1</a> два<a id="r2" epub:type="noteref" href="notes.xhtml#n2">2</a>` +
			` три<a epub:type="noteref" href="notes.xhtml#n3">3</a> четыре<a epub:type="noteref" href="notes.xhtml#n4">4</a>.</p>`},
		srcDoc{notesPath, `<ol>` +
			`<li id="n1"><p>Один. <a epub:type="backlink" href="ch1.xhtml#zz">читать дальше</a></p></li>` +
			`<li id="n2"><p>Два. <a href="ch1.xhtml#r2">тут</a></p></li>` +
			`<li id="n3"><p>Три. <a href="ch1.xhtml">↑</a> <a href="ch1.xhtml">↩</a> <a href="ch1.xhtml">назад</a>` +
			` <a href="ch1.xhtml">Обратно</a> <a href="ch1.xhtml">[back]</a></p></li>` +
			`<li id="n4"><p>Четыре, см. <a href="ch1.xhtml#other">главу</a> и <a href="https://example.org/">сайт</a>.</p></li>` +
			`</ol>`})
	r.assertNotes(t, "section(1){p:Один.}", "section(2){p:Два.}", "section(3){p:Три.}",
		"section(4){p:Четыре, см. главу и <a https://example.org/>сайт</a>.}")
	var kinds []string
	words := 0
	for _, d := range r.rep.Dropped {
		kinds = append(kinds, d.Kind)
		words += d.Words
	}
	if len(kinds) != 7 || strings.Count(strings.Join(kinds, " "), DropBacklink) != 7 {
		t.Errorf("dropped = %+v, want seven backlinks", r.rep.Dropped)
	}
	if words != 6 { // читать дальше, тут, назад, обратно, back
		t.Errorf("backlink words = %d, want 6", words)
	}
}

func TestNotesLinkInsideNote(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Текст<a epub:type="noteref" href="notes.xhtml#a">1</a>.</p>`},
		srcDoc{notesPath, `<section epub:type="endnotes"><ol><li id="a"><p>См. <a href="#b">2</a>.</p></li>` +
			`<li id="b"><p>Второе.</p></li></ol></section>`})
	r.assertNotes(t, "section(1){p:См. <note #note-2>2</note>.}", "section(2){p:Второе.}")
}

// TestNotesSharedBlock: two targets in one paragraph make one note, so its
// text is not written twice.
func TestNotesSharedBlock(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз<a epub:type="noteref" href="notes.xhtml#n4">4</a> два<a epub:type="noteref" href="notes.xhtml#n5">5</a>.</p>`},
		srcDoc{notesPath, `<p><span id="n4">4</span> Одна. <span id="n5">5</span> Другая.</p>`})
	r.assertFlow(t, ch1Path, "p:Раз<note #note-1>4</note> два<note #note-1>5</note>.")
	r.assertNotes(t, "section(4){p:4 Одна. 5 Другая.}")
}

// TestNotesNestedExtent: a note whose extent holds another note's target
// leaves that note out.
func TestNotesNestedExtent(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз<a epub:type="noteref" href="notes.xhtml#a">1</a> два<a epub:type="noteref" href="notes.xhtml#b">2</a>.</p>`},
		srcDoc{notesPath, `<div><p id="a">Первая.</p><span id="b"></span>Вторая.</div>`})
	r.assertNotes(t, "section(1){p:Первая.}", "section(2){p:Вторая.}")
}

// TestNotesBodySiblingRun: a note body in the middle of a class run is not
// read into the body with the run.
func TestNotesBodySiblingRun(t *testing.T) {
	r := readNotes(t, srcDoc{ch1Path, `<p class="epigraph">Эпиграф<a epub:type="noteref" href="#fn">1</a>.</p>` +
		`<p class="epigraph" id="fn">Сноска.</p><p class="epigraph">Ещё эпиграф.</p>`})
	r.assertFlow(t, ch1Path, "epigraph{p:Эпиграф<note #note-1>1</note>.}", "epigraph{p:Ещё эпиграф.}")
	r.assertNotes(t, "section(1){epigraph{p:Сноска.}}")
}

// TestNotesWritesValidFB2 writes a book with notes and reads it back
// through both app parsers: the notes body holds the notes with their
// labels, and the body's links point at them.
func TestNotesWritesValidFB2(t *testing.T) {
	roots := map[string]*html.Node{}
	docs := []srcDoc{
		{ch1Path, `<h1>Глава</h1><p>Раз<a href="notes.xhtml#e1">1</a>, два<a href="notes.xhtml#e2">2</a>, ` +
			`три<a href="notes.xhtml#e3">3</a>.</p><pre>код<a href="notes.xhtml#e1">1</a></pre>`},
		{notesPath, `<section epub:type="endnotes"><h1>Примечания</h1><ol><li id="e1"><p>Первое, см. <a href="#e2">2</a>.</p></li>` +
			`<li id="e2"><p>Второе.</p><p>Ещё абзац.</p></li><li id="e3"><a href="ch1.xhtml">↩</a></li></ol></section>`},
	}
	var spine []spineItem
	for _, d := range docs {
		root, err := parseDocument(d.path, xhtmlDoc("x", d.body), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		roots[d.path] = root
		spine = append(spine, spineItem{Path: d.path, Linear: true})
	}
	rc := newTestContext(t)
	ix := collectNotes(roots, spine, nil, nil)
	rc.Notes = ix
	f, err := readTree(ch1Path, roots[ch1Path], rc)
	if err != nil {
		t.Fatal(err)
	}
	b := minimalBook()
	b.Body = buildBody([]docFlow{f}, nil, nil, "", rc.Rep).Sections
	b.NotesTitle, b.Notes = ix.Sections(rc)
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)

	doc, _ := parseComplete(t, fb2)
	var notes []string
	for _, n := range doc.Notes {
		var paras []string
		for _, it := range n.Content {
			if it.Paragraph != nil {
				paras = append(paras, it.Paragraph.Text)
			}
		}
		notes = append(notes, n.ID+"("+n.Title+"):"+strings.Join(paras, "|"))
	}
	want := []string{"note-1(1):Первое, см. 2.", "note-2(2):Второе.|Ещё абзац.", "note-3(3):"}
	if !reflect.DeepEqual(notes, want) {
		t.Errorf("notes read back\n got %q\nwant %q", notes, want)
	}
	if got := noteHrefs(doc.Body); !reflect.DeepEqual(got, []string{"#note-1", "#note-2", "#note-3", "#note-1"}) {
		t.Errorf("body note links = %q", got)
	}
	if got := noteHrefs(doc.Notes[0]); !reflect.DeepEqual(got, []string{"#note-2"}) {
		t.Errorf("note links inside notes = %q", got)
	}
	readAuthors(t, fb2)
}

// noteHrefs collects the hrefs of the links in a parsed section tree.
func noteHrefs(s *converter.FB2BodySection) []string {
	var out []string
	var walk func(in []*converter.FB2InlineElement)
	walk = func(in []*converter.FB2InlineElement) {
		for _, e := range in {
			if e.Type == converter.InlineTypeLink {
				out = append(out, e.Attrs["href"])
			}
			walk(e.Children)
		}
	}
	for _, it := range s.Content {
		switch {
		case it.Section != nil:
			out = append(out, noteHrefs(it.Section)...)
		case it.Paragraph != nil:
			walk(it.Paragraph.Content)
		}
	}
	return out
}

// TestNotesHiddenContent: links and targets inside skipped elements take
// no part in notes, the way their text takes no part in the book.
func TestNotesHiddenContent(t *testing.T) {
	t.Run("a reference inside a template", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<template><a epub:type="noteref" href="#paragraph">1</a></template>` +
			`<h1>Глава</h1><p id="paragraph">Основной текст главы.</p>`})
		r.assertFlow(t, ch1Path, "h1:Глава", "p:Основной текст главы.")
		r.assertNotes(t)
		if len(r.rep.Warnings) != 0 || len(r.rep.Dropped) != 0 {
			t.Errorf("report = %+v", r.rep)
		}
	})
	t.Run("a target inside a template", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>Текст<a epub:type="noteref" href="#n1">1</a>.</p>` +
			`<template><aside id="n1"><p>Скрыто.</p></aside></template><p>Дальше.</p>`})
		r.assertFlow(t, ch1Path, "p:Текст1.", "p:Дальше.")
		r.assertNotes(t)
		if w := warnings(&r.rep, WarnUnresolvedNote); len(w) != 1 {
			t.Errorf("warnings = %+v, want one unresolved note", r.rep.Warnings)
		}
	})
	t.Run("a hidden target does not end an extent", func(t *testing.T) {
		r := readNotes(t,
			srcDoc{ch1Path, `<p>Раз<a epub:type="noteref" href="notes.xhtml#n1">1</a>, два<a epub:type="noteref" href="notes.xhtml#n2">2</a>.</p>`},
			srcDoc{notesPath, `<p><a id="n1"></a>Первый.</p><p>Второй.<template><span id="n2"></span></template></p><p>Третий.</p>`})
		r.assertNotes(t, "section(1){p:Первый.;p:Второй.;p:Третий.}")
	})
}

// TestNotesSupNeedsNotesContext: an untyped superscript link makes its
// target a note only in a notes context. Anywhere else the link is text,
// the target stays where it is, and the report says so.
func TestNotesSupNeedsNotesContext(t *testing.T) {
	const romans = "OEBPS/romans.xhtml"
	t.Run("a cross-reference into a chapter", func(t *testing.T) {
		r := readNotes(t,
			srcDoc{ch1Path, `<h1>Комментарий</h1><p>См. стих <sup><a href="romans.xhtml#v2">2</a></sup>.</p>`},
			srcDoc{romans, `<h1>Послание к Римлянам</h1><p><a id="v2"></a><sup>2</sup> Закон духа жизни освободил меня.</p>` +
				`<p><sup>3</sup> Следующий стих главы продолжается.</p><h2>Следующая глава</h2><p>Продолжение книги.</p>`})
		r.assertNotes(t)
		r.assertFlow(t, ch1Path, "h1:Комментарий", "p:См. стих <sup>2</sup>.")
		r.assertFlow(t, romans, "h1:Послание к Римлянам", "p:<sup>2</sup> Закон духа жизни освободил меня.",
			"p:<sup>3</sup> Следующий стих главы продолжается.", "h2:Следующая глава", "p:Продолжение книги.")
		w := warnings(&r.rep, WarnAmbiguousNoteLink)
		if len(w) != 1 || w[0].Path != ch1Path || w[0].Detail != romans+"#v2" {
			t.Errorf("warnings = %+v, want one ambiguous_note_link from %s to %s#v2", r.rep.Warnings, ch1Path, romans)
		}
	})
	ref := srcDoc{ch1Path, `<p>Текст<sup><a href="notes.xhtml#x">1</a></sup>.</p>`}
	contexts := map[string]struct {
		opts notesOpts
		body string
	}{
		"notes landmark":           {notesOpts{landmarks: map[string][]string{"notes": {notesPath}}}, `<p id="x">Сноска.</p>`},
		"endnotes landmark":        {notesOpts{landmarks: map[string][]string{"endnotes": {notesPath}}}, `<p id="x">Сноска.</p>`},
		"non-linear":               {notesOpts{nonLinear: map[string]bool{notesPath: true}}, `<p id="x">Сноска.</p>`},
		"notes heading":            {notesOpts{}, `<h1>Комментарии</h1><p id="x">Сноска.</p>`},
		"english heading":          {notesOpts{}, `<h2>Endnotes</h2><p id="x">Сноска.</p>`},
		"heading with words":       {notesOpts{}, `<h1>Примечания переводчика</h1><p id="x">Сноска.</p>`},
		"notes grouped by chapter": {notesOpts{}, `<h1>Примечания</h1><h2>Глава 1</h2><p id="x">Сноска.</p>`},
		// The reviewer's case: a notes section has its own subsections.
		"under a subsection of a notes heading": {notesOpts{},
			`<h1>Глава первая</h1><p>Основной текст.</p><section><h2>Примечания</h2><h3>Редакторские пояснения</h3><p id="x">Сноска.</p></section>`},
		"under a heading in a chapter": {notesOpts{},
			`<h1>Глава</h1><p>Текст главы.</p><h2>Сноски</h2><p id="x">Сноска.</p>`},
	}
	for name, c := range contexts {
		t.Run(name, func(t *testing.T) {
			r := readNotesWith(t, c.opts, ref, srcDoc{notesPath, c.body})
			r.assertNotes(t, "section(1){p:Сноска.}")
			if w := warnings(&r.rep, WarnAmbiguousNoteLink); len(w) != 0 {
				t.Errorf("warnings = %+v", w)
			}
		})
	}
	t.Run("a heading before a notes heading does not count", func(t *testing.T) {
		r := readNotes(t, ref, srcDoc{notesPath, `<h1>Глава</h1><p id="x">Текст.</p><h2>Примечания</h2><p>Сноска.</p>`})
		r.assertNotes(t)
		r.assertFlow(t, notesPath, "h1:Глава", "p:Текст.", "h2:Примечания", "p:Сноска.")
	})
	t.Run("a chapter after a notes heading", func(t *testing.T) {
		r := readNotes(t, ref, srcDoc{notesPath, `<h1>Глава</h1><h2>Примечания</h2><p>Сноска.</p><h2>Глава 2</h2><p id="x">Текст.</p>`})
		r.assertNotes(t)
	})
	t.Run("a higher heading after a notes heading", func(t *testing.T) {
		r := readNotes(t, ref, srcDoc{notesPath, `<h2>Глава</h2><h3>Примечания</h3><p>Сноска.</p><h1>Часть 2</h1><p id="x">Текст.</p>`})
		r.assertNotes(t)
	})
	t.Run("a heading that only starts like a notes heading", func(t *testing.T) {
		r := readNotes(t, ref, srcDoc{notesPath, `<h1>Сноскаев и другие</h1><p id="x">Текст.</p>`})
		r.assertNotes(t)
	})
}

// TestNotesTargetsNameEntries: a note link spelled differently from the
// notes document's entry still reaches the note; fragments stay exact.
func TestNotesTargetsNameEntries(t *testing.T) {
	r := readNotesWith(t, notesOpts{entry: entriesOf(ch1Path, notesPath)},
		srcDoc{ch1Path, `<p>Раз<a id="r1" epub:type="noteref" href="NOTES.XHTML#n1">1</a>, ` +
			`два<a epub:type="noteref" href="Notes.xhtml#N1">2</a>.</p>`},
		srcDoc{notesPath, `<h1>Примечания</h1><ol><li id="n1">Сноска. <a href="CH1.xhtml#r1">тут</a></li></ol>`})
	r.assertFlow(t, ch1Path, "p:Раз<note #note-1>1</note>, два2.")
	r.assertNotes(t, "section(1){p:Сноска.}")
	if d := r.rep.Dropped; len(d) != 1 || d[0].Kind != DropBacklink || d[0].Reason != reasonBacklinkRef {
		t.Errorf("dropped = %+v, want the backlink to r1", d)
	}
	if w := warnings(&r.rep, WarnUnresolvedNote); len(w) != 1 || w[0].Detail != "Notes.xhtml#N1" {
		t.Errorf("warnings = %+v, want the case-changed fragment unresolved", r.rep.Warnings)
	}
}

// TestNotesDocumentOfNotesAndHeading: a document holding a heading and
// notes, nothing else, is a notes document: it leaves the body, and its
// heading titles the notes body.
func TestNotesDocumentOfNotesAndHeading(t *testing.T) {
	ref := srcDoc{ch1Path, `<p>Текст<a epub:type="noteref" href="notes.xhtml#n1">1</a>.</p>`}
	t.Run("asides under a heading", func(t *testing.T) {
		r := readNotes(t, ref, srcDoc{notesPath, `<h1>Примечания</h1><aside epub:type="footnote" id="n1"><p>Сноска.</p></aside>`})
		if _, inBody := r.flows[notesPath]; inBody {
			t.Errorf("notes document read as body: %q", r.flows[notesPath])
		}
		if r.title == nil || nodeText(r.title) != "Примечания " {
			t.Errorf("notes title = %+v", r.title)
		}
		r.assertNotes(t, "section(1){p:Сноска.}")
	})
	t.Run("text beside the notes keeps the document", func(t *testing.T) {
		r := readNotes(t, ref, srcDoc{notesPath, `<h1>Глава</h1><p>Своё слово.</p><aside epub:type="footnote" id="n1"><p>Сноска.</p></aside>`})
		r.assertFlow(t, notesPath, "h1:Глава", "p:Своё слово.")
	})
}

// TestNotesNumberParagraph: the app's EPUB generator opens each note with
// its number in a paragraph of its own; the number is the note's title,
// so the paragraph is dropped, and reported, rather than kept twice.
func TestNotesNumberParagraph(t *testing.T) {
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Слово<a href="notes.xhtml#note-n_1"><sup>1</sup></a> и<a href="notes.xhtml#note-n_2"><sup>2</sup></a>.</p>`},
		srcDoc{notesPath, `<div class="titleblock_nobreak"><p class="title">Примечания</p></div>` +
			"<div class=\"note\" id=\"note-n_1\">\n  <p class=\"notenum\">1.</p>\n  <p>Первая сноска.</p>\n</div>" +
			`<div class="note" id="note-n_2"><p>2 – вторая сноска.</p></div>`})
	r.assertNotes(t, "section(1){p:Первая сноска.}", "section(2){p:2 – вторая сноска.}")
	if d := r.rep.Dropped; len(d) != 1 || d[0].Kind != DropNoteNumber || d[0].Path != notesPath {
		t.Errorf("dropped = %+v, want the first note's number", d)
	}
	// A block with anything besides the label is no number block: its
	// picture stays in the note.
	for name, block := range map[string]string{
		"an image beside the number": `<p><img src="diagram.png"/>1</p>`,
		"an image deeper in":         `<p><span><img src="diagram.png"/></span>1</p>`,
	} {
		t.Run(name, func(t *testing.T) {
			files := minimalEPUB3(t, `<h1>Глава</h1><p>Текст<a epub:type="noteref" href="#n">1</a>.</p>`+
				`<aside epub:type="footnote" id="n">`+block+`<p>Пояснение.</p></aside>`)
			files["OEBPS/diagram.png"] = pngBytes(t, 2, 2)
			res := mustConvert(t, buildEPUB(t, files), &Options{})
			if res.Report.Counts.Images != 1 || len(res.Report.Dropped) != 0 {
				t.Errorf("images %d, dropped %+v", res.Report.Counts.Images, res.Report.Dropped)
			}
		})
	}
	// A backlink already dropped is not dropped again as the number: a
	// source word is credited once.
	for name, body := range map[string]string{
		"a backlink alone":       `<p><a epub:type="backlink" href="#r">a</a></p><p>Пояснение.</p>`,
		"a backlink and number":  `<p><a epub:type="backlink" href="#r">↑</a> a</p><p>Пояснение.</p>`,
		"a backlink, the number": `<p><a epub:type="backlink" href="#r">↑</a></p><p>a</p><p>Пояснение.</p>`,
	} {
		t.Run(name, func(t *testing.T) {
			files := minimalEPUB3(t, `<h1>Глава</h1><p id="r">Текст <a epub:type="noteref" href="#n">a</a>.</p>`+
				`<aside epub:type="footnote" id="n">`+body+`</aside>`)
			res := mustConvert(t, buildEPUB(t, files), &Options{})
			cov := res.Report.Coverage
			if cov.DroppedWords != 1 || cov.MissingWords != 0 {
				t.Errorf("coverage %+v, dropped %+v", cov, res.Report.Dropped)
			}
		})
	}
}

// TestNotesBracketLabels: a bracketed label without superscript is taken
// like a superscript one, the app's EPUB generator's note link: in a notes
// context it is a guessed note, outside one it stays a link and is
// reported.
func TestNotesBracketLabels(t *testing.T) {
	notes := srcDoc{notesPath, `<div class="titleblock_nobreak"><p class="title">Примечания</p></div>` +
		`<div class="note" id="note-n_1"><p class="notenum">1</p><p>Первая.</p></div>` +
		`<div class="note" id="note-n_2"><p>Вторая.</p></div>`}
	r := readNotes(t, srcDoc{ch1Path, `<p>Слово<a href="notes.xhtml#note-n_1">[1]</a> и<a href="notes.xhtml#note-n_2">{2}</a>.</p>`}, notes)
	r.assertNotes(t, "section(1){p:Первая.}", "section(2){p:Вторая.}")
	if w := warnings(&r.rep, WarnGuessedNote); len(w) != 2 {
		t.Errorf("guessed notes = %+v, want two", w)
	}
	// Each guessed reference is reported, also to a note an earlier
	// reference, typed or guessed, already made.
	t.Run("every guessed reference", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>Слово<a epub:type="noteref" href="notes.xhtml#note-n_1">1</a>` +
			` ещё<a href="notes.xhtml#note-n_1">[1]</a> и<a href="notes.xhtml#note-n_1">{1}</a>` +
			` и<a href="notes.xhtml#note-n_2">[2]</a> снова<a href="notes.xhtml#note-n_2">[2]</a>.</p>`}, notes)
		r.assertNotes(t, "section(1){p:Первая.}", "section(2){p:Вторая.}")
		var ids []string
		for _, w := range warnings(&r.rep, WarnGuessedNote) {
			ids = append(ids, w.SectionID)
		}
		if want := []string{"note-1", "note-1", "note-2", "note-2"}; !slices.Equal(ids, want) {
			t.Errorf("guessed notes = %v, want %v", ids, want)
		}
	})
	t.Run("outside a notes context", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>См.<a href="ch2.xhtml#x">[1]</a>.</p>`},
			srcDoc{"OEBPS/ch2.xhtml", `<h1>Глава</h1><p id="x">Текст главы.</p>`})
		r.assertNotes(t)
		if w := warnings(&r.rep, WarnAmbiguousNoteLink); len(w) != 1 {
			t.Errorf("ambiguous = %+v, want one", w)
		}
	})
	t.Run("a long bracketed label is no note label", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>См.<a href="notes.xhtml#note-n_1">[12345]</a>.</p>`}, notes)
		r.assertNotes(t)
	})
	t.Run("brackets on one side only", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>См.<a href="notes.xhtml#note-n_1">[1</a>.</p>`}, notes)
		r.assertNotes(t)
	})
}

// TestNotesMutualPairInNotesContext: Project Gutenberg links a reference
// and its note both ways; the end that lies in a notes context is the
// note, and its link back is dropped.
func TestNotesMutualPairInNotesContext(t *testing.T) {
	pair := `<p>Дуб<a class="fnanchor" href="ch1.xhtml#Footnote_1" id="FNanchor_1">[1]</a> шумел.</p>` +
		`<div class="footnotes"><h3>FOOTNOTES:</h3><div class="footnote">` +
		`<p><a id="Footnote_1" href="ch1.xhtml#FNanchor_1" class="label">[1]</a> Букв. «дуб».</p></div></div>`
	r := readNotes(t, srcDoc{ch1Path, `<h2>Сон</h2>` + pair})
	r.assertNotes(t, "section(1){p:Букв. «дуб».}")
	r.assertFlow(t, ch1Path, "h2:Сон", "p:Дуб<note #note-1>[1]</note> шумел.", "h3:FOOTNOTES:")
	// With both ends in a notes context neither is told from the other,
	// whether the context is the document or a notes heading in it.
	t.Run("both ends in a notes context", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, pair})
		r.assertNotes(t)
		r = readNotes(t, srcDoc{ch1Path, `<h1>Глава</h1><p>Текст.</p><h2>Примечания</h2>` +
			`<p><a id="a1" href="ch1.xhtml#b1">[1]</a> Первое.</p><p><a id="b1" href="ch1.xhtml#a1">[2]</a> Второе.</p>`})
		r.assertNotes(t)
	})
	// A note's link back to an empty anchor before the reference's
	// paragraph links to no note: it leads back, and is not reported. Its
	// text is the source's and stays.
	t.Run("a link back to an anchor", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<a id="r1"></a><p>Слово<a href="notes.xhtml#n1">[1]</a>.</p>`},
			srcDoc{notesPath, `<h1>Примечания</h1><div class="note" id="n1"><p><a href="ch1.xhtml#r1">[1]</a> Сноска.</p></div>`})
		r.assertNotes(t, "section(1){p:[1] Сноска.}")
		if w := warnings(&r.rep, WarnAmbiguousNoteLink); len(w) != 0 {
			t.Errorf("ambiguous = %+v, want none", w)
		}
		// The same under a notes heading at the end of a chapter.
		r = readNotes(t, srcDoc{ch1Path, `<h1>Глава</h1><a id="r1"></a><p>Слово<a href="#n1">[1]</a>.</p>` +
			`<h2>Примечания</h2><p id="n1"><a href="#r1">[1]</a> Сноска.</p>`})
		if w := warnings(&r.rep, WarnAmbiguousNoteLink); len(w) != 0 {
			t.Errorf("under a notes heading: ambiguous = %+v, want none", w)
		}
	})
	// Outside a notes context a pair is a cross-reference: plain links,
	// nothing to report.
	t.Run("a pair outside a notes context", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, `<p>См.<sup><a id="x" href="ch2.xhtml#y">1</a></sup></p>`},
			srcDoc{"OEBPS/ch2.xhtml", `<h1>Глава</h1><p>Там<sup><a id="y" href="ch1.xhtml#x">1</a></sup></p>`})
		r.assertNotes(t)
		if w := warnings(&r.rep, WarnAmbiguousNoteLink); len(w) != 0 {
			t.Errorf("ambiguous = %+v, want none", w)
		}
	})
}

// TestNotesContextAcrossSplitDocuments: some converters put each note in a
// document of its own and only the first carries the notes heading; the
// context runs on through the documents without a heading right after it
// and stops at the first one with a heading.
func TestNotesContextAcrossSplitDocuments(t *testing.T) {
	ref := func(doc, id, label string) string {
		return `<sup><a id="back_` + id + `" href="` + doc + `#` + id + `">` + label + `</a></sup>`
	}
	note := func(id, back, text string) string {
		return `<dl id="` + id + `" class="footnote"><dt>[<a href="ch1.xhtml#back_` + id + `">←` + back + `</a>]</dt>` +
			`<dd><p>` + text + `</p></dd></dl>`
	}
	r := readNotes(t,
		srcDoc{ch1Path, `<p>Раз` + ref("n1.xhtml", "note_1", "1") + ` два` + ref("n2.xhtml", "note_2", "2") +
			` три` + ref("n4.xhtml", "note_4", "4") + `.</p>`},
		srcDoc{"OEBPS/n1.xhtml", `<h1>Notes</h1>` + note("note_1", "1", "Первая.")},
		srcDoc{"OEBPS/n2.xhtml", note("note_2", "2", "Вторая.")},
		srcDoc{"OEBPS/n3.xhtml", `<h1>Послесловие</h1><p>Текст.</p>`},
		srcDoc{"OEBPS/n4.xhtml", note("note_4", "4", "Четвёртая.")})
	r.assertNotes(t, "section(1){p:Первая.}", "section(2){p:Вторая.}")
	if w := warnings(&r.rep, WarnAmbiguousNoteLink); len(w) != 1 || w[0].Detail != "OEBPS/n4.xhtml#note_4" {
		t.Errorf("ambiguous = %+v, want the note after the headed document", w)
	}
	// A notes document recognized by its type or a landmark starts the
	// carry whatever its heading says; the next headed document stops it.
	for name, o := range map[string]struct {
		first     string
		landmarks map[string][]string
	}{
		"typed":    {`<section epub:type="endnotes"><h1>К первой главе</h1><p id="x">Первая.</p></section>`, nil},
		"landmark": {`<h1>К первой главе</h1><p id="x">Первая.</p>`, map[string][]string{"endnotes": {"OEBPS/n1.xhtml"}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := readNotesWith(t, notesOpts{landmarks: o.landmarks},
				srcDoc{ch1Path, `<p>Слово<a href="n1.xhtml#x">[1]</a> ещё<a href="n2.xhtml#y">[2]</a> и<a href="n4.xhtml#z">[3]</a>.</p>`},
				srcDoc{"OEBPS/n1.xhtml", o.first},
				srcDoc{"OEBPS/n2.xhtml", `<p id="y">Вторая.</p>`},
				srcDoc{"OEBPS/n3.xhtml", `<h1>Послесловие</h1><p>Текст.</p>`},
				srcDoc{"OEBPS/n4.xhtml", `<p id="z">Третья.</p>`})
			r.assertNotes(t, "section(1){p:Первая.}", "section(2){p:Вторая.}")
		})
	}
	// A document outside the reading order is a notes context of its own;
	// with an ordinary heading it starts no carry.
	t.Run("non-linear with a heading", func(t *testing.T) {
		r := readNotesWith(t, notesOpts{nonLinear: map[string]bool{"OEBPS/n1.xhtml": true}},
			srcDoc{ch1Path, `<p>Слово<a href="n1.xhtml#x">[1]</a> ещё<a href="n2.xhtml#y">[2]</a>.</p>`},
			srcDoc{"OEBPS/n1.xhtml", `<h1>Приложение</h1><p id="x">Первая.</p>`},
			srcDoc{"OEBPS/n2.xhtml", `<p id="y">Вторая.</p>`})
		r.assertNotes(t, "section(1){p:Первая.}")
	})
}

// TestNotesDocumentImageOutsideNotes: the app's EPUB generator writes a
// notes body's untitled image section after the notes. An image outside
// every note keeps the document in the body; in a document marked as notes
// it is dropped with a report entry.
func TestNotesDocumentImageOutsideNotes(t *testing.T) {
	ref := `<p>Слово<a href="notes.xhtml#n1">[1]</a>.</p>`
	notes := `<h1>Примечания</h1><div class="note" id="n1"><p>Сноска.</p></div><div><img src="i.png" alt=""/></div>`
	r := readNotes(t, srcDoc{ch1Path, ref}, srcDoc{notesPath, notes})
	if r.ix.IsNotesDocument(notesPath) {
		t.Errorf("a document with an image outside its notes is a notes document")
	}
	r.assertNotes(t, "section(1){p:Сноска.}")
	t.Run("marked notes document", func(t *testing.T) {
		r := readNotes(t, srcDoc{ch1Path, ref}, srcDoc{notesPath, `<section epub:type="endnotes">` + notes + `</section>`})
		if !r.ix.IsNotesDocument(notesPath) {
			t.Fatalf("a marked notes document is not one")
		}
		var images int
		for _, d := range r.rep.Dropped {
			if d.Kind == DropImage && d.Path == notesPath {
				images++
			}
		}
		if images != 1 {
			t.Errorf("dropped = %+v, want the image", r.rep.Dropped)
		}
	})
}
