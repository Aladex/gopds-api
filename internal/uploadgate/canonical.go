package uploadgate

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"gopds-api/internal/converter"
	"gopds-api/internal/epub2fb2"
	"gopds-api/internal/parser"
	"gopds-api/models"
)

var (
	ErrNoText     = errors.New("uploadgate: no text")
	ErrNoLanguage = errors.New("uploadgate: no language")
	ErrTooLarge   = errors.New("uploadgate: too large")
	ErrNotFB2     = errors.New("uploadgate: not FB2")
	ErrNoGenre    = errors.New("uploadgate: no allowed genre")
)

// Options supplies the live genre allowlist and deterministic document identity hooks.
type Options struct {
	Limits Limits
	Genres map[string]bool
	Now    func() time.Time
	NewID  func() string
}

// Canonical is one validated FB2 artifact and its public metadata and conversion report.
type Canonical struct {
	FB2    []byte
	Meta   Metadata
	Report GateReport
}

// DroppedImage records a binary that did not pass raster re-encoding.
type DroppedImage struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// GateReport records deliberate losses and non-fatal conversion warnings.
type GateReport struct {
	DroppedImages []DroppedImage `json:"dropped_images,omitempty"`
	DroppedMeta   []FieldError   `json:"dropped_meta,omitempty"`
	MissingWords  int            `json:"missing_words"`
	MissingSample []string       `json:"missing_sample,omitempty"`
	Warnings      []string       `json:"warnings,omitempty"`
}

// Canonicalize rewrites either FB2 origin into the one safe FB2 subset.
//
//nolint:gocritic // Options is a value in the phase interface.
func Canonicalize(ctx context.Context, fb2 []byte, opt Options) (*Canonical, error) {
	return canonicalize(ctx, fb2, nil, opt)
}

// ApplyEdits replaces title-info fields and runs the complete output gate again.
//
//nolint:gocritic // Edits and options are values in the phase interface.
func ApplyEdits(ctx context.Context, canonicalFB2 []byte, edits Metadata, opt Options) (*Canonical, error) {
	return canonicalize(ctx, canonicalFB2, &edits, opt)
}

//nolint:gocritic,gocyclo,funlen // Sequential conversion stages each have explicit error handling.
func canonicalize(ctx context.Context, fb2 []byte, edits *Metadata, opt Options) (*Canonical, error) {
	lim := ClampLimits(opt.Limits)
	if int64(len(fb2)) > lim.MaxFB2Bytes {
		return nil, fmt.Errorf("%w: input FB2", ErrTooLarge)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.NewID == nil {
		opt.NewID = uuid.NewString
	}
	documentID := opt.NewID()
	if len(documentID) > lim.Meta.MaxIDBytes {
		return nil, fmt.Errorf("%w: document-info ID is %d bytes, cap is %d", ErrTooLarge, len(documentID), lim.Meta.MaxIDBytes)
	}
	decoded, err := parser.DecodeToUTF8(fb2)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotFB2, err)
	}
	parseLimits := converter.FB2ParseLimits{MaxNodes: lim.MaxNodes, MaxBinaries: lim.MaxBinaries}
	doc, _, _, err := converter.ParseFB2CompleteLimited(ctx, decoded, false, parseLimits)
	if err != nil {
		if errors.Is(err, converter.ErrFB2NodeLimit) || errors.Is(err, converter.ErrFB2BinaryLimit) || errors.Is(err, converter.ErrDepthLimit) {
			return nil, fmt.Errorf("%w: %v", ErrTooLarge, err)
		}
		return nil, fmt.Errorf("%w: %v", ErrNotFB2, err)
	}
	extracted, err := readDescription(decoded)
	if err != nil {
		return nil, fmt.Errorf("%w: description: %v", ErrNotFB2, err)
	}
	meta, dropped, err := normalizeExtracted(extracted.meta, lim.Meta, opt.Genres)
	if err != nil {
		return nil, err
	}
	fileWorkYear := meta.WorkYear
	if edits != nil {
		normalized, fieldErrs := NormalizeMetadata(*edits, lim.Meta, opt.Genres)
		if len(fieldErrs) > 0 {
			return nil, FieldErrors(fieldErrs)
		}
		normalized.Annotation, normalized.Publisher = meta.Annotation, meta.Publisher
		normalized.Year, normalized.ISBN = meta.Year, meta.ISBN
		validated, validationErrs := NormalizeMetadata(normalized, lim.Meta, opt.Genres)
		if len(validationErrs) > 0 {
			return nil, FieldErrors(validationErrs)
		}
		meta = validated
	}
	date := truncateExtractedBytes(fieldDate, cleanMetadataString(extracted.date), lim.Meta.MaxIDBytes, &dropped)
	// The book's own year is the uploader's to keep, fill or clear: the
	// file's date stays as written while the year it starts with does,
	// and a changed year replaces it. The edition's year stays the file's.
	if meta.WorkYear != fileWorkYear {
		date = meta.WorkYear
	}
	mapper := newBookMapper(doc, lim, opt.Genres)
	book := mapper.book()
	book.Description = epub2fb2.Description{
		Genres: append([]string(nil), meta.Genres...), Authors: peopleToFB2(meta.Authors),
		Translators: peopleToFB2(meta.Translators), BookTitle: meta.Title,
		Annotation: annotationParagraphs(meta.Annotation), Date: date, Lang: meta.Lang,
		CoverID: mapper.coverID(extracted.coverID), Publisher: meta.Publisher,
		PublishYear: meta.Year, ISBN: meta.ISBN, DocID: documentID,
		ProgramUsed: "booksdump uploads 1.0", DocDate: opt.Now(),
	}
	if meta.Series != "" {
		book.Description.Sequence = &epub2fb2.Sequence{Name: meta.Series, Number: meta.SeriesNumber}
	}
	epub2fb2.Shape(book)
	out, err := writeCanonical(book, lim.MaxFB2Bytes)
	if err != nil {
		return nil, err
	}
	if checkErr := checkWritten(ctx, out, lim); checkErr != nil {
		return nil, checkErr
	}
	writtenDoc, _, _, err := converter.ParseFB2CompleteLimited(ctx, out, false, parseLimits)
	if err != nil {
		return nil, fmt.Errorf("%w: written FB2: %v", ErrNotFB2, err)
	}
	missingTokens := missingWords(documentWords(doc), documentWords(writtenDoc))
	missing := len(missingTokens)
	if len(documentWords(doc)) == 0 {
		return nil, ErrNoText
	}
	report := GateReport{DroppedImages: mapper.droppedImages, DroppedMeta: dropped, MissingWords: missing,
		MissingSample: append([]string(nil), missingTokens[:min(len(missingTokens), maxMissingSample)]...)}
	if missing > 0 {
		report.Warnings = append(report.Warnings, "text_missing")
	}
	return &Canonical{FB2: out, Meta: meta, Report: report}, nil
}

