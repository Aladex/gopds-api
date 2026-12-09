package uploadgate

import (
	"bytes"
	"fmt"
	"image"
	"sort"
	"strings"

	"gopds-api/internal/converter"
	"gopds-api/internal/epub2fb2"
)

type bookMapper struct {
	doc           *converter.FB2Document
	lim           Limits
	binaries      map[string]string
	ids           map[string]string
	sectionIDs    map[*converter.FB2BodySection]string
	noteIDs       map[string]bool
	droppedImages []DroppedImage
	sections      int
	notes         int
	totalPixels   int64
}

//nolint:gocritic // The immutable limits value is intentional.
func newBookMapper(doc *converter.FB2Document, lim Limits, _ map[string]bool) *bookMapper {
	return &bookMapper{
		doc: doc, lim: lim, binaries: map[string]string{}, ids: map[string]string{},
		sectionIDs: map[*converter.FB2BodySection]string{}, noteIDs: map[string]bool{},
	}
}

func (m *bookMapper) book() *epub2fb2.Book {
	m.indexSections(m.doc.Body, false)
	for _, note := range m.doc.Notes {
		m.indexSections(note, true)
	}
	binaries := m.reencodeBinaries()
	body := m.mapRoot(m.doc.Body)
	out := &epub2fb2.Book{Body: body, Binaries: binaries}
	var notesTitleLines []string
	for _, title := range m.doc.NotesBodyTitles {
		notesTitleLines = append(notesTitleLines, title.TitleParagraphs...)
	}
	if len(notesTitleLines) > 0 {
		out.NotesTitle = mapTitle(notesTitleLines)
	}
	for _, note := range m.doc.Notes {
		out.Notes = append(out.Notes, m.mapSection(note))
	}
	return out
}

func (m *bookMapper) indexSections(section *converter.FB2BodySection, notes bool) {
	if section == nil {
		return
	}
	if section != m.doc.Body || notes {
		if notes {
			m.notes++
			generated := fmt.Sprintf("note-%d", m.notes)
			m.sectionIDs[section] = generated
			m.noteIDs[generated] = true
			if section.ID != "" {
				m.ids[strings.ToLower(section.ID)] = generated
			}
		} else {
			m.sections++
			generated := fmt.Sprintf("sec-%d", m.sections)
			m.sectionIDs[section] = generated
			if section.ID != "" {
				m.ids[strings.ToLower(section.ID)] = generated
			}
		}
	}
	for _, item := range section.Content {
		if item.Section != nil {
			m.indexSections(item.Section, notes)
		}
	}
}

func (m *bookMapper) reencodeBinaries() []epub2fb2.Binary {
	ids := make([]string, 0, len(m.doc.Binary))
	for id := range m.doc.Binary {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]epub2fb2.Binary, 0, len(ids))
	for _, id := range ids {
		payload, mime, err := ReencodeImage(m.doc.Binary[id].Data, m.lim)
		if err != nil {
			m.dropImage(id, err)
			continue
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(payload))
		if err != nil {
			m.dropImage(id, err)
			continue
		}
		pixels := int64(cfg.Width) * int64(cfg.Height)
		if m.totalPixels+pixels > m.lim.MaxTotalPixels {
			m.dropImage(id, ErrTooLarge)
			continue
		}
		m.totalPixels += pixels
		ext := ".jpg"
		if mime == mimePNG {
			ext = ".png"
		}
		newID := fmt.Sprintf("img-%d%s", len(out)+1, ext)
		m.binaries[strings.ToLower(id)] = newID
		out = append(out, epub2fb2.Binary{ID: newID, ContentType: mime, Data: payload})
	}
	return out
}

func (m *bookMapper) dropImage(id string, err error) {
	m.droppedImages = append(m.droppedImages, DroppedImage{ID: id, Reason: err.Error()})
}

func (m *bookMapper) dropMissingImage(id string) {
	if _, exists := m.doc.Binary[id]; !exists {
		m.dropImage(id, ErrImageRefused)
	}
}

func (m *bookMapper) coverID(id string) string { return m.binaries[strings.ToLower(id)] }

