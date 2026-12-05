package epub2fb2

// read.go turns one spine document into a flow of headings and FB2
// blocks: the reading-order material the book structure is built from.

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

// noteResolver tells the document reader which links point at notes and
// which elements are note bodies, which belong to the notes and not to the
// text.
type noteResolver interface {
	NoteFor(docPath, href string) (noteID string, ok bool)
	IsNoteBody(n *html.Node) bool
}

// noNotes resolves nothing.
type noNotes struct{}

func (noNotes) NoteFor(string, string) (string, bool) { return "", false }
func (noNotes) IsNoteBody(*html.Node) bool            { return false }

// readContext is what reading a document needs from the conversion.
type readContext struct {
	Lim       Limits
	Notes     noteResolver
	Images    *imageStore
	Rep       *reportBuilder
	CoverPath string
	// Entry names the archive entry a reference reaches; every internal
	// reference is resolved through it before it is used as a key. Nil
	// resolves nothing.
	Entry entryFunc
}

// heading is a section boundary with its title. Level is the source level,
// 1 for h1 or a title class without a number; Part marks a part heading.
type heading struct {
	Level int
	Title *Title
	Part  bool
	// Words and LinkWords are the source words of the heading, and those
	// of them inside links into the book, as the document's counts hold
	// them.
	Words, LinkWords int
}

// flowItem is one step of a document's flow: a heading or a block. Anchors
// are the source ids ("path#id") found since the previous item; an item at
// the end of a document may carry anchors alone.
type flowItem struct {
	Heading *heading
	Node    Node
	Anchors []string
}

// docFlow is one spine document read: its flow and what the book
// structure needs to know of it. ImageOnly is the image path when the
// document holds one image and no words.
type docFlow struct {
	Path              string
	Linear            bool
	Items             []flowItem
	Words             int
	InternalLinkWords int
	ImageOnly         string
}

// readDocument reads one XHTML document under the document size and depth
// limits. Linear is true; the caller sets it from the spine.
func readDocument(path string, data []byte, rc *readContext) (docFlow, error) {
	root, err := parseDocument(path, data, rc.Lim)
	if err != nil {
		return docFlow{}, err
	}
	return readTree(path, root, rc)
}

// parseDocument decodes and parses one XHTML document under the document
// size and depth limits. The notes and the body are read from the same
// trees: notes are told apart from the body by their nodes.
func parseDocument(path string, data []byte, lim Limits) (*html.Node, error) {
	lim = lim.withDefaults()
	if int64(len(data)) > lim.MaxDocumentBytes {
		return nil, fmt.Errorf("%w: %s holds %d bytes, limit %d", ErrTooLarge, path, len(data), lim.MaxDocumentBytes)
	}
	root, err := parseHTMLLimited(decodeDocument(data), lim.MaxHTMLDepth)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return root, nil
}

// readTree reads a parsed document's body into its flow.
func readTree(path string, root *html.Node, rc *readContext) (docFlow, error) {
	if rc.Notes == nil {
		rc.Notes = noNotes{}
	}
	rd := newReader(path, rc, root)
	body := findBody(root)
	fs := &flowSink{rd: rd}
	if body != nil {
		rd.pushID(body)
		rd.blocks(body, fs)
	}
	fs.finish()
	if err := rc.Images.Err(); err != nil {
		return docFlow{}, err
	}
	f := docFlow{Path: path, Linear: true, Items: fs.items, Words: rd.words, InternalLinkWords: rd.linkWords}
	if rd.words == 0 && len(rd.images) == 1 {
		f.ImageOnly = rd.images[0]
	}
	return f, nil
}

// findBody returns the document's body element.
func findBody(root *html.Node) *html.Node {
	var found *html.Node
	walkElements(root, func(n *html.Node) bool {
		if found == nil && n.Data == elBody {
			found = n
		}
		return found == nil
	})
	return found
}

var (
	utf8BOM    = []byte{0xEF, 0xBB, 0xBF}
	utf16LEBOM = []byte{0xFF, 0xFE}
	utf16BEBOM = []byte{0xFE, 0xFF}
)

// charsetScanBytes is how far into a document its declared encoding is
// looked for.
const charsetScanBytes = 4096

var (
	prologEncodingRe = regexp.MustCompile(`^\s*<\?xml[^>]*?encoding\s*=\s*["']([^"']+)["']`)
	metaCharsetRe    = regexp.MustCompile(`(?i)<meta[^>]*?charset\s*=\s*["']?\s*([a-z0-9_.:\-]+)`)
)

// decodeDocument turns a document into UTF-8: a byte order mark decides
// first; bytes that are valid UTF-8 are read as UTF-8 whatever they declare,
// as the app's own charset stage does; otherwise the XML prolog's encoding,
// then a meta charset, names the charset. With none, the bytes are read as
// UTF-8.
func decodeDocument(data []byte) []byte {
	switch {
	case bytes.HasPrefix(data, utf8BOM):
		return data[len(utf8BOM):]
	case bytes.HasPrefix(data, utf16LEBOM), bytes.HasPrefix(data, utf16BEBOM):
		if out, err := parser.DecodeToUTF8(data); err == nil {
			return out
		}
		return data
	case utf8.Valid(data):
		return data
	}
	head := data[:min(len(data), charsetScanBytes)]
	label := ""
	if m := prologEncodingRe.FindSubmatch(head); m != nil {
		label = string(m[1])
	} else if m := metaCharsetRe.FindSubmatch(head); m != nil {
		label = string(m[1])
	}
	if label == "" {
		return data
	}
	r, err := converter.NewCharsetReader(label, bytes.NewReader(data))
	if err != nil {
		return data
	}
	out, err := io.ReadAll(r)
	if err != nil {
		return data
	}
	return out
}

// countWords counts the word tokens of s.
func countWords(s string) int {
	n, in := 0, false
	for _, r := range s {
		letter := unicode.IsLetter(r)
		if letter && !in {
			n++
		}
		in = letter
	}
	return n
}

// wordTokens returns the words of s, lower-cased: maximal runs of letters.
func wordTokens(s string) []string {
	var out []string
	start := -1
	for i, r := range s {
		switch {
		case unicode.IsLetter(r) && start < 0:
			start = i
		case !unicode.IsLetter(r) && start >= 0:
			out = append(out, strings.ToLower(s[start:i]))
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, strings.ToLower(s[start:]))
	}
	return out
}