//nolint:gocritic // Each extracted field has its own explicit policy.
func normalizeExtracted(m Metadata, lim MetaLimits, genres map[string]bool) (Metadata, []FieldError, error) {
	normalized, dropped := NormalizeMetadata(m, lim, genres)
	normalized.Title = truncateExtractedRunes(fieldTitle, normalized.Title, lim.MaxTitleRunes, &dropped)
	normalized.Annotation = truncateExtractedRunes(fieldAnnotation, normalized.Annotation, lim.MaxAnnotationRunes, &dropped)
	normalized.Series = truncateExtractedRunes(fieldSeries, normalized.Series, lim.MaxSeriesRunes, &dropped)
	normalized.Publisher = truncateExtractedRunes(fieldPublisher, normalized.Publisher, lim.MaxPublisherRunes, &dropped)
	normalized.ISBN = truncateExtractedBytes(fieldISBN, normalized.ISBN, lim.MaxISBNBytes, &dropped)
	if normalized.Year != "" && !fourDigits(normalized.Year) {
		dropped = append(dropped, FieldError{Field: fieldYear, Reason: reasonDropped})
		normalized.Year = ""
	}
	if normalized.SeriesNumber < 0 || normalized.SeriesNumber > lim.MaxSequenceNumber {
		dropped = append(dropped, FieldError{Field: fieldSeriesNumber, Reason: reasonDropped})
		normalized.SeriesNumber = 0
	}
	normalized.Authors = trimExtractedPeople(normalized.Authors, fieldAuthors, lim, &dropped)
	normalized.Translators = trimExtractedPeople(normalized.Translators, fieldTranslators, lim, &dropped)
	normalized = trimContributorLists(normalized, lim, &dropped)
	if len(normalized.Genres) > lim.MaxGenres {
		dropped = append(dropped, FieldError{Field: fieldGenres, Reason: reasonListTruncated})
		normalized.Genres = normalized.Genres[:lim.MaxGenres]
	}
	if len(normalized.Authors) == 0 {
		normalized.Authors = []Person{{Last: models.UnknownAuthorName}}
		dropped = append(dropped, FieldError{Field: fieldAuthors, Reason: "fallback unknown author"})
	}
	if len(normalized.Genres) == 0 && genres[genreUnrecognised] {
		normalized.Genres = []string{genreUnrecognised}
		dropped = append(dropped, FieldError{Field: fieldGenres, Reason: "fallback unrecognised"}) //nolint:misspell // XSD spelling
	}
	validated, validationErrs := NormalizeMetadata(normalized, lim, genres)
	dropped = append(dropped, validationErrs...)
	if !iso6391[validated.Lang] {
		return Metadata{}, dropped, ErrNoLanguage
	}
	if len(validated.Genres) == 0 {
		return Metadata{}, dropped, ErrNoGenre
	}
	if len(validationErrs) > 0 {
		return Metadata{}, dropped, fmt.Errorf("%w: metadata validation: %v", ErrNotFB2, FieldErrors(validationErrs))
	}
	return validated, dropped, nil
}

