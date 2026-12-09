package epub2fb2

// blocks.go maps the block structure of a document: paragraphs, headings,
// quotes, epigraphs, poems, lists, tables, preformatted text and images.

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// skipElements hold no book text: their content is neither carried over nor
// counted.
var skipElements = map[string]bool{"script": true, "style": true, "noscript": true, "head": true, "template": true}

// htmlBlockTags are the elements that end a paragraph.
var htmlBlockTags = map[string]bool{
	elP: true, elDiv: true, elH1: true, elH2: true, elH3: true, elH4: true, elH5: true, elH6: true,
	elBlockquote: true, elUL: true, elOL: true, elLI: true, elDL: true, elDT: true, elDD: true,
	elTable: true, elTHead: true, elTBody: true, elTFoot: true, elTR: true, elTD: true, elTH: true, elCaption: true,
	elPre: true, elHR: true, elFigure: true, elFigcaption: true, elAside: true, elSection: true, elArticle: true,
	elMain: true, elHeader: true, elFooter: true, elNav: true, elAddress: true, elCenter: true, elDetails: true,
	elSummary: true, elFieldset: true, elLegend: true, elForm: true, elHgroup: true, elSVG: true, elBody: true,
	elMenu: true, elDir: true,
}

// Class names that mark blocks. Books made from FB2 and our own generator
// use these; the class lists are matched case-insensitively.
//
//nolint:goconst // data tables of class names; some coincide with tag names and genre words elsewhere
var (
	epigraphClasses    = map[string]bool{"epigraph": true, "epigraf": true, "эпиграф": true}
	citeClasses        = map[string]bool{"cite": true, "citation": true}
	textAuthorClasses  = map[string]bool{"text-author": true, "textauthor": true, "text_author": true, "epigraph-author": true}
	subtitleClasses    = map[string]bool{"subtitle": true}
	emptyLineClasses   = map[string]bool{"emptyline": true, "empty-line": true}
	stanzaClasses      = map[string]bool{"stanza": true, "strofa": true, "строфа": true}
	stanzaTitleClasses = map[string]bool{"poem-title": true}
	// poemClasses mark a poem container, or verse lines when they sit on
	// paragraphs.
	poemClasses = map[string]bool{
		"poem": true, "poetry": true, "verse": true, "poem-line": true, "v": true, "stanza": true,
		"stih": true, "stihi": true, "стих": true, "стихи": true, "стихотворение": true,
	}
	dateClasses = map[string]bool{"date": true}
)

// dinkusRunes are the characters a scene-break line is made of.
const dinkusRunes = "*⁂✱✲✳✴✵✶✷✸✹✺✻✼✽✾✿❀❁❂❃❇❈❉❊❋※•·~＊"

// maxHeadingLevel is the deepest heading level HTML has.
const maxHeadingLevel = 6

// reader holds the state of reading one document.
type reader struct {
	path string
	rc   *readContext
	// hasBlock marks elements holding block-level content.
	hasBlock    map[*html.Node]bool
	anchors     []string
	words       int
	linkWords   int
	linkDepth   int
	images      []string
	imageSeen   map[string]bool
	partPending bool
	// fence ends the sibling runs: mapBlocks reads only up to it.
	fence *html.Node
}

func newReader(path string, rc *readContext, root *html.Node) *reader {
	rd := &reader{path: path, rc: rc, hasBlock: map[*html.Node]bool{}, imageSeen: map[string]bool{}}
	if root != nil {
		rd.markBlocks(root)
	}
	return rd
}

// markBlocks marks, in one post-order pass with an explicit stack, every
// element that holds block-level content.
func (rd *reader) markBlocks(root *html.Node) {
	type entry struct {
		n    *html.Node
		done bool
	}
	stack := []entry{{n: root}}
	for len(stack) > 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !e.done {
			stack = append(stack, entry{n: e.n, done: true})
			for c := e.n.FirstChild; c != nil; c = c.NextSibling {
				stack = append(stack, entry{n: c})
			}
			continue
		}
		for c := e.n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && !skipElements[c.Data] && (htmlBlockTags[c.Data] || rd.hasBlock[c]) {
				rd.hasBlock[e.n] = true
				break
			}
		}
	}
}

// sink receives what the block mapper produces.
type sink interface {
	heading(h *heading)
	node(n Node)
	// author receives a paragraph naming the author of the quote, poem or
	// epigraph it ends.
	author(p *Paragraph)
}

