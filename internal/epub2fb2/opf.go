package epub2fb2

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopds-api/internal/parser"
)

// eventOriginalPublication is the dc:date event that names the work's
// first publication rather than this file's.
const eventOriginalPublication = "original-publication"

// opfMeta is the package metadata as the OPF states it, before any mapping
// to FB2. Dates are this file's publication dates; OriginalDates are the
// work's, when the OPF marks one as its original publication.
type opfMeta struct {
	Titles                 []string
	Creators, Contributors []opfCreator
	Languages              []string
	Description            string
	Subjects               []string
	Dates                  []string
	OriginalDates          []string
	Publisher              string
	Identifiers            []opfIdentifier
	Series, SeriesIndex    string
}

// opfCreator is a dc:creator or dc:contributor with its EPUB 2 attributes or
// EPUB 3 refinements.
type opfCreator struct {
	Name, FileAs, Role string
}

// opfIdentifier is a dc:identifier and its scheme, when one is given.
type opfIdentifier struct {
	Scheme, Value string
}

// opfDoc is everything read from the OPF: metadata plus the raw manifest,
// spine and guide, with hrefs not yet resolved.
type opfDoc struct {
	Version     string
	Meta        opfMeta
	CoverID     string
	FixedLayout bool
	Items       []opfItem
	SpineTOC    string
	Itemrefs    []opfItemref
	Guide       []opfReference
}

type opfItem struct {
	ID, Href, MediaType, Properties string
}

type opfItemref struct {
	IDRef  string
	Linear bool
}

type opfReference struct {
	Type, Href string
}

// opfRecord is one metadata element with its attributes by local name.
type opfRecord struct {
	Name  string
	Attrs map[string]string
	Text  string
}

// refinement is an EPUB 3 <meta refines="#id" property="…">.
type refinement struct {
	Property, Scheme, Value string
}

// newXMLDecoder returns a lenient decoder that expands no entities: the
// internal DTD subset is never read, and an undefined entity stays as text.
func newXMLDecoder(data []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.Entity = nil
	// The content is UTF-8 by now; parser.DecodeToUTF8 also rewrote the
	// declaration, so this is only reached by an odd label it kept.
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return dec
}

// decodeXMLDoc turns a package-level XML file into UTF-8.
func decodeXMLDoc(data []byte) ([]byte, error) {
	out, err := parser.DecodeToUTF8(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotEPUB, err)
	}
	return out, nil
}

// OPF element names the reader acts on.
const (
	elPackage    = "package"
	elMetadata   = "metadata"
	elManifest   = "manifest"
	elSpine      = "spine"
	elGuide      = "guide"
	elMeta       = "meta"
	elCreator    = "creator"
	elDate       = "date"
	elPublisher  = "publisher"
	elIdentifier = "identifier"
)

// opfParser walks the package document's tokens.
type opfParser struct {
	doc        *opfDoc
	records    []opfRecord
	section    string // metadata, manifest, spine or guide
	cur        *opfRecord
	sawPackage bool
}

// parseOPF reads the package document.
func parseOPF(data []byte) (*opfDoc, error) {
	data, err := decodeXMLDoc(data)
	if err != nil {
		return nil, err
	}
	op := &opfParser{doc: &opfDoc{}}
	dec := newXMLDecoder(data)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: package document: %v", ErrNotEPUB, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			op.start(t.Name.Local, attrMap(t.Attr))
		case xml.CharData:
			if op.cur != nil {
				op.cur.Text += string(t)
			}
		case xml.EndElement:
			op.end(t.Name.Local)
		}
	}
	if !op.sawPackage {
		return nil, fmt.Errorf("%w: no package element", ErrNotEPUB)
	}
	readMetadata(op.doc, op.records)
	return op.doc, nil
}

