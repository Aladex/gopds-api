package epub2fb2

import (
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	fb2Namespace   = "http://www.gribuser.ru/xml/fictionbook/2.0"
	xlinkNamespace = "http://www.w3.org/1999/xlink"
	// docAuthorNickname names the library as the document's author in
	// document-info: it made the FB2, not the book.
	docAuthorNickname = "booksdump"
	docVersion        = "1.0"
	base64LineLength  = 76
	yearDigits        = 4
	// fb2Emphasis is FB2's italic element.
	fb2Emphasis = "emphasis"
)

var (
	// ErrIncompleteDescription means a field the schema requires is missing
	// or unusable: genre, author, book title, language, document id or date.
	ErrIncompleteDescription = errors.New("epub2fb2: incomplete description")
	// ErrDuplicateID means two sections or binaries share an id.
	ErrDuplicateID = errors.New("epub2fb2: duplicate id")
	// errShape means the tree breaks the schema in a way Shape should have
	// fixed; it points at a converter bug, not at the input.
	errShape = errors.New("epub2fb2: tree does not fit the FB2 schema")
)

// Write serializes a shaped book to FictionBook 2.0. It does not fix the
// tree: it checks the description, the ids and the schema's placement rules,
// and refuses a tree that breaks them.
func Write(w io.Writer, b *Book) error {
	if err := checkDescription(&b.Description); err != nil {
		return err
	}
	if err := checkIDs(b); err != nil {
		return err
	}
	if len(b.Body) == 0 {
		return fmt.Errorf("%w: the body has no sections", errShape)
	}

	fw := &fb2Writer{enc: xml.NewEncoder(w)}
	fw.token(xml.ProcInst{Target: "xml", Inst: []byte(`version="1.0" encoding="UTF-8"`)})
	fw.nl()
	fw.start("FictionBook", "xmlns", fb2Namespace, "xmlns:l", xlinkNamespace)
	fw.nl()
	fw.description(&b.Description)
	fw.start("body")
	fw.nl()
	for _, s := range b.Body {
		fw.section(s)
	}
	fw.end("body")
	fw.nl()
	if len(b.Notes) > 0 {
		fw.start("body", "name", "notes")
		fw.nl()
		if b.NotesTitle != nil {
			fw.title(b.NotesTitle)
		}
		for _, s := range b.Notes {
			fw.section(s)
		}
		fw.end("body")
		fw.nl()
	}
	for _, bin := range orderBinaries(b.Binaries, b.Description.CoverID) {
		fw.binary(bin)
	}
	fw.end("FictionBook")
	fw.nl()
	if fw.err != nil {
		return fw.err
	}
	return fw.enc.Flush()
}

// checkDescription refuses a description the schema would reject.
func checkDescription(d *Description) error {
	missing := func(what string) error {
		return fmt.Errorf("%w: %s", ErrIncompleteDescription, what)
	}
	if len(d.Genres) == 0 {
		return missing("no genre")
	}
	for _, g := range d.Genres {
		if !knownGenreCodes[g] {
			return missing(fmt.Sprintf("genre %q is not in the schema's enumeration", g))
		}
	}
	if len(d.Authors) == 0 {
		return missing("no author")
	}
	for _, p := range append(append([]Person{}, d.Authors...), d.Translators...) {
		if p.empty() {
			return missing("a person without a name")
		}
	}
	if strings.TrimSpace(d.BookTitle) == "" {
		return missing("no book title")
	}
	if strings.TrimSpace(d.Lang) == "" {
		return missing("no language")
	}
	if strings.TrimSpace(d.DocID) == "" {
		return missing("no document id")
	}
	if d.DocDate.IsZero() {
		return missing("no document date")
	}
	if d.PublishYear != "" && !isGYear(d.PublishYear) {
		return missing(fmt.Sprintf("publish year %q is not a year", d.PublishYear))
	}
	return nil
}