// flowSink builds a document's flow; anchors found so far go with the
// next item.
type flowSink struct {
	rd    *reader
	items []flowItem
}

func (f *flowSink) heading(h *heading) {
	f.items = append(f.items, flowItem{Heading: h, Anchors: f.rd.takeAnchors()})
}

func (f *flowSink) node(n Node) {
	if _, empty := n.(*EmptyLine); empty && len(f.items) > 0 {
		if last := &f.items[len(f.items)-1]; isEmptyLine(last.Node) {
			last.Anchors = append(last.Anchors, f.rd.takeAnchors()...)
			return
		}
	}
	f.items = append(f.items, flowItem{Node: n, Anchors: f.rd.takeAnchors()})
}

// author places an author line that no quote, poem or epigraph took: it
// joins the cite right before it, else it becomes the author of a cite with
// no text. FB2 has no author line of its own in a section, and an FB2 cite
// holding only its author is written as a lone author line.
func (f *flowSink) author(p *Paragraph) {
	if len(f.items) > 0 {
		if c, ok := f.items[len(f.items)-1].Node.(*Cite); ok {
			c.TextAuthors = append(c.TextAuthors, p)
			return
		}
	}
	f.node(&Cite{TextAuthors: []*Paragraph{p}})
}

// finish keeps the anchors found after the last item.
func (f *flowSink) finish() {
	if a := f.rd.takeAnchors(); len(a) > 0 {
		f.items = append(f.items, flowItem{Anchors: a})
	}
}

func isEmptyLine(n Node) bool {
	_, ok := n.(*EmptyLine)
	return ok
}

// listSink collects the blocks of a quote, epigraph, list item or note;
// a heading inside one becomes a subtitle.
type listSink struct {
	nodes   []Node
	authors map[*Paragraph]bool
}

func (l *listSink) heading(h *heading) {
	for _, p := range h.Title.Paragraphs {
		if !isBlank(p.Inline) {
			l.node(&Subtitle{Inline: p.Inline})
		}
	}
}

func (l *listSink) node(n Node) {
	if isEmptyLine(n) && len(l.nodes) > 0 && isEmptyLine(l.nodes[len(l.nodes)-1]) {
		return
	}
	l.nodes = append(l.nodes, n)
}

func (l *listSink) author(p *Paragraph) {
	if l.authors == nil {
		l.authors = map[*Paragraph]bool{}
	}
	l.authors[p] = true
	l.nodes = append(l.nodes, p)
}

// split returns the blocks and, apart, the author paragraphs that end them.
func (l *listSink) split() (items []Node, authors []*Paragraph) {
	end := len(l.nodes)
	for end > 0 {
		p, ok := l.nodes[end-1].(*Paragraph)
		if !ok || !l.authors[p] {
			break
		}
		end--
	}
	for _, n := range l.nodes[end:] {
		authors = append(authors, n.(*Paragraph))
	}
	return l.nodes[:end], authors
}

// takeAnchors returns and clears the anchors found so far.
func (rd *reader) takeAnchors() []string {
	a := rd.anchors
	rd.anchors = nil
	return a
}

// pushID records an element's id, and an a element's name, as an anchor.
func (rd *reader) pushID(n *html.Node) {
	for _, key := range []string{attrID, attrName} {
		if key == attrName && n.Data != elA {
			continue
		}
		if v := strings.TrimSpace(attr(n, key)); v != "" {
			rd.anchors = append(rd.anchors, rd.path+"#"+v)
		}
	}
}

// countText adds a text's words to the document's counts.
func (rd *reader) countText(s string) {
	n := countWords(s)
	rd.words += n
	if rd.linkDepth > 0 {
		rd.linkWords += n
	}
}

// classes returns an element's class names, lower-cased.
func classes(n *html.Node) []string {
	return strings.Fields(strings.ToLower(attr(n, "class")))
}

func hasClass(n *html.Node, set map[string]bool) bool {
	for _, c := range classes(n) {
		if set[c] {
			return true
		}
	}
	return false
}

// epubTypes returns the structural semantics of an element: its epub:type
// and role tokens, lower-cased, with vocabulary prefixes dropped.
func epubTypes(n *html.Node) []string {
	var out []string
	for _, t := range strings.Fields(strings.ToLower(attr(n, "epub:type") + " " + attr(n, "role"))) {
		if i := strings.LastIndexByte(t, ':'); i >= 0 {
			t = t[i+1:]
		}
		out = append(out, strings.TrimPrefix(t, "doc-"))
	}
	return out
}

