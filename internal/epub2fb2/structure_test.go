package epub2fb2

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopds-api/internal/converter"
)

// flowOf reads body markup as the document at path.
func flowOf(t *testing.T, rc *readContext, path, body string) docFlow {
	t.Helper()
	f, err := readDocument(path, xhtmlDoc("x", body), rc)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return f
}

// flows reads bodies as OEBPS/d1.xhtml, OEBPS/d2.xhtml, ….
func flows(t *testing.T, bodies ...string) []docFlow {
	t.Helper()
	rc := newTestContext(t)
	out := make([]docFlow, 0, len(bodies))
	for i, b := range bodies {
		out = append(out, flowOf(t, rc, fmt.Sprintf("OEBPS/d%d.xhtml", i+1), b))
	}
	return out
}

func dumpSections(ss []*Section) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, dumpNode(s))
	}
	return out
}

func build5(t *testing.T, docs []docFlow, toc []tocEntry, landmarks map[string][]string, cover string) (bodyResult, Report) {
	t.Helper()
	rep := &reportBuilder{}
	res := buildBody(docs, toc, landmarks, cover, rep)
	return res, rep.report()
}

func assertTree(t *testing.T, got []*Section, want []string) {
	t.Helper()
	if d := dumpSections(got); !reflect.DeepEqual(d, want) {
		t.Errorf("tree\n got %q\nwant %q", d, want)
	}
}

func TestBuildBodyHeadingLevels(t *testing.T) {
	want := []string{"section(Один){p:a;section(Один.1){p:b};section(Один.2){p:c}}", "section(Два){p:d}"}
	for name, tags := range map[string][2]string{"h1 and h2": {"h1", "h2"}, "h2 and h3": {"h2", "h3"}, "h3 and h6": {"h3", "h6"}} {
		t.Run(name, func(t *testing.T) {
			hi, lo := tags[0], tags[1]
			body := fmt.Sprintf("<%[1]s>Один</%[1]s><p>a</p><%[2]s>Один.1</%[2]s><p>b</p>"+
				"<%[2]s>Один.2</%[2]s><p>c</p><%[1]s>Два</%[1]s><p>d</p>", hi, lo)
			res, _ := build5(t, flows(t, body), nil, nil, "")
			assertTree(t, res.Sections, want)
			if res.Sections[0].ID != "sec-1" || res.Sections[1].ID != "sec-2" {
				t.Errorf("ids = %q, %q; want sec-1, sec-2", res.Sections[0].ID, res.Sections[1].ID)
			}
			if res.FirstHeading != "Один" {
				t.Errorf("first heading = %q", res.FirstHeading)
			}
		})
	}
}

// partsTree is the tree both part tests build.
var partsTree = []string{
	"section(Часть первая){section(Глава 1){p:текст один};section(Глава 2){p:текст два}}",
	"section(Часть вторая){section(Глава 3){p:текст три}}",
}

