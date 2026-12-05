package epub2fb2

import (
	"reflect"
	"strings"
	"testing"
)

// flatText lists the plain text of every paragraph-like unit under the nodes
// in document order, section titles included, so a test can check that
// shaping kept the text and its order.
func flatText(nodes []Node) []string {
	var out []string
	var inline func(in []Inline) string
	inline = func(in []Inline) string {
		var b strings.Builder
		for _, x := range in {
			b.WriteString(x.Text)
			b.WriteString(inline(x.Children))
		}
		return b.String()
	}
	paras := func(ps []*Paragraph) {
		for _, p := range ps {
			out = append(out, inline(p.Inline))
		}
	}
	title := func(t *Title) {
		if t != nil {
			paras(t.Paragraphs)
		}
	}
	var walk func(n Node)
	walk = func(n Node) {
		switch v := n.(type) {
		case *Section:
			title(v.Title)
			for _, e := range v.Epigraphs {
				walk(e)
			}
			for _, c := range v.Items {
				walk(c)
			}
		case *Paragraph:
			out = append(out, inline(v.Inline))
		case *Subtitle:
			out = append(out, inline(v.Inline))
		case *Epigraph:
			for _, c := range v.Items {
				walk(c)
			}
			paras(v.TextAuthors)
		case *Cite:
			for _, c := range v.Items {
				walk(c)
			}
			paras(v.TextAuthors)
		case *Poem:
			title(v.Title)
			for _, e := range v.Epigraphs {
				walk(e)
			}
			for _, s := range v.Stanzas {
				for _, l := range s.Lines {
					out = append(out, inline(l))
				}
			}
			paras(v.TextAuthors)
		case *Table:
			for _, r := range v.Rows {
				for _, c := range r {
					out = append(out, inline(c.Inline))
				}
			}
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	// Units without text (an inline image alone) carry no words to compare.
	kept := out[:0]
	for _, s := range out {
		if s != "" {
			kept = append(kept, s)
		}
	}
	return kept
}

func TestShapeWrapsLooseText(t *testing.T) {
	s1 := &Section{Title: titled("S1"), Items: []Node{text("one")}}
	s2 := &Section{Title: titled("S2"), Items: []Node{text("two")}}
	root := &Section{Title: titled("T"), Items: []Node{text("A"), s1, text("B"), s2}}
	b := minimalBook()
	b.Body = []*Section{root}
	before := flatText([]Node{root})

	Shape(b)

	if len(root.Items) != 4 {
		t.Fatalf("items = %d, want 4", len(root.Items))
	}
	for i, want := range []string{"A", "", "B", ""} {
		sec, ok := root.Items[i].(*Section)
		if !ok {
			t.Fatalf("item %d is %T, want *Section", i, root.Items[i])
		}
		if want == "" {
			continue
		}
		if sec.Title != nil {
			t.Errorf("item %d: wrapper has a title %+v", i, sec.Title)
		}
		if got := flatText(sec.Items); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("item %d text = %v, want [%s]", i, got, want)
		}
	}
	if root.Items[1] != s1 || root.Items[3] != s2 {
		t.Errorf("subsections moved: %v", root.Items)
	}
	if after := flatText([]Node{root}); !reflect.DeepEqual(after, before) {
		t.Errorf("text order changed: %v → %v", before, after)
	}
	validateXSD(t, writeBook(t, b))
}

func TestShapeLateEpigraph(t *testing.T) {
	e := &Epigraph{Items: []Node{text("E")}}
	root := &Section{Title: titled("T"), Items: []Node{text("A"), e, text("B")}}
	b := minimalBook()
	b.Body = []*Section{root}
	before := flatText([]Node{root})

	Shape(b)

	if len(root.Epigraphs) != 0 {
		t.Errorf("late epigraph moved to the section head: %+v", root.Epigraphs)
	}
	if len(root.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(root.Items))
	}
	first, ok1 := root.Items[0].(*Section)
	second, ok2 := root.Items[1].(*Section)
	if !ok1 || !ok2 {
		t.Fatalf("items = %T, %T, want two sections", root.Items[0], root.Items[1])
	}
	if first.Title != nil || second.Title != nil {
		t.Errorf("wrappers have titles")
	}
	if got := flatText(first.Items); !reflect.DeepEqual(got, []string{"A"}) {
		t.Errorf("first wrapper = %v, want [A]", got)
	}
	if len(second.Epigraphs) != 1 || second.Epigraphs[0] != e {
		t.Errorf("second wrapper epigraphs = %+v, want [E]", second.Epigraphs)
	}
	if got := flatText(second.Items); !reflect.DeepEqual(got, []string{"B"}) {
		t.Errorf("second wrapper = %v, want [B]", got)
	}
	if after := flatText([]Node{root}); !reflect.DeepEqual(after, before) {
		t.Errorf("text order changed: %v → %v", before, after)
	}
	validateXSD(t, writeBook(t, b))

	t.Run("leading epigraph", func(t *testing.T) {
		lead := &Epigraph{Items: []Node{text("L")}}
		sec := &Section{Title: titled("T"), Items: []Node{lead, text("A")}}
		b := minimalBook()
		b.Body = []*Section{sec}
		Shape(b)
		if len(sec.Epigraphs) != 1 || sec.Epigraphs[0] != lead {
			t.Fatalf("epigraphs = %+v, want the leading one", sec.Epigraphs)
		}
		if got := flatText(sec.Items); !reflect.DeepEqual(got, []string{"A"}) {
			t.Errorf("items = %v, want [A]", got)
		}
		validateXSD(t, writeBook(t, b))
	})
}