func hasType(n *html.Node, want ...string) bool {
	for _, t := range epubTypes(n) {
		for _, w := range want {
			if t == w {
				return true
			}
		}
	}
	return false
}

// headingLevel returns the heading level of h1–h6, or of a block with a
// title class: «title» is level 1, «titleN» level N.
func headingLevel(n *html.Node) int {
	if len(n.Data) == 2 && n.Data[0] == 'h' && n.Data[1] >= '1' && n.Data[1] <= '6' {
		return int(n.Data[1] - '0')
	}
	if !htmlBlockTags[n.Data] {
		return 0
	}
	for _, c := range classes(n) {
		rest, ok := strings.CutPrefix(c, "title")
		if !ok {
			continue
		}
		if rest == "" {
			return 1
		}
		if lvl, err := strconv.Atoi(rest); err == nil && lvl >= 1 {
			return min(lvl, maxHeadingLevel)
		}
	}
	return 0
}

func isEpigraph(n *html.Node) bool { return hasClass(n, epigraphClasses) || hasType(n, "epigraph") }

func isPoem(n *html.Node) bool {
	return hasClass(n, poemClasses) || hasType(n, "poem", "verse")
}

func isCite(n *html.Node) bool {
	return n.Data == elBlockquote || n.Data == elAside || hasClass(n, citeClasses)
}

// skipped reports whether a node holds nothing of the document's text.
func (rd *reader) skipped(n *html.Node) bool {
	return (n.Type == html.ElementNode && skipElements[n.Data]) || rd.rc.Notes.IsNoteBody(n)
}

// inlineLevel reports whether a node belongs inside a paragraph.
func (rd *reader) inlineLevel(n *html.Node) bool {
	return n.Type == html.TextNode || (n.Type == html.ElementNode && !htmlBlockTags[n.Data] && !rd.hasBlock[n])
}

// blocks maps the children of parent: runs of inline content become
// paragraphs, block elements are mapped by block.
func (rd *reader) blocks(parent *html.Node, s sink) {
	rd.blockList(children(parent), s)
}

// blockList maps consecutive sibling nodes as blocks does a parent's
// children.
func (rd *reader) blockList(nodes []*html.Node, s sink) {
	var run []*html.Node
	flush := func() {
		if len(run) > 0 {
			rd.paragraphs(run, s, false, false)
			run = nil
		}
	}
	for i := 0; i < len(nodes); i++ {
		c := nodes[i]
		switch {
		case c.Type != html.TextNode && c.Type != html.ElementNode, rd.skipped(c):
		case rd.inlineLevel(c):
			run = append(run, c)
		default:
			flush()
			last := rd.block(c, s)
			for nodes[i] != last && i+1 < len(nodes) {
				i++
			}
		}
	}
	flush()
}

// mapBlocks maps consecutive sibling nodes, such as a note's extent, into
// blocks the way a quote's content is mapped: a heading becomes a subtitle.
// A run of paragraph-shaped siblings never reaches past the last node.
func mapBlocks(path string, nodes []*html.Node, rc *readContext) []Node {
	if len(nodes) == 0 {
		return nil
	}
	if rc.Notes == nil {
		c := *rc
		c.Notes = noNotes{}
		rc = &c
	}
	rd := newReader(path, rc, nil)
	for _, n := range nodes {
		rd.markBlocks(n)
	}
	rd.fence = nodes[len(nodes)-1].NextSibling
	ls := &listSink{}
	rd.blockList(nodes, ls)
	return ls.nodes
}

// block maps one block element and returns the last sibling it consumed:
// paragraph-shaped epigraph, cite and verse lines group with the siblings
// that continue them.
func (rd *reader) block(n *html.Node, s sink) *html.Node {
	rd.pushID(n)
	if lvl := headingLevel(n); lvl > 0 {
		rd.heading(n, lvl, s)
		return n
	}
	switch n.Data {
	case elTable:
		rd.table(n, s)
		return n
	case elUL, elOL, elMenu, elDir:
		rd.list(n, s)
		return n
	case elDL:
		rd.definitions(n, s)
		return n
	case elPre:
		rd.pre(n, s)
		return n
	case elHR:
		s.node(&EmptyLine{})
		return n
	case elSVG:
		rd.svg(n, s)
		return n
	}
	return rd.classedBlock(n, s)
}

// blankEmptyLine reports an element of an empty-line class that holds
// nothing: the class names spacing, and an element that holds anything
// keeps it.
func blankEmptyLine(n *html.Node) bool {
	return hasClass(n, emptyLineClasses) && collapse(visibleText(n)) == "" && onlyText(n)
}

