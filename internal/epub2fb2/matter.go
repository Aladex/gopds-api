package epub2fb2

// matter.go flags likely front and back matter for the reviewer. Such
// documents are never dropped: they stay in the body with a warning.

import (
	"slices"
	"strings"
)

// strongFrontHints are the marks of an imprint that a chapter's prose
// rarely holds; frontMatterHints adds the weaker ones.
var strongFrontHints = []string{
	"©", "(c) ", isbnWord, "все права защищены", "all rights reserved", "copyright", "удк", "ббк", "подписано в печать",
}

// frontMatterHints are the marks of an imprint or title page.
var frontMatterHints = append(slices.Clone(strongFrontHints), "тираж", "литрес", "издательство", "оформление обложки", "printed in")

// frontLandmarks are the landmark and guide types of front matter.
var frontLandmarks = []string{"copyright-page", "imprint", landmarkTitlePage, landmarkTitlePage3, "frontmatter"}

// isTitlePage reports whether a document's words are all words of the
// book's title and author names.
func isTitlePage(d *docFlow, titleWords map[string]bool) bool {
	words := wordTokens(docText(d))
	if len(words) == 0 || len(titleWords) == 0 {
		return false
	}
	for _, w := range words {
		if !titleWords[w] {
			return false
		}
	}
	return true
}

// hintTitlePage is the front-matter hint of a title page.
const hintTitlePage = "title page"

// wordSet is the set of the words of texts.
func wordSet(texts ...string) map[string]bool {
	set := map[string]bool{}
	for _, t := range texts {
		for _, w := range wordTokens(t) {
			set[w] = true
		}
	}
	return set
}

// landmarkTitlePage is the guide type of a title page.
const landmarkTitlePage = "titlepage"

// landmarkTitlePage3 is the EPUB 3 landmark type of a title page.
const landmarkTitlePage3 = "title-page"

// headedFrontHints is how many distinct strong marks a document with a
// heading must hold to be front matter: an imprint holds several, a first
// chapter may mention one.
const headedFrontHints = 2

// backMatterHints are the marks of a publisher's list of books, an
// advertisement or a distributor's license terms at the end of a book.
var backMatterHints = []string{
	"читайте также", "также читайте", "другие книги", "книги серии", "ознакомительный фрагмент",
	"купить полную версию", "also by", "about the author", "об авторе", "more from",
	"end of the project gutenberg", "об этом электронном издании", "about this digital edition",
	"вышли книги",
}

// frontMatterMaxWords bounds a front matter document: an imprint is short.
const frontMatterMaxWords = 300

// backMatterLead is how much of a document's start a back matter mark is
// looked for in: such a page names itself in its title or first line.
const backMatterLead = 200

// flagMatter warns about likely front matter, back matter and documents
// outside the linear reading order. spans hold the top-level sections
// each document starts in.
func flagMatter(docs []docFlow, spans []docSpan, roots []*Section, front map[int]frontPart,
	frontSpans map[int]docSpan, rep *reportBuilder) {
	sectionID := func(i int) string { return sectionOf(spans, roots, i) }
	for i := range docs {
		part, ok := front[i]
		if !ok {
			continue
		}
		for _, id := range sectionsIn(frontSpans[i], roots) {
			rep.warn(WarnFrontMatter, docs[i].Path, id, part.hint)
		}
	}
	for i, d := range docs {
		if !d.Linear {
			rep.warn(WarnBackMatter, d.Path, sectionID(i), "outside the linear reading order")
		}
	}
	for i := lastLinear(docs); i >= 0; i-- {
		text := []rune(docText(&docs[i]))
		hint := findHint(string(text[:min(len(text), backMatterLead)]), backMatterHints)
		if hint == "" {
			break
		}
		rep.warn(WarnBackMatter, docs[i].Path, sectionID(i), hint)
	}
}

// sectionOf is the id of the top-level section document i starts in, or ""
// when it adds nothing.
func sectionOf(spans []docSpan, roots []*Section, i int) string {
	if spans[i].first < 0 {
		return ""
	}
	return roots[spans[i].first].ID
}

// sectionsIn are the ids of every top-level section a span covers, or one
// "" when it covers none.
func sectionsIn(span docSpan, roots []*Section) []string {
	if span.first < 0 {
		return []string{""}
	}
	ids := make([]string, 0, span.last-span.first+1)
	for _, s := range roots[span.first : span.last+1] {
		ids = append(ids, s.ID)
	}
	return ids
}

// frontPart is the front matter of one document: why, and its items from
// from up to to.
type frontPart struct {
	hint     string
	from, to int
}

// whole reports whether the part is the whole document of n items.
func (f frontPart) whole(n int) bool { return f.from == 0 && f.to == n }

