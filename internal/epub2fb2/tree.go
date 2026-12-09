// Package epub2fb2 converts EPUB 2 and EPUB 3 books into FictionBook 2.0.
//
// The converter builds its own document tree, which mirrors FB2 elements one
// to one, and serializes that tree. The shared internal/converter model is
// only used on the checking side.
package epub2fb2

import "time"

// Book is a whole FB2 document: the description, the main body, the notes
// body and the binaries.
type Book struct {
	Description Description
	Body        []*Section
	NotesTitle  *Title
	Notes       []*Section
	Binaries    []Binary
}

// Description holds what the writer puts into title-info, publish-info and
// document-info.
type Description struct {
	Genres      []string
	Authors     []Person
	Translators []Person
	BookTitle   string
	Annotation  []*Paragraph
	Date        string
	Lang        string
	Sequence    *Sequence
	CoverID     string
	Publisher   string
	PublishYear string
	ISBN        string
	DocID       string
	ProgramUsed string
	DocDate     time.Time
}

// Person is an FB2 author or translator. A person with only a nickname is
// written in the nickname-only form.
type Person struct {
	First, Middle, Last, Nickname string
}

// Sequence is a book series; Number 0 means the book has no number in it.
type Sequence struct {
	Name   string
	Number int
}

// Binary is an image carried at the end of the document.
type Binary struct {
	ID, ContentType string
	Data            []byte
}

// Node is a block of the tree.
type Node interface{ fb2Node() }

// Section is an FB2 section. Before Shape, Items may mix subsections, blocks
// and epigraphs in source order; after it, Items is either all subsections or
// all blocks, as the schema demands.
type Section struct {
	ID        string
	Title     *Title
	Epigraphs []*Epigraph
	Items     []Node
}

// Title is a section, poem or notes-body title.
type Title struct {
	Paragraphs []*Paragraph
}

// Paragraph is a paragraph of inline content.
type Paragraph struct {
	Inline []Inline
}

// Subtitle is a subtitle line inside a section, cite or poem.
type Subtitle struct {
	Inline []Inline
}

// EmptyLine is a vertical gap: a scene break or an empty source paragraph.
type EmptyLine struct{}

// Epigraph holds paragraphs, poems, cites and empty lines, then the lines
// naming its author.
type Epigraph struct {
	Items       []Node
	TextAuthors []*Paragraph
}

// Cite is a quotation block with optional author lines.
type Cite struct {
	Items       []Node
	TextAuthors []*Paragraph
}

// Poem is verse: an optional title and epigraphs, stanzas of lines, author
// lines and a date.
type Poem struct {
	Title       *Title
	Epigraphs   []*Epigraph
	Stanzas     []*Stanza
	TextAuthors []*Paragraph
	Date        string
}

// Stanza is a group of verse lines with an optional title.
type Stanza struct {
	Title *Title
	Lines [][]Inline
}

// Table is a table of inline cells.
type Table struct {
	Rows [][]TableCell
}

// TableCell is one cell; a span of 0 or 1 is written without the attribute.
type TableCell struct {
	Header           bool
	ColSpan, RowSpan int
	Inline           []Inline
}

// Image is a block image pointing at a binary.
type Image struct {
	BinaryID string
}

func (*Section) fb2Node()   {}
func (*Paragraph) fb2Node() {}
func (*Subtitle) fb2Node()  {}
func (*EmptyLine) fb2Node() {}
func (*Epigraph) fb2Node()  {}
func (*Cite) fb2Node()      {}
func (*Poem) fb2Node()      {}
func (*Table) fb2Node()     {}
func (*Image) fb2Node()     {}

// InlineKind is the kind of an inline element.
type InlineKind int

// Inline kinds. Text carries its words in Text; every other kind writes its
// Text first and then its Children.
const (
	InlineText InlineKind = iota
	InlineStrong
	InlineEmphasis
	InlineStrikethrough
	InlineSup
	InlineSub
	InlineCode
	InlineLink
	InlineNoteLink
	InlineImage
)

// Inline is a piece of inline content. Href is the external URL of a Link,
// "#note-N" for a NoteLink and "#<binary id>" for an Image.
type Inline struct {
	Kind     InlineKind
	Text     string
	Href     string
	Children []Inline
}