func (m *bookMapper) mapRoot(root *converter.FB2BodySection) []*epub2fb2.Section {
	if root == nil {
		return nil
	}
	var out []*epub2fb2.Section
	var loose *epub2fb2.Section
	if len(root.TitleParagraphs) > 0 {
		loose = &epub2fb2.Section{Title: mapTitle(root.TitleParagraphs)}
	}
	flush := func() {
		if loose != nil {
			if len(loose.Items) == 0 && loose.Title != nil {
				loose.Items = []epub2fb2.Node{&epub2fb2.EmptyLine{}}
			}
			if len(loose.Items) > 0 {
				out = append(out, loose)
			}
		}
		loose = nil
	}
	for _, item := range root.Content {
		if item.Section != nil {
			flush()
			out = append(out, m.mapSection(item.Section))
			continue
		}
		if item.Paragraph != nil {
			if loose == nil {
				loose = &epub2fb2.Section{}
			}
			loose.Items = append(loose.Items, m.mapBlocks([]*converter.FB2Paragraph{item.Paragraph})...)
		}
	}
	flush()
	return out
}

func (m *bookMapper) mapSection(section *converter.FB2BodySection) *epub2fb2.Section {
	out := &epub2fb2.Section{ID: m.sectionIDs[section], Title: mapTitle(section.TitleParagraphs)}
	var paragraphs []*converter.FB2Paragraph
	flush := func() {
		if len(paragraphs) > 0 {
			out.Items = append(out.Items, m.mapBlocks(paragraphs)...)
			paragraphs = nil
		}
	}
	for _, item := range section.Content {
		if item.Section != nil {
			flush()
			out.Items = append(out.Items, m.mapSection(item.Section))
			continue
		}
		if item.Paragraph != nil {
			paragraphs = append(paragraphs, item.Paragraph)
		}
	}
	flush()
	if len(out.Items) == 0 && out.Title == nil {
		out.Items = []epub2fb2.Node{&epub2fb2.EmptyLine{}}
	}
	return out
}

func mapTitle(lines []string) *epub2fb2.Title {
	if len(lines) == 0 {
		return nil
	}
	title := &epub2fb2.Title{}
	for _, line := range lines {
		title.Paragraphs = append(title.Paragraphs, &epub2fb2.Paragraph{Inline: []epub2fb2.Inline{{Kind: epub2fb2.InlineText, Text: line}}})
	}
	return title
}

//nolint:gocyclo,funlen // Every supported block kind has an explicit mapping.
func (m *bookMapper) mapBlocks(paragraphs []*converter.FB2Paragraph) []epub2fb2.Node {
	var out []epub2fb2.Node
	for i := 0; i < len(paragraphs); {
		p := paragraphs[i]
		switch p.Kind {
		case converter.ParagraphKindPoem, converter.ParagraphKindPoemTitle, converter.ParagraphKindPoemLine, converter.ParagraphKindPoemBreak:
			poem := &epub2fb2.Poem{}
			stanza := &epub2fb2.Stanza{}
			for i < len(paragraphs) {
				p = paragraphs[i]
				if !isPoemKind(p.Kind) {
					break
				}
				switch p.Kind {
				case converter.ParagraphKindPoemTitle:
					if poem.Title == nil {
						poem.Title = &epub2fb2.Title{}
					}
					poem.Title.Paragraphs = append(poem.Title.Paragraphs, &epub2fb2.Paragraph{Inline: m.mapInline(p.Content, p.Text)})
				case converter.ParagraphKindPoemBreak:
					if len(stanza.Lines) > 0 {
						poem.Stanzas = append(poem.Stanzas, stanza)
						stanza = &epub2fb2.Stanza{}
					}
				default:
					stanza.Lines = append(stanza.Lines, m.mapInline(p.Content, p.Text))
				}
				i++
			}
			if len(stanza.Lines) > 0 {
				poem.Stanzas = append(poem.Stanzas, stanza)
			}
			if len(poem.Stanzas) > 0 {
				out = append(out, poem)
			}
			continue
		case converter.ParagraphKindEmptyLine:
			out = append(out, &epub2fb2.EmptyLine{})
		case converter.ParagraphKindSubtitle:
			out = append(out, &epub2fb2.Subtitle{Inline: m.mapInline(p.Content, p.Text)})
		case converter.ParagraphKindTable:
			out = append(out, m.mapTable(p.Table))
		case converter.ParagraphKindImage:
			if blockImage := m.mapBlockImage(p); blockImage != nil {
				out = append(out, blockImage)
			}
		case converter.ParagraphKindCite:
			out = append(out, &epub2fb2.Cite{Items: []epub2fb2.Node{&epub2fb2.Paragraph{Inline: m.mapInline(p.Content, p.Text)}}})
		case converter.ParagraphKindEpigraph:
			out = append(out, &epub2fb2.Epigraph{Items: []epub2fb2.Node{&epub2fb2.Paragraph{Inline: m.mapInline(p.Content, p.Text)}}})
		default:
			out = append(out, &epub2fb2.Paragraph{Inline: m.mapInline(p.Content, p.Text)})
		}
		i++
	}
	return out
}

