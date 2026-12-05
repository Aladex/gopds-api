package epub2fb2

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

// sec is a parsed section for the comparator tests.
func sec(id, title string, items ...*converter.FB2ContentItem) *converter.FB2ContentItem {
	return &converter.FB2ContentItem{Section: &converter.FB2BodySection{ID: id, Title: title, Content: items}}
}

// para is a parsed paragraph of a kind.
func para(kind, text string) *converter.FB2ContentItem {
	return &converter.FB2ContentItem{Paragraph: &converter.FB2Paragraph{Kind: kind, Text: text}}
}

// cmpDoc is a parsed book with the given top-level items and notes.
func cmpDoc(items []*converter.FB2ContentItem, notes ...*converter.FB2BodySection) *converter.FB2Document {
	return &converter.FB2Document{Body: &converter.FB2BodySection{Content: items}, Notes: notes, Binary: map[string]converter.FB2Binary{}}
}

// cmpMeta is book metadata with the given author names.
func cmpMeta(authors ...string) *parser.BookFile {
	m := &parser.BookFile{Title: "Книга", Language: "ru"}
	for _, a := range authors {
		m.Authors = append(m.Authors, parser.Author{Name: a})
	}
	return m
}

const kindP = converter.ParagraphKindNormal

// cmpBook is a two-chapter book with a poem line and a note.
func cmpBook() *converter.FB2Document {
	return cmpDoc([]*converter.FB2ContentItem{
		sec("a", "Глава 1", para(kindP, "Первый абзац."), para(converter.ParagraphKindPoemLine, "Строка стиха")),
		sec("b", "Глава 2", para(kindP, "Второй  абзац.")),
	}, &converter.FB2BodySection{ID: "n1", Title: "1", Content: []*converter.FB2ContentItem{para(kindP, "Сноска.")}})
}

func TestCompareIdentical(t *testing.T) {
	if got := compareBooks(cmpBook(), cmpBook(), cmpMeta("Лев Толстой"), cmpMeta("Лев Толстой"), nil); len(got) != 0 {
		t.Errorf("classes = %q", got)
	}
	// Spacing is not compared: the converter writes a no-break space after
	// a dash that opens a line of speech.
	spaced := cmpBook()
	spaced.Body.Content[1].Section.Content[0].Paragraph.Text = "Второй\u00a0абзац. "
	if got := compareBooks(cmpBook(), spaced, cmpMeta("А Б"), cmpMeta("А Б"), nil); len(got) != 0 {
		t.Errorf("spacing: classes = %q", got)
	}
}

func TestCompareDetectsKindChange(t *testing.T) {
	changed := cmpBook()
	changed.Body.Content[0].Section.Content[1].Paragraph.Kind = kindP
	if got := compareBooks(cmpBook(), changed, cmpMeta("А Б"), cmpMeta("А Б"), nil); !slices.Equal(got, []string{classParagraphKind}) {
		t.Errorf("classes = %q, want paragraph_kind only", got)
	}
}

// TestCompareDetectsEachClass: each kind of difference is named once.
func TestCompareDetectsEachClass(t *testing.T) {
	cases := map[string]struct {
		change func(d *converter.FB2Document, m *parser.BookFile)
		want   string
	}{
		classTitle: {func(_ *converter.FB2Document, m *parser.BookFile) { m.Title = "Другая" }, classTitle},
		"lang":     {func(_ *converter.FB2Document, m *parser.BookFile) { m.Language = "en" }, classLang},
		"section title": {func(d *converter.FB2Document, _ *parser.BookFile) {
			d.Body.Content[1].Section.Title = "Глава вторая"
		}, classSectionTree},
		"nesting": {func(d *converter.FB2Document, _ *parser.BookFile) {
			second := d.Body.Content[1]
			d.Body.Content = d.Body.Content[:1]
			d.Body.Content[0].Section.Content = append(d.Body.Content[0].Section.Content, second)
		}, classSectionTree},
		"text": {func(d *converter.FB2Document, _ *parser.BookFile) {
			d.Body.Content[1].Section.Content[0].Paragraph.Text = "Иной абзац."
		}, classParagraphText},
		"a paragraph lost at the end": {func(d *converter.FB2Document, _ *parser.BookFile) {
			d.Body.Content[1].Section.Content = nil
		}, classParagraphText},
		"notes": {func(d *converter.FB2Document, _ *parser.BookFile) {
			d.Notes[0].Content[0].Paragraph.Text = "Другая сноска."
		}, classNotes},
		"images": {func(d *converter.FB2Document, _ *parser.BookFile) {
			d.Binary["a.png"] = converter.FB2Binary{}
		}, classImages},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, meta := cmpBook(), cmpMeta("Лев Толстой")
			c.change(got, meta)
			if classes := compareBooks(cmpBook(), got, cmpMeta("Лев Толстой"), meta, nil); !slices.Equal(classes, []string{c.want}) {
				t.Errorf("classes = %q, want %q", classes, c.want)
			}
		})
	}
}

