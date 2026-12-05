package epub2fb2

// structure.go builds the book's section tree from the documents' flows.

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// bodyResult is the main body's sections, the cover image path (from the
// OPF or found as the book's first page) and the first heading's text.
type bodyResult struct {
	Sections     []*Section
	CoverPath    string
	FirstHeading string
}

// contentsLinkShare is the share of a document's words inside links to
// the book above which it is a contents page.
const contentsLinkShare = 0.8

// Reasons a document is dropped as a contents page.
const (
	reasonContentsHeadingLinks = "contents heading and internal links"
	reasonLandmarkTOC          = "landmark toc"
	reasonNavDocument          = "nav document"
)

// Reasons a document becomes the coverpage.
const (
	reasonOPFCover       = "holds the OPF cover image"
	reasonFirstImagePage = "first page holds one image"
)

// landmarkNavDoc is the landmarks key under which the package records its
// navigation document.
const landmarkNavDoc = "nav"

// isContentsPage reports whether a document is an HTML contents page that
// is left out of the book: the navigation document, one the landmarks or
// guide mark as toc, or one under a contents heading whose words are
// almost all links into the book. Link-heavy pages without such evidence
// (character lists, glossaries) stay; see possibleContentsPage.
//
//nolint:gocritic // the flow is passed by value as the plan's interface fixes it
func isContentsPage(d docFlow, landmarks map[string][]string) bool {
	return contentsReason(&d, landmarks) != ""
}

func contentsReason(d *docFlow, landmarks map[string][]string) string {
	switch {
	case slices.Contains(landmarks[landmarkNavDoc], d.Path):
		return reasonNavDocument
	case slices.Contains(landmarks["toc"], d.Path):
		return reasonLandmarkTOC
	case contentsHeadingLinks(d):
		return reasonContentsHeadingLinks
	}
	return ""
}

// linkHeavy reports whether almost all of a document's words are inside
// links into the book.
func linkHeavy(d *docFlow) bool {
	return d.Words > 0 && float64(d.InternalLinkWords) >= contentsLinkShare*float64(d.Words)
}

// possibleContentsPage reports a link-heavy document that is kept because
// nothing else marks it as contents.
func possibleContentsPage(d *docFlow, landmarks map[string][]string) bool {
	return linkHeavy(d) && contentsReason(d, landmarks) == ""
}

// contentsHeadingLinks reports whether a document has a contents heading
// and almost all of its other words are inside links into the book. The
// heading's own words, and its own link words, are left out of both sides
// of the share: a short contents page holds little but the heading and a
// few one-word links.
func contentsHeadingLinks(d *docFlow) bool {
	found := false
	words, links := d.Words, d.InternalLinkWords
	for _, it := range d.Items {
		if it.Heading != nil && isContentsHeading(nodeText(it.Heading.Title)) {
			found = true
			words -= it.Heading.Words
			links -= it.Heading.LinkWords
		}
	}
	return found && words > 0 && float64(links) >= contentsLinkShare*float64(words)
}

// contentsHeadings are the headings of a contents page, lower-cased.
var contentsHeadings = []string{"содержание", "оглавление", "contents", "table of contents"}

func isContentsHeading(text string) bool {
	return slices.Contains(contentsHeadings, strings.ToLower(strings.Trim(collapse(text), " .:;")))
}

// buildBody builds the main body. The cover page and contents pages are
// left out, contents pages with a report entry. Linear documents come in
// spine order, the others after them, each starting a top-level section of
// its own. Headings make sections, nested by their ranked levels; a part
// holds the chapters after it. A book with no headings takes its titles
// from the table of contents.
func buildBody(docs []docFlow, toc []tocEntry, landmarks map[string][]string, coverPath string, rep *reportBuilder) bodyResult {
	return buildBodyFor(docs, toc, landmarks, coverPath, nil, rep)
}