// classedBlock maps a block by its class or semantics.
func (rd *reader) classedBlock(n *html.Node, s sink) *html.Node {
	switch {
	case isEpigraph(n):
		return rd.quote(n, s, isEpigraph, true)
	case isPoem(n) && rd.hasBlock[n]:
		poem := rd.poem(n)
		last := rd.trailingAuthors(n, &poem.TextAuthors)
		s.node(poem)
		return last
	case isPoem(n):
		return rd.poemRun(n, s)
	case isCite(n):
		return rd.quote(n, s, func(c *html.Node) bool { return hasClass(c, citeClasses) }, false)
	case hasClass(n, textAuthorClasses):
		rd.paragraphs(children(n), s, false, true)
	case hasClass(n, subtitleClasses):
		for _, l := range rd.childLines(n) {
			if !isBlank(l) {
				s.node(&Subtitle{Inline: l})
			}
		}
	case blankEmptyLine(n):
		s.node(&EmptyLine{})
	case !rd.hasBlock[n]:
		rd.paragraphs(children(n), s, n.Data == elP && !holdsImage(n), false)
	default:
		part := rd.partPending
		if hasType(n, "part") {
			rd.partPending = true
		}
		rd.blocks(n, s)
		rd.partPending = part
	}
	return n
}

// paragraphs maps inline nodes to paragraphs, one per line. A line made of
// images alone becomes image blocks, a line of dinkus characters a
// subtitle. An empty p element is an empty line.
func (rd *reader) paragraphs(nodes []*html.Node, s sink, emptyIsLine, author bool) {
	emitted := false
	for _, l := range rd.lines(nodes) {
		if isBlank(l) {
			continue
		}
		emitted = true
		switch {
		case onlyImages(l):
			for _, x := range l {
				if x.Kind == InlineImage {
					s.node(&Image{BinaryID: strings.TrimPrefix(x.Href, "#")})
				}
			}
		case isDinkus(l):
			s.node(&Subtitle{Inline: l})
		case author:
			s.author(&Paragraph{Inline: l})
		default:
			s.node(&Paragraph{Inline: l})
		}
	}
	if !emitted && emptyIsLine {
		s.node(&EmptyLine{})
	}
}

// holdsImage reports whether an element has an image inside: when the
// image is dropped, the paragraph left empty is not an empty line.
func holdsImage(n *html.Node) bool {
	found := false
	walkVisible(n, func(c *html.Node) bool {
		found = found || c.Data == elImg || c.Data == elImage || c.Data == elSVG
		return !found
	})
	return found
}

// onlyImages reports whether a line holds images and nothing else visible.
func onlyImages(l []Inline) bool {
	images := 0
	for _, x := range l {
		switch {
		case x.Kind == InlineImage:
			images++
		case x.Kind == InlineText && strings.TrimFunc(x.Text, unicode.IsSpace) == "":
		default:
			return false
		}
	}
	return images > 0
}

// isDinkus reports whether a line is a scene break drawn with characters.
func isDinkus(l []Inline) bool {
	text := strings.TrimFunc(plainText(l), unicode.IsSpace)
	if text == "" {
		return false
	}
	for _, r := range text {
		if !unicode.IsSpace(r) && !strings.ContainsRune(dinkusRunes, r) {
			return false
		}
	}
	return true
}

// heading emits a section heading. Each source line becomes one FB2 title
// paragraph, including an explicit blank line between two breaks.
func (rd *reader) heading(n *html.Node, level int, s sink) {
	words, linkWords := rd.words, rd.linkWords
	lines := rd.childLines(n)
	paragraphs := make([]*Paragraph, 0, len(lines))
	nonBlank := false
	for _, line := range lines {
		nonBlank = nonBlank || !isBlank(line)
		paragraphs = append(paragraphs, &Paragraph{Inline: line})
	}
	if !nonBlank {
		return
	}
	part := rd.partPending || hasType(n, "part")
	rd.partPending = false
	s.heading(&heading{Level: level, Title: &Title{Paragraphs: paragraphs}, Part: part,
		Words: rd.words - words, LinkWords: rd.linkWords - linkWords})
}