func truncateExtractedRunes(field, value string, maxRunes int, dropped *[]FieldError) string {
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	*dropped = append(*dropped, FieldError{Field: field, Reason: reasonTruncated})
	return string([]rune(value)[:maxRunes])
}

func truncateExtractedBytes(field, value string, maxBytes int, dropped *[]FieldError) string {
	if len(value) <= maxBytes {
		return value
	}
	*dropped = append(*dropped, FieldError{Field: field, Reason: reasonTruncated})
	end := maxBytes
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}

//nolint:gocritic // The immutable limits value is intentional.
func trimExtractedPeople(people []Person, field string, lim MetaLimits, dropped *[]FieldError) []Person {
	out := people[:0]
	for _, person := range people {
		person = truncatePerson(person, lim, field, dropped)
		if personEmpty(person) {
			*dropped = append(*dropped, FieldError{Field: field, Reason: "empty person dropped"})
			continue
		}
		out = append(out, person)
	}
	return out
}

//nolint:gocritic // The immutable limits value is intentional.
func trimContributorLists(m Metadata, lim MetaLimits, dropped *[]FieldError) Metadata {
	if len(m.Authors) > lim.MaxAuthors {
		*dropped = append(*dropped, FieldError{Field: fieldAuthors, Reason: reasonListTruncated})
		m.Authors = m.Authors[:lim.MaxAuthors]
	}
	if len(m.Translators) > lim.MaxTranslators {
		*dropped = append(*dropped, FieldError{Field: fieldTranslators, Reason: reasonListTruncated})
		m.Translators = m.Translators[:lim.MaxTranslators]
	}
	if len(m.Authors) > lim.MaxContributors {
		*dropped = append(*dropped, FieldError{Field: fieldAuthors, Reason: reasonListTruncated})
		m.Authors = m.Authors[:lim.MaxContributors]
	}
	reservedAuthor := 0
	if len(m.Authors) == 0 {
		reservedAuthor = 1
	}
	maxTranslators := max(0, lim.MaxContributors-len(m.Authors)-reservedAuthor)
	if len(m.Translators) > maxTranslators {
		*dropped = append(*dropped, FieldError{Field: fieldTranslators, Reason: reasonListTruncated})
		m.Translators = m.Translators[:maxTranslators]
	}
	return m
}

//nolint:gocritic // The immutable limits value is intentional.
func truncatePerson(p Person, lim MetaLimits, field string, dropped *[]FieldError) Person {
	cut := func(value string, max int) string {
		if utf8.RuneCountInString(value) <= max {
			return value
		}
		*dropped = append(*dropped, FieldError{Field: field, Reason: "name truncated"})
		return string([]rune(value)[:max])
	}
	p.First = cut(p.First, lim.MaxNamePartRunes)
	p.Middle = cut(p.Middle, lim.MaxNamePartRunes)
	p.Last = cut(p.Last, lim.MaxNamePartRunes)
	p.Nickname = cut(p.Nickname, lim.MaxNamePartRunes)
	full := strings.Join([]string{p.First, p.Middle, p.Last, p.Nickname}, " ")
	if utf8.RuneCountInString(full) > lim.MaxFullNameRunes {
		*dropped = append(*dropped, FieldError{Field: field, Reason: "full name truncated"})
		for _, part := range []*string{&p.Nickname, &p.Last, &p.Middle, &p.First} {
			excess := utf8.RuneCountInString(full) - lim.MaxFullNameRunes
			if excess <= 0 {
				break
			}
			runes := []rune(*part)
			cut := min(len(runes), excess)
			*part = string(runes[:len(runes)-cut])
			full = strings.Join([]string{p.First, p.Middle, p.Last, p.Nickname}, " ")
		}
	}
	return p
}

func personEmpty(p Person) bool { return strings.TrimSpace(p.First+p.Middle+p.Last+p.Nickname) == "" }

