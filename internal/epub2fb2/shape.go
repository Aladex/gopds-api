package epub2fb2

// shape.go fits the tree into the FictionBook 2.0 schema without moving any
// text. The schema is strict about what may sit where: a section holds either
// subsections or blocks, never both; epigraphs come only at a section's head;
// a cite holds no cite or image; an epigraph holds no subtitle, table or
// image; a poem needs a stanza and a stanza needs a line. Shape rewrites what
// breaks those rules into allowed content at the same place in reading order,
// and Write refuses any tree that still breaks them.

// blockContext names the containers that hold blocks; each allows a different
// set of them.
type blockContext int

const (
	inSection blockContext = iota
	inCite
	inEpigraph
)

// allowedIn reports whether the schema allows the block in the container.
// Subsections and epigraphs of a section are placed by Shape itself and are
// never blocks.
func allowedIn(ctx blockContext, n Node) bool {
	switch n.(type) {
	case *Paragraph, *EmptyLine, *Poem:
		return true
	case *Subtitle, *Table:
		return ctx == inSection || ctx == inCite
	case *Image:
		return ctx == inSection
	case *Cite:
		return ctx == inSection || ctx == inEpigraph
	default:
		return false
	}
}

// Shape fits every section of the body and the notes into the schema.
func Shape(b *Book) {
	for _, s := range b.Body {
		shapeSection(s)
	}
	for _, s := range b.Notes {
		shapeSection(s)
	}
}

// shapeSection fits one section and everything under it.
func shapeSection(s *Section) {
	items := compact(s.Items)
	for i, e := range s.Epigraphs {
		s.Epigraphs[i] = shapeEpigraph(e)
	}

	// Epigraphs before any other item belong to the section's head.
	for len(items) > 0 {
		e, ok := items[0].(*Epigraph)
		if !ok {
			break
		}
		s.Epigraphs = append(s.Epigraphs, shapeEpigraph(e))
		items = items[1:]
	}

	if needsGrouping(items) {
		s.Items = groupItems(items)
		return
	}

	s.Items = legalize(items, inSection)
	if len(s.Items) > 0 {
		if _, ok := s.Items[0].(*Image); ok {
			// The schema wants a section's content to open with a text block;
			// an empty line in front keeps the image where it was.
			s.Items = append([]Node{&EmptyLine{}}, s.Items...)
		}
	}
	if len(s.Items) == 0 && (s.Title != nil || len(s.Epigraphs) > 0) {
		// A section with a head must have content; an empty line is the
		// smallest content there is.
		s.Items = []Node{&EmptyLine{}}
	}
}

// needsGrouping reports whether the items mix subsections with blocks or hold
// an epigraph after other content.
func needsGrouping(items []Node) bool {
	for _, n := range items {
		switch n.(type) {
		case *Section, *Epigraph:
			return true
		}
	}
	return false
}

// groupItems keeps subsections in place and wraps every run of blocks
// between them into an untitled section of its own. An epigraph that comes
// after content opens a new untitled section and becomes its head.
func groupItems(items []Node) []Node {
	var out []Node
	var cur *Section
	flush := func() {
		if cur != nil {
			shapeSection(cur)
			out = append(out, cur)
			cur = nil
		}
	}
	for _, n := range items {
		switch v := n.(type) {
		case *Section:
			flush()
			shapeSection(v)
			out = append(out, v)
		case *Epigraph:
			if cur == nil || len(cur.Items) > 0 {
				flush()
				cur = &Section{}
			}
			cur.Epigraphs = append(cur.Epigraphs, v)
		default:
			if cur == nil {
				cur = &Section{}
			}
			cur.Items = append(cur.Items, v)
		}
	}
	flush()
	return out
}

// shapeEpigraph fits an epigraph's own content.
func shapeEpigraph(e *Epigraph) *Epigraph {
	e.Items = legalize(compact(e.Items), inEpigraph)
	return e
}

// legalize rewrites blocks the container does not allow into allowed ones,
// in place and with their text.
func legalize(items []Node, ctx blockContext) []Node {
	var out []Node
	for _, n := range compact(items) {
		out = append(out, legalizeOne(n, ctx)...)
	}
	return out
}