// buildBodyFor is buildBody for a book whose title and author names are
// titleWords: a leading page of those words alone is its title page.
func buildBodyFor(docs []docFlow, toc []tocEntry, landmarks map[string][]string, coverPath string,
	titleWords map[string]bool, rep *reportBuilder) bodyResult {
	res := bodyResult{CoverPath: coverPath}
	var linear, appended []docFlow
	for _, d := range selectDocs(docs, landmarks, &res, rep) {
		if d.Linear {
			linear = append(linear, d)
		} else {
			appended = append(appended, d)
		}
	}
	ordered := slices.Concat(linear, appended)
	if !hasHeadings(ordered) && len(toc) > 0 {
		var n int
		ordered, n = tocHeadings(ordered, toc, rep)
		if n > 0 {
			rep.warn(WarnTOCTitles, "", "", fmt.Sprintf("%d section titles from the table of contents", n))
		}
	}

	b := &treeBuilder{rank: headingRanks(ordered)}
	parts := partHeadings(ordered, b.rank)
	front := frontMatter(ordered, landmarks, titleWords)
	spans, frontSpans := b.docs(ordered, parts, front)
	for _, d := range ordered {
		if res.FirstHeading == "" {
			res.FirstHeading = firstHeading(d.Items)
		}
	}
	for i, s := range b.roots {
		s.ID = fmt.Sprintf("sec-%d", i+1)
	}
	res.Sections = b.roots
	flagMatter(ordered, spans, b.roots, front, frontSpans, rep)
	for i := range ordered {
		if d := &ordered[i]; possibleContentsPage(d, landmarks) {
			rep.warn(WarnPossibleContentsPage, d.Path, sectionOf(spans, b.roots, i),
				fmt.Sprintf("%d of %d words in links into the book", d.InternalLinkWords, d.Words))
		}
	}
	return res
}

// selectDocs leaves out the cover page and the contents pages. The cover
// page is a document holding only the OPF cover image before any text, or,
// with no OPF cover, a first document holding only one image.
func selectDocs(docs []docFlow, landmarks map[string][]string, res *bodyResult, rep *reportBuilder) []docFlow {
	kept := make([]docFlow, 0, len(docs))
	sawText := false
	for i, d := range docs {
		if !sawText && d.ImageOnly != "" &&
			(d.ImageOnly == res.CoverPath || (res.CoverPath == "" && i == 0)) {
			reason := reasonOPFCover
			if res.CoverPath == "" {
				reason = reasonFirstImagePage
			}
			rep.drop(DropCoverPage, d.Path, 0, reason)
			res.CoverPath = d.ImageOnly
			continue
		}
		if reason := contentsReason(&d, landmarks); reason != "" {
			rep.dropText(DropContentsPage, d.Path, docText(&d), d.Words, reason)
			continue
		}
		sawText = sawText || d.Words > 0
		kept = append(kept, d)
	}
	return kept
}

func hasHeadings(docs []docFlow) bool {
	for _, d := range docs {
		for _, it := range d.Items {
			if it.Heading != nil {
				return true
			}
		}
	}
	return false
}

func firstHeading(items []flowItem) string {
	for _, it := range items {
		if it.Heading != nil {
			return collapse(nodeText(it.Heading.Title))
		}
	}
	return ""
}

