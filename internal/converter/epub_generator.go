package converter

import (
	"archive/zip"
	"bytes"
	"context"

	// #nosec G505 -- SHA-1 here builds the "urn:sha1:" identifier the EPUB
	// format specifies. The algorithm is fixed by the spec and names a
	// resource rather than protecting one.
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"

	"gopds-api/internal/fb2image"
	"gopds-api/internal/parser"
)

// EPUBGenerator builds a valid EPUB 3.0 archive with EPUB 2.0 compatibility.
// It manages image references, section anchors, and note links during generation.
type EPUBGenerator struct {
	// ctx is the context of the conversion this generator is part of, when it
	// was given one (Following); looked at between the stages of GenerateEPUB.
	ctx            context.Context
	images         map[string]epubImage       // Images from FB2 binary elements
	sectionAnchors map[*FB2BodySection]string // Section ID to anchor mapping
	sectionFiles   map[*FB2BodySection]string // Section to filename mapping
	idIndex        map[string]string          // FB2 section/paragraph id to chapter filename, for internal links
	sourceIDs      map[string]bool            // Every source id, never reused as a synthetic anchor
	anchorSeq      int                        // Sequential anchor counter
	notesAnchors   map[string]string          // Note ID to anchor mapping
	notesFile      string                     // Filename for notes page
	// noteSections is every section of the notes bodies, nested ones
	// included, in document order, with the anchor of its block.
	noteSections map[*FB2BodySection]string
	// noteParagraphIDs are the ids of the paragraphs on the notes page:
	// renderParagraphAnchor writes them there.
	noteParagraphIDs map[string]bool
}

// NewEPUBGenerator creates a new EPUB generator instance.
func NewEPUBGenerator() *EPUBGenerator {
	return &EPUBGenerator{}
}

// Following is this generator for one conversion that follows ctx: its
// GenerateEPUB looks at ctx between its stages, and stops at the first look
// that finds it ended, with an error naming the stage. The stages are long —
// the pictures, the chapters' rendering, the compression of everything into
// the archive — and none can be interrupted from within, so a conversion
// whose time ran out stops at the next stage's door instead of running every
// stage out and then reporting success. The archive is the same either way.
//
// It returns a generator of its own; the one it is called on is left as it
// was. A generator with no context does not look.
func (g *EPUBGenerator) Following(ctx context.Context) *EPUBGenerator {
	next := *g
	next.ctx = ctx
	return &next
}

// look is a stage's look at the context the generator follows: nil when
// there is none or it is alive, and the context's error naming the stage
// when it has ended.
func (g *EPUBGenerator) look(stage string) error {
	if g.ctx == nil {
		return nil
	}
	if err := g.ctx.Err(); err != nil {
		return fmt.Errorf("%w: %s", err, stage)
	}
	return nil
}

// GenerateEPUB creates a complete EPUB 3.0 archive from FB2 document and metadata.
//
// The generated EPUB includes:
//   - Cover page (from BookFile.Cover or first image)
//   - Title page with author and book title
//   - Table of contents (EPUB 2.0 NCX + EPUB 3.0 NAV)
//   - All chapters with proper hierarchy and formatting
//   - Notes/footnotes page (if present in FB2)
//   - Embedded images from FB2 binary elements
//   - CSS styling for all paragraph types and formatting
//
// Returns an io.ReadCloser containing the complete EPUB as a ZIP archive,
// or an error if document is nil or generation fails.
//
// The EPUB structure follows the IDPF EPUB 3.0 specification with backward
// compatibility for EPUB 2.0 readers.
//
// Between its stages the generator looks at the context a conversion gave it
// (Following): at the door, once the chapters are rendered and before they
// are compressed, and before the pictures are compressed.
func (g *EPUBGenerator) GenerateEPUB(doc *FB2Document, bookFile *parser.BookFile) (io.ReadCloser, error) {
	if err := g.look("before anything was rendered"); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("fb2 document is nil")
	}

	// Graceful degradation: if body parsing failed, create minimal document
	if doc.Body == nil {
		doc.Body = &FB2BodySection{
			Title: safeTitle(bookFile),
			Content: []*FB2ContentItem{
				{Paragraph: &FB2Paragraph{Text: "Unable to parse book content", Kind: ParagraphKindNormal}},
			},
		}
	}

	g.images = buildImages(doc)
	g.sectionAnchors = make(map[*FB2BodySection]string)
	g.sectionFiles = make(map[*FB2BodySection]string)
	g.idIndex = make(map[string]string)
	g.sourceIDs = make(map[string]bool, len(doc.SourceIDs))
	for id := range doc.SourceIDs {
		g.sourceIDs[id] = true
	}
	g.anchorSeq = 0
	// Notes state must not survive into the next document either: planNotes
	// returns early for a noteless book, so without this reset a reused
	// generator would emit the previous book's notes page and anchors.
	g.notesAnchors = nil
	g.notesFile = ""
	g.noteSections = nil
	g.noteParagraphIDs = nil
	cover := buildCover(bookFile, g.images)
	titlePage := buildTitlePage(bookFile)
	if titlePage != nil {
		g.anchorSeq = 1
	}
	tocPage := buildTocPage()
	// Note anchors are assigned before any chapter renders: chapters link
	// into the notes file, so its anchors must already exist.
	g.planNotes(doc)

	var buf bytes.Buffer
	zipWriter := zip.NewWriter(&buf)

	if err := writeStoredFile(zipWriter, "mimetype", "application/epub+zip"); err != nil {
		return nil, err
	}
	if err := writeFile(zipWriter, "META-INF/container.xml", buildContainerXML()); err != nil {
		return nil, err
	}

	chapters := g.buildSectionFiles(doc, bodyTitleChapterNeeded(doc.Body, titlePage))
	if len(chapters) == 0 {
		chapters = append(chapters, &epubChapter{Title: safeTitle(bookFile), Filename: "index001.xhtml", Body: ""})
	}

	// Notes render after the chapters: the id index must already cover the
	// main body, because notes link back into it.
	notesPage := g.buildNotesPage(doc)

	if err := g.look("after the chapters were rendered, before they were compressed"); err != nil {
		return nil, err
	}

	for i := range chapters {
		if chapters[i].Filename == "" {
			chapters[i].Filename = fmt.Sprintf("index%03d.xhtml", i+1)
		}
		xhtml := buildChapterXHTML(chapters[i])
		if err := writeFile(zipWriter, path.Join("OEBPS", chapters[i].Filename), xhtml); err != nil {
			return nil, err
		}
	}

	tocNodes := g.buildTOC(doc, chapters, titlePage)

	if cover != nil {
		coverXHTML := buildCoverXHTML(cover)
		if err := writeFile(zipWriter, path.Join("OEBPS", cover.XHTMLFilename), coverXHTML); err != nil {
			return nil, err
		}
		if !cover.FromImages {
			if err := writeFileBytes(zipWriter, path.Join("OEBPS", "images", cover.Image.Filename), cover.Image.Data); err != nil {
				return nil, err
			}
		}
	}

	if titlePage != nil {
		if err := writeFile(zipWriter, path.Join("OEBPS", titlePage.XHTMLFilename), titlePage.Content); err != nil {
			return nil, err
		}
	}

	if err := writeFile(zipWriter, "OEBPS/style.css", buildStyleCSS()); err != nil {
		return nil, err
	}

	if err := g.look("before the pictures were compressed"); err != nil {
		return nil, err
	}

	for _, image := range imagesInOrder(g.images) {
		if err := writeFileBytes(zipWriter, path.Join("OEBPS", "images", image.Filename), image.Data); err != nil {
			return nil, err
		}
	}

	if notesPage != nil {
		if err := writeFile(zipWriter, path.Join("OEBPS", notesPage.XHTMLFilename), notesPage.Content); err != nil {
			return nil, err
		}
	}

	navXHTML := buildNavXHTML(tocNodes)
	if err := writeFile(zipWriter, "OEBPS/nav.xhtml", navXHTML); err != nil {
		return nil, err
	}

	if tocPage != nil {
		tocXHTML := buildTocXHTML(tocNodes)
		if err := writeFile(zipWriter, path.Join("OEBPS", tocPage.XHTMLFilename), tocXHTML); err != nil {
			return nil, err
		}
	}

	tocNCX := buildTocNCX(bookFile, tocNodes, tocPage)
	if err := writeFile(zipWriter, "OEBPS/toc.ncx", tocNCX); err != nil {
		return nil, err
	}

	contentOPF := buildContentOPF(bookFile, chapters, g.images, cover, titlePage, tocPage, notesPage)
	if err := writeFile(zipWriter, "OEBPS/content.opf", contentOPF); err != nil {
		return nil, err
	}

	if err := zipWriter.Close(); err != nil {
		return nil, err
	}

	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