// siblingRun returns n and the element siblings after it that match,
// skipping whitespace between them. It stops at a skipped node, such as a
// note body, and at the fence.
func (rd *reader) siblingRun(n *html.Node, match func(*html.Node) bool) []*html.Node {
	run := []*html.Node{n}
	for c := n.NextSibling; c != nil && c != rd.fence; c = c.NextSibling {
		switch {
		case rd.skipped(c):
			return run
		case c.Type == html.TextNode && strings.TrimSpace(c.Data) == "", c.Type == html.CommentNode:
		case c.Type == html.ElementNode && match(c):
			run = append(run, c)
		default:
			return run
		}
	}
	return run
}

// trailingAuthors moves the text-author paragraphs right after n into
// authors and returns the last sibling consumed.
func (rd *reader) trailingAuthors(n *html.Node, authors *[]*Paragraph) *html.Node {
	run := rd.siblingRun(n, func(c *html.Node) bool { return hasClass(c, textAuthorClasses) })
	for _, c := range run[1:] {
		rd.pushID(c)
		*authors = append(*authors, rd.lineParagraphs(c)...)
	}
	return run[len(run)-1]
}

// lineParagraphs maps an element's lines to paragraphs.
func (rd *reader) lineParagraphs(n *html.Node) []*Paragraph {
	var out []*Paragraph
	for _, l := range rd.childLines(n) {
		if !isBlank(l) {
			out = append(out, &Paragraph{Inline: l})
		}
	}
	return out
}

// quote maps a cite or an epigraph: a container is mapped whole; a
// paragraph-shaped one takes the matching paragraphs after it. Text-author
// paragraphs that end it, inside or right after, become its authors.
func (rd *reader) quote(n *html.Node, s sink, same func(*html.Node) bool, epigraph bool) *html.Node {
	members := []*html.Node{n}
	if !rd.hasBlock[n] {
		members = rd.siblingRun(n, func(c *html.Node) bool { return same(c) && !rd.hasBlock[c] })
	}
	ls := &listSink{}
	for i, m := range members {
		if i > 0 {
			rd.pushID(m)
		}
		if rd.hasBlock[m] {
			rd.blocks(m, ls)
		} else {
			rd.paragraphs(children(m), ls, false, false)
		}
	}
	items, authors := ls.split()
	last := rd.trailingAuthors(members[len(members)-1], &authors)
	if epigraph {
		s.node(&Epigraph{Items: items, TextAuthors: authors})
	} else {
		s.node(&Cite{Items: items, TextAuthors: authors})
	}
	return last
}

// poemBuilder collects verse lines into stanzas. root is the poem
// container, the end of which its author lines and date must reach.
type poemBuilder struct {
	poem *Poem
	cur  *Stanza
	root *html.Node
}

func (pb *poemBuilder) started() bool { return len(pb.poem.Stanzas) > 0 }

func (pb *poemBuilder) ensureStanza() *Stanza {
	if pb.cur == nil {
		pb.cur = &Stanza{}
		pb.poem.Stanzas = append(pb.poem.Stanzas, pb.cur)
	}
	return pb.cur
}

// lines adds verse lines; a blank line ends the stanza.
func (pb *poemBuilder) lines(lines [][]Inline) {
	for _, l := range lines {
		if isBlank(l) {
			pb.cur = nil
			continue
		}
		st := pb.ensureStanza()
		st.Lines = append(st.Lines, l)
	}
}

func (pb *poemBuilder) stanzaTitle(paragraphs []*Paragraph) {
	if len(paragraphs) == 0 {
		return
	}
	st := pb.ensureStanza()
	if st.Title == nil {
		st.Title = &Title{}
	}
	st.Title.Paragraphs = append(st.Title.Paragraphs, paragraphs...)
}

func (pb *poemBuilder) brk() { pb.cur = nil }

// poem maps a poem container.
func (rd *reader) poem(n *html.Node) *Poem {
	pb := &poemBuilder{poem: &Poem{}, root: n}
	rd.poemChildren(n, pb)
	return pb.poem
}

// poemChildren maps the children of a poem container: a title or an
// epigraph before the first line, stanza containers, verse paragraphs with
// their line breaks, author lines and a date.
func (rd *reader) poemChildren(n *html.Node, pb *poemBuilder) {
	inStanza := hasClass(n, stanzaClasses)
	var run []*html.Node
	flush := func() {
		if len(run) > 0 {
			pb.lines(rd.lines(run))
			run = nil
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type != html.TextNode && c.Type != html.ElementNode, rd.skipped(c):
		case rd.inlineLevel(c) && headingLevel(c) == 0:
			run = append(run, c)
		default:
			flush()
			rd.pushID(c)
			c = rd.poemBlock(c, pb, inStanza)
		}
	}
	flush()
}

