package epub2fb2

// coverage.go checks that the book's text was carried over: the words of
// the EPUB's documents against the words of the FB2 as written.

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"

	"golang.org/x/net/html"
)

// maxMissingSample bounds the missing words a report lists.
const maxMissingSample = 20

// sourceTokens are the words of a document's body as a reader sees it:
// the text outside the skipped elements, split at block boundaries and line
// breaks, not at inline markup. It is read from the parsed tree, not from
// the converter's flow, so it checks the flow.
func sourceTokens(root *html.Node) []string {
	body := findBody(root)
	if body == nil {
		return nil
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data)
			case c.Type != html.ElementNode || skipElements[c.Data]:
			case c.Data == elBR || htmlBlockTags[c.Data]:
				b.WriteByte(' ')
				walk(c)
				b.WriteByte(' ')
			default:
				walk(c)
			}
		}
	}
	walk(body)
	return wordTokens(b.String())
}

// subtractTokens returns the tokens of from with each token of take
// removed once, in from's order.
func subtractTokens(from, take []string) []string {
	n := map[string]int{}
	for _, t := range take {
		n[t]++
	}
	out := make([]string, 0, len(from))
	for _, t := range from {
		if n[t] > 0 {
			n[t]--
			continue
		}
		out = append(out, t)
	}
	return out
}

// measureCoverage compares the source words, without those the report
// lists as dropped, with the written words that come from the source: a
// source word they lack, counted as often as it is short, is missing.
// dropped is the number of source words left out on purpose.
func measureCoverage(source []string, dropped int, written []string) Coverage {
	missing := subtractTokens(source, written)
	return Coverage{
		SourceWords:   len(source) + dropped,
		DroppedWords:  dropped,
		MissingWords:  len(missing),
		MissingSample: append([]string{}, missing[:min(len(missing), maxMissingSample)]...),
	}
}

// inlineFB2 are the FB2 elements the writer puts inside a line of text,
// an inline image among them: a word may run across them.
var inlineFB2 = func() map[string]bool {
	m := map[string]bool{elA: true, elImage: true}
	for _, e := range inlineElement {
		m[e] = true
	}
	return m
}()

// writtenTokens reads the words of a written FB2's bodies back from its
// bytes, joined across inline elements and split at every other one.
func writtenTokens(fb2 []byte) ([]string, error) {
	d := xml.NewDecoder(bytes.NewReader(fb2))
	var b strings.Builder
	depth := 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return wordTokens(b.String()), nil
		}
		if err != nil {
			return nil, err
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if depth > 0 || tok.Name.Local == elBody {
				depth++
			}
			if depth > 0 && !inlineFB2[tok.Name.Local] {
				b.WriteByte(' ')
			}
		case xml.EndElement:
			if depth > 0 && !inlineFB2[tok.Name.Local] {
				b.WriteByte(' ')
			}
			if depth > 0 {
				depth--
			}
		case xml.CharData:
			if depth > 0 {
				b.Write(tok)
			}
		}
	}
}

// bookText is the text of the main body and the notes body.
func bookText(b *Book) string {
	var sb strings.Builder
	for _, s := range b.Body {
		writeText(&sb, s)
	}
	writeText(&sb, b.NotesTitle)
	for _, s := range b.Notes {
		writeText(&sb, s)
	}
	return sb.String()
}

// countBook counts what the FB2 holds. Sections are those of the main body
// at every depth. Paragraphs are its text paragraphs, in cites and
// epigraphs too, but not titles, author lines, verse lines or table cells.
// Poems are counted in both bodies.
func countBook(b *Book) Counts {
	var c Counts
	var nodes func(ns []Node, main bool)
	var epigraphs func(es []*Epigraph, main bool)
	nodes = func(ns []Node, main bool) {
		for _, n := range ns {
			switch n := n.(type) {
			case *Section:
				if main {
					c.Sections++
				}
				epigraphs(n.Epigraphs, main)
				nodes(n.Items, main)
			case *Paragraph:
				if main {
					c.Paragraphs++
				}
			case *Epigraph:
				nodes(n.Items, main)
			case *Cite:
				nodes(n.Items, main)
			case *Poem:
				c.Poems++
				epigraphs(n.Epigraphs, main)
			}
		}
	}
	epigraphs = func(es []*Epigraph, main bool) {
		for _, e := range es {
			nodes(e.Items, main)
		}
	}
	for _, s := range b.Body {
		nodes([]Node{s}, true)
	}
	for _, s := range b.Notes {
		nodes([]Node{s}, false)
	}
	c.Notes = len(b.Notes)
	c.Images = len(b.Binaries)
	return c
}