type epubChapter struct {
	Title      string
	Filename   string
	Body       string
	Section    *FB2BodySection
	Paragraphs []*FB2Paragraph
	Depth      int
	BodyTitle  bool
}

func (g *EPUBGenerator) buildSectionFiles(doc *FB2Document, includeBodyTitle bool) []*epubChapter {
	var chapters []*epubChapter
	if doc.Body != nil {
		chapters = g.flattenBody(doc.Body, chapters, includeBodyTitle)
	}

	// Filenames and the id index are assigned for the whole document before
	// any chapter renders: a link may point at a section rendered later.
	for i, chapter := range chapters {
		filename := fmt.Sprintf("index%03d.xhtml", i+1)
		chapter.Filename = filename
		if chapter.Section != nil {
			g.sectionFiles[chapter.Section] = filename
			if id := strings.TrimSpace(chapter.Section.ID); id != "" {
				g.sourceIDs[id] = true
				if _, taken := g.idIndex[id]; !taken {
					g.idIndex[id] = filename
				}
			}
		}
		for _, p := range chapter.Paragraphs {
			if p == nil {
				continue
			}
			if id := strings.TrimSpace(p.ID); id != "" {
				g.sourceIDs[id] = true
				if _, taken := g.idIndex[id]; !taken {
					g.idIndex[id] = filename
				}
			}
		}
	}
	for _, chapter := range chapters {
		var body strings.Builder
		if chapter.Section != nil {
			g.renderSectionHeader(&body, chapter.Section, chapter.Depth)
			chapter.Title = chapter.Section.TitleText()
		}
		g.renderParagraphs(&body, chapter.Paragraphs)
		chapter.Body = body.String()
	}
	return chapters
}

func bodyTitleChapterNeeded(body *FB2BodySection, titlePage *epubTitlePage) bool {
	if body == nil || len(body.TitleLines()) == 0 {
		return false
	}
	if titlePage == nil {
		return true
	}
	available := map[string]int{}
	for _, word := range canonicalTitleWords(titlePage.Title) {
		available[word]++
	}
	for _, word := range canonicalTitleWords(body.TitleText()) {
		if available[word] == 0 {
			return true
		}
		available[word]--
	}
	return false
}

// flattenBody turns the root container into chapters. A body title not covered
// by the description title page becomes an initial chapter; top-level sections
// become real chapters and root paragraphs between them become anonymous ones.
func (g *EPUBGenerator) flattenBody(root *FB2BodySection, chapters []*epubChapter, includeBodyTitle bool) []*epubChapter {
	if includeBodyTitle && len(root.TitleLines()) > 0 {
		chapters = append(chapters, &epubChapter{Section: root, Depth: 1, BodyTitle: true})
	}
	var run []*FB2Paragraph
	flushRun := func() {
		if len(run) == 0 {
			return
		}
		chapters = append(chapters, &epubChapter{Paragraphs: run, Depth: 1})
		run = nil
	}
	for _, item := range root.Content {
		if item == nil {
			continue
		}
		if item.Paragraph != nil {
			run = append(run, item.Paragraph)
			continue
		}
		flushRun()
		chapters = g.flattenSection(item.Section, 1, chapters)
	}
	flushRun()
	return chapters
}

// flattenSection emits the section's own chapter (header plus the paragraphs
// preceding its first subsection, or all of them when there are no
// subsections), then recurses. Paragraph runs found after a subsection become
// anonymous chapters placed right after that subsection's chapters.
func (g *EPUBGenerator) flattenSection(section *FB2BodySection, depth int, chapters []*epubChapter) []*epubChapter {
	if section == nil {
		return chapters
	}
	var run []*FB2Paragraph
	ownEmitted := false
	emitOwn := func() {
		chapters = append(chapters, &epubChapter{Section: section, Paragraphs: run, Depth: depth})
		run = nil
		ownEmitted = true
	}
	flushRun := func() {
		if len(run) == 0 {
			return
		}
		chapters = append(chapters, &epubChapter{Paragraphs: run, Depth: depth})
		run = nil
	}
	for _, item := range section.Content {
		if item == nil {
			continue
		}
		if item.Paragraph != nil {
			run = append(run, item.Paragraph)
			continue
		}
		if !ownEmitted {
			emitOwn()
		} else {
			flushRun()
		}
		chapters = g.flattenSection(item.Section, depth+1, chapters)
	}
	if !ownEmitted {
		emitOwn()
	} else {
		flushRun()
	}
	return chapters
}