// TestCompareLiftsUntitled: the same text with an extra untitled wrapper,
// on either side, is the same book.
func TestCompareLiftsUntitled(t *testing.T) {
	wrapped := cmpBook()
	wrapped.Body.Content[0].Section.Content = []*converter.FB2ContentItem{sec("w", "", wrapped.Body.Content[0].Section.Content...)}
	wrapped.Body.Content = []*converter.FB2ContentItem{sec("top", "", wrapped.Body.Content...)}
	for _, pair := range [][2]*converter.FB2Document{{cmpBook(), wrapped}, {wrapped, cmpBook()}} {
		if got := compareBooks(pair[0], pair[1], cmpMeta("А Б"), cmpMeta("А Б"), nil); len(got) != 0 {
			t.Errorf("classes = %q", got)
		}
	}
}

// TestCompareParagraphPlacement: each paragraph is compared with the
// titled sections it lies in, so text that moved to another chapter, or a
// chapter nested differently, is a section_tree difference though the
// titles and the text in order are the same.
func TestCompareParagraphPlacement(t *testing.T) {
	two := func(first, second []*converter.FB2ContentItem) *converter.FB2Document {
		return cmpDoc([]*converter.FB2ContentItem{sec("a", "Первая", first...), sec("b", "Вторая", second...)})
	}
	one, dva := para(kindP, "Один"), para(kindP, "Два")
	for name, got := range map[string]*converter.FB2Document{
		"moved to the next chapter":    two(nil, []*converter.FB2ContentItem{one, dva}),
		"moved to the chapter before":  two([]*converter.FB2ContentItem{one, dva}, nil),
		"moved out of the chapters":    cmpDoc([]*converter.FB2ContentItem{one, sec("a", "Первая"), sec("b", "Вторая", dva)}),
		"under a nested chapter":       cmpDoc([]*converter.FB2ContentItem{sec("a", "Первая", one, sec("b", "Вторая", dva))}),
		"a chapter inside an untitled": cmpDoc([]*converter.FB2ContentItem{sec("a", "Первая", one, sec("w", "", sec("b", "Вторая", dva)))}),
	} {
		t.Run(name, func(t *testing.T) {
			orig := two([]*converter.FB2ContentItem{one}, []*converter.FB2ContentItem{dva})
			if classes := compareBooks(orig, got, cmpMeta("А Б"), cmpMeta("А Б"), nil); !slices.Equal(classes, []string{classSectionTree}) {
				t.Errorf("classes = %q, want section_tree", classes)
			}
		})
	}
	// The whole path counts: a chapter of the same name in another part
	// is another place.
	parts := func(first, second []*converter.FB2ContentItem) *converter.FB2Document {
		return cmpDoc([]*converter.FB2ContentItem{
			sec("p1", "Часть 1", sec("a", "Глава", first...)), sec("p2", "Часть 2", sec("b", "Глава", second...)),
		})
	}
	before := parts([]*converter.FB2ContentItem{one}, []*converter.FB2ContentItem{dva})
	after := parts(nil, []*converter.FB2ContentItem{one, dva})
	if classes := compareBooks(before, after, cmpMeta("А Б"), cmpMeta("А Б"), nil); !slices.Equal(classes, []string{classSectionTree}) {
		t.Errorf("same chapter name in another part: classes = %q, want section_tree", classes)
	}
	// Sections are told apart by their place among their siblings as well
	// as by title: two interludes are two places. The place is counted
	// after untitled wrappers are lifted, so a wrapper shifts nothing.
	same := func(first, second []*converter.FB2ContentItem, wrap bool) *converter.FB2Document {
		a, b := sec("a", "Интерлюдия", first...), sec("b", "Интерлюдия", second...)
		if wrap {
			return cmpDoc([]*converter.FB2ContentItem{sec("w", "", a), b})
		}
		return cmpDoc([]*converter.FB2ContentItem{a, b})
	}
	ev1, ev2 := para(kindP, "Первое событие"), para(kindP, "Второе событие")
	sameOrig := same([]*converter.FB2ContentItem{ev1}, []*converter.FB2ContentItem{ev2}, false)
	sameMoved := same(nil, []*converter.FB2ContentItem{ev1, ev2}, false)
	if classes := compareBooks(sameOrig, sameMoved, cmpMeta("А Б"), cmpMeta("А Б"), nil); !slices.Equal(classes, []string{classSectionTree}) {
		t.Errorf("moved between same-named chapters: classes = %q, want section_tree", classes)
	}
	sameWrapped := same([]*converter.FB2ContentItem{ev1}, []*converter.FB2ContentItem{ev2}, true)
	if classes := compareBooks(sameOrig, sameWrapped, cmpMeta("А Б"), cmpMeta("А Б"), nil); len(classes) != 0 {
		t.Errorf("same-named chapters, one wrapped: classes = %q", classes)
	}
	// A kind changed besides the place is reported too.
	moved := two(nil, []*converter.FB2ContentItem{para(converter.ParagraphKindSubtitle, "Один"), dva})
	if classes := compareBooks(two([]*converter.FB2ContentItem{one}, []*converter.FB2ContentItem{dva}), moved,
		cmpMeta("А Б"), cmpMeta("А Б"), nil); !slices.Equal(classes, []string{classParagraphKind, classSectionTree}) {
		t.Errorf("moved and a subtitle: classes = %q", classes)
	}
	// An untitled wrapper around the paragraphs is lifted, so it changes
	// no place.
	wrapped := two([]*converter.FB2ContentItem{sec("w", "", one)}, []*converter.FB2ContentItem{dva})
	orig := two([]*converter.FB2ContentItem{one}, []*converter.FB2ContentItem{dva})
	if classes := compareBooks(orig, wrapped, cmpMeta("А Б"), cmpMeta("А Б"), nil); len(classes) != 0 {
		t.Errorf("wrapped: classes = %q", classes)
	}
}