// legalizeOne returns the allowed blocks that stand for n in the container.
func legalizeOne(n Node, ctx blockContext) []Node {
	switch v := n.(type) {
	case *Poem:
		shapePoem(v)
		if len(v.Stanzas) > 0 {
			return []Node{v}
		}
		return legalize(poemAsBlocks(v), ctx)
	case *Table:
		return legalizeTable(v, ctx)
	case *Cite:
		if allowedIn(ctx, v) {
			v.Items = legalize(v.Items, inCite)
			return []Node{v}
		}
		return legalize(withAuthors(v.Items, v.TextAuthors), ctx)
	case *Epigraph:
		return legalize(withAuthors(v.Items, v.TextAuthors), ctx)
	case *Section:
		return legalize(sectionAsBlocks(v), ctx)
	case *Subtitle:
		if allowedIn(ctx, v) {
			return []Node{v}
		}
		return []Node{&Paragraph{Inline: v.Inline}}
	case *Image:
		if allowedIn(ctx, v) {
			return []Node{v}
		}
		return []Node{&Paragraph{Inline: []Inline{{Kind: InlineImage, Href: "#" + v.BinaryID}}}}
	default:
		return []Node{n}
	}
}

// legalizeTable drops empty rows and spells out a table the container
// does not allow.
func legalizeTable(t *Table, ctx blockContext) []Node {
	dropEmptyRows(t)
	if len(t.Rows) == 0 {
		return nil
	}
	if allowedIn(ctx, t) {
		return []Node{t}
	}
	return tableAsParagraphs(t)
}

// withAuthors returns the items followed by the author lines as paragraphs.
func withAuthors(items []Node, authors []*Paragraph) []Node {
	return append(append([]Node{}, items...), paragraphNodes(authors)...)
}

// sectionAsBlocks spells out a section found inside a block container: its
// title as paragraphs, its epigraphs, then its items.
func sectionAsBlocks(s *Section) []Node {
	var flat []Node
	if s.Title != nil {
		flat = append(flat, paragraphNodes(s.Title.Paragraphs)...)
	}
	for _, e := range s.Epigraphs {
		flat = append(flat, e)
	}
	return append(flat, s.Items...)
}

// shapePoem fits a poem's epigraphs and drops only wholly empty stanzas. A
// titled stanza without verse lines is kept; the writer supplies the empty v
// required by the FB2 schema.
func shapePoem(p *Poem) {
	for i, e := range p.Epigraphs {
		p.Epigraphs[i] = shapeEpigraph(e)
	}
	stanzas := p.Stanzas[:0]
	for _, st := range p.Stanzas {
		if st != nil && (len(st.Lines) > 0 || st.Title != nil) {
			stanzas = append(stanzas, st)
		}
	}
	p.Stanzas = stanzas
}

// poemAsBlocks spells out a poem without verse lines as plain blocks: its
// title, epigraphs, author lines and date, in that order.
func poemAsBlocks(p *Poem) []Node {
	var out []Node
	if p.Title != nil {
		out = append(out, paragraphNodes(p.Title.Paragraphs)...)
	}
	for _, e := range p.Epigraphs {
		out = append(out, e)
	}
	out = append(out, paragraphNodes(p.TextAuthors)...)
	if p.Date != "" {
		out = append(out, &Paragraph{Inline: []Inline{{Kind: InlineText, Text: p.Date}}})
	}
	return out
}

// dropEmptyRows removes rows without cells, which the schema forbids.
func dropEmptyRows(t *Table) {
	rows := t.Rows[:0]
	for _, r := range t.Rows {
		if len(r) > 0 {
			rows = append(rows, r)
		}
	}
	t.Rows = rows
}

// tableAsParagraphs spells out a table as one paragraph per cell, row by row.
func tableAsParagraphs(t *Table) []Node {
	var out []Node
	for _, r := range t.Rows {
		for _, c := range r {
			out = append(out, &Paragraph{Inline: c.Inline})
		}
	}
	return out
}

// paragraphNodes turns paragraphs into blocks.
func paragraphNodes(ps []*Paragraph) []Node {
	out := make([]Node, 0, len(ps))
	for _, p := range ps {
		if p != nil {
			out = append(out, p)
		}
	}
	return out
}

// compact drops nil nodes, including typed nils.
func compact(items []Node) []Node {
	out := items[:0:0]
	for _, n := range items {
		if !isNilNode(n) {
			out = append(out, n)
		}
	}
	return out
}

// isNilNode reports whether n is nil or a typed nil pointer.
func isNilNode(n Node) bool {
	switch v := n.(type) {
	case nil:
		return true
	case *Section:
		return v == nil
	case *Paragraph:
		return v == nil
	case *Subtitle:
		return v == nil
	case *EmptyLine:
		return v == nil
	case *Epigraph:
		return v == nil
	case *Cite:
		return v == nil
	case *Poem:
		return v == nil
	case *Table:
		return v == nil
	case *Image:
		return v == nil
	}
	return false
}