func (g *EPUBGenerator) renderSectionHeader(builder *strings.Builder, section *FB2BodySection, level int) {
	if section == nil || builder == nil {
		return
	}
	anchor := g.sectionAnchor(section)
	if anchor != "" {
		builder.WriteString("<a id=\"")
		builder.WriteString(escapeAttr(anchor))
		builder.WriteString("\"></a>\n")
	}
	// The FB2 section id becomes an anchor of its own: internal links in the
	// source point at these ids, not at our generated tocref anchors.
	if id := strings.TrimSpace(section.ID); id != "" {
		builder.WriteString("<a id=\"")
		builder.WriteString(escapeAttr(id))
		builder.WriteString("\"></a>\n")
	}
	if len(section.TitleLines()) == 0 {
		return
	}
	heading := fmt.Sprintf("h%d", clampHeading(level))
	builder.WriteString("<")
	builder.WriteString(heading)
	builder.WriteString(">")
	builder.WriteString(sectionTitleHTML(section))
	builder.WriteString("</")
	builder.WriteString(heading)
	builder.WriteString(">\n")
}

func sectionTitleHTML(section *FB2BodySection) string {
	var out strings.Builder
	for i, line := range section.TitleLines() {
		if i > 0 {
			out.WriteString("<br/>")
		}
		out.WriteString(escapeText(line))
	}
	return out.String()
}

func (g *EPUBGenerator) renderParagraphs(builder *strings.Builder, paragraphs []*FB2Paragraph) {
	if builder == nil || len(paragraphs) == 0 {
		return
	}
	for i := 0; i < len(paragraphs); {
		p := paragraphs[i]
		if p != nil && (p.Kind == ParagraphKindPoemTitle || p.Kind == ParagraphKindPoemLine || p.Kind == ParagraphKindPoemBreak) {
			i = g.renderPoemBlock(builder, paragraphs, i)
			continue
		}
		g.renderParagraphAnchor(builder, p)
		paragraph := g.renderParagraph(p)
		if paragraph != "" {
			builder.WriteString(paragraph)
		}
		i++
	}
}

// renderParagraphAnchor emits the paragraph's FB2 id as an anchor: internal
// links in the source point at these ids. The anchor is written even when the
// paragraph itself renders to nothing, so the id index never points into a
// void.
func (g *EPUBGenerator) renderParagraphAnchor(builder *strings.Builder, p *FB2Paragraph) {
	if p == nil {
		return
	}
	if id := strings.TrimSpace(p.ID); id != "" {
		builder.WriteString("<a id=\"")
		builder.WriteString(escapeAttr(id))
		builder.WriteString("\"></a>\n")
	}
}

func clampHeading(level int) int {
	if level < 1 {
		return 1
	}
	if level > 6 {
		return 6
	}
	return level
}

// renderParagraph renders one paragraph by its kind. Tables and empty lines
// carry no text of their own, so they are rendered before the check that
// drops a paragraph with no content, as the online reader does: behind it
// they could never render. Stanza breaks never get here: renderParagraphs
// hands every poem line and break to renderPoemBlock.
func (g *EPUBGenerator) renderParagraph(p *FB2Paragraph) string {
	if p == nil {
		return ""
	}
	switch p.Kind {
	case ParagraphKindTable:
		return g.renderTable(p.Table)
	case ParagraphKindEmptyLine:
		return "<div class=\"emptyline\"></div>\n"
	}
	var content strings.Builder
	if len(p.Content) > 0 {
		g.renderInlineElements(&content, p.Content)
	} else if strings.TrimSpace(p.Text) != "" {
		content.WriteString(escapeText(p.Text))
	}
	if strings.TrimSpace(content.String()) == "" {
		return ""
	}
	switch p.Kind {
	case "cite":
		return "<p class=\"cite\">" + content.String() + "</p>\n"
	case "epigraph":
		return "<p class=\"epigraph\">" + content.String() + "</p>\n"
	case "text-author":
		return "<p class=\"text-author\">" + content.String() + "</p>\n"
	case "subtitle":
		return "<p class=\"subtitle\">" + content.String() + "</p>\n"
	case "poem":
		return "<p class=\"poem-line\">" + content.String() + "</p>\n"
	case ParagraphKindPoemTitle:
		return "<p class=\"poem-title\">" + content.String() + "</p>\n"
	case "poem-line":
		return "<p class=\"poem-line\">" + content.String() + "</p>\n"
	case "image":
		return "<div class=\"image\">" + content.String() + "</div>\n"
	default:
		return "<p>" + content.String() + "</p>\n"
	}
}

func (g *EPUBGenerator) renderPoemBlock(builder *strings.Builder, paragraphs []*FB2Paragraph, start int) int {
	if builder == nil || len(paragraphs) == 0 || start >= len(paragraphs) {
		return start + 1
	}
	builder.WriteString("<div class=\"poem\">\n")
	builder.WriteString("  <div class=\"stanza\">\n")
	for i := start; i < len(paragraphs); i++ {
		p := paragraphs[i]
		if p == nil {
			continue
		}
		if p.Kind != ParagraphKindPoemTitle && p.Kind != ParagraphKindPoemLine && p.Kind != ParagraphKindPoemBreak {
			builder.WriteString("  </div>\n</div>\n")
			return i
		}
		if p.Kind == "poem-break" {
			builder.WriteString("  </div>\n  <div class=\"stanza\">\n")
			continue
		}
		line := g.inlineContent(p)
		if strings.TrimSpace(line) == "" {
			continue
		}
		g.renderParagraphAnchor(builder, p)
		if p.Kind == ParagraphKindPoemTitle {
			builder.WriteString("    <p class=\"poem-title\">")
		} else {
			builder.WriteString("    <p>")
		}
		builder.WriteString(line)
		builder.WriteString("</p>\n")
	}
	builder.WriteString("  </div>\n</div>\n")
	return len(paragraphs)
}

func (g *EPUBGenerator) inlineContent(p *FB2Paragraph) string {
	if p == nil {
		return ""
	}
	if len(p.Content) == 0 {
		return escapeText(p.Text)
	}
	var content strings.Builder
	g.renderInlineElements(&content, p.Content)
	return content.String()
}