// TestCompareStripsOnlyBoundedFrontMatter: the original's front matter is
// stripped only as whole top-level sections whose entries the converted
// book's skipped sections hold, exactly and in order: no word inside
// another, no copy of the text in a contents list, no choice by agreement
// with the kept text.
func TestCompareStripsOnlyBoundedFrontMatter(t *testing.T) {
	front := map[string]bool{"front": true}
	cases := map[string]struct {
		orig, got []*converter.FB2ContentItem
		want      []string
	}{
		"a word inside another": {
			[]*converter.FB2ContentItem{para(kindP, "мир")},
			[]*converter.FB2ContentItem{sec("front", "Владимир")},
			[]string{classParagraphText},
		},
		"a chapter copied in a contents list": {
			[]*converter.FB2ContentItem{sec("a", "Глава", para(kindP, "Повтор")), sec("b", "Глава", para(kindP, "Повтор"))},
			[]*converter.FB2ContentItem{sec("front", "Оглавление", para(kindP, "Глава Повтор")), sec("b", "Глава", para(kindP, "Повтор"))},
			[]string{classParagraphText, classSectionTree},
		},
		"a heading for a paragraph": {
			[]*converter.FB2ContentItem{sec("a", "Аннотация."), para(kindP, "Текст.")},
			[]*converter.FB2ContentItem{sec("front", "", para(kindP, "Аннотация.")), sec("a", "Аннотация."), para(kindP, "Текст.")},
			nil,
		},
		"part of a top-level section": {
			[]*converter.FB2ContentItem{sec("a", "", para(kindP, "© Издательство"), para(kindP, "Начало."))},
			[]*converter.FB2ContentItem{sec("front", "", para(kindP, "© Издательство")), para(kindP, "Начало.")},
			[]string{classParagraphText},
		},
		"text lost after what the skipped ones begin with": {
			[]*converter.FB2ContentItem{sec("a", "", para(kindP, "© Издательство"), para(kindP, "Начало."))},
			[]*converter.FB2ContentItem{sec("front", "", para(kindP, "© Издательство"), para(kindP, "Аннотация"))},
			[]string{classParagraphText},
		},
		"between made-up pages": {
			[]*converter.FB2ContentItem{sec("i", "", para(kindP, "© Издательство")), sec("c", "Глава", para(kindP, "Текст."))},
			[]*converter.FB2ContentItem{sec("front", "", para(kindP, "Автор"), para(kindP, "© Издательство"), para(kindP, "Аннотация")),
				sec("c", "Глава", para(kindP, "Текст."))},
			nil,
		},
		"the copy in the front matter is stripped, not the book's": {
			[]*converter.FB2ContentItem{para(kindP, "Эпиграф."), para(kindP, "Автор."), para(kindP, "Глава.")},
			[]*converter.FB2ContentItem{sec("front", "", para(kindP, "Эпиграф.")), para(kindP, "Автор."), para(kindP, "Глава.")},
			nil,
		},
		"positions count from the kept text, not from the stripped": {
			[]*converter.FB2ContentItem{sec("t", "Титул"), sec("a", "Интерлюдия", para(kindP, "Один")), sec("b", "Интерлюдия", para(kindP, "Два"))},
			[]*converter.FB2ContentItem{
				sec("front", "Титул"), sec("a", "Интерлюдия", para(kindP, "Один")), sec("b", "Интерлюдия", para(kindP, "Два")),
			},
			nil,
		},
		"the most it holds is stripped": {
			[]*converter.FB2ContentItem{para(kindP, "Эпиграф."), para(kindP, "Эпиграф."), para(kindP, "Глава.")},
			[]*converter.FB2ContentItem{sec("front", "", para(kindP, "Эпиграф."), para(kindP, "Эпиграф.")), para(kindP, "Глава.")},
			nil,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			classes := compareBooks(cmpDoc(c.orig), cmpDoc(c.got), cmpMeta("А Б"), cmpMeta("А Б"), front)
			if !slices.Equal(classes, c.want) {
				t.Errorf("classes = %q, want %q", classes, c.want)
			}
		})
	}
}

