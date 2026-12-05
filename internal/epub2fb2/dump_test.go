package epub2fb2

import (
	"fmt"
	"strings"
)

// dumpInline renders inline content compactly for test expectations:
// formatting as short tags, links with their target.
func dumpInline(in []Inline) string {
	var b strings.Builder
	for _, x := range in {
		inner := x.Text + dumpInline(x.Children)
		switch x.Kind {
		case InlineText:
			b.WriteString(x.Text)
		case InlineStrong:
			b.WriteString("<b>" + inner + "</b>")
		case InlineEmphasis:
			b.WriteString("<i>" + inner + "</i>")
		case InlineStrikethrough:
			b.WriteString("<s>" + inner + "</s>")
		case InlineSup:
			b.WriteString("<sup>" + inner + "</sup>")
		case InlineSub:
			b.WriteString("<sub>" + inner + "</sub>")
		case InlineCode:
			b.WriteString("<code>" + inner + "</code>")
		case InlineLink:
			b.WriteString("<a " + x.Href + ">" + inner + "</a>")
		case InlineNoteLink:
			b.WriteString("<note " + x.Href + ">" + inner + "</note>")
		case InlineImage:
			b.WriteString("<img " + x.Href + ">")
		}
	}
	return b.String()
}

func dumpParas(ps []*Paragraph) string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, dumpInline(p.Inline))
	}
	return strings.Join(out, ";")
}

func dumpNodes(ns []Node) string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, dumpNode(n))
	}
	return strings.Join(out, ";")
}

// dumpNode renders one block compactly for test expectations.
func dumpNode(n Node) string {
	switch n := n.(type) {
	case *Paragraph:
		return "p:" + dumpInline(n.Inline)
	case *Subtitle:
		return "subtitle:" + dumpInline(n.Inline)
	case *EmptyLine:
		return "empty"
	case *Image:
		return "image:#" + n.BinaryID
	case *Cite:
		return "cite{" + dumpNodes(n.Items) + authors(n.TextAuthors) + "}"
	case *Epigraph:
		return "epigraph{" + dumpNodes(n.Items) + authors(n.TextAuthors) + "}"
	case *Poem:
		var parts []string
		if n.Title != nil {
			parts = append(parts, "title:"+dumpParas(n.Title.Paragraphs))
		}
		for _, e := range n.Epigraphs {
			parts = append(parts, dumpNode(e))
		}
		for _, s := range n.Stanzas {
			lines := make([]string, 0, len(s.Lines))
			for _, l := range s.Lines {
				lines = append(lines, dumpInline(l))
			}
			parts = append(parts, "stanza:["+strings.Join(lines, "/")+"]")
		}
		date := ""
		if n.Date != "" {
			date = "|date:" + n.Date
		}
		return "poem{" + strings.Join(parts, ";") + authors(n.TextAuthors) + date + "}"
	case *Table:
		rows := make([]string, 0, len(n.Rows))
		for _, r := range n.Rows {
			cells := make([]string, 0, len(r))
			for _, c := range r {
				tag := "td"
				if c.Header {
					tag = "th"
				}
				if c.ColSpan > 0 {
					tag += fmt.Sprintf(" colspan=%d", c.ColSpan)
				}
				if c.RowSpan > 0 {
					tag += fmt.Sprintf(" rowspan=%d", c.RowSpan)
				}
				cells = append(cells, tag+":"+dumpInline(c.Inline))
			}
			rows = append(rows, strings.Join(cells, "|"))
		}
		return "table{" + strings.Join(rows, ";") + "}"
	case *Section:
		title := ""
		if n.Title != nil {
			title = dumpParas(n.Title.Paragraphs)
		}
		return "section(" + title + "){" + dumpNodes(n.Items) + "}"
	}
	return fmt.Sprintf("%T", n)
}

func authors(ps []*Paragraph) string {
	if len(ps) == 0 {
		return ""
	}
	return "|author:" + dumpParas(ps)
}

// dumpFlow renders a document flow: headings as hN[ part]:title, blocks as
// dumpNode does; items with neither are left out.
func dumpFlow(f *docFlow) []string {
	var out []string
	for _, it := range f.Items {
		switch {
		case it.Heading != nil:
			part := ""
			if it.Heading.Part {
				part = " part"
			}
			out = append(out, fmt.Sprintf("h%d%s:%s", it.Heading.Level, part, dumpParas(it.Heading.Title.Paragraphs)))
		case it.Node != nil:
			out = append(out, dumpNode(it.Node))
		}
	}
	return out
}