func (g *EPUBGenerator) renderInlineElements(builder *strings.Builder, elements []*FB2InlineElement) {
	for _, el := range elements {
		if el == nil {
			continue
		}
		switch el.Type {
		case "text":
			builder.WriteString(escapeText(el.Content))
		case "strong", "emphasis", "code", "sup", "sub":
			tag := inlineTag(el.Type)
			builder.WriteString("<")
			builder.WriteString(tag)
			builder.WriteString(">")
			g.renderInlineElements(builder, el.Children)
			builder.WriteString("</")
			builder.WriteString(tag)
			builder.WriteString(">")
		case "a":
			href := ""
			if el.Attrs != nil {
				href = strings.TrimSpace(el.Attrs["href"])
			}
			href = g.resolveHref(href, el.Attrs)
			if href == "" {
				g.renderInlineElements(builder, el.Children)
				break
			}
			builder.WriteString("<a href=\"")
			builder.WriteString(escapeAttr(href))
			builder.WriteString("\">")
			g.renderInlineElements(builder, el.Children)
			builder.WriteString("</a>")
		case "br":
			builder.WriteString("<br/>")
		case "image":
			g.renderImage(builder, el)
		default:
			g.renderInlineElements(builder, el.Children)
		}
	}
}

// externalSchemes are the schemes a link may keep: they lead out of the
// book to a place a reader can open.
var externalSchemes = []string{"http://", "https://", "mailto:", "ftp://"}

// resolveHref maps a link of the book to the href the EPUB writes, or to ""
// when the link leads nowhere a reader can follow; the caller then writes
// its text without the link, as the online reader does.
//
// A fragment resolves to a note, then to a section or paragraph of the main
// body, then to a paragraph on the notes page; a fragment the book holds
// nowhere resolves to "". The fragment is looked up as written, then
// percent-decoded, the usual spelling of a non-ASCII id. A note link
// (type="note") may also name its note without the "#". A web or mail link
// stays as it is. Anything else, a path to another file or another scheme,
// has no target in this book.
func (g *EPUBGenerator) resolveHref(href string, attrs map[string]string) string {
	href = strings.TrimSpace(href)
	if href == "" || g == nil {
		return ""
	}
	lower := strings.ToLower(href)
	for _, scheme := range externalSchemes {
		if strings.HasPrefix(lower, scheme) {
			return href
		}
	}
	id, fragment := strings.CutPrefix(href, "#")
	if !fragment && !strings.EqualFold(strings.TrimSpace(attrs["type"]), "note") {
		return ""
	}
	if id == "" {
		return ""
	}
	if target := g.resolveID(id, fragment); target != "" {
		return target
	}
	if decoded, err := url.PathUnescape(id); err == nil && decoded != id {
		return g.resolveID(decoded, fragment)
	}
	return ""
}

// resolveID is the href of the note, section or paragraph an id names, or
// "". Only a note is found by a link without "#".
func (g *EPUBGenerator) resolveID(id string, fragment bool) string {
	if anchor, ok := g.notesAnchors[id]; ok && g.notesFile != "" {
		return g.notesFile + "#" + escapeFragment(anchor)
	}
	if !fragment {
		return ""
	}
	if file := g.idIndex[id]; file != "" {
		return file + "#" + escapeFragment(id)
	}
	if g.noteParagraphIDs[id] && g.notesFile != "" {
		return g.notesFile + "#" + escapeFragment(id)
	}
	return ""
}