// poemBlock maps one block of a poem and returns the last sibling it
// consumed: an epigraph takes the author lines right after it.
func (rd *reader) poemBlock(c *html.Node, pb *poemBuilder, inStanza bool) *html.Node {
	switch {
	case inStanza && hasClass(c, stanzaTitleClasses):
		pb.stanzaTitle(rd.lineParagraphs(c))
	case headingLevel(c) > 0 && !pb.started() && pb.poem.Title == nil:
		if ps := rd.lineParagraphs(c); len(ps) > 0 {
			pb.poem.Title = &Title{Paragraphs: ps}
		}
	case isEpigraph(c) && !pb.started():
		return rd.poemEpigraph(c, pb)
	case rd.isPoemAuthor(c, pb):
		pb.poem.TextAuthors = append(pb.poem.TextAuthors, rd.lineParagraphs(c)...)
	case rd.isPoemDate(c, pb):
		pb.poem.Date = plainText(joinLines(rd.childLines(c)))
	case hasClass(c, stanzaClasses) || rd.hasBlock[c]:
		pb.brk()
		rd.poemChildren(c, pb)
		pb.brk()
	case c.Data == elHR || hasClass(c, emptyLineClasses):
		pb.brk()
	default:
		pb.verse(rd.childLines(c))
	}
	return c
}

// poemEpigraph maps an epigraph at the head of a poem and returns the last
// sibling it consumed.
func (rd *reader) poemEpigraph(c *html.Node, pb *poemBuilder) *html.Node {
	ls := &listSink{}
	last := rd.quote(c, ls, func(*html.Node) bool { return false }, true)
	for _, e := range ls.nodes {
		pb.poem.Epigraphs = append(pb.poem.Epigraphs, e.(*Epigraph))
	}
	return last
}

// isPoemAuthor reports whether c is an author line where FB2 puts a poem's
// authors: at its end, followed by nothing but more author lines or the date.
func (rd *reader) isPoemAuthor(c *html.Node, pb *poemBuilder) bool {
	return hasClass(c, textAuthorClasses) && rd.poemTail(c, pb.root, isPoemEnding)
}

// isPoemDate reports whether c is the poem's first date and its last block.
func (rd *reader) isPoemDate(c *html.Node, pb *poemBuilder) bool {
	return hasClass(c, dateClasses) && pb.poem.Date == "" && rd.poemTail(c, pb.root, func(*html.Node) bool { return false })
}

// isPoemEnding reports whether an element may follow a poem's author lines:
// another author line or the date.
func isPoemEnding(n *html.Node) bool {
	return hasClass(n, textAuthorClasses) || hasClass(n, dateClasses)
}

// poemTail reports whether everything after c up to the end of the poem
// container root is blank, skipped, or allowed: then c stands where FB2
// puts a poem's author lines and date, and taking it into that field keeps
// the text in order.
func (rd *reader) poemTail(c, root *html.Node, allow func(*html.Node) bool) bool {
	for x := c; x != nil && x != root; x = x.Parent {
		for s := x.NextSibling; s != nil; s = s.NextSibling {
			switch {
			case s.Type == html.CommentNode, rd.skipped(s):
			case s.Type == html.TextNode && strings.TrimSpace(s.Data) == "":
			case s.Type == html.ElementNode && (allow(s) || (strings.TrimSpace(visibleText(s)) == "" && !holdsImage(s))):
			default:
				return false
			}
		}
	}
	return true
}

// verse adds the lines of one verse paragraph. A paragraph of one line is
// a line of the current stanza; an empty one ends the stanza; one broken
// into several lines is a stanza of its own.
func (pb *poemBuilder) verse(lines [][]Inline) {
	switch {
	case len(lines) == 0:
		pb.brk()
	case len(lines) == 1:
		pb.lines(lines)
	default:
		pb.brk()
		pb.lines(lines)
		pb.brk()
	}
}

// poemRun maps verse paragraphs that are not inside a poem container: the
// consecutive paragraphs with a verse class form one poem, an empty one
// splitting stanzas. The poem is a guess and is reported as one.
func (rd *reader) poemRun(n *html.Node, s sink) *html.Node {
	members := rd.siblingRun(n, func(c *html.Node) bool { return isPoem(c) && !rd.hasBlock[c] })
	pb := &poemBuilder{poem: &Poem{}}
	for i, m := range members {
		if i > 0 {
			rd.pushID(m)
		}
		pb.verse(rd.childLines(m))
	}
	last := rd.trailingAuthors(members[len(members)-1], &pb.poem.TextAuthors)
	rd.rc.Rep.warn(WarnGuessedPoem, rd.path, "", "class "+attr(n, "class"))
	s.node(pb.poem)
	return last
}