// TestCompareSkipsFlaggedFrontMatter: leading sections the report flags
// are left out of the converted book, and so is the original's copy of
// the same text.
func TestCompareSkipsFlaggedFrontMatter(t *testing.T) {
	got := cmpBook()
	got.Body.Content = append([]*converter.FB2ContentItem{
		sec("sec-1", "Лев Толстой"), sec("sec-2", "", para(kindP, "© Издательство")),
	}, got.Body.Content...)
	orig := cmpBook()
	orig.Body.Content = append([]*converter.FB2ContentItem{sec("imprint", "", para(kindP, "© Издательство"))}, orig.Body.Content...)
	skip := map[string]bool{"sec-1": true, "sec-2": true}
	if classes := compareBooks(orig, got, cmpMeta("А Б"), cmpMeta("А Б"), skip); len(classes) != 0 {
		t.Errorf("classes = %q", classes)
	}
	if classes := compareBooks(orig, got, cmpMeta("А Б"), cmpMeta("А Б"), nil); !slices.Contains(classes, classSectionTree) {
		t.Errorf("unskipped classes = %q, want section_tree", classes)
	}
	// The original holds the same front matter in one section with its
	// cover image, the converted book in two flagged sections.
	orig = cmpBook()
	orig.Body.Content = append([]*converter.FB2ContentItem{sec("front", "",
		para(converter.ParagraphKindImage, ""), para(kindP, "© Издательство"), para(kindP, "Аннотация книги."))}, orig.Body.Content...)
	got = cmpBook()
	got.Body.Content = append([]*converter.FB2ContentItem{
		sec("sec-1", "", para(kindP, "© Издательство")), sec("sec-2", "", para(kindP, "Аннотация книги.")),
	}, got.Body.Content...)
	// The original's section holds an image the skipped sections lack, so
	// it is not stripped whole, and nothing of it is.
	if classes := compareBooks(orig, got, cmpMeta("А Б"), cmpMeta("А Б"), skip); !slices.Equal(classes, []string{classParagraphText}) {
		t.Errorf("split front matter with an image: classes = %q, want paragraph_text", classes)
	}
	orig.Body.Content[0].Section.Content = orig.Body.Content[0].Section.Content[1:]
	if classes := compareBooks(orig, got, cmpMeta("А Б"), cmpMeta("А Б"), skip); len(classes) != 0 {
		t.Errorf("split front matter: classes = %q", classes)
	}
	// What the converted book kept after its skipped sections is not
	// stripped from the original, though the front matter holds the same
	// words: here the cover image and a chapter named like the book.
	for name, first := range map[string]*converter.FB2ContentItem{
		"image":   para(converter.ParagraphKindImage, ""),
		"chapter": sec("c", "Аннотация книги."),
	} {
		o, g := cmpBook(), cmpBook()
		o.Body.Content = append([]*converter.FB2ContentItem{first}, o.Body.Content...)
		g.Body.Content = append([]*converter.FB2ContentItem{sec("sec-1", "", para(kindP, "Аннотация книги.")), first}, g.Body.Content...)
		if classes := compareBooks(o, g, cmpMeta("А Б"), cmpMeta("А Б"), map[string]bool{"sec-1": true}); len(classes) != 0 {
			t.Errorf("%s kept: classes = %q", name, classes)
		}
	}
	// The original's image paragraph is the converted book's block image:
	// the kinds differ, but the converted book kept it, so it is compared
	// and not stripped.
	for _, images := range []int{1, 2} {
		o, g := cmpBook(), cmpBook()
		for range images {
			o.Body.Content = append([]*converter.FB2ContentItem{para(kindP, "")}, o.Body.Content...)
			g.Body.Content = append([]*converter.FB2ContentItem{para(converter.ParagraphKindImage, "")}, g.Body.Content...)
		}
		g.Body.Content = append([]*converter.FB2ContentItem{sec("sec-1", "Лев Толстой")}, g.Body.Content...)
		classes := compareBooks(o, g, cmpMeta("А Б"), cmpMeta("А Б"), map[string]bool{"sec-1": true})
		if !slices.Equal(classes, []string{classParagraphKind}) {
			t.Errorf("%d image paragraphs kept: classes = %q, want paragraph_kind", images, classes)
		}
	}
	// The skipped front matter lists the chapters, so the first kept line
	// also appears inside it: the original's own copy of the front matter
	// is stripped, as far as the skipped sections hold it.
	listed := func(front bool) []*converter.FB2ContentItem {
		lines := []*converter.FB2ContentItem{para(kindP, "Copyright"), para(kindP, "Prologue"), para(kindP, "Chapter 1")}
		if front {
			return []*converter.FB2ContentItem{sec("sec-1", "", lines...)}
		}
		return lines
	}
	o, g := cmpBook(), cmpBook()
	o.Body.Content = append(append(listed(false), para(kindP, "Prologue"), para(kindP, "Rockabye")), o.Body.Content...)
	g.Body.Content = append(append(listed(true), para(kindP, "Prologue"), para(kindP, "Rockabye")), g.Body.Content...)
	if classes := compareBooks(o, g, cmpMeta("А Б"), cmpMeta("А Б"), map[string]bool{"sec-1": true}); len(classes) != 0 {
		t.Errorf("listed chapters: classes = %q", classes)
	}
	// The front matter repeats the text the book opens with: the second
	// copy is the book's.
	o = cmpDoc([]*converter.FB2ContentItem{para(kindP, "Эпиграф."), para(kindP, "Автор."), para(kindP, "Эпиграф."), para(kindP, "Автор.")})
	g = cmpDoc([]*converter.FB2ContentItem{
		sec("sec-1", "", para(kindP, "Эпиграф."), para(kindP, "Автор.")), para(kindP, "Эпиграф."), para(kindP, "Автор."),
	})
	if classes := compareBooks(o, g, cmpMeta("А Б"), cmpMeta("А Б"), map[string]bool{"sec-1": true}); len(classes) != 0 {
		t.Errorf("repeated opening: classes = %q", classes)
	}
	// A title repeated inside the text is a section on one side only; the
	// paragraphs around it still line up, and only the tree differs.
	o = cmpDoc([]*converter.FB2ContentItem{para(kindP, ""), sec("t", "Название"), para(kindP, ""), para(kindP, "Начало.")})
	g = cmpDoc([]*converter.FB2ContentItem{sec("sec-1", "Название"), para(kindP, ""), para(kindP, ""), para(kindP, "Начало.")})
	classes := compareBooks(o, g, cmpMeta("А Б"), cmpMeta("А Б"), map[string]bool{"sec-1": true})
	if !slices.Equal(classes, []string{classSectionTree}) {
		t.Errorf("title inside the text: classes = %q, want section_tree", classes)
	}
	// The original opens with a section the skipped one holds: it is
	// stripped whatever the kept text, and the book reads one title short.
	o = cmpDoc([]*converter.FB2ContentItem{sec("p1", "Название"), sec("p2", "Название"), para(kindP, "Начало.")})
	g = cmpDoc([]*converter.FB2ContentItem{sec("sec-1", "Название"), sec("p1", "Название"), sec("p2", "Название"), para(kindP, "Начало.")})
	classes = compareBooks(o, g, cmpMeta("А Б"), cmpMeta("А Б"), map[string]bool{"sec-1": true})
	if !slices.Equal(classes, []string{classSectionTree}) {
		t.Errorf("titles alike: classes = %q, want section_tree", classes)
	}
	// A book of front matter alone keeps nothing to stop at.
	onlyFront := cmpDoc([]*converter.FB2ContentItem{sec("x", "", para(kindP, "© Издательство"))})
	flagged := cmpDoc([]*converter.FB2ContentItem{sec("sec-1", "", para(kindP, "© Издательство"))})
	if classes := compareBooks(onlyFront, flagged, cmpMeta("А Б"), cmpMeta("А Б"), skip); len(classes) != 0 {
		t.Errorf("front matter only: classes = %q", classes)
	}
	// Text of the original that the skipped sections do not hold is
	// compared.
	orig.Body.Content[0].Section.Content = append(orig.Body.Content[0].Section.Content, para(kindP, "Начало первой главы."))
	if classes := compareBooks(orig, got, cmpMeta("А Б"), cmpMeta("А Б"), skip); !slices.Equal(classes, []string{classParagraphText}) {
		t.Errorf("text past the front matter: classes = %q, want paragraph_text", classes)
	}
}

