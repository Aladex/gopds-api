package converter

import (
	"strings"
	"unicode"
)

const titleParagraphSeparator = " / "

func canonicalTitleWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// TitleText returns the title in the one-line form used by navigation. Explicit
// blank lines have no navigation text. Title remains the fallback for documents
// built by callers rather than the parser.
func (s *FB2BodySection) TitleText() string {
	if s == nil {
		return ""
	}
	if s.TitleParagraphs == nil {
		return s.Title
	}
	lines := make([]string, 0, len(s.TitleParagraphs))
	for _, line := range s.TitleParagraphs {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, titleParagraphSeparator)
}

// TitleLines returns the ordered paragraphs to draw as a heading.
func (s *FB2BodySection) TitleLines() []string {
	if s == nil {
		return nil
	}
	if s.TitleParagraphs != nil {
		return s.TitleParagraphs
	}
	if s.Title == "" {
		return nil
	}
	return []string{s.Title}
}

func (s *FB2BodySection) appendTitleParagraph(text string) {
	s.TitleParagraphs = append(s.TitleParagraphs, text)
	s.Title = s.TitleText()
}

// document.go holds the shared semantic views and traversal of the parsed
// FB2 tree. Both the EPUB chapter builder and the preview chunker walk the
// document through these helpers, so they agree on what "the content" is.

// Paragraphs returns the section's own paragraphs in document order, skipping
// nested sections. It is a view over Content for callers that only care about
// text; callers that need the interleaved order of paragraphs and sections
// must read Content directly.
func (s *FB2BodySection) Paragraphs() []*FB2Paragraph {
	if s == nil {
		return nil
	}
	var out []*FB2Paragraph
	for _, item := range s.Content {
		if item != nil && item.Paragraph != nil {
			out = append(out, item.Paragraph)
		}
	}
	return out
}

// SubSections returns the section's nested sections in document order.
func (s *FB2BodySection) SubSections() []*FB2BodySection {
	if s == nil {
		return nil
	}
	var out []*FB2BodySection
	for _, item := range s.Content {
		if item != nil && item.Section != nil {
			out = append(out, item.Section)
		}
	}
	return out
}

// WalkSections visits every section in preorder (parent before children),
// passing its depth: top-level sections are depth 1.
func WalkSections(sections []*FB2BodySection, depth int, visit func(section *FB2BodySection, depth int)) {
	for _, section := range sections {
		if section == nil {
			continue
		}
		visit(section, depth)
		WalkSections(section.SubSections(), depth+1, visit)
	}
}