func (op *opfParser) start(name string, attrs map[string]string) {
	doc := op.doc
	switch {
	case name == elPackage:
		op.sawPackage = true
		doc.Version = strings.TrimSpace(attrs["version"])
	case name == elMetadata || name == elManifest || name == elSpine || name == elGuide:
		op.section = name
		if name == elSpine {
			doc.SpineTOC = attrs["toc"]
		}
	case op.section == elMetadata:
		op.metadataStart(name, attrs)
	case op.section == elManifest && name == "item":
		doc.Items = append(doc.Items, opfItem{
			ID: attrs["id"], Href: attrs["href"], MediaType: strings.ToLower(strings.TrimSpace(attrs["media-type"])),
			Properties: attrs["properties"],
		})
	case op.section == elSpine && name == "itemref":
		doc.Itemrefs = append(doc.Itemrefs, opfItemref{
			IDRef: strings.TrimSpace(attrs["idref"]), Linear: strings.TrimSpace(attrs["linear"]) != "no",
		})
	case op.section == elGuide && name == "reference":
		doc.Guide = append(doc.Guide, opfReference{Type: strings.ToLower(strings.TrimSpace(attrs["type"])), Href: attrs["href"]})
	}
}

// metadataStart opens a metadata record. dc-metadata and x-metadata are
// OEB 1.2 wrappers around the elements that matter.
func (op *opfParser) metadataStart(name string, attrs map[string]string) {
	if op.cur == nil && name != "dc-metadata" && name != "x-metadata" {
		op.cur = &opfRecord{Name: name, Attrs: attrs}
	}
}

func (op *opfParser) end(name string) {
	switch {
	case op.cur != nil && name == op.cur.Name:
		op.records = append(op.records, *op.cur)
		op.cur = nil
	case name == op.section:
		op.section = ""
	}
}

// attrMap keys attributes by local name; a prefixed duplicate (opf:role
// next to role) keeps the first value seen.
func attrMap(attrs []xml.Attr) map[string]string {
	m := make(map[string]string, len(attrs))
	for _, a := range attrs {
		if _, ok := m[a.Name.Local]; !ok {
			m[a.Name.Local] = a.Value
		}
	}
	return m
}

// collapse trims a string and turns every whitespace run into one space.
func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Series metadata keys of the most common e-book manager, which writes the
// series of most EPUBs in the wild.
const (
	metaSeries      = "calibre:series"       //nolint:misspell // the e-book manager's name, not a misspelling
	metaSeriesIndex = "calibre:series_index" //nolint:misspell // the e-book manager's name, not a misspelling
)

// metaReader maps metadata records to opfMeta, applying EPUB 3 refinements
// to the elements they name.
type metaReader struct {
	doc       *opfDoc
	refines   map[string][]refinement
	mainTitle string
	// seriesName and seriesIndex come from the series meta pair;
	// collection and collectionIndex from an EPUB 3 series collection.
	seriesName, seriesIndex     string
	collection, collectionIndex string
}

// readMetadata maps metadata records to opfMeta.
func readMetadata(doc *opfDoc, records []opfRecord) {
	mr := &metaReader{doc: doc, refines: map[string][]refinement{}}
	for _, r := range records {
		if r.Name == elMeta && r.Attrs["refines"] != "" {
			id := strings.TrimPrefix(strings.TrimSpace(r.Attrs["refines"]), "#")
			mr.refines[id] = append(mr.refines[id], refinement{
				Property: strings.TrimSpace(r.Attrs["property"]), Scheme: r.Attrs["scheme"], Value: collapse(r.Text),
			})
		}
	}
	for _, r := range records {
		mr.record(r)
	}
	m := &doc.Meta
	if mr.mainTitle != "" {
		m.Titles = append([]string{mr.mainTitle}, m.Titles...)
	}
	switch {
	case mr.seriesName != "":
		m.Series, m.SeriesIndex = mr.seriesName, mr.seriesIndex
	case mr.collection != "":
		m.Series, m.SeriesIndex = mr.collection, mr.collectionIndex
	}
}