// escapeFragment spells an id as a URI fragment that a reader decodes back
// to the id: '%', '#', spaces, controls and the characters an IRI may not
// hold are percent-encoded. Other characters, non-ASCII letters included,
// are written as they are, as they were before.
func escapeFragment(id string) string {
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= ' ' || c == 0x7f || strings.IndexByte("%#\"<>\\^`{|}[]", c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func (g *EPUBGenerator) renderTable(table *FB2Table) string {
	if table == nil || len(table.Rows) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("<table class=\"table\">\n")
	for _, row := range table.Rows {
		if len(row) == 0 {
			continue
		}
		out.WriteString("  <tr>")
		for _, cell := range row {
			if cell == nil {
				continue
			}
			tag := "td"
			if cell.Header {
				tag = "th"
			}
			out.WriteString("<")
			out.WriteString(tag)
			out.WriteString(">")
			if len(cell.Content) > 0 {
				var cellContent strings.Builder
				g.renderInlineElements(&cellContent, cell.Content)
				out.WriteString(cellContent.String())
			} else if strings.TrimSpace(cell.Text) != "" {
				out.WriteString(escapeText(cell.Text))
			}
			out.WriteString("</")
			out.WriteString(tag)
			out.WriteString(">")
		}
		out.WriteString("</tr>\n")
	}
	out.WriteString("</table>\n")
	return out.String()
}

func buildChapterXHTML(chapter *epubChapter) string {
	title := "Chapter"
	if chapter != nil && chapter.Title != "" {
		title = chapter.Title
	}
	body := ""
	if chapter != nil {
		body = chapter.Body
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml">
<head>
  <title>%s</title>
  <meta charset="utf-8" />
  <link rel="stylesheet" type="text/css" href="style.css" />
</head>
<body>
%s
</body>
</html>`, escapeText(title), body)
}

type tocNode struct {
	Title    string
	File     string
	Anchor   string
	Children []*tocNode
}

type epubTitlePage struct {
	ItemID        string
	XHTMLFilename string
	Content       string
	Title         string
}

type epubTocPage struct {
	ItemID        string
	XHTMLFilename string
	Title         string
}

type epubNotesPage struct {
	ItemID        string
	XHTMLFilename string
	Title         string
	Content       string
	Anchors       map[string]string
}

func (g *EPUBGenerator) buildTOC(doc *FB2Document, chapters []*epubChapter, titlePage *epubTitlePage) []*tocNode {
	var topSections []*FB2BodySection
	if doc != nil && doc.Body != nil {
		// Only real sections enter the table of contents: the root container
		// is not a chapter, and anonymous paragraph runs between sections
		// would read as untitled noise.
		topSections = doc.Body.SubSections()
	}
	// No early exit for a sectionless book: the title page and the notes page
	// still need their entries, or the navigation renders an empty list.
	var nodes []*tocNode
	if titlePage != nil {
		nodes = append(nodes, &tocNode{
			Title:  titlePage.Title,
			File:   titlePage.XHTMLFilename,
			Anchor: "tocref1",
		})
	}
	for _, section := range topSections {
		if section == nil {
			continue
		}
		node := g.buildTOCSection(section)
		if node != nil {
			nodes = append(nodes, node)
		}
	}
	if g.notesFile != "" {
		nodes = append(nodes, &tocNode{
			Title:  notesBodyTitleText(doc),
			File:   g.notesFile,
			Anchor: "",
		})
	}
	return nodes
}

func (g *EPUBGenerator) buildTOCSection(section *FB2BodySection) *tocNode {
	if section == nil {
		return nil
	}
	title := strings.TrimSpace(section.TitleText())
	if title == "" {
		title = "Section"
	}
	filename := g.sectionFiles[section]
	if filename == "" {
		filename = "index001.xhtml"
	}
	node := &tocNode{
		Title:  title,
		File:   filename,
		Anchor: g.sectionAnchor(section),
	}
	for _, sub := range section.SubSections() {
		child := g.buildTOCSection(sub)
		if child != nil {
			node.Children = append(node.Children, child)
		}
	}
	return node
}

func (g *EPUBGenerator) sectionAnchor(section *FB2BodySection) string {
	if section == nil {
		return ""
	}
	if anchor, ok := g.sectionAnchors[section]; ok {
		return anchor
	}
	var anchor string
	for {
		g.anchorSeq++
		anchor = fmt.Sprintf("tocref%d", g.anchorSeq)
		if !g.sourceIDs[anchor] {
			break
		}
	}
	g.sectionAnchors[section] = anchor
	return anchor
}

func buildNavXHTML(nodes []*tocNode) string {
	var list strings.Builder
	list.WriteString(buildNavList(nodes))

	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head>
  <title>Contents</title>
  <meta charset="utf-8" />
  <link rel="stylesheet" type="text/css" href="style.css" />
</head>
<body>
  <nav epub:type="toc">
%s
  </nav>
</body>
</html>`, indentLines(list.String(), "      "))
}

func buildTocXHTML(nodes []*tocNode) string {
	var list strings.Builder
	list.WriteString(buildNavList(nodes))
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml">
<head>
  <title>Content</title>
  <meta charset="utf-8" />
  <link rel="stylesheet" type="text/css" href="style.css" />
</head>
<body>
  <div class="titleblock_nobreak">
    <p class="title">Содержание</p>
  </div>
%s
</body>
</html>`, indentLines(list.String(), "  "))
}

func buildNavList(nodes []*tocNode) string {
	if len(nodes) == 0 {
		return "<ol></ol>"
	}
	var out strings.Builder
	out.WriteString("<ol>\n")
	for _, node := range nodes {
		if node == nil {
			continue
		}
		out.WriteString("  <li><a href=\"")
		out.WriteString(escapeAttr(node.File))
		if node.Anchor != "" {
			out.WriteString("#")
			out.WriteString(escapeAttr(node.Anchor))
		}
		out.WriteString("\">")
		out.WriteString(escapeText(node.Title))
		out.WriteString("</a>")
		if len(node.Children) > 0 {
			out.WriteString("\n")
			out.WriteString(indentLines(buildNavList(node.Children), "  "))
			out.WriteString("  ")
		}
		out.WriteString("</li>\n")
	}
	out.WriteString("</ol>\n")
	return out.String()
}

func buildTocNCX(bookFile *parser.BookFile, nodes []*tocNode, tocPage *epubTocPage) string {
	title := safeTitle(bookFile)
	identifier := buildIdentifier(bookFile)
	var navMap strings.Builder
	playOrder := 0
	buildNCXNavMap(nodes, &playOrder, &navMap)
	if tocPage != nil {
		playOrder++
		navMap.WriteString(fmt.Sprintf("<navPoint id=\"navPoint-%d\" playOrder=\"%d\">", playOrder, playOrder))
		navMap.WriteString("<navLabel><text>")
		navMap.WriteString(escapeText(tocPage.Title))
		navMap.WriteString("</text></navLabel>")
		navMap.WriteString("<content src=\"")
		navMap.WriteString(escapeAttr(tocPage.XHTMLFilename))
		navMap.WriteString("\"/>")
		navMap.WriteString("</navPoint>\n")
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1">
  <head>
    <meta name="dtb:uid" content="%s"/>
    <meta name="dtb:depth" content="1"/>
    <meta name="dtb:totalPageCount" content="0"/>
    <meta name="dtb:maxPageNumber" content="0"/>
  </head>
  <docTitle><text>%s</text></docTitle>
  <navMap>
%s  </navMap>
</ncx>`, escapeText(identifier), escapeText(title), indentLines(navMap.String(), "    "))
}

func buildNCXNavMap(nodes []*tocNode, playOrder *int, out *strings.Builder) {
	if out == nil || playOrder == nil {
		return
	}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		*playOrder++
		out.WriteString(fmt.Sprintf("<navPoint id=\"navPoint-%d\" playOrder=\"%d\">", *playOrder, *playOrder))
		out.WriteString("<navLabel><text>")
		out.WriteString(escapeText(node.Title))
		out.WriteString("</text></navLabel>")
		out.WriteString("<content src=\"")
		out.WriteString(escapeAttr(node.File))
		if node.Anchor != "" {
			out.WriteString("#")
			out.WriteString(escapeAttr(node.Anchor))
		}
		out.WriteString("\"/>")
		if len(node.Children) > 0 {
			buildNCXNavMap(node.Children, playOrder, out)
		}
		out.WriteString("</navPoint>\n")
	}
}