func isPoemKind(kind string) bool {
	switch kind {
	case converter.ParagraphKindPoem, converter.ParagraphKindPoemTitle,
		converter.ParagraphKindPoemLine, converter.ParagraphKindPoemBreak:
		return true
	default:
		return false
	}
}

func (m *bookMapper) mapTable(table *converter.FB2Table) epub2fb2.Node {
	if table == nil {
		return &epub2fb2.EmptyLine{}
	}
	out := &epub2fb2.Table{}
	for _, row := range table.Rows {
		var cells []epub2fb2.TableCell
		for _, cell := range row {
			cells = append(cells, epub2fb2.TableCell{Header: cell.Header, Inline: m.mapInline(cell.Content, cell.Text)})
		}
		if len(cells) > 0 {
			out.Rows = append(out.Rows, cells)
		}
	}
	if len(out.Rows) == 0 {
		return &epub2fb2.EmptyLine{}
	}
	return out
}

func (m *bookMapper) mapBlockImage(p *converter.FB2Paragraph) *epub2fb2.Image {
	for _, inline := range p.Content {
		if inline.Type == converter.InlineTypeImage {
			id := m.binaries[referenceID(inline.Attrs[attrHref])]
			if id != "" {
				return &epub2fb2.Image{BinaryID: id}
			}
			m.dropMissingImage(referenceID(inline.Attrs[attrHref]))
		}
	}
	return nil
}

//nolint:gocyclo,funlen // Every supported inline kind has an explicit mapping.
func (m *bookMapper) mapInline(elements []*converter.FB2InlineElement, fallback string) []epub2fb2.Inline {
	if len(elements) == 0 && fallback != "" {
		return []epub2fb2.Inline{{Kind: epub2fb2.InlineText, Text: fallback}}
	}
	var out []epub2fb2.Inline
	for _, el := range elements {
		if el == nil {
			continue
		}
		x := epub2fb2.Inline{Children: m.mapInline(el.Children, "")}
		switch el.Type {
		case converter.InlineTypeText:
			x.Kind, x.Text = epub2fb2.InlineText, el.Content
		case converter.InlineTypeStrong:
			x.Kind = epub2fb2.InlineStrong
		case converter.InlineTypeEmphasis:
			x.Kind = epub2fb2.InlineEmphasis
		case converter.InlineTypeCode:
			x.Kind = epub2fb2.InlineCode
		case converter.InlineTypeSup:
			x.Kind = epub2fb2.InlineSup
		case converter.InlineTypeSub:
			x.Kind = epub2fb2.InlineSub
		case converter.InlineTypeBreak:
			x.Kind, x.Text = epub2fb2.InlineText, "\n"
		case converter.InlineTypeImage:
			id := m.binaries[referenceID(el.Attrs[attrHref])]
			if id == "" {
				m.dropMissingImage(referenceID(el.Attrs[attrHref]))
				continue
			}
			x.Kind, x.Href = epub2fb2.InlineImage, "#"+id
		case converter.InlineTypeLink:
			href := strings.TrimSpace(el.Attrs[attrHref])
			if strings.HasPrefix(href, "#") {
				target := m.ids[strings.ToLower(strings.TrimPrefix(href, "#"))]
				if target == "" {
					out = append(out, plainInline(el)...)
					continue
				}
				x.Kind, x.Href = epub2fb2.InlineLink, "#"+target
				if m.noteIDs[target] {
					x.Kind = epub2fb2.InlineNoteLink
				}
			} else {
				lower := strings.ToLower(href)
				external := strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:") ||
					strings.HasPrefix(lower, "mailto:")
				if !external || len(href) > 2048 {
					out = append(out, plainInline(el)...)
					continue
				}
				x.Kind, x.Href = epub2fb2.InlineLink, href
			}
		default:
			out = append(out, plainInline(el)...)
			continue
		}
		out = append(out, x)
	}
	return out
}

func plainInline(el *converter.FB2InlineElement) []epub2fb2.Inline {
	if el == nil {
		return nil
	}
	var out []epub2fb2.Inline
	if el.Type == converter.InlineTypeText && el.Content != "" {
		out = append(out, epub2fb2.Inline{Kind: epub2fb2.InlineText, Text: el.Content})
	}
	for _, child := range el.Children {
		out = append(out, plainInline(child)...)
	}
	return out
}

func referenceID(href string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(href), "#"))
}
