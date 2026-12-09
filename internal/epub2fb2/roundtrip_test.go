package epub2fb2

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

// Mismatch classes of a round trip.
const (
	classSectionTree   = "section_tree"
	classParagraphText = "paragraph_text"
	classParagraphKind = "paragraph_kind"
	classNotes         = "notes"
	classImages        = "images"
	classTitle         = "title"
	classLang          = "lang"
	classAuthors       = "authors"
)

// compareBooks names the ways a converted book differs from the original:
// the titled section tree and the titled sections each paragraph lies in,
// the paragraph texts and kinds in order, the notes, the image count, the
// title, the language and the authors' name words. Untitled sections are
// lifted into their parents on both sides; the converted book's top-level
// sections in skipSections are left out, and so are the original's leading
// top-level sections that the skipped ones hold exactly (stripFront).
func compareBooks(orig, got *converter.FB2Document, origMeta, gotMeta *parser.BookFile, skipSections map[string]bool) []string {
	diffs := compareDetail(orig, got, origMeta, gotMeta, skipSections)
	classes := make([]string, 0, len(diffs))
	for c := range diffs {
		classes = append(classes, c)
	}
	sort.Strings(classes)
	return classes
}

// cmpEntry is one step of a flattened book: a titled section at a depth,
// or a paragraph of a kind under the titled sections path names.
type cmpEntry struct {
	section     bool
	depth       int
	title, kind string
	text, path  string
}

// compareDetail is compareBooks with the first difference of each class,
// for the corpus report.
func compareDetail(orig, got *converter.FB2Document, origMeta, gotMeta *parser.BookFile, skip map[string]bool) map[string]string {
	diffs := map[string]string{}
	var skipped, kept []*converter.FB2ContentItem
	for _, it := range topItems(got) {
		if it.Section != nil && skip[it.Section.ID] {
			skipped = append(skipped, it)
		} else {
			kept = append(kept, it)
		}
	}
	b := flattenItems(kept, 0, "")
	a := stripFront(topItems(orig), flattenItems(skipped, 0, ""))

	texts := func(es []cmpEntry) []string { return paragraphField(es, func(e cmpEntry) string { return e.text }) }
	kinds := func(es []cmpEntry) []string { return paragraphField(es, func(e cmpEntry) string { return e.kind }) }
	paths := func(es []cmpEntry) []string { return paragraphField(es, func(e cmpEntry) string { return e.path }) }
	if d := firstDiff(sectionLines(a), sectionLines(b)); d != "" {
		diffs[classSectionTree] = d
	}
	if d := firstDiff(texts(a), texts(b)); d != "" {
		diffs[classParagraphText] = d
	} else {
		// The same paragraphs in order: each must lie in the same titled
		// sections.
		if d := firstDiff(paths(a), paths(b)); d != "" && diffs[classSectionTree] == "" {
			diffs[classSectionTree] = "paragraph placed under " + d
		}
		if d := firstDiff(kinds(a), kinds(b)); d != "" {
			diffs[classParagraphKind] = d
		}
	}
	if d := firstDiff(noteLines(orig), noteLines(got)); d != "" {
		diffs[classNotes] = d
	}
	if len(orig.Binary) != len(got.Binary) {
		diffs[classImages] = fmt.Sprintf("%d binaries, got %d", len(orig.Binary), len(got.Binary))
	}
	if norm(origMeta.Title) != norm(gotMeta.Title) {
		diffs[classTitle] = fmt.Sprintf("%q, got %q", origMeta.Title, gotMeta.Title)
	}
	if !strings.EqualFold(norm(origMeta.Language), norm(gotMeta.Language)) {
		diffs[classLang] = fmt.Sprintf("%q, got %q", origMeta.Language, gotMeta.Language)
	}
	if a, b := authorWords(origMeta), authorWords(gotMeta); !slices.Equal(a, b) {
		diffs[classAuthors] = fmt.Sprintf("%q, got %q", a, b)
	}
	return diffs
}

// stripFront returns the original's entries without its front matter:
// the longest run of whole leading top-level items whose entries the
// converted book's skipped sections hold exactly and in order, each entry
// once. A top-level item is the bound: part of one is never stripped. The
// run is chosen by the skipped sections alone, never by the kept text.
//
// The rest is flattened afresh, so the sections' places count from the
// first item kept, as they do on the converted side.
func stripFront(items []*converter.FB2ContentItem, skipped []cmpEntry) []cmpEntry {
	all := flattenItems(items, 0, "")
	if len(skipped) == 0 {
		return all
	}
	strip, n := 0, 0
	for i, it := range items {
		n += len(flattenItems([]*converter.FB2ContentItem{it}, 0, ""))
		if n > len(skipped) {
			break
		}
		if holdsRun(skipped, all[:n]) {
			strip = i + 1
		}
	}
	return flattenItems(items[strip:], 0, "")
}

