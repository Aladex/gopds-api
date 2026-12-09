package converter

import (
	"context"
	"strings"
	"testing"
)

func TestParserTitlesSectionParagraphsPreserved(t *testing.T) {
	fb2 := fb2Head + `<body><section id="chapter"><title><p>Chapter</p><p>Second line</p><empty-line/><p>Third line</p></title>` +
		`<p>Body text.</p></section></body></FictionBook>`
	doc, _, _, err := ParseFB2CompleteLimited(context.Background(), []byte(fb2), false, FB2ParseLimits{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	section := doc.Body.SubSections()[0]
	if got, want := strings.Join(section.TitleParagraphs, "|"), "Chapter|Second line||Third line"; got != want {
		t.Errorf("parsed title paragraphs = %q, want %q", got, want)
	}
	if got, want := section.Title, "Chapter / Second line / Third line"; got != want {
		t.Errorf("one-line title = %q, want %q", got, want)
	}

	files := epubFromFB2(t, fb2)
	chapter := files["OEBPS/index001.xhtml"]
	const heading = `<h1>Chapter<br/>Second line<br/><br/>Third line</h1>`
	if !strings.Contains(chapter, heading) {
		t.Errorf("chapter heading does not preserve every line and the empty line:\n%s", chapter)
	}
	for _, name := range []string{"OEBPS/nav.xhtml", "OEBPS/toc.ncx"} {
		if !strings.Contains(files[name], "Chapter / Second line / Third line") {
			t.Errorf("%s does not contain the complete one-line title: %s", name, files[name])
		}
	}

	portions := previewPortions(t, fb2)
	if got := strings.Join(portions, ""); !strings.Contains(got, heading) {
		t.Errorf("reader heading does not preserve every line and the empty line: %s", got)
	}
	chunks, err := ChunkPreview(context.Background(), doc, PreviewImages{}, testPreviewPolicy())
	if err != nil {
		t.Fatalf("ChunkPreview: %v", err)
	}
	if got := chunks[0].Headings(); len(got) != 1 || got[0].Title != "Chapter / Second line / Third line" {
		t.Errorf("reader TOC headings = %+v", got)
	}
}

func TestParserTitlesBodyTitleWithExtraWordRenderedOnce(t *testing.T) {
	fb2 := fb2Head + `<body><title><p>Книга</p><p>Extra word</p></title><section><title><p>Chapter</p></title>` +
		`<p>Body text.</p></section></body></FictionBook>`
	doc, _, _, err := ParseFB2CompleteLimited(context.Background(), []byte(fb2), false, FB2ParseLimits{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got, want := doc.Body.Title, "Книга / Extra word"; got != want {
		t.Errorf("body title = %q, want %q", got, want)
	}

	files := epubFromFB2(t, fb2)
	chapter := files["OEBPS/index001.xhtml"]
	const heading = `<h1>Книга<br/>Extra word</h1>`
	if got := strings.Count(chapter, heading); got != 1 {
		t.Errorf("EPUB body heading occurs %d times, want once:\n%s", got, chapter)
	}
	if !strings.Contains(files["OEBPS/index002.xhtml"], "<h1>Chapter</h1>") {
		t.Errorf("chapter after the body title is missing: %s", files["OEBPS/index002.xhtml"])
	}
	if !strings.Contains(files["OEBPS/content.opf"], `<guide><reference type="title-page" href="index001.xhtml"`) {
		t.Errorf("body-title chapter is not marked as front matter: %s", files["OEBPS/content.opf"])
	}
	if got := strings.Count(strings.Join(previewPortions(t, fb2), ""), heading); got != 1 {
		t.Errorf("reader body heading occurs %d times, want once", got)
	}
}

func TestParserTitlesCoveredBodyTitleSkipsEPUBChapter(t *testing.T) {
	fb2 := fb2Head + `<body><title><p>кНиГа,</p><p>Автор Имя</p></title><section><title><p>Chapter</p></title>` +
		`<p>Body text.</p></section></body></FictionBook>`
	files := epubFromFB2(t, fb2)
	if !strings.Contains(files["OEBPS/index001.xhtml"], "<h1>Chapter</h1>") {
		t.Errorf("covered body title displaced the first real chapter: %s", files["OEBPS/index001.xhtml"])
	}
	if _, exists := files["OEBPS/index002.xhtml"]; exists {
		t.Error("covered body title produced an extra EPUB chapter")
	}
	if strings.Contains(files["OEBPS/content.opf"], "<guide>") {
		t.Errorf("covered body title produced an OPF title-page guide: %s", files["OEBPS/content.opf"])
	}
	const heading = `<h1>кНиГа,<br/>Автор Имя</h1>`
	if got := strings.Count(strings.Join(previewPortions(t, fb2), ""), heading); got != 1 {
		t.Errorf("reader covered body heading occurs %d times, want once", got)
	}
}

func TestParserTitlesBodyTitleRepeatedWordNeedsEPUBChapter(t *testing.T) {
	fb2 := fb2Head + `<body><title><p>Книга Книга</p></title><section><title><p>Chapter</p></title>` +
		`<p>Body text.</p></section></body></FictionBook>`
	files := epubFromFB2(t, fb2)
	if !strings.Contains(files["OEBPS/index001.xhtml"], "<h1>Книга Книга</h1>") {
		t.Error("body title with a word count exceeding the title page lost its chapter")
	}
	if !strings.Contains(files["OEBPS/index002.xhtml"], "<h1>Chapter</h1>") {
		t.Error("real chapter after the repeated-word body title is missing")
	}
}

func TestParserTitlesBodyTitleAnchorDoesNotCollide(t *testing.T) {
	fb2 := fb2Head + `<body><title><p>Unique body heading</p></title>
<section id="tocref3"><title><p>Chapter</p></title><p>Text <a l:href="#tocref3">back</a>.</p></section>
</body></FictionBook>`
	files := epubFromFB2(t, fb2)
	docs := epubDocs(t, files)
	if dead := deadLinks(docs); len(dead) > 0 {
		t.Errorf("dead links after synthetic anchor allocation: %v", dead)
	}
	if !strings.Contains(files["OEBPS/nav.xhtml"], `index002.xhtml#tocref4`) {
		t.Errorf("navigation does not use the reserved-ID-safe anchor: %s", files["OEBPS/nav.xhtml"])
	}
}

func TestParserTitlesStanzaTitlePreserved(t *testing.T) {
	fb2 := fb2Head + `<body><section><title><p>Chapter</p></title><poem><stanza><title><p>Stanza heading</p></title>` +
		`<v>First line</v><v>Second line</v></stanza></poem></section></body></FictionBook>`
	files := epubFromFB2(t, fb2)
	chapter := files["OEBPS/index001.xhtml"]
	const want = `<div class="stanza">
    <p class="poem-title">Stanza heading</p>
    <p>First line</p>`
	if !strings.Contains(chapter, want) {
		t.Errorf("EPUB stanza title is missing or out of order:\n%s", chapter)
	}
	if got := strings.Join(previewPortions(t, fb2), ""); !strings.Contains(got,
		`<p class="poem-title">Stanza heading</p>`+"\n"+`<p class="poem-line">First line</p>`) {
		t.Errorf("reader stanza title is missing or out of order: %s", got)
	}
}

func TestParserTitlesNotesBodyTitleNotDuplicated(t *testing.T) {
	fb2 := fb2Head + `<body><section><title><p>Chapter</p></title><p>Reference<a l:href="#n1" type="note">[1]</a>.</p></section></body>
<body name="notes"><title><p>Сноски</p></title><section><title><p>Примечания</p></title>` +
		`<section id="n1"><title><p>1</p></title><p>Note text.</p></section></section></body></FictionBook>`
	files := epubFromFB2(t, fb2)
	notes := files["OEBPS/notes.xhtml"]
	if got := strings.Count(notes, "Сноски"); got != 1 {
		t.Errorf("notes body title occurs %d times, want once:\n%s", got, notes)
	}
	if strings.Contains(notes, `>Примечания</p></div>`) {
		t.Errorf("generic notes heading duplicates the source body title:\n%s", notes)
	}
	if got := strings.Count(notes, "Note text."); got != 1 {
		t.Errorf("grouped note text occurs %d times, want once", got)
	}
	if got := portionsText(previewPortions(t, fb2)); got != "Chapter Reference [1] . 1 Note text." {
		t.Errorf("grouped-notes reader text changed: %q", got)
	}
}

func TestParserTitlesSingleParagraphUnchanged(t *testing.T) {
	fb2 := fb2Head + `<body><section><title><p>Chapter</p></title><p>Body text.</p></section></body></FictionBook>`
	files := epubFromFB2(t, fb2)
	chapter := files["OEBPS/index001.xhtml"]
	const body = "<a id=\"tocref2\"></a>\n<h1>Chapter</h1>\n<p>Body text.</p>"
	if !strings.Contains(chapter, body) {
		t.Errorf("single-paragraph chapter rendering changed:\n%s", chapter)
	}
	if strings.Contains(chapter, "<h1>Chapter<br") {
		t.Error("single-paragraph title acquired a line break")
	}
	if strings.Contains(files["OEBPS/content.opf"], "<guide>") {
		t.Error("book without a body title acquired a front-matter guide")
	}
	if got := strings.Join(previewPortions(t, fb2), ""); !strings.Contains(got, "<h1>Chapter</h1>\n<p>Body text.</p>") {
		t.Errorf("single-paragraph reader rendering changed: %s", got)
	}
}