// table maps a table: a caption becomes paragraphs before it, every row of
// the head, bodies and foot a row, every cell its inline content on one
// line.
func (rd *reader) table(n *html.Node, s sink) {
	t := &Table{}
	var walk func(*html.Node)
	walk = func(p *html.Node) {
		for c := p.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || rd.skipped(c) {
				continue
			}
			rd.pushID(c)
			switch c.Data {
			case elCaption:
				rd.paragraphs(children(c), s, false, false)
			case elTHead, elTBody, elTFoot:
				walk(c)
			case elTR:
				t.Rows = append(t.Rows, rd.tableRow(c))
			}
		}
	}
	walk(n)
	if len(t.Rows) > 0 {
		s.node(t)
	}
}

func (rd *reader) tableRow(tr *html.Node) []TableCell {
	var row []TableCell
	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || (c.Data != elTD && c.Data != elTH) {
			continue
		}
		rd.pushID(c)
		row = append(row, TableCell{
			Header:  c.Data == elTH,
			ColSpan: span(attr(c, "colspan")),
			RowSpan: span(attr(c, "rowspan")),
			Inline:  joinLines(rd.childLines(c)),
		})
	}
	return row
}

// span reads a colspan or rowspan; anything but a number above 1 is 0.
func span(v string) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 2 {
		return 0
	}
	return n
}

// list maps a list: every item's first paragraph starts with its marker,
// «• » or the item's number, «1. ».
func (rd *reader) list(n *html.Node, s sink) {
	ordered := n.Data == elOL
	num := 1
	if v, err := strconv.Atoi(strings.TrimSpace(attr(n, "start"))); err == nil {
		num = v
	}
	var run []*html.Node
	flush := func() {
		if len(run) > 0 {
			rd.paragraphs(run, s, false, false)
			run = nil
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type != html.TextNode && c.Type != html.ElementNode, rd.skipped(c):
		case c.Type == html.ElementNode && c.Data == elLI:
			flush()
			if v, err := strconv.Atoi(strings.TrimSpace(attr(c, "value"))); err == nil {
				num = v
			}
			marker := "• "
			if ordered {
				marker = strconv.Itoa(num) + ". "
			}
			num++
			rd.pushID(c)
			rd.listItem(c, marker, s)
		case rd.inlineLevel(c):
			run = append(run, c)
		default:
			flush()
			rd.block(c, s)
		}
	}
	flush()
}

func (rd *reader) listItem(li *html.Node, marker string, s sink) {
	ls := &listSink{}
	rd.blocks(li, ls)
	if len(ls.nodes) > 0 {
		if p, ok := ls.nodes[0].(*Paragraph); ok {
			p.Inline = append([]Inline{{Kind: InlineText, Text: marker}}, p.Inline...)
		}
	}
	for _, x := range ls.nodes {
		s.node(x)
	}
}

// definitions maps a definition list: a term is a strong paragraph, its
// definition the blocks after it.
func (rd *reader) definitions(n *html.Node, s sink) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type != html.TextNode && c.Type != html.ElementNode, rd.skipped(c):
		case c.Type == html.ElementNode && c.Data == elDT:
			rd.pushID(c)
			for _, l := range rd.childLines(c) {
				if !isBlank(l) {
					s.node(&Paragraph{Inline: []Inline{{Kind: InlineStrong, Children: l}}})
				}
			}
		case c.Type == html.ElementNode && c.Data == elDD:
			rd.pushID(c)
			rd.blocks(c, s)
		case rd.inlineLevel(c):
			rd.paragraphs([]*html.Node{c}, s, false, false)
		default:
			rd.block(c, s)
		}
	}
}

// pre maps preformatted text: every line is a paragraph of code, its
// whitespace as written; blank lines inside are empty lines. The content is
// walked with the reader's own rules: br ends a line, skipped elements and
// note bodies stay out, a link to a note stays a note link, and other
// markup keeps only its text.
func (rd *reader) pre(n *html.Node, s sink) {
	pl := &preLines{}
	rd.preWalk(n, pl)
	pl.br()
	pendingEmpty := false
	started := false
	for _, l := range pl.lines {
		l = trimPreLine(l)
		if isBlank(l) {
			pendingEmpty = started
			continue
		}
		if pendingEmpty {
			s.node(&EmptyLine{})
			pendingEmpty = false
		}
		started = true
		s.node(&Paragraph{Inline: []Inline{{Kind: InlineCode, Children: l}}})
	}
}