func peopleToFB2(people []Person) []epub2fb2.Person {
	out := make([]epub2fb2.Person, len(people))
	for i, p := range people {
		out[i] = epub2fb2.Person{First: p.First, Middle: p.Middle, Last: p.Last, Nickname: p.Nickname}
	}
	return out
}

type boundedBuffer struct {
	bytes.Buffer
	max int64
}

func (w *boundedBuffer) Write(p []byte) (int, error) {
	if int64(w.Len()+len(p)) > w.max {
		return 0, ErrTooLarge
	}
	return w.Buffer.Write(p)
}

func writeCanonical(book *epub2fb2.Book, maxBytes int64) ([]byte, error) {
	out := &boundedBuffer{max: maxBytes}
	if err := epub2fb2.Write(out, book); err != nil {
		if errors.Is(err, ErrTooLarge) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrNotFB2, err)
	}
	return out.Bytes(), nil
}

//nolint:gocritic // The immutable limits value is intentional.
func checkWritten(ctx context.Context, fb2 []byte, lim Limits) error {
	if int64(len(fb2)) > lim.MaxFB2Bytes {
		return ErrTooLarge
	}
	parseLimits := converter.FB2ParseLimits{MaxNodes: lim.MaxNodes, MaxBinaries: lim.MaxBinaries}
	if _, _, _, err := converter.ParseFB2CompleteLimited(ctx, fb2, true, parseLimits); err != nil {
		return fmt.Errorf("%w: output parse: %v", ErrNotFB2, err)
	}
	meta, err := parser.NewFB2Parser(true).Parse(bytes.NewReader(fb2))
	if err != nil || len(meta.Issues) > 0 {
		return fmt.Errorf("%w: metadata issues: %v %v", ErrNotFB2, err, meta.Issues)
	}
	if err := validateWrittenMetadata(fb2, lim.Meta); err != nil {
		return err
	}
	if err := scanCanonical(fb2, lim); err != nil {
		return fmt.Errorf("%w: output allowlist: %v", ErrNotFB2, err)
	}
	start, end := bytes.Index(fb2, []byte("<description>")), bytes.Index(fb2, []byte("</description>"))
	if start >= 0 && end > start && end-start > lim.Meta.MaxDescriptionBytes {
		return fmt.Errorf("%w: description", ErrTooLarge)
	}
	return nil
}

//nolint:gocritic // The immutable limits value is intentional.
func validateWrittenMetadata(fb2 []byte, lim MetaLimits) error {
	extracted, err := readDescription(fb2)
	if err != nil {
		return fmt.Errorf("%w: reading final metadata: %v", ErrNotFB2, err)
	}
	if _, fieldErrs := NormalizeMetadata(extracted.meta, lim, nil); len(fieldErrs) > 0 {
		return fmt.Errorf("%w: final metadata limits: %v", ErrNotFB2, FieldErrors(fieldErrs))
	}
	if date := cleanMetadataString(extracted.date); len(date) > lim.MaxIDBytes {
		return fmt.Errorf("%w: final document date is %d bytes", ErrNotFB2, len(date))
	}
	if len(extracted.documentID) > lim.MaxIDBytes {
		return fmt.Errorf("%w: final document-info ID is %d bytes, cap is %d", ErrNotFB2, len(extracted.documentID), lim.MaxIDBytes)
	}
	return nil
}

var canonicalElements = map[string]map[string]bool{
	elFictionBook: {}, "description": {}, "title-info": {}, "genre": {}, "author": {},
	"first-name": {}, "middle-name": {}, "last-name": {}, "nickname": {}, "book-title": {},
	fieldAnnotation: {}, fieldDate: {"value": true}, "coverpage": {}, fieldLang: {}, "translator": {},
	elSequence: {attrName: true, attrNumber: true}, "document-info": {}, "program-used": {},
	attrID: {}, "version": {}, "publish-info": {}, fieldPublisher: {}, fieldYear: {}, fieldISBN: {},
	"body": {attrName: true}, "section": {attrID: true}, fieldTitle: {}, "epigraph": {}, "p": {},
	"subtitle": {}, "empty-line": {}, "poem": {}, "stanza": {}, "v": {}, "text-author": {},
	"cite": {}, "table": {}, "tr": {}, "td": {attrColspan: true, attrRowspan: true},
	"th": {attrColspan: true, attrRowspan: true}, "strong": {}, "emphasis": {}, "strikethrough": {},
	"sup": {}, "sub": {}, "code": {}, "a": {attrHref: true, "type": true},
	elImage: {attrHref: true}, elBinary: {attrID: true, attrContentType: true},
}