func buildContentOPF(bookFile *parser.BookFile, chapters []*epubChapter, images map[string]epubImage, cover *epubCover, titlePage *epubTitlePage, tocPage *epubTocPage, notesPage *epubNotesPage) string {
	title := safeTitle(bookFile)
	language := "und"
	if bookFile != nil && strings.TrimSpace(bookFile.Language) != "" {
		language = strings.TrimSpace(bookFile.Language)
	}
	identifier := buildIdentifier(bookFile)
	creators := buildCreators(bookFile)
	coverMeta := buildCoverMeta(cover)

	var manifest strings.Builder
	manifest.WriteString("<item id=\"style\" href=\"style.css\" media-type=\"text/css\"/>")
	manifest.WriteString("\n")
	manifest.WriteString("<item id=\"nav\" href=\"nav.xhtml\" media-type=\"application/xhtml+xml\" properties=\"nav\"/>")
	manifest.WriteString("\n")
	manifest.WriteString("<item id=\"ncx\" href=\"toc.ncx\" media-type=\"application/x-dtbncx+xml\"/>")
	manifest.WriteString("\n")
	if tocPage != nil {
		manifest.WriteString(fmt.Sprintf("<item id=\"%s\" href=\"%s\" media-type=\"application/xhtml+xml\"/>", tocPage.ItemID, tocPage.XHTMLFilename))
		manifest.WriteString("\n")
	}
	if notesPage != nil {
		manifest.WriteString(fmt.Sprintf("<item id=\"%s\" href=\"%s\" media-type=\"application/xhtml+xml\"/>", notesPage.ItemID, notesPage.XHTMLFilename))
		manifest.WriteString("\n")
	}
	if titlePage != nil {
		manifest.WriteString(fmt.Sprintf("<item id=\"%s\" href=\"%s\" media-type=\"application/xhtml+xml\"/>", titlePage.ItemID, titlePage.XHTMLFilename))
		manifest.WriteString("\n")
	}
	if cover != nil {
		manifest.WriteString(fmt.Sprintf("<item id=\"%s\" href=\"%s\" media-type=\"application/xhtml+xml\"/>", cover.ItemID, cover.XHTMLFilename))
		manifest.WriteString("\n")
	}
	for _, image := range imagesInOrder(images) {
		props := ""
		if cover != nil && image.ItemID == cover.Image.ItemID {
			props = " properties=\"cover-image\""
		}
		manifest.WriteString(fmt.Sprintf("<item id=\"%s\" href=\"images/%s\" media-type=\"%s\"%s/>", image.ItemID, image.Filename, image.MediaType, props))
		manifest.WriteString("\n")
	}
	if cover != nil && !cover.FromImages {
		manifest.WriteString(fmt.Sprintf("<item id=\"%s\" href=\"images/%s\" media-type=\"%s\" properties=\"cover-image\"/>", cover.Image.ItemID, cover.Image.Filename, cover.Image.MediaType))
		manifest.WriteString("\n")
	}
	for i, chapter := range chapters {
		if chapter == nil {
			continue
		}
		manifest.WriteString(fmt.Sprintf("<item id=\"chap%03d\" href=\"%s\" media-type=\"application/xhtml+xml\"/>", i+1, chapter.Filename))
		manifest.WriteString("\n")
	}

	var spine strings.Builder
	if cover != nil {
		spine.WriteString(fmt.Sprintf("<itemref idref=\"%s\"/>", cover.ItemID))
		spine.WriteString("\n")
	}
	if titlePage != nil {
		spine.WriteString(fmt.Sprintf("<itemref idref=\"%s\"/>", titlePage.ItemID))
		spine.WriteString("\n")
	}
	for i := range chapters {
		spine.WriteString(fmt.Sprintf("<itemref idref=\"chap%03d\"/>", i+1))
		spine.WriteString("\n")
	}
	if tocPage != nil {
		spine.WriteString(fmt.Sprintf("<itemref idref=\"%s\"/>", tocPage.ItemID))
		spine.WriteString("\n")
	}
	if notesPage != nil {
		spine.WriteString(fmt.Sprintf("<itemref idref=\"%s\"/>", notesPage.ItemID))
		spine.WriteString("\n")
	}

	guide := buildBodyTitleGuide(chapters)

	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" unique-identifier="bookid" version="3.0" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <metadata>
    <dc:identifier id="bookid">%s</dc:identifier>
    <dc:title>%s</dc:title>
%s    <dc:language>%s</dc:language>
%s
  </metadata>
  <manifest>
%s  </manifest>
  <spine toc="ncx">
%s  </spine>
%s</package>`, escapeText(identifier), escapeText(title), creators, escapeText(language), coverMeta,
		indentLines(manifest.String(), "    "), indentLines(spine.String(), "    "), guide)
}

func buildBodyTitleGuide(chapters []*epubChapter) string {
	if len(chapters) == 0 || !chapters[0].BodyTitle {
		return ""
	}
	return fmt.Sprintf("  <guide><reference type=\"title-page\" href=%q/></guide>\n", chapters[0].Filename)
}

func buildContainerXML() string {
	return `<?xml version="1.0" encoding="utf-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`
}

func buildStyleCSS() string {
	return `@page {
  margin: 20px 20px 5px;
}

body {
  font-family: serif;
  line-height: 1.5;
  margin: 20px 20px 5px;
  padding: 0;
}

h1 {
  font-size: 140%;
  font-weight: bold;
  margin-bottom: 1em;
}

h2, h3 {
  font-size: 120%;
  font-weight: bold;
  margin-bottom: 1em;
}

h4, h5, h6 {
  text-align: center;
  font-size: 120%;
  font-weight: bold;
  margin-bottom: 1em;
}

.titleblock {
  page-break-before: always;
  text-indent: 0em;
  margin-top: 2em;
  margin-bottom: 1em;
}

.titleblock_nobreak {
  text-indent: 0em;
  margin-top: 2em;
  margin-bottom: 1em;
}

p.title {
  text-indent: 0em;
  text-align: center;
  padding-bottom: 0;
}

.note {
  margin: 0 0 1em 0;
}

.notenum {
  font-weight: bold;
  text-indent: 0em;
}

.notegroup {
  font-weight: bold;
  text-align: center;
  text-indent: 0em;
  margin: 1em 0 0.5em 0;
  page-break-after: avoid;
}

p {
  text-indent: 1em;
  text-align: justify;
  padding-bottom: 0.3em;
  margin: 0;
}

.subtitle {
  text-align: center;
  font-weight: bold;
  margin-bottom: 0.5em;
  margin-top: 1em;
  page-break-after: avoid;
  text-indent: 0em;
}

p.subtitle {
  text-indent: 0em;
}

.epigraph {
  text-align: right;
  margin-top: 0.4em;
  margin-bottom: 0.2em;
  margin-left: 4em;
  font-style: italic;
}

.text-author {
  page-break-before: avoid;
  text-align: right;
  font-weight: bold;
}

.cite {
  font-style: italic;
  text-indent: 1em;
  margin-top: 0.3em;
  margin-bottom: 0.3em;
}

.emptyline {
  margin-top: 1em;
}

.poem {
  text-indent: 0em;
  font-style: italic;
  margin-left: 3em;
  margin-bottom: 0em;
  margin-top: 0em;
}

.stanza {
  margin-bottom: 0.5em;
}

.poem p {
  margin-top: 0em;
  margin-bottom: 0em;
  text-indent: 0em;
  text-align: left;
}

img {
  max-width: 100%;
  height: auto;
}

.image {
  text-indent: 0em;
  text-align: center;
}

.image img {
  display: block;
  margin: 0 auto;
  max-width: 100%;
  height: auto;
}

.cover {
  text-align: center;
  margin-top: 1em;
}

table.table {
  border-collapse: collapse;
  margin: 1em 0;
  width: 100%;
}

table.table td,
table.table th {
  border: 1px solid #000;
  padding: 0.3em 0.5em;
  text-align: left;
  text-indent: 0;
  vertical-align: top;
}

table.table th {
  font-weight: bold;
}

code {
  font-family: "Courier New", Courier, monospace;
  background: #f2f2f2;
  padding: 0 0.2em;
}`
}

func writeStoredFile(writer *zip.Writer, name string, content string) error {
	header := &zip.FileHeader{Name: name, Method: zip.Store}
	w, err := writer.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, content)
	return err
}

