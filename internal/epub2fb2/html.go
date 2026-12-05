package epub2fb2

// html.go holds the tolerant HTML parsing shared by the nav reader and the
// document reader, under the depth limit.

import (
	"bytes"
	"fmt"
	"strings"

	"golang.org/x/net/html"
)

// HTML element and attribute names the document reader acts on. FB2 uses
// some of the same names (strong, sup, sub, code, td, th) and the writer
// shares them.
const (
	elDiv        = "div"
	elBlockquote = "blockquote"
	elCaption    = "caption"
	elAside      = "aside"
	elMain       = "main"
	elSVG        = "svg"
	elDir        = "dir"
	elMenu       = "menu"
	elCite       = "cite"
	elImg        = "img"
	elImage      = "image"
	elStrong     = "strong"
	elEm         = "em"
	elDel        = "del"
	elSub        = "sub"
	elSup        = "sup"
	elCode       = "code"
	elTD         = "td"
	elTH         = "th"
	elDD         = "dd"
	elDT         = "dt"
	elNav        = "nav"
	elP          = "p"
	elPre        = "pre"
	elTable      = "table"
	elHR         = "hr"
	elA          = "a"
	elB          = "b"
	elI          = "i"
	elS          = "s"
	elTT         = "tt"
	elKbd        = "kbd"
	elSamp       = "samp"
	elVar        = "var"
	elDfn        = "dfn"
	elStrike     = "strike"
	elTHead      = "thead"
	elTBody      = "tbody"
	elTFoot      = "tfoot"
	elDL         = "dl"
	elSection    = "section"
	elBody       = "body"
	elFigure     = "figure"
	elFigcaption = "figcaption"
	elArticle    = "article"
	elHeader     = "header"
	elFooter     = "footer"
	elAddress    = "address"
	elCenter     = "center"
	elDetails    = "details"
	elSummary    = "summary"
	elFieldset   = "fieldset"
	elLegend     = "legend"
	elForm       = "form"
	elHgroup     = "hgroup"
	elH1         = "h1"
	elH2         = "h2"
	elH3         = "h3"
	elH4         = "h4"
	elH5         = "h5"
	elH6         = "h6"
	attrID       = "id"
	attrName     = "name"
)

// parserStackError is how x/net/html reports its own refusal of a document
// whose open-element stack passes 512.
const parserStackError = "open stack of elements"

// parseHTMLLimited parses markup with the tolerant HTML parser, after
// turning a declared encoding into UTF-8 when it can, and refuses, with ErrTooLarge, a tree deeper than maxDepth elements.
//
// Depth is measured on the tree the parser built, not on tags: the tree
// builder opens an element for a self-closing <div/> and ignores an end tag
// that matches nothing, so counting tags understates the depth. The parser
// itself refuses an open-element stack over 512, so its tree is bounded
// before it is measured; that refusal is ErrTooLarge as well.
func parseHTMLLimited(data []byte, maxDepth int) (*html.Node, error) {
	if utf8Data, decErr := decodeXMLDoc(data); decErr == nil {
		data = utf8Data
	}
	root, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		if strings.Contains(err.Error(), parserStackError) {
			return nil, fmt.Errorf("%w: elements nest deeper than the HTML parser allows: %v", ErrTooLarge, err)
		}
		return nil, fmt.Errorf("%w: %v", ErrNotEPUB, err)
	}
	if depth := domDepth(root); depth > maxDepth {
		return nil, fmt.Errorf("%w: elements nest %d deep, limit %d", ErrTooLarge, depth, maxDepth)
	}
	return root, nil
}

// domDepth returns the deepest element nesting of a parsed tree, walking it
// with an explicit stack so a deep tree cannot exhaust the goroutine stack.
func domDepth(root *html.Node) int {
	type frame struct {
		n     *html.Node
		depth int
	}
	deepest := 0
	stack := []frame{{root, 0}}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		depth := f.depth
		if f.n.Type == html.ElementNode {
			depth++
		}
		deepest = max(deepest, depth)
		for c := f.n.FirstChild; c != nil; c = c.NextSibling {
			stack = append(stack, frame{c, depth})
		}
	}
	return deepest
}

// walkElements visits element nodes in document order; visit returns false
// to skip a node's children. Callers walk only trees parseHTMLLimited
// accepted, so the recursion is bounded by the depth limit.
func walkElements(n *html.Node, visit func(*html.Node) bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if visit(c) {
			walkElements(c, visit)
		}
	}
}

// walkVisible is walkElements over the part of the tree that becomes book
// text: it never enters an element the reader skips (script, style,
// template…). Ids, note references, note targets and extents are all
// looked for with it, so hidden markup takes part in none of them.
func walkVisible(n *html.Node, visit func(*html.Node) bool) {
	walkElements(n, func(c *html.Node) bool {
		return !skipElements[c.Data] && visit(c)
	})
}

// attr returns an attribute's value by its literal key.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// visibleText returns the text under n that becomes book text: the text
// of skipped elements is left out.
func visibleText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data)
			case c.Type == html.ElementNode && !skipElements[c.Data]:
				walk(c)
			}
		}
	}
	walk(n)
	return b.String()
}

// textOf returns all text under n.
func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