// refined returns the value of the first refinement of id with property.
func (mr *metaReader) refined(id, property string) string {
	if id == "" {
		return ""
	}
	for _, ref := range mr.refines[id] {
		if ref.Property == property {
			return ref.Value
		}
	}
	return ""
}

// record reads one metadata element.
func (mr *metaReader) record(r opfRecord) {
	m := &mr.doc.Meta
	text := collapse(r.Text)
	if text == "" && r.Name != elMeta {
		return
	}
	id := r.Attrs["id"]
	switch r.Name {
	case "title":
		if mr.refined(id, "title-type") == "main" && mr.mainTitle == "" {
			mr.mainTitle = text
			return
		}
		m.Titles = append(m.Titles, text)
	case elCreator, "contributor":
		mr.creator(r, text)
	case "language":
		m.Languages = append(m.Languages, text)
	case "description":
		if m.Description == "" {
			m.Description = strings.TrimSpace(r.Text)
		}
	case "subject":
		m.Subjects = append(m.Subjects, text)
	case elDate, elPublisher, elIdentifier:
		mr.publication(r, text)
	case elMeta:
		mr.meta(r, text)
	}
}

// publication reads the publication dates, publisher and identifiers. A
// date marking a later modification or conversion of the file is skipped;
// one marked as the original publication is the work's, kept apart from
// the dates of this file's own publication.
func (mr *metaReader) publication(r opfRecord, text string) {
	m := &mr.doc.Meta
	switch r.Name {
	case elDate:
		switch strings.ToLower(strings.TrimSpace(r.Attrs["event"])) {
		case "modification", "conversion":
		case eventOriginalPublication:
			m.OriginalDates = append(m.OriginalDates, text)
		default:
			m.Dates = append(m.Dates, text)
		}
	case elPublisher:
		if m.Publisher == "" {
			m.Publisher = text
		}
	case elIdentifier:
		scheme := strings.TrimSpace(r.Attrs["scheme"])
		if scheme == "" {
			scheme = mr.refined(r.Attrs["id"], "identifier-type")
		}
		m.Identifiers = append(m.Identifiers, opfIdentifier{Scheme: scheme, Value: text})
	}
}

// creator reads a dc:creator or dc:contributor with its EPUB 2 attributes,
// falling back to its EPUB 3 refinements.
func (mr *metaReader) creator(r opfRecord, name string) {
	id := r.Attrs["id"]
	c := opfCreator{Name: name, FileAs: collapse(r.Attrs["file-as"]), Role: strings.ToLower(strings.TrimSpace(r.Attrs["role"]))}
	if c.FileAs == "" {
		c.FileAs = mr.refined(id, "file-as")
	}
	if c.Role == "" {
		c.Role = strings.ToLower(mr.refined(id, "role"))
	}
	if r.Name == elCreator {
		mr.doc.Meta.Creators = append(mr.doc.Meta.Creators, c)
	} else {
		mr.doc.Meta.Contributors = append(mr.doc.Meta.Contributors, c)
	}
}

// meta reads an OPF <meta>: the EPUB 2 cover and series pairs, and the
// EPUB 3 layout and collection properties.
func (mr *metaReader) meta(r opfRecord, text string) {
	content := collapse(r.Attrs["content"])
	switch strings.TrimSpace(r.Attrs["name"]) {
	case "cover":
		mr.doc.CoverID = content
	case metaSeries:
		mr.seriesName = content
	case metaSeriesIndex:
		mr.seriesIndex = content
	}
	if r.Attrs["refines"] != "" {
		return
	}
	switch strings.TrimSpace(r.Attrs["property"]) {
	case "rendition:layout":
		if text == "pre-paginated" {
			mr.doc.FixedLayout = true
		}
	case "belongs-to-collection":
		kind := mr.refined(r.Attrs["id"], "collection-type")
		if text == "" || (kind != "" && kind != "series") || mr.collection != "" {
			return
		}
		mr.collection = text
		mr.collectionIndex = mr.refined(r.Attrs["id"], "group-position")
	}
}
