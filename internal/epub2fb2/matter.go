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
var frontLandmarks = []string{"copyright-page", "imprint", landmarkTitlePage, "title-page", "frontmatter"}

// landmarkTitlePage is the guide type of a title page.
const landmarkTitlePage = "titlepage"

// headedFrontHints is how many distinct strong marks a document with a
// heading must hold to be front matter: an imprint holds several, a first
// chapter may mention one.
const headedFrontHints = 2

// backMatterHints are the marks of a publisher's list of books or an
// advertisement at the end of a book.
var backMatterHints = []string{
	"читайте также", "также читайте", "другие книги", "книги серии", "ознакомительный фрагмент",
	"купить полную версию", "also by", "about the author", "об авторе", "more from",
}

// frontMatterMaxWords bounds a front matter document: an imprint is short.
const frontMatterMaxWords = 300

// backMatterLead is how much of a document's start a back matter mark is
// looked for in: such a page names itself in its title or first line.
const backMatterLead = 200

// flagMatter warns about likely front matter, back matter and documents
// outside the linear reading order. docTop holds the top-level section
// each document starts in.
func flagMatter(docs []docFlow, docTop []int, roots []*Section, landmarks map[string][]string, rep *reportBuilder) {
	sectionID := func(i int) string { return sectionOf(docTop, roots, i) }
	for i := range docs {
		d := &docs[i]
		if !d.Linear {
			break
		}
		headed := hasHeadings(docs[i : i+1])
		if hint := frontHint(d, headed, landmarks); hint != "" {
			rep.warn(WarnFrontMatter, d.Path, sectionID(i), hint)
			continue
		}
		if headed {
			break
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
func sectionOf(docTop []int, roots []*Section, i int) string {
	if docTop[i] < 0 {
		return ""
	}
	return roots[docTop[i]].ID
}

// frontHint returns why a document before the first chapter is front
// matter: a front-matter landmark names it, or, under the word bound, it
// holds an imprint mark. A document with a heading needs several strong
// marks, since its heading may be chapter one's.
func frontHint(d *docFlow, headed bool, landmarks map[string][]string) string {
	for _, kind := range frontLandmarks {
		if slices.Contains(landmarks[kind], d.Path) {
			return "landmark " + kind
		}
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
	text = strings.ToLower(text)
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
		for _, l := range s.Lines {
			b.WriteString(plainText(l) + " ")
		}
	}
	writeParagraphs(b, p.TextAuthors)
	b.WriteString(p.Date + " ")
}