// tocHeadings puts the table of contents' titles into the flows as
// headings, at the start of the documents and at the anchors they point
// at; the depth is the level. Entries whose target is not in the flows are
// left out. The flows passed in are not changed. The titles are recorded
// as generated text.
func tocHeadings(docs []docFlow, toc []tocEntry, rep *reportBuilder) (out []docFlow, titles int) {
	type pos struct{ doc, item int }
	at := map[pos][]*heading{}
	byPath := map[string]int{}
	for i, d := range docs {
		byPath[d.Path] = i
	}
	for _, e := range toc {
		di, ok := byPath[e.Path]
		if !ok || collapse(e.Title) == "" {
			continue
		}
		p := pos{doc: di}
		if e.Fragment != "" {
			p.item = anchorItem(docs[di].Items, e.Path+"#"+e.Fragment)
			if p.item < 0 {
				continue
			}
		}
		title := &Title{Paragraphs: []*Paragraph{{Inline: []Inline{{Kind: InlineText, Text: collapse(e.Title)}}}}}
		rep.generated(e.Title)
		at[p] = append(at[p], &heading{Level: max(e.Depth, 1), Title: title})
		titles++
	}
	out = make([]docFlow, len(docs))
	for di, d := range docs {
		items := make([]flowItem, 0, len(d.Items)+len(at))
		for ii, it := range d.Items {
			for _, h := range at[pos{di, ii}] {
				items = append(items, flowItem{Heading: h})
			}
			items = append(items, it)
		}
		if len(d.Items) == 0 {
			for _, h := range at[pos{di, 0}] {
				items = append(items, flowItem{Heading: h})
			}
		}
		d.Items = items
		out[di] = d
	}
	return out, titles
}

// anchorItem returns the index of the flow item an anchor stands at, or -1.
func anchorItem(items []flowItem, anchor string) int {
	for i, it := range items {
		if slices.Contains(it.Anchors, anchor) {
			return i
		}
	}
	return -1
}

// headingRanks maps each heading level the book uses to its rank: the
// highest level used is rank 1, so a book that starts at h2 nests as one
// that starts at h1.
func headingRanks(docs []docFlow) map[int]int {
	var levels []int
	for _, d := range docs {
		for _, it := range d.Items {
			if it.Heading != nil && !slices.Contains(levels, it.Heading.Level) {
				levels = append(levels, it.Heading.Level)
			}
		}
	}
	slices.Sort(levels)
	rank := make(map[int]int, len(levels))
	for i, l := range levels {
		rank[l] = i + 1
	}
	return rank
}

// partHeadings returns the headings that open a part over chapters of
// their own rank: those marked as a part, and a top-rank heading alone in
// its document (with no text) when the next document starts with a
// heading; either only when the next heading has the part's rank. A part
// whose next heading ranks lower holds its chapters by rank already; taking
// it as a part would also make it hold the later headings of its own rank,
// an epilogue after the last part.
func partHeadings(docs []docFlow, rank map[int]int) map[*heading]bool {
	parts := map[*heading]bool{}
	var order []*heading
	for i, d := range docs {
		for _, it := range d.Items {
			if it.Heading != nil {
				order = append(order, it.Heading)
			}
			if it.Heading != nil && it.Heading.Part {
				parts[it.Heading] = true
			}
		}
		h := loneHeading(d.Items)
		if h == nil || rank[h.Level] != 1 || i+1 >= len(docs) || docs[i+1].Linear != d.Linear {
			continue
		}
		if leadingHeading(docs[i+1].Items) != nil {
			parts[h] = true
		}
	}
	for i, h := range order {
		if parts[h] && i+1 < len(order) && rank[order[i+1].Level] != rank[h.Level] {
			delete(parts, h)
		}
	}
	return parts
}

// loneHeading returns a document's heading when it is the document's only
// content besides empty lines, images and epigraphs.
func loneHeading(items []flowItem) *heading {
	var h *heading
	for _, it := range items {
		switch {
		case it.Heading != nil && h == nil:
			h = it.Heading
		case it.Heading != nil:
			return nil
		case it.Node == nil:
		default:
			switch it.Node.(type) {
			case *EmptyLine, *Image, *Epigraph:
			default:
				return nil
			}
		}
	}
	return h
}

// leadingHeading returns a document's first item when it is a heading.
func leadingHeading(items []flowItem) *heading {
	for _, it := range items {
		if it.Heading != nil {
			return it.Heading
		}
		if it.Node != nil {
			return nil
		}
	}
	return nil
}

