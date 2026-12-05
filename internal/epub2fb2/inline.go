package epub2fb2

// inline.go maps inline markup to FB2 inline content, line by line.

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// lineBuilder collects inline content into lines. Formatting may span a
// line break: the open formatting closes at the break and opens again on
// the next line, so every line is well-formed on its own.
type lineBuilder struct {
	frames []frame
	lines  [][]Inline
}

type frame struct {
	kind  InlineKind
	href  string
	items []Inline
}

func newLineBuilder() *lineBuilder {
	return &lineBuilder{frames: []frame{{kind: InlineText}}}
}

func (lb *lineBuilder) top() *frame { return &lb.frames[len(lb.frames)-1] }

func (lb *lineBuilder) text(s string) {
	lb.top().items = append(lb.top().items, Inline{Kind: InlineText, Text: s})
}

func (lb *lineBuilder) add(in Inline) { lb.top().items = append(lb.top().items, in) }

func (lb *lineBuilder) open(kind InlineKind, href string) {
	lb.frames = append(lb.frames, frame{kind: kind, href: href})
}

func (lb *lineBuilder) close() {
	f := lb.frames[len(lb.frames)-1]
	lb.frames = lb.frames[:len(lb.frames)-1]
	if len(f.items) > 0 {
		lb.add(Inline{Kind: f.kind, Href: f.href, Children: f.items})
	}
}

// split ends the current line. A hard split (a br) records the line even
// when it is blank, so two breaks in a row leave a blank line between; a
// soft split (a block boundary inside inline content) records only a line
// with content.
func (lb *lineBuilder) split(hard bool) {
	line := lb.current()
	if hard || !isBlank(line) {
		lb.lines = append(lb.lines, line)
	}
	for i := range lb.frames {
		lb.frames[i].items = nil
	}
}

// current wraps the open frames' content into one line.
func (lb *lineBuilder) current() []Inline {
	var acc []Inline
	for i := len(lb.frames) - 1; i >= 1; i-- {
		items := append(append([]Inline{}, lb.frames[i].items...), acc...)
		acc = nil
		if len(items) > 0 {
			acc = []Inline{{Kind: lb.frames[i].kind, Href: lb.frames[i].href, Children: items}}
		}
	}
	return append(append([]Inline{}, lb.frames[0].items...), acc...)
}

// finish returns the lines, each normalized; a blank last line is left out.
func (lb *lineBuilder) finish() [][]Inline {
	lb.split(false)
	out := make([][]Inline, 0, len(lb.lines))
	for _, l := range lb.lines {
		out = append(out, normalizeLine(l))
	}
	return out
}

// isASCIISpace reports the whitespace HTML collapses; the no-break space
// and the other Unicode spaces are text.
func isASCIISpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f'
}

// normalizeLine collapses whitespace runs to one space across inline
// boundaries, trims the line's ends and drops what is left empty.
func normalizeLine(in []Inline) []Inline {
	prevSpace := true
	out := collapseSpace(hoistSpaces(in), &prevSpace)
	trimEnd(out)
	return prune(out)
}

// hoistSpaces moves whitespace at the edges of formatting out of it, so
// «a<i> b </i>c» reads «a <i>b</i> c».
func hoistSpaces(in []Inline) []Inline {
	out := make([]Inline, 0, len(in))
	for _, x := range in {
		if x.Kind == InlineText || x.Kind == InlineImage {
			out = append(out, x)
			continue
		}
		x.Children = hoistSpaces(x.Children)
		lead, trail := "", ""
		if n := len(x.Children); n > 0 {
			if first := &x.Children[0]; first.Kind == InlineText {
				rest := strings.TrimLeftFunc(first.Text, isASCIISpace)
				lead, first.Text = first.Text[:len(first.Text)-len(rest)], rest
			}
			if last := &x.Children[n-1]; last.Kind == InlineText {
				rest := strings.TrimRightFunc(last.Text, isASCIISpace)
				trail, last.Text = last.Text[len(rest):], rest
			}
		}
		if lead != "" {
			out = append(out, Inline{Kind: InlineText, Text: lead})
		}
		out = append(out, x)
		if trail != "" {
			out = append(out, Inline{Kind: InlineText, Text: trail})
		}
	}
	return out
}