func TestBuildBodyPartsFlatLevels(t *testing.T) {
	t.Run("heading-only files", func(t *testing.T) {
		res, _ := build5(t, flows(t,
			`<h1>Часть первая</h1>`,
			`<h1>Глава 1</h1><p>текст один</p>`,
			`<h1>Глава 2</h1><p>текст два</p>`,
			`<h1>Часть вторая</h1>`,
			`<h1>Глава 3</h1><p>текст три</p>`), nil, nil, "")
		assertTree(t, res.Sections, partsTree)
	})
	t.Run("marked parts", func(t *testing.T) {
		res, _ := build5(t, flows(t,
			`<h1 epub:type="part">Часть первая</h1><h1>Глава 1</h1><p>текст один</p>`,
			`<h1>Глава 2</h1><p>текст два</p>`,
			`<section epub:type="part"><h1>Часть вторая</h1></section><h1>Глава 3</h1><p>текст три</p>`), nil, nil, "")
		assertTree(t, res.Sections, partsTree)
	})
	t.Run("parts at h2", func(t *testing.T) {
		res, _ := build5(t, flows(t,
			`<h2>Часть первая</h2>`,
			`<h2>Глава 1</h2><p>текст один</p>`,
			`<h2>Глава 2</h2><p>текст два</p>`,
			`<h2>Часть вторая</h2>`,
			`<h2>Глава 3</h2><p>текст три</p>`), nil, nil, "")
		assertTree(t, res.Sections, partsTree)
	})
	// The corpus case (the app's generator): parts at h1 hold chapters at
	// h2, and the epilogue at h1 comes after the last part, not inside it.
	t.Run("a part over lower chapters does not hold a later peer", func(t *testing.T) {
		want := []string{"section(Часть 4){section(Глава 1){p:текст}}", "section(Эпилог){p:конец}"}
		for name, first := range map[string]string{"heading-only file": `<h1>Часть 4</h1>`, "marked": `<h1 epub:type="part">Часть 4</h1>`} {
			res, _ := build5(t, flows(t, first, `<h2>Глава 1</h2><p>текст</p>`, `<h1>Эпилог</h1><p>конец</p>`), nil, nil, "")
			if got := dumpSections(res.Sections); !slices.Equal(got, want) {
				t.Errorf("%s: tree = %q, want %q", name, got, want)
			}
		}
	})
	t.Run("a heading-only file is not a part before text", func(t *testing.T) {
		res, _ := build5(t, flows(t, `<h1>Пролог</h1>`, `<p>текст</p>`, `<h1>Глава 1</h1><p>ещё</p>`), nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Пролог){p:текст}", "section(Глава 1){p:ещё}"})
	})
	t.Run("a heading-only file at the end is not a part", func(t *testing.T) {
		res, _ := build5(t, flows(t, `<h1>Глава 1</h1><p>текст</p>`, `<h1>Конец</h1>`), nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава 1){p:текст}", "section(Конец){}"})
	})
	t.Run("a lower heading-only file is not a part", func(t *testing.T) {
		res, _ := build5(t, flows(t, `<h1>Глава 1</h1><p>текст</p>`, `<h2>Раздел</h2>`, `<h2>Пункт</h2><p>ещё</p>`), nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава 1){p:текст;section(Раздел){};section(Пункт){p:ещё}}"})
	})
}

func TestBuildBodyClassHeadings(t *testing.T) {
	classes := `<div class="title"><p>Часть</p></div><p class="title2">Глава</p><p>текст</p><div class="title3"><p>Раздел</p></div><p>ещё</p>`
	tags := `<h1>Часть</h1><h2>Глава</h2><p>текст</p><h3>Раздел</h3><p>ещё</p>`
	a, _ := build5(t, flows(t, classes), nil, nil, "")
	b, _ := build5(t, flows(t, tags), nil, nil, "")
	assertTree(t, a.Sections, dumpSections(b.Sections))
	assertTree(t, a.Sections, []string{"section(Часть){section(Глава){p:текст;section(Раздел){p:ещё}}}"})
}

func TestBuildBodyContinuesAcrossFiles(t *testing.T) {
	res, _ := build5(t, flows(t, `<h1>Глава</h1><p>a</p>`, `<p>b</p>`, `<h1>Другая</h1><p>c</p>`), nil, nil, "")
	assertTree(t, res.Sections, []string{"section(Глава){p:a;p:b}", "section(Другая){p:c}"})
}

func TestBuildBodyLeadingText(t *testing.T) {
	res, _ := build5(t, flows(t, `<p>до</p>`, `<h1>Глава</h1><p>после</p>`), nil, nil, "")
	assertTree(t, res.Sections, []string{"section(){p:до}", "section(Глава){p:после}"})
	if res.Sections[0].ID != "sec-1" || res.Sections[0].Title != nil {
		t.Errorf("leading section = %+v", res.Sections[0])
	}
}