//nolint:gocritic,gocyclo // The token loop keeps every allowlist check explicit.
func scanCanonical(fb2 []byte, lim Limits) error {
	dec := xml.NewDecoder(bytes.NewReader(fb2)) // #nosec G709 -- canonical-size input, strict allowlist, no entities, depth-capped
	dec.Strict = true
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.Directive:
			return errors.New("directive refused")
		case xml.ProcInst:
			if t.Target != "xml" {
				return errors.New("processing instruction refused")
			}
		case xml.StartElement:
			depth++
			if depth > maxCanonicalDepth {
				return errors.New("output nesting too deep")
			}
			if t.Name.Space != fb2Namespace {
				return errors.New("foreign element namespace")
			}
			attrs, ok := canonicalElements[t.Name.Local]
			if !ok {
				return fmt.Errorf("element %s refused", t.Name.Local)
			}
			for _, a := range t.Attr {
				if t.Name.Local == elFictionBook &&
					((a.Name.Space == "" && a.Name.Local == attrXMLNS && a.Value == fb2Namespace) ||
						(a.Name.Space == attrXMLNS && a.Name.Local == "l" && a.Value == xlinkNamespace)) {
					continue
				}
				if !attrs[a.Name.Local] {
					return fmt.Errorf("attribute %s on %s refused", a.Name.Local, t.Name.Local)
				}
				if a.Name.Local == attrHref && a.Name.Space != xlinkNamespace {
					return errors.New("href namespace refused")
				}
				if a.Name.Local != attrHref && a.Name.Space != "" {
					return errors.New("foreign attribute namespace")
				}
				if err := checkCanonicalAttribute(t.Name.Local, a, lim.Meta); err != nil {
					return err
				}
			}
		case xml.EndElement:
			depth--
		}
	}
}

//nolint:gocritic,gocyclo // Attribute rules stay explicit rather than table-driven.
func checkCanonicalAttribute(element string, a xml.Attr, lim MetaLimits) error {
	maxBytes := lim.MaxAttributeBytes
	if a.Name.Local == attrName && element == elSequence {
		maxBytes = lim.MaxSeriesRunes * maxUTF8Bytes
	}
	if a.Name.Local == attrHref {
		maxBytes = 2048
	}
	if len(a.Value) > maxBytes {
		return errors.New("attribute too long")
	}
	if a.Name.Local == attrID && len(a.Value) > lim.MaxIDBytes {
		return errors.New("id too long")
	}
	switch element {
	case "a":
		if a.Name.Local == attrHref && !safeLink(a.Value) {
			return errors.New("link scheme refused")
		}
	case elImage:
		if a.Name.Local == attrHref && (!strings.HasPrefix(a.Value, "#") || len(a.Value) < 2) {
			return errors.New("external image refused")
		}
	case elBinary:
		if a.Name.Local == attrContentType && a.Value != mimePNG && a.Value != mimeJPEG {
			return errors.New("binary type refused")
		}
	case elSequence:
		if a.Name.Local == attrNumber {
			if n, err := strconv.Atoi(a.Value); err != nil || n < 0 || n > lim.MaxSequenceNumber {
				return errors.New("sequence number refused")
			}
		}
	}
	return nil
}

func safeLink(href string) bool {
	if strings.HasPrefix(href, "#") && len(href) > 1 {
		return true
	}
	lower := strings.ToLower(href)
	return strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:") || strings.HasPrefix(lower, "mailto:")
}

func documentWords(doc *converter.FB2Document) []string {
	if doc == nil {
		return nil
	}
	var texts []string
	var section func(*converter.FB2BodySection)
	section = func(s *converter.FB2BodySection) {
		if s == nil {
			return
		}
		texts = append(texts, s.TitleParagraphs...)
		for _, item := range s.Content {
			if item.Paragraph != nil {
				texts = append(texts, item.Paragraph.Text)
				if item.Paragraph.Table != nil {
					for _, row := range item.Paragraph.Table.Rows {
						for _, cell := range row {
							texts = append(texts, cell.Text)
						}
					}
				}
			}
			if item.Section != nil {
				section(item.Section)
			}
		}
	}
	section(doc.Body)
	for _, s := range doc.NotesBodyTitles {
		section(s)
	}
	for _, s := range doc.Notes {
		section(s)
	}
	return epub2fb2.WordTokens(strings.Join(texts, " "))
}

func missingWords(source, written []string) []string {
	remaining := map[string]int{}
	for _, word := range written {
		remaining[word]++
	}
	var missing []string
	for _, word := range source {
		if remaining[word] > 0 {
			remaining[word]--
		} else {
			missing = append(missing, word)
		}
	}
	return missing
}
