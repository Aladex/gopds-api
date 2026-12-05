package epub2fb2

// html.go holds the tolerant HTML parsing shared by the nav reader and the
// document reader, under the depth limit.

import (
	"bytes"
	"fmt"
	"strings"

	"golang.org/x/net/html"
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

// attr returns an attribute's value by its literal key.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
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