func TestBuildBodyTOCTitles(t *testing.T) {
	docs := flows(t, `<p>один</p>`, `<p>два</p><p id="x">три</p>`, `<p>четыре</p>`)
	toc := []tocEntry{
		{Title: "Часть", Path: "OEBPS/d1.xhtml", Depth: 1},
		{Title: "Глава 1", Path: "OEBPS/d1.xhtml", Depth: 2},
		{Title: "Глава 2", Path: "OEBPS/d2.xhtml", Depth: 2},
		{Title: "Глава 2.1", Path: "OEBPS/d2.xhtml", Fragment: "x", Depth: 3},
		{Title: "Нет такого", Path: "OEBPS/d2.xhtml", Fragment: "nope", Depth: 3},
	}
	res, rep := build5(t, docs, toc, nil, "")
	assertTree(t, res.Sections, []string{
		"section(Часть){section(Глава 1){p:один};section(Глава 2){p:два;section(Глава 2.1){p:три;p:четыре}}}",
	})
	if w := warnings(&rep, WarnTOCTitles); len(w) != 1 {
		t.Errorf("warnings = %+v, want one toc_titles", rep.Warnings)
	}
	if res.FirstHeading != "Часть" {
		t.Errorf("first heading = %q", res.FirstHeading)
	}
	if len(docs[0].Items) != 1 {
		t.Errorf("the caller's flow was changed: %d items", len(docs[0].Items))
	}

	t.Run("headings win over the toc", func(t *testing.T) {
		toc := []tocEntry{{Title: "Чужая", Path: "OEBPS/d2.xhtml", Depth: 1}}
		res, rep := build5(t, flows(t, `<h1>Своя</h1><p>один</p>`, `<p>два</p>`), toc, nil, "")
		assertTree(t, res.Sections, []string{"section(Своя){p:один;p:два}"})
		if len(warnings(&rep, WarnTOCTitles)) != 0 {
			t.Errorf("warnings = %+v", rep.Warnings)
		}
	})
}