func TestShapeTitleOnlySectionIsValid(t *testing.T) {
	b := minimalBook()
	b.Body = []*Section{
		{Title: titled("Часть первая")},
		{Title: titled("Глава"), Items: []Node{text("Текст.")}},
	}
	fb2 := writeBook(t, b)
	validateXSD(t, fb2)
	doc, _ := parseComplete(t, fb2)
	if got := doc.Body.SubSections(); len(got) != 2 || got[0].Title != "Часть первая" {
		t.Fatalf("sections = %+v", got)
	}
}

// TestShapeLegalizesContainers covers blocks that FB2 does not allow where
// the source put them: each must stay in place as allowed content, with its
// text, and the result must be schema-valid.
func TestShapeLegalizesContainers(t *testing.T) {
	inner := &Cite{Items: []Node{text("inner")}, TextAuthors: []*Paragraph{text("inner author")}}
	table := &Table{Rows: [][]TableCell{
		{{Header: true, Inline: []Inline{{Kind: InlineText, Text: "h"}}}},
		{},
		{{Inline: []Inline{{Kind: InlineText, Text: "c"}}}},
	}}
	emptyPoem := &Poem{Title: titled("poem title"), Stanzas: []*Stanza{{}}, TextAuthors: []*Paragraph{text("poet")}}
	root := &Section{Title: titled("T"), Items: []Node{
		&Image{BinaryID: "img1.png"},
		&Image{BinaryID: "img1.png"},
		&Cite{Items: []Node{text("outer"), inner, &Image{BinaryID: "img1.png"}, &Epigraph{Items: []Node{text("epi in cite")}}}},
		&Epigraph{Items: []Node{&Subtitle{Inline: []Inline{{Kind: InlineText, Text: "subtitle text"}}}, table}},
		emptyPoem,
		&Table{},
		&Section{Title: titled("nested")},
	}}
	b := minimalBook()
	b.Body = []*Section{root}
	b.Binaries = []Binary{{ID: "img1.png", ContentType: "image/png", Data: []byte("x")}}
	before := flatText([]Node{root})

	fb2 := writeBook(t, b)
	validateXSD(t, fb2)

	if after := flatText([]Node{root}); !reflect.DeepEqual(after, before) {
		t.Errorf("text changed:\n before %q\n after  %q", before, after)
	}
}