func writeFile(writer *zip.Writer, name string, content string) error {
	w, err := writer.Create(name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, content)
	return err
}

func writeFileBytes(writer *zip.Writer, name string, content []byte) error {
	w, err := writer.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write(content)
	return err
}

func buildIdentifier(bookFile *parser.BookFile) string {
	source := "unknown"
	if bookFile != nil {
		parts := []string{strings.TrimSpace(bookFile.Title)}
		for _, author := range bookFile.Authors {
			parts = append(parts, strings.TrimSpace(author.Name))
		}
		source = strings.Join(parts, "|")
	}
	// #nosec G401 -- the EPUB spec names SHA-1 for this identifier.
	hash := sha1.Sum([]byte(source))
	return "urn:sha1:" + hex.EncodeToString(hash[:])
}

func buildCreators(bookFile *parser.BookFile) string {
	if bookFile == nil || len(bookFile.Authors) == 0 {
		return ""
	}
	var out strings.Builder
	for _, author := range bookFile.Authors {
		name := strings.TrimSpace(author.Name)
		if name == "" {
			continue
		}
		out.WriteString("<dc:creator>")
		out.WriteString(escapeText(name))
		out.WriteString("</dc:creator>\n")
	}
	return indentLines(strings.TrimSuffix(out.String(), "\n"), "    ")
}

func safeTitle(bookFile *parser.BookFile) string {
	if bookFile != nil && strings.TrimSpace(bookFile.Title) != "" {
		return strings.TrimSpace(bookFile.Title)
	}
	return "Untitled"
}

func indentLines(content string, indent string) string {
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines[i] = indent + line
	}
	return strings.Join(lines, "\n") + "\n"
}

type epubImage struct {
	ItemID    string
	Filename  string
	MediaType string
	Data      []byte
}

type epubCover struct {
	ItemID        string
	XHTMLFilename string
	Image         epubImage
	FromImages    bool
}

func buildTitlePage(bookFile *parser.BookFile) *epubTitlePage {
	if bookFile == nil {
		return nil
	}
	title := strings.TrimSpace(bookFile.Title)
	authors := buildAuthorsLine(bookFile)
	if title == "" && authors == "" {
		return nil
	}
	var lines []string
	if authors != "" {
		lines = append(lines, fmt.Sprintf("<p class=\"title\">%s</p>", escapeText(authors)))
	}
	if title != "" {
		lines = append(lines, fmt.Sprintf("<p class=\"title\">%s</p>", escapeText(title)))
	}
	content := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml">
<head>
  <title>Title</title>
  <meta charset="utf-8" />
  <link rel="stylesheet" type="text/css" href="style.css" />
</head>
<body>
  <div id="tocref1" class="titleblock">
%s  </div>
</body>
</html>`, indentLines(strings.Join(lines, "\n"), "    "))

	return &epubTitlePage{
		ItemID:        "titlepage",
		XHTMLFilename: "title.xhtml",
		Content:       content,
		Title:         strings.TrimSpace(authors + " " + title),
	}
}

func buildTocPage() *epubTocPage {
	return &epubTocPage{
		ItemID:        "toc",
		XHTMLFilename: "toc.xhtml",
		Title:         "Content",
	}
}

// planNotes assigns note anchors and the notes filename without rendering
// anything. It runs before chapter rendering, which rewrites note links to
// point at these anchors.
//
// The notes bodies often group their notes: a section «Примечания» and a
// section «Комментарии», each holding the notes as subsections. Every
// section at every depth gets a block and an anchor, and the ids of the
// paragraphs inside are recorded, so a link to any of them resolves.
func (g *EPUBGenerator) planNotes(doc *FB2Document) {
	if doc == nil || len(doc.Notes) == 0 {
		return
	}
	g.notesAnchors = make(map[string]string, len(doc.Notes))
	g.noteSections = make(map[*FB2BodySection]string)
	g.noteParagraphIDs = make(map[string]bool)
	g.notesFile = "notes.xhtml"
	// The source paragraph ids are written to the notes page as they are,
	// so they are reserved before any anchor is made up: note-<id> may be
	// a paragraph's id too.
	used := make(map[string]bool)
	WalkSections(doc.Notes, 1, func(section *FB2BodySection, _ int) {
		for _, p := range section.Paragraphs() {
			if id := strings.TrimSpace(p.ID); id != "" {
				used[id] = true
				g.noteParagraphIDs[id] = true
			}
		}
	})
	seq := 0
	WalkSections(doc.Notes, 1, func(section *FB2BodySection, _ int) {
		seq++
		anchor := buildNoteAnchor(section, seq-1)
		// Two ids, an id and a sequence number, or an anchor and a
		// paragraph id may spell one id: the anchor takes a suffix, so no
		// id is written twice.
		for base, n := anchor, 2; used[anchor]; n++ {
			anchor = fmt.Sprintf("%s-%d", base, n)
		}
		used[anchor] = true
		g.noteSections[section] = anchor
		if id := strings.TrimSpace(section.ID); id != "" {
			if _, taken := g.notesAnchors[id]; !taken {
				g.notesAnchors[id] = anchor
			}
		}
	})
}

func (g *EPUBGenerator) buildNotesPage(doc *FB2Document) *epubNotesPage {
	if doc == nil || len(doc.Notes) == 0 {
		return nil
	}
	var body strings.Builder
	if len(doc.NotesBodyTitles) == 0 {
		body.WriteString("<div class=\"titleblock_nobreak\"><p class=\"title\">Примечания</p></div>\n")
	} else {
		for _, title := range doc.NotesBodyTitles {
			body.WriteString("<div class=\"titleblock_nobreak\"><p class=\"title\">")
			body.WriteString(sectionTitleHTML(title))
			body.WriteString("</p></div>\n")
		}
	}
	for _, section := range doc.Notes {
		g.renderNoteSection(&body, section)
	}

	content := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml">
<head>
  <title>Notes</title>
  <meta charset="utf-8" />
  <link rel="stylesheet" type="text/css" href="style.css" />
</head>
<body>
%s
</body>
</html>`, indentLines(body.String(), "  "))

	return &epubNotesPage{
		ItemID:        "notes",
		XHTMLFilename: g.notesFile,
		Title:         notesBodyTitleText(doc),
		Content:       content,
		Anchors:       g.notesAnchors,
	}
}

func notesBodyTitleText(doc *FB2Document) string {
	if doc != nil {
		for _, title := range doc.NotesBodyTitles {
			if text := title.TitleText(); text != "" {
				return text
			}
		}
	}
	return "Примечания"
}