func collapseSpace(in []Inline, prevSpace *bool) []Inline {
	out := make([]Inline, len(in))
	for i, x := range in {
		if x.Kind == InlineText {
			var b strings.Builder
			for _, r := range x.Text {
				if isASCIISpace(r) {
					if !*prevSpace {
						b.WriteByte(' ')
						*prevSpace = true
					}
					continue
				}
				b.WriteRune(r)
				*prevSpace = false
			}
			x.Text = b.String()
		} else if x.Kind == InlineImage {
			*prevSpace = false
		} else {
			x.Children = collapseSpace(x.Children, prevSpace)
		}
		out[i] = x
	}
	return out
}

// trimEnd removes the trailing space of the last text in the line; it
// reports whether it reached content.
func trimEnd(in []Inline) bool {
	for i := len(in) - 1; i >= 0; i-- {
		x := &in[i]
		if x.Kind == InlineImage {
			return true
		}
		if x.Kind == InlineText {
			x.Text = strings.TrimSuffix(x.Text, " ")
			if x.Text != "" {
				return true
			}
			continue
		}
		if trimEnd(x.Children) {
			return true
		}
	}
	return false
}

// prune drops empty texts and formatting left without content.
func prune(in []Inline) []Inline {
	out := in[:0]
	for _, x := range in {
		if x.Kind == InlineText && x.Text == "" {
			continue
		}
		if x.Kind != InlineText && x.Kind != InlineImage {
			x.Children = prune(x.Children)
			if len(x.Children) == 0 {
				continue
			}
		}
		out = append(out, x)
	}
	return out
}

// isBlank reports whether a line holds neither visible text nor an image.
func isBlank(in []Inline) bool {
	for _, x := range in {
		if x.Kind == InlineImage {
			return false
		}
		if x.Kind == InlineText && strings.TrimFunc(x.Text, unicode.IsSpace) != "" {
			return false
		}
		if x.Kind != InlineText && !isBlank(x.Children) {
			return false
		}
	}
	return true
}

// plainText is the text of inline content.
func plainText(in []Inline) string {
	var b strings.Builder
	for _, x := range in {
		b.WriteString(x.Text)
		b.WriteString(plainText(x.Children))
	}
	return b.String()
}

// joinLines makes one line of several, a space between them.
func joinLines(lines [][]Inline) []Inline {
	var out []Inline
	for _, l := range lines {
		if isBlank(l) {
			continue
		}
		if len(out) > 0 {
			out = append(out, Inline{Kind: InlineText, Text: " "})
		}
		out = append(out, l...)
	}
	return normalizeLine(out)
}

// speechDashSpace turns the en space typesetters put after the dash that
// opens direct speech into a no-break space.
var speechDashSpace = strings.NewReplacer("— ", "— ", "– ", "– ")

// Inline elements by the FB2 formatting they stand for.
var inlineTags = map[string]InlineKind{
	elEm: InlineEmphasis, elI: InlineEmphasis, elCite: InlineEmphasis, elVar: InlineEmphasis, elDfn: InlineEmphasis,
	elB: InlineStrong, elStrong: InlineStrong,
	elS: InlineStrikethrough, elDel: InlineStrikethrough, elStrike: InlineStrikethrough,
	elSup: InlineSup, elSub: InlineSub,
	elCode: InlineCode, elTT: InlineCode, elKbd: InlineCode, elSamp: InlineCode,
}

// Class names that mean italic or bold.
var (
	italicClasses = map[string]bool{"italic": true, elI: true, elEm: true, "emphasis": true, "italics": true}
	boldClasses   = map[string]bool{"bold": true, elB: true, elStrong: true}
)