// empty reports whether the person has no name at all.
func (p Person) empty() bool {
	return strings.TrimSpace(p.First+p.Middle+p.Last+p.Nickname) == ""
}

// isGYear reports whether s is an unsigned XSD 1.0 gYear without a time
// zone: at least four digits, no leading zero beyond four, and not year 0.
func isGYear(s string) bool {
	if len(s) < yearDigits || (len(s) > yearDigits && s[0] == '0') {
		return false
	}
	zero := true
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
		zero = zero && r == '0'
	}
	return !zero
}

// idSet collects the ids of one document. Section and binary ids share one
// xs:ID space.
type idSet map[string]bool

// add records an id, refusing one that repeats or is not an XML name.
func (ids idSet) add(id string) error {
	if id == "" {
		return nil
	}
	if !isNCName(id) {
		return fmt.Errorf("%w: id %q is not an XML name", errShape, id)
	}
	if ids[id] {
		return fmt.Errorf("%w: %q", ErrDuplicateID, id)
	}
	ids[id] = true
	return nil
}

// addSections records the ids of the sections and all their subsections.
func (ids idSet) addSections(ss []*Section) error {
	for _, s := range ss {
		if s == nil {
			continue
		}
		if err := ids.add(s.ID); err != nil {
			return err
		}
		for _, n := range s.Items {
			if sub, ok := n.(*Section); ok {
				if err := ids.addSections([]*Section{sub}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkIDs refuses ids that repeat or are not XML names, and a cover that
// names no binary.
func checkIDs(b *Book) error {
	ids := idSet{}
	if err := ids.addSections(b.Body); err != nil {
		return err
	}
	if err := ids.addSections(b.Notes); err != nil {
		return err
	}
	binaries := map[string]bool{}
	for _, bin := range b.Binaries {
		if bin.ID == "" || bin.ContentType == "" {
			return fmt.Errorf("%w: binary %q lacks an id or a content type", errShape, bin.ID)
		}
		if err := ids.add(bin.ID); err != nil {
			return err
		}
		binaries[bin.ID] = true
	}
	if id := b.Description.CoverID; id != "" && !binaries[id] {
		return fmt.Errorf("%w: cover %q is not among the binaries", errShape, id)
	}
	return nil
}

// isNCName reports whether s is a valid non-colonized XML name, the lexical
// space of xs:ID.
func isNCName(s string) bool {
	for i, r := range s {
		switch {
		case r == '_' || unicode.IsLetter(r):
		case i > 0 && (r == '-' || r == '.' || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)):
		default:
			return false
		}
	}
	return s != "" && utf8.ValidString(s)
}

// orderBinaries returns the binaries with the cover first, the rest in their
// own order.
func orderBinaries(bins []Binary, coverID string) []Binary {
	out := make([]Binary, 0, len(bins))
	for _, b := range bins {
		if b.ID == coverID {
			out = append(out, b)
		}
	}
	for _, b := range bins {
		if b.ID != coverID {
			out = append(out, b)
		}
	}
	return out
}

// fb2Writer writes tokens and keeps the first error; later calls do nothing.
type fb2Writer struct {
	enc *xml.Encoder
	err error
}

func (fw *fb2Writer) token(t xml.Token) {
	if fw.err == nil {
		fw.err = fw.enc.EncodeToken(t)
	}
}

func (fw *fb2Writer) failf(format string, args ...any) {
	if fw.err == nil {
		fw.err = fmt.Errorf("%w: "+format, append([]any{errShape}, args...)...)
	}
}

// start opens an element; attrs are name, value pairs written verbatim, so
// prefixed names such as l:href keep their prefix.
func (fw *fb2Writer) start(name string, attrs ...string) {
	el := xml.StartElement{Name: xml.Name{Local: name}}
	for i := 0; i+1 < len(attrs); i += 2 {
		el.Attr = append(el.Attr, xml.Attr{Name: xml.Name{Local: attrs[i]}, Value: attrs[i+1]})
	}
	fw.token(el)
}

func (fw *fb2Writer) end(name string) {
	fw.token(xml.EndElement{Name: xml.Name{Local: name}})
}

func (fw *fb2Writer) text(s string) {
	if s != "" {
		fw.token(xml.CharData(s))
	}
}

// nl writes a line break between elements of element-only content, where
// the schema ignores whitespace; it is never written inside mixed content.
func (fw *fb2Writer) nl() {
	fw.token(xml.CharData("\n"))
}

// element writes <name>text</name>.
func (fw *fb2Writer) element(name, text string, attrs ...string) {
	fw.start(name, attrs...)
	fw.text(text)
	fw.end(name)
}

func (fw *fb2Writer) description(d *Description) {
	fw.start("description")
	fw.nl()
	fw.titleInfo(d)
	fw.documentInfo(d)
	fw.publishInfo(d)
	fw.end("description")
	fw.nl()
}

func (fw *fb2Writer) titleInfo(d *Description) {
	fw.start("title-info")
	fw.nl()
	for _, g := range d.Genres {
		fw.element("genre", g)
		fw.nl()
	}
	for _, p := range d.Authors {
		fw.person("author", p)
	}
	fw.element("book-title", d.BookTitle)
	fw.nl()
	if len(d.Annotation) > 0 {
		fw.start("annotation")
		for _, p := range d.Annotation {
			fw.paragraph("p", p.Inline)
		}
		fw.end("annotation")
		fw.nl()
	}
	if d.Date != "" {
		fw.element("date", d.Date)
		fw.nl()
	}
	if d.CoverID != "" {
		fw.start("coverpage")
		fw.element("image", "", "l:href", "#"+d.CoverID)
		fw.end("coverpage")
		fw.nl()
	}
	fw.element("lang", d.Lang)
	fw.nl()
	for _, p := range d.Translators {
		fw.person("translator", p)
	}
	if d.Sequence != nil && strings.TrimSpace(d.Sequence.Name) != "" {
		attrs := []string{"name", d.Sequence.Name}
		if d.Sequence.Number > 0 {
			attrs = append(attrs, "number", strconv.Itoa(d.Sequence.Number))
		}
		fw.element("sequence", "", attrs...)
		fw.nl()
	}
	fw.end("title-info")
	fw.nl()
}

func (fw *fb2Writer) documentInfo(d *Description) {
	fw.start("document-info")
	fw.nl()
	fw.person("author", Person{Nickname: docAuthorNickname})
	if d.ProgramUsed != "" {
		fw.element("program-used", d.ProgramUsed)
		fw.nl()
	}
	day := d.DocDate.Format("2006-01-02")
	fw.element("date", day, "value", day)
	fw.nl()
	fw.element("id", d.DocID)
	fw.nl()
	fw.element("version", docVersion)
	fw.nl()
	fw.end("document-info")
	fw.nl()
}

func (fw *fb2Writer) publishInfo(d *Description) {
	if d.Publisher != "" || d.PublishYear != "" || d.ISBN != "" {
		fw.start("publish-info")
		fw.nl()
		if d.Publisher != "" {
			fw.element("publisher", d.Publisher)
			fw.nl()
		}
		if d.PublishYear != "" {
			fw.element("year", d.PublishYear)
			fw.nl()
		}
		if d.ISBN != "" {
			fw.element("isbn", d.ISBN)
			fw.nl()
		}
		fw.end("publish-info")
		fw.nl()
	}
}

// person writes an author or translator: the full form, or the
// nickname-only form when the person has nothing but a nickname. The full
// form needs first-name and last-name; a missing one is written as a single
// space (see requiredName).
func (fw *fb2Writer) person(name string, p Person) {
	fw.start(name)
	if p.First == "" && p.Middle == "" && p.Last == "" {
		fw.element("nickname", p.Nickname)
	} else {
		fw.element("first-name", requiredName(p.First))
		if p.Middle != "" {
			fw.element("middle-name", p.Middle)
		}
		fw.element("last-name", requiredName(p.Last))
		if p.Nickname != "" {
			fw.element("nickname", p.Nickname)
		}
	}
	fw.end(name)
	fw.nl()
}

// emptyName stands in for a required name part the person lacks.
const emptyName = " "

// requiredName returns a required name part, or one space for a missing
// one. The app's metadata parser collects first and last names in two
// lists and pairs them by position, and it records a value only when an
// element holds text: an empty <first-name/> leaves no slot, so the next
// author's first name would land on this one. A single space keeps the slot
// and reads back trimmed to nothing; the schema takes any string here.
func requiredName(part string) string {
	if part == "" {
		return emptyName
	}
	return part
}

func (fw *fb2Writer) title(t *Title) {
	fw.start("title")
	for _, p := range t.Paragraphs {
		fw.paragraph("p", p.Inline)
	}
	fw.end("title")
	fw.nl()
}

// section writes a section; its items must be all subsections or all blocks
// that open with a text block.
func (fw *fb2Writer) section(s *Section) {
	if s.ID != "" {
		fw.start("section", "id", s.ID)
	} else {
		fw.start("section")
	}
	fw.nl()
	if s.Title != nil {
		fw.title(s.Title)
	}
	for _, e := range s.Epigraphs {
		fw.epigraph(e)
	}
	subs := 0
	for _, n := range s.Items {
		if _, ok := n.(*Section); ok {
			subs++
		}
	}
	switch {
	case len(s.Items) == 0:
		if s.Title != nil || len(s.Epigraphs) > 0 {
			fw.failf("a section with a head has no content")
		}
	case subs == len(s.Items):
		for _, n := range s.Items {
			fw.section(n.(*Section))
		}
	case subs > 0:
		fw.failf("a section mixes subsections and blocks")
	default:
		if _, ok := s.Items[0].(*Image); ok {
			fw.failf("a section's content opens with an image")
		}
		fw.blocks(s.Items, inSection)
	}
	fw.end("section")
	fw.nl()
}

// blocks writes blocks the container allows and fails on any other.
func (fw *fb2Writer) blocks(items []Node, ctx blockContext) {
	for _, n := range items {
		if !allowedIn(ctx, n) {
			fw.failf("%T is not allowed here", n)
			return
		}
		switch v := n.(type) {
		case *Paragraph:
			fw.paragraph("p", v.Inline)
		case *Subtitle:
			fw.paragraph("subtitle", v.Inline)
		case *EmptyLine:
			fw.element("empty-line", "")
		case *Poem:
			fw.poem(v)
		case *Cite:
			fw.start("cite")
			fw.nl()
			fw.blocks(v.Items, inCite)
			for _, p := range v.TextAuthors {
				fw.paragraph("text-author", p.Inline)
			}
			fw.end("cite")
		case *Table:
			fw.table(v)
		case *Image:
			fw.element("image", "", "l:href", "#"+v.BinaryID)
		}
		fw.nl()
	}
}

func (fw *fb2Writer) epigraph(e *Epigraph) {
	fw.start("epigraph")
	fw.nl()
	fw.blocks(e.Items, inEpigraph)
	for _, p := range e.TextAuthors {
		fw.paragraph("text-author", p.Inline)
		fw.nl()
	}
	fw.end("epigraph")
	fw.nl()
}

func (fw *fb2Writer) poem(p *Poem) {
	if len(p.Stanzas) == 0 {
		fw.failf("a poem without stanzas")
		return
	}
	fw.start("poem")
	if p.Title != nil {
		fw.title(p.Title)
	}
	for _, e := range p.Epigraphs {
		fw.epigraph(e)
	}
	for _, st := range p.Stanzas {
		if len(st.Lines) == 0 && st.Title == nil {
			fw.failf("a stanza without lines or a title")
			return
		}
		fw.start("stanza")
		if st.Title != nil {
			fw.title(st.Title)
		}
		if len(st.Lines) == 0 {
			fw.element("v", "")
		}
		for _, line := range st.Lines {
			fw.paragraph("v", line)
		}
		fw.end("stanza")
		fw.nl()
	}
	for _, a := range p.TextAuthors {
		fw.paragraph("text-author", a.Inline)
		fw.nl()
	}
	if p.Date != "" {
		fw.element("date", p.Date)
	}
	fw.end("poem")
}

func (fw *fb2Writer) table(t *Table) {
	if len(t.Rows) == 0 {
		fw.failf("a table without rows")
		return
	}
	fw.start("table")
	for _, row := range t.Rows {
		if len(row) == 0 {
			fw.failf("a table row without cells")
			return
		}
		fw.start("tr")
		for _, c := range row {
			name := elTD
			if c.Header {
				name = elTH
			}
			var attrs []string
			if c.ColSpan > 1 {
				attrs = append(attrs, "colspan", strconv.Itoa(c.ColSpan))
			}
			if c.RowSpan > 1 {
				attrs = append(attrs, "rowspan", strconv.Itoa(c.RowSpan))
			}
			fw.start(name, attrs...)
			fw.inline(c.Inline, false)
			fw.end(name)
		}
		fw.end("tr")
	}
	fw.end("table")
}

// paragraph writes a pType element: p, subtitle, v or text-author.
func (fw *fb2Writer) paragraph(name string, in []Inline) {
	fw.start(name)
	fw.inline(in, false)
	fw.end(name)
}

// inline writes inline content. Inside a link the schema allows no further
// link, so a nested link is written as its text and formatting only.
func (fw *fb2Writer) inline(in []Inline, inLink bool) {
	for _, x := range in {
		switch x.Kind {
		case InlineText:
			fw.text(x.Text)
		case InlineStrong, InlineEmphasis, InlineStrikethrough, InlineSup, InlineSub, InlineCode:
			name := inlineElement[x.Kind]
			fw.start(name)
			fw.text(x.Text)
			fw.inline(x.Children, inLink)
			fw.end(name)
		case InlineLink, InlineNoteLink:
			if inLink {
				fw.text(x.Text)
				fw.inline(x.Children, true)
				continue
			}
			if x.Href == "" {
				fw.failf("a link without a target")
				return
			}
			if x.Kind == InlineNoteLink {
				fw.start("a", "l:href", x.Href, "type", "note")
			} else {
				fw.start("a", "l:href", x.Href)
			}
			fw.text(x.Text)
			fw.inline(x.Children, true)
			fw.end("a")
		case InlineImage:
			if !strings.HasPrefix(x.Href, "#") || len(x.Href) < 2 {
				fw.failf("an inline image without a binary")
				return
			}
			fw.element("image", "", "l:href", x.Href)
		default:
			fw.failf("unknown inline kind %d", x.Kind)
			return
		}
	}
}

// inlineElement names the FB2 element of each formatting kind.
var inlineElement = map[InlineKind]string{
	InlineStrong:        elStrong,
	InlineEmphasis:      fb2Emphasis,
	InlineStrikethrough: "strikethrough",
	InlineSup:           elSup,
	InlineSub:           elSub,
	InlineCode:          elCode,
}

// binary writes one binary, base64 in fixed-length lines.
func (fw *fb2Writer) binary(b Binary) {
	fw.start("binary", "id", b.ID, "content-type", b.ContentType)
	enc := base64.StdEncoding.EncodeToString(b.Data)
	var sb strings.Builder
	sb.Grow(len(enc) + len(enc)/base64LineLength + 1)
	for len(enc) > base64LineLength {
		sb.WriteString(enc[:base64LineLength])
		sb.WriteByte('\n')
		enc = enc[base64LineLength:]
	}
	sb.WriteString(enc)
	fw.text(sb.String())
	fw.end("binary")
	fw.nl()
}