func TestCompareAuthorOrder(t *testing.T) {
	if got := compareBooks(cmpBook(), cmpBook(), cmpMeta("Толстой Лев"), cmpMeta("Лев Толстой"), nil); len(got) != 0 {
		t.Errorf("classes = %q", got)
	}
	got := compareBooks(cmpBook(), cmpBook(), cmpMeta("Толстой Лев"), cmpMeta("Алексей Толстой"), nil)
	if !slices.Equal(got, []string{classAuthors}) {
		t.Errorf("classes = %q, want authors", got)
	}
}

// TestCompareIgnoresEmptyLines: an empty line is spacing, and the app's
// EPUB generator writes none, so the round trip cannot carry it.
func TestCompareIgnoresEmptyLines(t *testing.T) {
	spaced := cmpBook()
	ch := spaced.Body.Content[0].Section
	ch.Content = append([]*converter.FB2ContentItem{para(converter.ParagraphKindEmptyLine, "")}, ch.Content...)
	if got := compareBooks(spaced, cmpBook(), cmpMeta("А Б"), cmpMeta("А Б"), nil); len(got) != 0 {
		t.Errorf("classes = %q", got)
	}
}

// TestRefusedStage: a book refused for having no language is a designed
// refusal, counted and listed apart from convert errors; any other error
// is a convert error.
func TestRefusedStage(t *testing.T) {
	if got := convertStage(fmt.Errorf("wrapped: %w", ErrNoLanguage)); got != stageRefused {
		t.Errorf("no language: stage %q", got)
	}
	if got := convertStage(fmt.Errorf("wrapped: %w", ErrNoText)); got != stageConvert {
		t.Errorf("no text: stage %q", got)
	}
	s := summarize([]corpusBook{
		{Archive: "a.zip", Name: "1.fb2", Stage: stageRefused, Error: "no language"},
		{Archive: "a.zip", Name: "2.fb2", Classes: []string{}},
	}, 0)
	if s.Stages[stageRefused] != 1 || !slices.Equal(s.Refused, []string{"a.zip/1.fb2: no language"}) || s.Compared != 1 {
		t.Errorf("summary = %+v", s)
	}
}

// TestThirdPartyRefusal: a third-party book with no language and Latin
// text is reported as refused, not as an error.
func TestThirdPartyRefusal(t *testing.T) {
	files := minimalEPUB3(t, "<p>Plain English text with no declared language.</p>")
	files["OEBPS/content.opf"] = bytes.Replace(files["OEBPS/content.opf"], []byte("<dc:language>ru</dc:language>"), nil, 1)
	path := filepath.Join(t.TempDir(), "nolang.epub")
	if err := os.WriteFile(path, buildEPUB(t, files), 0o600); err != nil {
		t.Fatal(err)
	}
	b := convertThirdParty(t, path, t.TempDir())
	if b.Error != "" || !strings.Contains(b.Refused, "no language") {
		t.Errorf("error %q, refused %q", b.Error, b.Refused)
	}
}