func TestBuildBodyCoverPage(t *testing.T) {
	cover := `<div><img src="cover.png" alt="Обложка"/></div>`
	t.Run("OPF cover", func(t *testing.T) {
		res, rep := build5(t, flows(t, cover, `<h1>Глава</h1><p>текст</p>`), nil, nil, "OEBPS/cover.png")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
		wantDrop := []Dropped{{Kind: DropCoverPage, Path: "OEBPS/d1.xhtml", Reason: reasonOPFCover}}
		if res.CoverPath != "OEBPS/cover.png" || !reflect.DeepEqual(rep.Dropped, wantDrop) {
			t.Errorf("cover %q, dropped %+v", res.CoverPath, rep.Dropped)
		}
	})
	t.Run("no OPF cover", func(t *testing.T) {
		res, _ := build5(t, flows(t, cover, `<h1>Глава</h1><p>текст</p>`), nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
		if res.CoverPath != "OEBPS/cover.png" {
			t.Errorf("cover = %q", res.CoverPath)
		}
	})
	t.Run("an illustration page stays", func(t *testing.T) {
		res, _ := build5(t, flows(t, `<h1>Глава</h1><p>текст</p>`, `<div><img src="img/a.png"/></div>`), nil, nil, "OEBPS/cover.png")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст;image:#img1.png}"})
	})
	t.Run("another image first is not the OPF cover", func(t *testing.T) {
		res, _ := build5(t, flows(t, `<div><img src="img/a.png"/></div>`, `<h1>Глава</h1><p>текст</p>`), nil, nil, "OEBPS/cover.png")
		assertTree(t, res.Sections, []string{"section(){image:#img1.png}", "section(Глава){p:текст}"})
		if res.CoverPath != "OEBPS/cover.png" {
			t.Errorf("cover = %q", res.CoverPath)
		}
	})
}

func TestBuildBodyContentsPageDropped(t *testing.T) {
	links := `<h1>Содержание</h1><p><a href="d2.xhtml">Глава первая</a></p><p><a href="d3.xhtml">Глава вторая длинная</a></p>`
	t.Run("internal links", func(t *testing.T) {
		docs := flows(t, links, `<h1>Глава первая</h1><p>текст</p>`, `<h1>Глава вторая</h1><p>ещё</p>`)
		res, rep := build5(t, docs, nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава первая){p:текст}", "section(Глава вторая){p:ещё}"})
		want := []Dropped{{Kind: DropContentsPage, Path: "OEBPS/d1.xhtml", Words: docs[0].Words, Reason: reasonContentsHeadingLinks}}
		if !reflect.DeepEqual(rep.Dropped, want) || docs[0].Words != 6 {
			t.Errorf("dropped = %+v, want %+v (6 words)", rep.Dropped, want)
		}
	})
	t.Run("landmark", func(t *testing.T) {
		docs := flows(t, `<h1>Оглавление</h1><p>Просто текст, без ссылок.</p>`, `<h1>Глава</h1><p>текст</p>`)
		res, rep := build5(t, docs, nil, map[string][]string{"toc": {"OEBPS/d1.xhtml"}}, "")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
		if len(rep.Dropped) != 1 || rep.Dropped[0].Reason != "landmark toc" || rep.Dropped[0].Words != docs[0].Words {
			t.Errorf("dropped = %+v", rep.Dropped)
		}
	})
	// The reviewer's case: the book's title comes before the contents
	// heading.
	t.Run("contents heading after the book title", func(t *testing.T) {
		docs := flows(t, `<h1>Название книги</h1><h2>Оглавление</h2>`+
			`<p><a href="d2.xhtml">Глава первая о начале путешествия героя и его первых открытиях</a></p>`+
			`<p><a href="d2.xhtml">Глава вторая о возвращении героя домой после долгой дороги</a></p>`, `<h1>Глава</h1><p>текст</p>`)
		res, rep := build5(t, docs, nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
		if len(rep.Dropped) != 1 || rep.Dropped[0].Reason != reasonContentsHeadingLinks {
			t.Errorf("dropped = %+v", rep.Dropped)
		}
	})
	// The contents heading's own words are not counted against the links:
	// the app's EPUB generator writes a short page of a heading and a few
	// one-word links.
	t.Run("short contents page", func(t *testing.T) {
		docs := flows(t, `<h1>Содержание</h1><p><a href="d2.xhtml">Пролог</a></p>`+
			`<p><a href="d2.xhtml">Глава</a></p><p><a href="d2.xhtml">Эпилог</a></p>`, `<h1>Глава</h1><p>текст</p>`)
		res, rep := build5(t, docs, nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
		if len(rep.Dropped) != 1 || rep.Dropped[0].Reason != reasonContentsHeadingLinks {
			t.Errorf("dropped = %+v", rep.Dropped)
		}
		// Other text under the heading still counts.
		docs = flows(t, `<h1>Содержание</h1><p>Несколько слов вступления.</p><p><a href="d2.xhtml">Пролог</a></p>`+
			`<p><a href="d2.xhtml">Глава</a></p><p><a href="d2.xhtml">Эпилог</a></p>`, `<h1>Глава</h1><p>текст</p>`)
		if _, rep := build5(t, docs, nil, nil, ""); len(rep.Dropped) != 0 {
			t.Errorf("with prose: dropped = %+v", rep.Dropped)
		}
		// A linked heading leaves both sides of the share: two of the
		// three other words in links is below the line, three of three
		// is over it.
		docs = flows(t, `<h1 id="toc"><a href="#toc">Содержание</a></h1><p>Предисловие.</p>`+
			`<p><a href="d2.xhtml#a">Раз</a> <a href="d2.xhtml#b">Два</a></p>`, `<h1>Глава</h1><p id="a">текст</p><p id="b">ещё</p>`)
		if _, rep := build5(t, docs, nil, nil, ""); len(rep.Dropped) != 0 {
			t.Errorf("linked heading: dropped = %+v", rep.Dropped)
		}
		docs = flows(t, `<h1 id="toc"><a href="#toc">Содержание</a></h1><p><a href="d2.xhtml">Предисловие</a></p>`+
			`<p><a href="d2.xhtml#a">Раз</a> <a href="d2.xhtml#b">Два</a></p>`, `<h1>Глава</h1><p id="a">текст</p><p id="b">ещё</p>`)
		if _, rep := build5(t, docs, nil, nil, ""); len(rep.Dropped) != 1 {
			t.Errorf("linked heading, all links: dropped = %+v", rep.Dropped)
		}
	})
	t.Run("nav document", func(t *testing.T) {
		docs := flows(t, `<p><a href="d2.xhtml">Глава</a></p>`, `<h1>Глава</h1><p>текст</p>`)
		res, rep := build5(t, docs, nil, map[string][]string{landmarkNavDoc: {"OEBPS/d1.xhtml"}}, "")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
		if len(rep.Dropped) != 1 || rep.Dropped[0].Reason != reasonNavDocument {
			t.Errorf("dropped = %+v", rep.Dropped)
		}
	})
	t.Run("english contents heading", func(t *testing.T) {
		docs := flows(t, `<h1>Table of Contents</h1>`+strings.Repeat(`<p><a href="d2.xhtml">The first chapter</a></p>`, 4),
			`<h1>Глава</h1><p>текст</p>`)
		res, _ := build5(t, docs, nil, nil, "")
		assertTree(t, res.Sections, []string{"section(Глава){p:текст}"})
	})
	// Linked prose without a contents heading or landmark is front matter,
	// not a contents page: it stays, flagged for review.
	t.Run("a character list stays", func(t *testing.T) {
		docs := flows(t, `<h1>Действующие лица</h1>`+
			`<p><a href="d2.xhtml#ivan">Иван Петрович — сельский учитель, главный герой этой истории, живущий у реки.</a></p>`+
			`<p><a href="d3.xhtml#maria">Мария Ивановна — его соседка, врач местной больницы и старая подруга семьи.</a></p>`,
			`<h1 id="ivan">Глава первая</h1><p>Начало истории.</p>`, `<h1 id="maria">Глава вторая</h1><p>Продолжение истории.</p>`)
		res, rep := build5(t, docs, nil, nil, "")
		if len(res.Sections) != 3 || !strings.Contains(nodeText(res.Sections[0]), "соседка") {
			t.Fatalf("sections = %q", dumpSections(res.Sections))
		}
		if len(rep.Dropped) != 0 {
			t.Errorf("dropped = %+v", rep.Dropped)
		}
		w := warnings(&rep, WarnPossibleContentsPage)
		if len(w) != 1 || w[0].Path != "OEBPS/d1.xhtml" || w[0].SectionID != "sec-1" {
			t.Errorf("warnings = %+v, want one possible_contents_page for sec-1", rep.Warnings)
		}
	})
	t.Run("a contents heading without links stays", func(t *testing.T) {
		docs := flows(t, `<h1>Оглавление</h1><p>Глава первая, глава вторая.</p>`, `<h1>Глава</h1><p>текст</p>`)
		res, rep := build5(t, docs, nil, nil, "")
		if len(res.Sections) != 2 || len(rep.Dropped) != 0 || len(rep.Warnings) != 0 {
			t.Errorf("sections = %q, report = %+v", dumpSections(res.Sections), rep)
		}
	})
	t.Run("a chapter with a few links stays", func(t *testing.T) {
		docs := flows(t, `<h1>Глава</h1><p>Текст главы и <a href="d2.xhtml">ссылка</a> на другую.</p>`, `<p>ещё</p>`)
		if isContentsPage(docs[0], nil) {
			t.Error("a chapter with one link is a contents page")
		}
	})
	t.Run("no words", func(t *testing.T) {
		if isContentsPage(docFlow{Path: "a"}, nil) {
			t.Error("an empty document is a contents page")
		}
	})
}

func TestBuildBodyFrontBackMatter(t *testing.T) {
	docs := flows(t,
		`<p>© Иван Автор, текст.</p><p>ISBN 978-5-17-000000-0</p><p>Все права защищены.</p>`,
		`<h1>Глава 1</h1><p>Начало романа. Издательство упомянуто в тексте ©.</p>`,
		`<h1>Глава 2</h1><p>Конец романа.</p>`,
		`<h1>Читайте также</h1><p>Другие книги автора.</p>`)
	res, rep := build5(t, docs, nil, nil, "")
	assertTree(t, res.Sections, []string{
		"section(){p:© Иван Автор, текст.;p:ISBN 978-5-17-000000-0;p:Все права защищены.}",
		"section(Глава 1){p:Начало романа. Издательство упомянуто в тексте ©.}",
		"section(Глава 2){p:Конец романа.}",
		"section(Читайте также){p:Другие книги автора.}",
	})
	front, back := warnings(&rep, WarnFrontMatter), warnings(&rep, WarnBackMatter)
	if len(front) != 1 || front[0].SectionID != "sec-1" || front[0].Path != "OEBPS/d1.xhtml" {
		t.Errorf("front matter = %+v, want one for sec-1", front)
	}
	if len(back) != 1 || back[0].SectionID != "sec-4" || back[0].Path != "OEBPS/d4.xhtml" {
		t.Errorf("back matter = %+v, want one for sec-4", back)
	}

	// An imprint with its own heading is still front matter; so is a page
	// a landmark names. A first chapter that mentions © once is not.
	t.Run("a headed imprint", func(t *testing.T) {
		docs := flows(t, `<h1>Выходные сведения</h1><p>ISBN 9785170000000. Издательство. Все права защищены.</p>`,
			`<h1>Глава первая</h1><p>Начало истории.</p>`, `<h1>Глава вторая</h1><p>© Все права, сказал он, ISBN.</p>`)
		_, rep := build5(t, docs, nil, nil, "")
		front := warnings(&rep, WarnFrontMatter)
		if len(front) != 1 || front[0].Path != "OEBPS/d1.xhtml" || front[0].SectionID != "sec-1" {
			t.Errorf("front matter = %+v, want the imprint only", front)
		}
	})
	t.Run("a landmark names it", func(t *testing.T) {
		docs := flows(t, `<h1>Титул</h1><p>Роман в двух частях.</p>`, `<h1>Глава первая</h1><p>Начало истории.</p>`)
		_, rep := build5(t, docs, nil, map[string][]string{landmarkTitlePage: {"OEBPS/d1.xhtml"}}, "")
		if front := warnings(&rep, WarnFrontMatter); len(front) != 1 || front[0].Path != "OEBPS/d1.xhtml" {
			t.Errorf("front matter = %+v", front)
		}
	})
	// A landmark with a fragment names that part of the document: from
	// its anchor up to the next heading. The chapters after it in the same
	// file are the book's, and the front run ends there.
	t.Run("a landmark names a fragment", func(t *testing.T) {
		one := `<h1 id="title">Тестовая книга</h1><p>Роман.</p><h1>Первая глава</h1><p>Первый абзац.</p>` +
			`<h1>Вторая глава</h1><p>Второй абзац.</p>`
		for name, c := range map[string]struct {
			docs []string
			want []string
		}{
			"chapters after it": {[]string{one}, []string{"sec-1"}},
			"text before the anchor": {
				[]string{`<p>Вступление.</p><h1 id="title">Тестовая книга</h1><h1>Глава</h1><p>Текст.</p>`}, []string{"sec-2"},
			},
			"the fragment ends the doc": {
				[]string{`<h1 id="title">Тестовая книга</h1><p>Роман.</p>`, `<p>© Издательство.</p>`, `<h1>Глава</h1><p>Текст.</p>`},
				[]string{"sec-1", "sec-2"},
			},
			"the next file is no front": {[]string{one, `<p>© Издательство.</p>`}, []string{"sec-1"}},
			"an anchor on a paragraph": {
				[]string{`<p>Вступление.</p><p id="title">Тестовая книга</p><h1>Глава</h1><p>Текст.</p>`}, []string{"sec-2"},
			},
			"a lower heading after it": {
				[]string{`<h1 id="title">Книга</h1><h2>Глава</h2><p>Текст.</p>`, `<h1>Часть</h1><p>Ещё.</p>`}, []string{"sec-1"},
			},
		} {
			t.Run(name, func(t *testing.T) {
				res, rep := build5(t, flows(t, c.docs...), nil, map[string][]string{landmarkTitlePage3: {"OEBPS/d1.xhtml#title"}}, "")
				var ids []string
				for _, w := range warnings(&rep, WarnFrontMatter) {
					ids = append(ids, w.SectionID)
				}
				if !slices.Equal(ids, c.want) {
					t.Errorf("front matter = %v, want %v; tree %q", ids, c.want, dumpSections(res.Sections))
				}
				// The front part holds no text of the book's.
				for _, w := range warnings(&rep, WarnFrontMatter) {
					for _, sec := range res.Sections {
						if sec.ID == w.SectionID && strings.Contains(dumpSections([]*Section{sec})[0], "Текст") {
							t.Errorf("front section %s holds the chapter: %q", sec.ID, dumpSections(res.Sections))
						}
					}
				}
			})
		}
		// An anchor the document lacks names the whole document.
		_, rep := build5(t, flows(t, `<h1>Титул</h1><p>Роман.</p>`, `<h1>Глава</h1><p>Текст.</p>`), nil,
			map[string][]string{landmarkTitlePage3: {"OEBPS/d1.xhtml#none"}}, "")
		if front := warnings(&rep, WarnFrontMatter); len(front) != 1 || front[0].SectionID != "sec-1" {
			t.Errorf("missing anchor: front matter = %+v", front)
		}
	})
	// A page of the book's title and author names alone is a title page,
	// headed or not; a chapter named like the book is not.
	t.Run("a title page", func(t *testing.T) {
		docs := flows(t, `<div class="titleblock"><p class="title">Лев Толстой</p><p class="title">Война и мир</p></div>`,
			`<h1>Война и мир</h1><p>Начало романа.</p>`)
		rep := &reportBuilder{}
		buildBodyFor(docs, nil, nil, "", wordSet("Война и мир", "Толстой, Лев Николаевич"), rep)
		r := rep.report()
		// Each title line is a heading, so the page opens two sections:
		// both are flagged.
		want := []Warning{
			{Code: WarnFrontMatter, Path: "OEBPS/d1.xhtml", SectionID: "sec-1", Detail: hintTitlePage},
			{Code: WarnFrontMatter, Path: "OEBPS/d1.xhtml", SectionID: "sec-2", Detail: hintTitlePage},
		}
		if front := warnings(&r, WarnFrontMatter); !reflect.DeepEqual(front, want) {
			t.Errorf("front matter = %+v, want %+v", front, want)
		}
	})
	// The corpus case: the story's first page has no heading. It does not
	// join the title page's section, so it is neither hidden in the title
	// page nor flagged with it.
	t.Run("text after a title page starts its own section", func(t *testing.T) {
		docs := flows(t, `<h1>Лев Толстой</h1><h1>Война и мир</h1>`, `<p>Начало романа без заголовка.</p>`,
			`<h1>Глава 1</h1><p>текст</p>`)
		rep := &reportBuilder{}
		res := buildBodyFor(docs, nil, nil, "", wordSet("Война и мир", "Лев Толстой"), rep)
		assertTree(t, res.Sections, []string{"section(Лев Толстой){}", "section(Война и мир){}",
			"section(){p:Начало романа без заголовка.}", "section(Глава 1){p:текст}"})
		r := rep.report()
		if front := warnings(&r, WarnFrontMatter); len(front) != 2 || front[1].SectionID != "sec-2" {
			t.Errorf("front matter = %+v, want sec-1 and sec-2", front)
		}
	})
	// Pages outside the reading order come last: they are back matter even
	// when every reading page before them is front matter.
	// Project Gutenberg ends its books with its license on a page of its
	// own, Wikisource's export with a page about the edition.
	t.Run("a distributor's closing page", func(t *testing.T) {
		for _, last := range []string{
			`<p>*** END OF THE PROJECT GUTENBERG EBOOK ДУХОВНЫЕ ОДЫ ***</p><p>Updated editions will replace the previous one.</p>`,
			`<h1>Об этом электронном издании</h1><p>Эта книга из Викитеки — цифровой библиотеки.</p>`,
			"<h1>Об\u00a0этом электронном издании</h1><p>Wikisource writes a no-break space.</p>",
			`<h1>В издательстве Freedom Letters вышли книги:</h1><p>Список книг.</p>`,
			`<h1>About this digital edition</h1><p>This e-book comes from the online library Wikisource.</p>`,
		} {
			_, rep := build5(t, flows(t, `<h1>Глава</h1><p>Текст.</p>`, last), nil, nil, "")
			if back := warnings(&rep, WarnBackMatter); len(back) != 1 || back[0].Path != "OEBPS/d2.xhtml" {
				t.Errorf("%.40s: back matter = %+v, want the closing page", last, back)
			}
		}
	})
	t.Run("a non-linear page ends the front run", func(t *testing.T) {
		docs := flows(t, `<p>© Иван Автор, текст.</p>`, `<p>© Издательство, приложение.</p>`)
		docs[1].Linear = false
		_, rep := build5(t, docs, nil, nil, "")
		if front := warnings(&rep, WarnFrontMatter); len(front) != 1 || front[0].Path != "OEBPS/d1.xhtml" {
			t.Errorf("front matter = %+v, want d1 only", front)
		}
	})
	t.Run("a long first document is not front matter", func(t *testing.T) {
		long := `<p>© ` + strings.Repeat("слово ", 300) + `</p>`
		_, rep := build5(t, flows(t, long, `<h1>Глава</h1><p>текст</p>`), nil, nil, "")
		if w := warnings(&rep, WarnFrontMatter); len(w) != 0 {
			t.Errorf("front matter = %+v", w)
		}
	})
}

func TestBuildBodyNonLinearAppended(t *testing.T) {
	docs := flows(t, `<h1>Глава</h1><p>текст</p>`, `<p>приложение</p>`, `<p>продолжение</p>`)
	docs[1].Linear = false
	res, rep := build5(t, docs, nil, nil, "")
	assertTree(t, res.Sections, []string{"section(Глава){p:текст;p:продолжение}", "section(){p:приложение}"})
	back := warnings(&rep, WarnBackMatter)
	if len(back) != 1 || back[0].SectionID != "sec-2" || back[0].Path != "OEBPS/d2.xhtml" {
		t.Errorf("back matter = %+v, want one for sec-2", back)
	}
	var text strings.Builder
	for _, s := range res.Sections {
		text.WriteString(nodeText(s) + " ")
	}
	if got := wordTokens(text.String()); !reflect.DeepEqual(got, []string{"глава", "текст", "продолжение", "приложение"}) {
		t.Errorf("words = %q, want each once", got)
	}
}

// TestBuildBodyWritesValidFB2 writes the parts tree and reads it back
// through both app parsers: the section tree and titles survive. FB2 does
// not mix text and subsections in one section, so Shape puts the text
// before «Раздел» into an untitled section.
func TestBuildBodyWritesValidFB2(t *testing.T) {
	res, _ := build5(t, flows(t,
		`<p>Вступление.</p>`,
		`<h1>Часть первая</h1>`,
		`<h1>Глава 1</h1><p>текст один</p><h2>Раздел</h2><p>подробности</p>`,
		`<h1>Глава 2</h1><p>текст два</p>`,
		`<h1>Часть вторая</h1>`,
		`<h1>Глава 3</h1><p>текст три</p>`), nil, nil, "")
	b := minimalBook()
	b.Body = res.Sections
	Shape(b)
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)
	doc, _ := parseComplete(t, fb2)
	got := sectionTitles(doc.Body)
	want := "[{Вступление.}, Часть первая[Глава 1[{текст один}, Раздел[подробности]], Глава 2[текст два]], Часть вторая[Глава 3[текст три]]]"
	if got != want {
		t.Errorf("sections read back\n got %s\nwant %s", got, want)
	}
	readAuthors(t, fb2)
}

// sectionTitles renders a parsed section tree: titled sections as
// Title[children], untitled ones as {children}, paragraphs as their text.
func sectionTitles(s *converter.FB2BodySection) string {
	var parts []string
	for _, item := range s.Content {
		switch {
		case item.Section != nil && item.Section.Title == "":
			parts = append(parts, "{"+strings.Trim(sectionTitles(item.Section), "[]")+"}")
		case item.Section != nil:
			parts = append(parts, item.Section.Title+sectionTitles(item.Section))
		case item.Paragraph != nil:
			parts = append(parts, item.Paragraph.Text)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