// holdsRun reports whether run is a contiguous run of es, entry by entry:
// a title for a title and a paragraph's text for a paragraph's, whatever
// the paragraph kinds, depths and places.
func holdsRun(es, run []cmpEntry) bool {
	same := func(a, b cmpEntry) bool {
		return a.section == b.section && a.title == b.title && a.text == b.text
	}
	for i := 0; i+len(run) <= len(es); i++ {
		j := 0
		for j < len(run) && same(es[i+j], run[j]) {
			j++
		}
		if j == len(run) {
			return true
		}
	}
	return false
}

func topItems(d *converter.FB2Document) []*converter.FB2ContentItem {
	if d.Body == nil {
		return nil
	}
	return d.Body.Content
}

// flattenItems lists titled sections and paragraphs in order; an untitled
// section's content takes its place. A paragraph's path is the titled
// sections it lies in, from the top, each as its place among its titled
// siblings and its title: two sections of one title are two places. The
// places are counted after the untitled sections are lifted. Empty lines
// are left out: they are spacing, not text or structure. The app's EPUB
// generator writes each as an empty div.emptyline, which the converter
// reads back as an empty line, but the comparison does not count them.
func flattenItems(items []*converter.FB2ContentItem, depth int, path string) []cmpEntry {
	place := 0
	return flattenLevel(items, depth, path, &place)
}

// flattenLevel is flattenItems for one level; place counts the titled
// sections of the level so far, across lifted untitled sections.
func flattenLevel(items []*converter.FB2ContentItem, depth int, path string, place *int) []cmpEntry {
	var out []cmpEntry
	for _, it := range items {
		switch {
		case it.Section != nil && norm(it.Section.Title) == "":
			out = append(out, flattenLevel(it.Section.Content, depth, path, place)...)
		case it.Section != nil:
			title := norm(it.Section.Title)
			out = append(out, cmpEntry{section: true, depth: depth, title: title})
			out = append(out, flattenItems(it.Section.Content, depth+1, fmt.Sprintf("%s / %d %s", path, *place, title))...)
			*place++
		case it.Paragraph != nil && it.Paragraph.Kind == converter.ParagraphKindEmptyLine:
		case it.Paragraph != nil:
			out = append(out, cmpEntry{kind: it.Paragraph.Kind, text: paragraphText(it.Paragraph), path: path})
		}
	}
	return out
}

// paragraphText is a paragraph's text, a table's cells joined.
func paragraphText(p *converter.FB2Paragraph) string {
	if p.Table == nil {
		return norm(p.Text)
	}
	var cells []string
	for _, row := range p.Table.Rows {
		for _, c := range row {
			cells = append(cells, norm(c.Text))
		}
	}
	return strings.Join(cells, " | ")
}

func sectionLines(es []cmpEntry) []string {
	var out []string
	for _, e := range es {
		if e.section {
			out = append(out, fmt.Sprintf("%d %s", e.depth, e.title))
		}
	}
	return out
}

func paragraphField(es []cmpEntry, field func(cmpEntry) string) []string {
	var out []string
	for _, e := range es {
		if !e.section {
			out = append(out, field(e))
		}
	}
	return out
}

func noteLines(d *converter.FB2Document) []string {
	out := make([]string, 0, len(d.Notes))
	for _, n := range d.Notes {
		out = append(out, sectionText(n))
	}
	return out
}

// sectionText is a section's whole text, normalized.
func sectionText(s *converter.FB2BodySection) string {
	var b strings.Builder
	collectFB2Text(&b, s)
	return norm(b.String())
}

// authorWords is the sorted multiset of the lower-cased words of the
// authors' names: name order is not compared.
func authorWords(m *parser.BookFile) []string {
	var words []string
	for _, a := range m.Authors {
		words = append(words, strings.Fields(strings.ToLower(a.Name))...)
	}
	sort.Strings(words)
	return words
}

// norm collapses whitespace, the no-break and other Unicode spaces too.
func norm(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// firstDiff describes where two lists first differ, or returns "".
func firstDiff(a, b []string) string {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return fmt.Sprintf("#%d: %q, got %q", i, clipText(a[i]), clipText(b[i]))
		}
	}
	if len(a) != len(b) {
		return fmt.Sprintf("%d items, got %d", len(a), len(b))
	}
	return ""
}