// renderNoteSection writes a notes section as a block with its anchor: its
// title, then its paragraphs and subsections in document order. A section
// that holds subsections groups notes, and its title is a group heading.
func (g *EPUBGenerator) renderNoteSection(body *strings.Builder, section *FB2BodySection) {
	if section == nil {
		return
	}
	body.WriteString("<div class=\"note\" id=\"")
	body.WriteString(escapeAttr(g.noteSections[section]))
	body.WriteString("\">\n")
	title := strings.TrimSpace(section.TitleText())
	if title == "" {
		title = strings.TrimSpace(section.ID)
	}
	if title != "" {
		class := "notenum"
		if len(section.SubSections()) > 0 {
			class = "notegroup"
		}
		body.WriteString("<p class=\"" + class + "\">")
		if strings.TrimSpace(section.TitleText()) != "" {
			body.WriteString(sectionTitleHTML(section))
		} else {
			body.WriteString(escapeText(title))
		}
		body.WriteString("</p>\n")
	}
	var run []*FB2Paragraph
	for _, item := range section.Content {
		switch {
		case item == nil:
		case item.Paragraph != nil:
			run = append(run, item.Paragraph)
		case item.Section != nil:
			g.renderParagraphs(body, run)
			run = nil
			g.renderNoteSection(body, item.Section)
		}
	}
	g.renderParagraphs(body, run)
	body.WriteString("</div>\n")
}

func buildNoteAnchor(section *FB2BodySection, index int) string {
	if section != nil {
		id := strings.TrimSpace(section.ID)
		if id != "" {
			return "note-" + id
		}
	}
	return fmt.Sprintf("note-%d", index+1)
}

func buildAuthorsLine(bookFile *parser.BookFile) string {
	if bookFile == nil || len(bookFile.Authors) == 0 {
		return ""
	}
	var names []string
	for _, author := range bookFile.Authors {
		name := strings.TrimSpace(author.Name)
		if name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, " ")
}

// imagesInOrder returns the images sorted by the binary id they came from, so
// every walk over them — writing files, listing the manifest, hunting for a
// cover — produces the same sequence. Go randomizes map iteration on purpose,
// and that randomness reached the output: the same book packed the same
// pictures in a different order on every run, so two builds of one book were
// never byte-identical and could not be compared by hash.
func imagesInOrder(images map[string]epubImage) []epubImage {
	keys := make([]string, 0, len(images))
	for key := range images {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]epubImage, 0, len(keys))
	for _, key := range keys {
		out = append(out, images[key])
	}
	return out
}

func buildImages(doc *FB2Document) map[string]epubImage {
	if doc == nil || len(doc.Binary) == 0 {
		return nil
	}
	keys := make([]string, 0, len(doc.Binary))
	for key := range doc.Binary {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	images := make(map[string]epubImage, len(keys))
	for i, key := range keys {
		data, mediaType, err := fb2image.Normalize(doc.Binary[key].Data)
		if err != nil {
			// Nothing here a reader can draw. Storing it anyway wrote an
			// image_001.bin into the EPUB and listed it in the manifest; the
			// <img> pointing at it rendered broken. Dropping the entry leaves
			// the paragraph's [image] placeholder, which is honest.
			continue
		}
		ext := fb2image.ExtensionFor(mediaType)
		filename := fmt.Sprintf("image_%03d%s", i+1, ext)
		itemID := fmt.Sprintf("img%03d", i+1)
		images[key] = epubImage{
			ItemID:    itemID,
			Filename:  filename,
			MediaType: mediaType,
			Data:      data,
		}
	}
	return images
}

func (g *EPUBGenerator) renderImage(builder *strings.Builder, el *FB2InlineElement) {
	if el == nil || builder == nil {
		return
	}
	href := ""
	if el.Attrs != nil {
		href = strings.TrimSpace(el.Attrs["href"])
	}
	href = strings.TrimPrefix(href, "#")
	if href == "" || g == nil || len(g.images) == 0 {
		builder.WriteString(imagePlaceholderHTML)
		return
	}
	image, ok := g.images[strings.ToLower(href)]
	if !ok {
		builder.WriteString(imagePlaceholderHTML)
		return
	}
	builder.WriteString("<img src=\"images/")
	builder.WriteString(escapeAttr(image.Filename))
	builder.WriteString("\" alt=\"\"/>")
}

func buildCover(bookFile *parser.BookFile, images map[string]epubImage) *epubCover {
	coverData := []byte(nil)
	if bookFile != nil && len(bookFile.Cover) > 0 {
		coverData = bookFile.Cover
	}

	// The cover arrives from the metadata parser as bare bytes; no declared
	// content-type survives that path. Normalising here rather than trusting
	// those bytes is also what keeps the comparison below working: the body
	// images went through the same function, so a cover that is one of them
	// still matches and is not written into the EPUB a second time.
	coverData, mediaType, err := fb2image.Normalize(coverData)

	// An unusable cover is the same thing as no cover. Writing cover.bin and
	// declaring it in the OPF gave the reader a cover page that renders empty;
	// falling through here offers the first illustration instead.
	if err == nil {
		for _, img := range imagesInOrder(images) {
			if bytes.Equal(img.Data, coverData) {
				return &epubCover{
					ItemID:        "cover",
					XHTMLFilename: "cover.xhtml",
					Image:         img,
					FromImages:    true,
				}
			}
		}

		return &epubCover{
			ItemID:        "cover",
			XHTMLFilename: "cover.xhtml",
			Image: epubImage{
				ItemID:    "cover-image",
				Filename:  "cover" + fb2image.ExtensionFor(mediaType),
				MediaType: mediaType,
				Data:      coverData,
			},
			FromImages: false,
		}
	}

	if len(images) == 0 {
		return nil
	}
	keys := make([]string, 0, len(images))
	for key := range images {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	first := images[keys[0]]
	if len(first.Data) == 0 {
		return nil
	}
	return &epubCover{
		ItemID:        "cover",
		XHTMLFilename: "cover.xhtml",
		Image:         first,
		FromImages:    true,
	}
}

func buildCoverXHTML(cover *epubCover) string {
	if cover == nil {
		return ""
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml">
<head>
  <title>Cover</title>
  <meta charset="utf-8" />
  <link rel="stylesheet" type="text/css" href="style.css" />
</head>
<body>
  <div class="cover"><img src="images/%s" alt=""/></div>
</body>
</html>`, escapeAttr(cover.Image.Filename))
}

func buildCoverMeta(cover *epubCover) string {
	if cover == nil {
		return ""
	}
	return indentLines(fmt.Sprintf("<meta name=\"cover\" content=\"%s\"/>", cover.Image.ItemID), "    ")
}