// frontMatter returns, by index, the front matter of the leading linear
// documents: the run stops at the first headed document that is not, and
// after a document whose front matter ends before the document does.
func frontMatter(docs []docFlow, landmarks map[string][]string, titleWords map[string]bool) map[int]frontPart {
	front := map[int]frontPart{}
	for i := range docs {
		d := &docs[i]
		if !d.Linear {
			break
		}
		headed := hasHeadings(docs[i : i+1])
		if part, ok := frontLandmark(d, landmarks); ok {
			front[i] = part
			if part.to < len(d.Items) {
				break
			}
			continue
		}
		if hint := frontHint(d, headed, titleWords); hint != "" {
			front[i] = frontPart{hint: hint, to: len(d.Items)}
			continue
		}
		if headed {
			break
		}
	}
	return front
}

// frontLandmark returns the part of a document a front-matter landmark
// names: the whole document, or with a fragment the items from its anchor
// up to the next heading. An anchor the document lacks names it whole.
func frontLandmark(d *docFlow, landmarks map[string][]string) (frontPart, bool) {
	for _, kind := range frontLandmarks {
		for _, target := range landmarks[kind] {
			path, frag, _ := strings.Cut(target, "#")
			if path != d.Path {
				continue
			}
			part := frontPart{hint: "landmark " + kind, to: len(d.Items)}
			if at := anchorItem(d.Items, target); frag != "" && at >= 0 {
				part.from = at
				for j := at + 1; j < len(d.Items); j++ {
					if d.Items[j].Heading != nil {
						part.to = j
						break
					}
				}
			}
			return part, true
		}
	}
	return frontPart{}, false
}

// frontHint returns why a document before the first chapter is front
// matter, under the word bound: it is the title page, or it holds an
// imprint mark. A document with a heading needs several strong marks,
// since its heading may be chapter one's.
func frontHint(d *docFlow, headed bool, titleWords map[string]bool) string {
	if isTitlePage(d, titleWords) {
		return hintTitlePage
	}
	if d.Words >= frontMatterMaxWords {
		return ""
	}
	text := docText(d)
	if !headed {
		return findHint(text, frontMatterHints)
	}
	var found []string
	for _, h := range strongFrontHints {
		if findHint(text, []string{h}) != "" {
			found = append(found, h)
		}
	}
	if len(found) >= headedFrontHints {
		return strings.Join(found, ", ")
	}
	return ""
}

func lastLinear(docs []docFlow) int {
	for i := len(docs) - 1; i >= 0; i-- {
		if docs[i].Linear {
			return i
		}
	}
	return -1
}

// findHint returns the first hint the text holds, case-insensitively.
func findHint(text string, hints []string) string {
	// Collapsing turns a no-break space between a mark's words into a
	// plain one.
	text = strings.ToLower(collapse(text))
	for _, h := range hints {
		if strings.Contains(text, h) {
			return h
		}
	}
	return ""
}

// docText is the text of a document's flow, headings included.
func docText(d *docFlow) string {
	var b strings.Builder
	for _, it := range d.Items {
		if it.Heading != nil {
			b.WriteString(nodeText(it.Heading.Title) + " ")
		}
		if it.Node != nil {
			b.WriteString(nodeText(it.Node) + " ")
		}
	}
	return b.String()
}

// nodeText is the text of a block, a title or a section, its parts
// separated by spaces.
func nodeText(n any) string {
	var b strings.Builder
	writeText(&b, n)
	return b.String()
}

func writeText(b *strings.Builder, n any) {
	switch n := n.(type) {
	case *Paragraph:
		b.WriteString(plainText(n.Inline) + " ")
	case *Subtitle:
		b.WriteString(plainText(n.Inline) + " ")
	case *Title:
		if n != nil {
			writeParagraphs(b, n.Paragraphs)
		}
	case *Section:
		writeText(b, n.Title)
		writeEpigraphs(b, n.Epigraphs)
		writeNodes(b, n.Items)
	case *Epigraph:
		writeNodes(b, n.Items)
		writeParagraphs(b, n.TextAuthors)
	case *Cite:
		writeNodes(b, n.Items)
		writeParagraphs(b, n.TextAuthors)
	case *Poem:
		writePoem(b, n)
	case *Table:
		for _, r := range n.Rows {
			for _, c := range r {
				b.WriteString(plainText(c.Inline) + " ")
			}
		}
	}
}

func writeParagraphs(b *strings.Builder, ps []*Paragraph) {
	for _, p := range ps {
		writeText(b, p)
	}
}

func writeNodes(b *strings.Builder, ns []Node) {
	for _, x := range ns {
		writeText(b, x)
	}
}

func writeEpigraphs(b *strings.Builder, es []*Epigraph) {
	for _, e := range es {
		writeText(b, e)
	}
}

func writePoem(b *strings.Builder, p *Poem) {
	writeText(b, p.Title)
	writeEpigraphs(b, p.Epigraphs)
	for _, s := range p.Stanzas {
		writeText(b, s.Title)
		for _, l := range s.Lines {
			b.WriteString(plainText(l) + " ")
		}
	}
	writeParagraphs(b, p.TextAuthors)
	b.WriteString(p.Date + " ")
}