func clipText(s string) string {
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

// corpusBook is one book's round trip in corpus.json.
type corpusBook struct {
	Archive  string            `json:"archive"`
	Name     string            `json:"name"`
	Stage    string            `json:"stage"` // where it stopped: "" when it went through
	Error    string            `json:"error,omitempty"`
	XSD      string            `json:"xsd,omitempty"`
	Classes  []string          `json:"classes"`
	Diffs    map[string]string `json:"diffs,omitempty"`
	Coverage Coverage          `json:"coverage"`
	Counts   Counts            `json:"counts"`
	Warnings map[string]int    `json:"warnings"`
	Dropped  map[string]int    `json:"dropped"`
	Millis   int64             `json:"millis"`
}

// Stages a round trip can stop at.
const (
	stageSource    = "source_unreadable"
	stageGenerator = "generator_error"
	stageConvert   = "convert_error"
	stageReparse   = "reparse_error"
	// stageRefused is a designed refusal: a book with no language and no
	// Cyrillic text, which the converter does not guess a language for.
	stageRefused = "refused"
)

// convertStage is the stage a conversion error stops a book at.
func convertStage(err error) string {
	if errors.Is(err, ErrNoLanguage) {
		return stageRefused
	}
	return stageConvert
}

// roundTrip takes one FB2 through the app's EPUB generator and back.
func roundTrip(archive, name string, data []byte) corpusBook {
	start := time.Now()
	r := corpusBook{Archive: archive, Name: name, Classes: []string{}, Warnings: map[string]int{}, Dropped: map[string]int{}}
	defer func() { r.Millis = time.Since(start).Milliseconds() }()
	ctx := context.Background()
	orig, origMeta, _, err := converter.ParseFB2CompleteLimited(ctx, data, true, converter.FB2ParseLimits{})
	if err != nil {
		r.Stage, r.Error = stageSource, err.Error()
		return r
	}
	rc, err := converter.NewEPUBGenerator().GenerateEPUB(orig, origMeta)
	if err != nil {
		r.Stage, r.Error = stageGenerator, err.Error()
		return r
	}
	epub, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		r.Stage, r.Error = stageGenerator, err.Error()
		return r
	}
	res, err := Convert(ctx, bytes.NewReader(epub), int64(len(epub)), Options{SourceName: name})
	if err != nil {
		r.Stage, r.Error = convertStage(err), err.Error()
		return r
	}
	r.Coverage, r.Counts = res.Report.Coverage, res.Report.Counts
	skip := map[string]bool{}
	for _, w := range res.Report.Warnings {
		r.Warnings[w.Code]++
		if w.Code == WarnFrontMatter {
			skip[w.SectionID] = true
		}
	}
	for _, d := range res.Report.Dropped {
		r.Dropped[d.Kind]++
	}
	if xerr := xsdCheck(res.FB2); xerr != nil {
		r.XSD = xerr.Error()
	}
	got, gotMeta, _, err := converter.ParseFB2CompleteLimited(ctx, res.FB2, true, converter.FB2ParseLimits{})
	if err != nil {
		r.Stage, r.Error = stageReparse, err.Error()
		return r
	}
	r.Diffs = compareDetail(orig, got, origMeta, gotMeta, skip)
	r.Classes = compareBooks(orig, got, origMeta, gotMeta, skip)
	return r
}

func TestRoundTripSimpleStanzaTitleExact(t *testing.T) {
	fb2 := `<?xml version="1.0" encoding="UTF-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">
<description><title-info><genre>prose</genre><author><first-name>Имя</first-name><last-name>Автор</last-name></author>
<book-title>Книга</book-title><lang>ru</lang></title-info></description>
<body><section><title><p>Chapter</p></title>
<poem><stanza><title><p>Stanza heading</p></title><v>Verse one</v><v>Verse two</v></stanza></poem>
</section></body></FictionBook>`
	result := roundTrip("test", "stanza.fb2", []byte(fb2))
	if result.Stage != "" || len(result.Classes) != 0 || result.XSD != "" || result.Coverage.MissingWords != 0 {
		t.Fatalf("stanza-title round trip is not exact: %+v", result)
	}
}