var (
	italicStyleRe = regexp.MustCompile(`(?i)font-style\s*:\s*(italic|oblique)`)
	boldStyleRe   = regexp.MustCompile(`(?i)font-weight\s*:\s*(bold|bolder|[6-9]00)`)
)

// formatting returns the FB2 formatting an inline element stands for: by
// its tag, else by an italic or bold class or style.
func formatting(n *html.Node) (InlineKind, bool) {
	if k, ok := inlineTags[n.Data]; ok {
		return k, true
	}
	for _, c := range classes(n) {
		switch {
		case italicClasses[c]:
			return InlineEmphasis, true
		case boldClasses[c]:
			return InlineStrong, true
		}
	}
	style := attr(n, "style")
	switch {
	case italicStyleRe.MatchString(style):
		return InlineEmphasis, true
	case boldStyleRe.MatchString(style):
		return InlineStrong, true
	}
	return InlineText, false
}

// inline maps a node into the line builder.
func (rd *reader) inline(n *html.Node, lb *lineBuilder) {
	if n.Type == html.TextNode {
		rd.countText(n.Data)
		lb.text(speechDashSpace.Replace(n.Data))
		return
	}
	if n.Type != html.ElementNode {
		return
	}
	if skipElements[n.Data] || rd.rc.Notes.IsNoteBody(n) {
		return
	}
	rd.pushID(n)
	switch {
	case n.Data == elBR:
		lb.split(true)
	case n.Data == elImg:
		if id, ok := rd.image(attr(n, "src")); ok {
			lb.add(Inline{Kind: InlineImage, Href: "#" + id})
		}
	case n.Data == elA:
		rd.link(n, lb)
	case htmlBlockTags[n.Data] || rd.hasBlock[n]:
		lb.split(false)
		rd.inlineChildren(n, lb)
		lb.split(false)
	default:
		if k, ok := formatting(n); ok {
			lb.open(k, "")
			rd.inlineChildren(n, lb)
			lb.close()
			return
		}
		rd.inlineChildren(n, lb)
	}
}

func (rd *reader) inlineChildren(n *html.Node, lb *lineBuilder) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		rd.inline(c, lb)
	}
}

// link maps an a element: a note reference becomes a note link, an http(s)
// link an external link; any other link is its text. The words of links
// inside the book are counted, to spot contents pages.
func (rd *reader) link(n *html.Node, lb *lineBuilder) {
	href := strings.TrimSpace(attr(n, "href"))
	if href == "" {
		rd.inlineChildren(n, lb)
		return
	}
	if id, ok := rd.rc.Notes.NoteFor(rd.path, href); ok {
		lb.open(InlineNoteLink, "#"+id)
		rd.inlineChildren(n, lb)
		lb.close()
		return
	}
	_, _, external, err := resolveEntry(rd.path, href, rd.rc.Entry)
	switch {
	case external && isWebURL(href):
		lb.open(InlineLink, href)
		rd.inlineChildren(n, lb)
		lb.close()
	case external || err != nil:
		rd.inlineChildren(n, lb)
	default:
		rd.linkDepth++
		rd.inlineChildren(n, lb)
		rd.linkDepth--
	}
}

// isWebURL reports whether href is an http or https URL.
func isWebURL(href string) bool {
	l := strings.ToLower(href)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// lines maps nodes into normalized lines.
func (rd *reader) lines(nodes []*html.Node) [][]Inline {
	lb := newLineBuilder()
	for _, n := range nodes {
		rd.inline(n, lb)
	}
	return lb.finish()
}

// childLines maps an element's children into normalized lines.
func (rd *reader) childLines(n *html.Node) [][]Inline {
	return rd.lines(children(n))
}

// children lists a node's children.
func children(n *html.Node) []*html.Node {
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, c)
	}
	return out
}