// preLines collects the lines of preformatted text.
type preLines struct {
	lines [][]Inline
	cur   []Inline
}

func (p *preLines) text(s string) {
	for i, part := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if i > 0 {
			p.br()
		}
		if part != "" {
			p.cur = append(p.cur, Inline{Kind: InlineText, Text: part})
		}
	}
}

func (p *preLines) br() {
	p.lines = append(p.lines, p.cur)
	p.cur = nil
}

func (rd *reader) preWalk(n *html.Node, p *preLines) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case rd.skipped(c):
		case c.Type == html.TextNode:
			rd.countText(c.Data)
			p.text(c.Data)
		case c.Type != html.ElementNode:
		case c.Data == elBR:
			rd.pushID(c)
			p.br()
		default:
			rd.pushID(c)
			rd.preElement(c, p)
		}
	}
}

// preElement walks an element inside pre; a link to a note becomes a note
// link holding its text.
func (rd *reader) preElement(c *html.Node, p *preLines) {
	href := strings.TrimSpace(attr(c, "href"))
	id, isNote := "", false
	if c.Data == elA && href != "" {
		id, isNote = rd.rc.Notes.NoteFor(rd.path, href)
	}
	if !isNote {
		rd.preWalk(c, p)
		return
	}
	link := &preLines{}
	rd.preWalk(c, link)
	link.br()
	var text []Inline
	for i, l := range link.lines {
		if i > 0 {
			text = append(text, Inline{Kind: InlineText, Text: " "})
		}
		text = append(text, l...)
	}
	p.cur = append(p.cur, Inline{Kind: InlineNoteLink, Href: "#" + id, Children: text})
}

// trimPreLine drops the trailing spaces and tabs of a line of code.
func trimPreLine(l []Inline) []Inline {
	for len(l) > 0 && l[len(l)-1].Kind == InlineText {
		t := strings.TrimRight(l[len(l)-1].Text, " \t\r")
		if t != "" {
			out := append([]Inline{}, l...)
			out[len(out)-1].Text = t
			return out
		}
		l = l[:len(l)-1]
	}
	return l
}

// svg maps an SVG element: its images become image blocks and any text it
// draws a paragraph.
func (rd *reader) svg(n *html.Node, s sink) {
	var text strings.Builder
	var walk func(*html.Node)
	walk = func(p *html.Node) {
		for c := p.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				text.WriteString(c.Data + " ")
			case c.Type == html.ElementNode && (c.Data == elImage || c.Data == elImg):
				rd.pushID(c)
				href := attr(c, "href")
				if href == "" {
					href = attr(c, "xlink:href")
				}
				if href == "" {
					href = attr(c, "src")
				}
				if id, ok := rd.image(href); ok {
					s.node(&Image{BinaryID: id})
				}
			case c.Type == html.ElementNode && !skipElements[c.Data]:
				rd.pushID(c)
				walk(c)
			}
		}
	}
	walk(n)
	rd.countText(text.String())
	if line := normalizeLine([]Inline{{Kind: InlineText, Text: text.String()}}); !isBlank(line) {
		s.node(&Paragraph{Inline: line})
	}
}

// image resolves an image reference and adds the image to the book. A
// remote or inline-data image is dropped and reported; it is never
// fetched.
func (rd *reader) image(src string) (string, bool) {
	src = strings.TrimSpace(src)
	if src == "" {
		return "", false
	}
	target, _, external, err := resolveEntry(rd.path, src, rd.rc.Entry)
	switch {
	case external && strings.HasPrefix(strings.ToLower(src), "data:"):
		rd.rc.Rep.drop(DropImage, rd.path, 0, "inline data URI")
		return "", false
	case external:
		rd.rc.Rep.drop(DropImage, src, 0, "remote")
		return "", false
	case err != nil:
		rd.rc.Rep.drop(DropImage, src, 0, err.Error())
		return "", false
	}
	if !rd.imageSeen[target] {
		rd.imageSeen[target] = true
		rd.images = append(rd.images, target)
	}
	if target == rd.rc.CoverPath {
		return rd.rc.Images.SetCover(target)
	}
	return rd.rc.Images.Add(target)
}