// treeBuilder nests sections by heading rank. A section's key orders it:
// keysPerRank times its rank, one less for a part, so a part holds the
// chapters of its own rank; an untitled section made for text before any
// heading yields to every heading.
const keysPerRank = 2

type treeBuilder struct {
	rank  map[int]int
	roots []*Section
	stack []openSection
}

type openSection struct {
	key int
	s   *Section
}

// docSpan holds the indexes of the first and last top-level sections a
// document's content lies in; both are -1 when it adds nothing.
type docSpan struct {
	first, last int
}

// docs adds the documents in order and returns the top-level sections
// each one's content lies in, and those of each one's front matter.
func (b *treeBuilder) docs(ordered []docFlow, parts map[*heading]bool,
	front map[int]frontPart) (spans []docSpan, frontSpans map[int]docSpan) {
	spans = make([]docSpan, len(ordered))
	frontSpans = map[int]docSpan{}
	for i, d := range ordered {
		if !d.Linear {
			b.stack = nil
		}
		part, ok := front[i]
		switch {
		case !ok:
			spans[i] = b.doc(d.Items, parts)
		case part.whole(len(d.Items)):
			spans[i] = b.doc(d.Items, parts)
			frontSpans[i] = spans[i]
		default:
			// A part of a document is front matter: it is a section, or
			// sections, of its own, apart from the text around it.
			before := b.doc(d.Items[:part.from], parts)
			b.stack = nil
			frontSpans[i] = b.doc(d.Items[part.from:part.to], parts)
			b.stack = nil
			spans[i] = joinSpans(before, frontSpans[i], b.doc(d.Items[part.to:], parts))
		}
		// A front-matter page holds no later text: the next document's
		// untitled text is the book's, not the title page's.
		if ok {
			b.stack = nil
		}
	}
	return spans, frontSpans
}

// joinSpans is the span of consecutive spans, some of them maybe empty.
func joinSpans(spans ...docSpan) docSpan {
	out := docSpan{first: -1, last: -1}
	for _, s := range spans {
		if s.first < 0 {
			continue
		}
		if out.first < 0 {
			out.first = s.first
		}
		out.last = s.last
	}
	return out
}

// doc adds a document's flow items and returns the top-level sections its
// content lies in.
func (b *treeBuilder) doc(items []flowItem, parts map[*heading]bool) docSpan {
	span := docSpan{first: -1, last: -1}
	for _, it := range items {
		switch {
		case it.Heading != nil:
			key := keysPerRank * b.rank[it.Heading.Level]
			if parts[it.Heading] {
				key--
			}
			b.heading(it.Heading, key)
		case it.Node != nil:
			b.node(it.Node)
		default:
			continue
		}
		top := len(b.roots) - 1
		if len(b.stack) > 0 {
			top = b.rootOf()
		}
		if span.first < 0 {
			span.first = top
		}
		span.last = top
	}
	return span
}

// rootOf is the index of the top-level section now open.
func (b *treeBuilder) rootOf() int {
	return slices.Index(b.roots, b.stack[0].s)
}

func (b *treeBuilder) heading(h *heading, key int) {
	for len(b.stack) > 0 && b.stack[len(b.stack)-1].key >= key {
		b.stack = b.stack[:len(b.stack)-1]
	}
	s := &Section{Title: h.Title}
	b.attach(s)
	b.stack = append(b.stack, openSection{key: key, s: s})
}

func (b *treeBuilder) node(n Node) {
	if len(b.stack) == 0 {
		s := &Section{}
		b.attach(s)
		b.stack = append(b.stack, openSection{key: math.MaxInt, s: s})
	}
	top := b.stack[len(b.stack)-1].s
	top.Items = append(top.Items, n)
}

func (b *treeBuilder) attach(s *Section) {
	if len(b.stack) == 0 {
		b.roots = append(b.roots, s)
		return
	}
	parent := b.stack[len(b.stack)-1].s
	parent.Items = append(parent.Items, s)
}