func TestRoundTripStanzaTitleOnlyFragments(t *testing.T) {
	cases := []struct{ name, poem string }{
		{"title-and-empty-verse", `<poem><stanza><title><p>Only heading</p></title><v> </v></stanza></poem>`},
		{"blank-line-in-stanza-title", `<poem><stanza><title><p>First heading</p><empty-line/><p>Last heading</p></title>` +
			`<v>Verse one</v></stanza></poem>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			template := writeBook(t, minimalBook())
			source := bytes.Replace(template, []byte(`<p>Текст.</p>`), []byte(`<title><p>Chapter</p></title>`+tc.poem), 1)
			if bytes.Equal(template, source) {
				t.Fatal("fixture paragraph was not replaced")
			}
			validateXSD(t, source)
			result := roundTrip("test", tc.name+".fb2", source)
			if result.Stage != "" || len(result.Classes) != 0 || result.XSD != "" || result.Coverage.MissingWords != 0 {
				t.Errorf("title-only stanza round trip changed: %+v", result)
			}
		})
	}
}

// TestCorpusRoundTrip runs every FB2 in the zips of EPUB2FB2_CORPUS through
// the app's EPUB generator and the converter, one book at a time, and
// writes corpus.json and summary.json to EPUB2FB2_REPORT_DIR. It runs only
// when EPUB2FB2_CORPUS is set. A convert error, an XSD failure or a missing
// word fails it; refusals and mismatch classes are reported for review.
func TestCorpusRoundTrip(t *testing.T) {
	dir := os.Getenv("EPUB2FB2_CORPUS")
	if dir == "" {
		t.Skip("EPUB2FB2_CORPUS is not set")
	}
	outDir := os.Getenv("EPUB2FB2_REPORT_DIR")
	if outDir == "" {
		outDir = t.TempDir()
	}
	zips, err := filepath.Glob(filepath.Join(dir, "*.zip"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(zips)
	var books []corpusBook
	start := time.Now()
	for _, z := range zips {
		books = append(books, corpusArchive(t, z)...)
	}
	summary := summarize(books, time.Since(start))
	writeJSON(t, filepath.Join(outDir, "corpus.json"), books)
	writeJSON(t, filepath.Join(outDir, "summary.json"), summary)
	t.Logf("%d books in %s: %d exact, stages %v, classes %v",
		summary.Books, summary.Elapsed, summary.Exact, summary.Stages, summary.ClassCounts)
	for _, b := range books {
		if b.Stage == stageConvert || b.Stage == stageReparse || b.XSD != "" || b.Coverage.MissingWords > 0 {
			t.Errorf("%s/%s: stage %q %s; xsd %q; missing %d %q", b.Archive, b.Name, b.Stage, b.Error, b.XSD,
				b.Coverage.MissingWords, b.Coverage.MissingSample)
		}
	}
}

// corpusArchive round-trips every FB2 in one zip.
func corpusArchive(t *testing.T, path string) []corpusBook {
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return nil
	}
	defer zr.Close()
	var out []corpusBook
	for _, f := range zr.File {
		if !strings.EqualFold(filepath.Ext(f.Name), ".fb2") {
			continue
		}
		data, err := readZipFile(f)
		if err != nil {
			out = append(out, corpusBook{Archive: filepath.Base(path), Name: f.Name, Stage: stageSource, Error: err.Error()})
			continue
		}
		out = append(out, roundTrip(filepath.Base(path), f.Name, data))
	}
	return out
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// corpusSummary counts a corpus run.
type corpusSummary struct {
	Books        int                 `json:"books"`
	Elapsed      string              `json:"elapsed"`
	Exact        int                 `json:"exact"`
	Compared     int                 `json:"compared"`
	Stages       map[string]int      `json:"stages"`
	Refused      []string            `json:"refused"`
	XSDFailures  int                 `json:"xsd_failures"`
	MissingBooks int                 `json:"missing_books"`
	ClassCounts  map[string]int      `json:"class_counts"`
	Examples     map[string][]string `json:"examples"`
	Warnings     map[string]int      `json:"warnings"`
	Dropped      map[string]int      `json:"dropped"`
}

// maxClassExamples bounds the example books listed per class.
const maxClassExamples = 5

func summarize(books []corpusBook, elapsed time.Duration) corpusSummary {
	s := corpusSummary{
		Books: len(books), Elapsed: elapsed.Round(time.Second).String(), Stages: map[string]int{},
		ClassCounts: map[string]int{}, Examples: map[string][]string{}, Warnings: map[string]int{}, Dropped: map[string]int{},
	}
	for i := range books {
		b := &books[i]
		if b.Stage != "" {
			s.Stages[b.Stage]++
			if b.Stage == stageRefused {
				s.Refused = append(s.Refused, b.Archive+"/"+b.Name+": "+b.Error)
			}
			continue
		}
		s.Compared++
		if b.XSD != "" {
			s.XSDFailures++
		}
		if b.Coverage.MissingWords > 0 {
			s.MissingBooks++
		}
		if len(b.Classes) == 0 {
			s.Exact++
		}
		for _, c := range b.Classes {
			s.ClassCounts[c]++
			if len(s.Examples[c]) < maxClassExamples {
				s.Examples[c] = append(s.Examples[c], b.Archive+"/"+b.Name+": "+b.Diffs[c])
			}
		}
		for k, n := range b.Warnings {
			s.Warnings[k] += n
		}
		for k, n := range b.Dropped {
			s.Dropped[k] += n
		}
	}
	return s
}

func writeJSON(t *testing.T, path string, v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
