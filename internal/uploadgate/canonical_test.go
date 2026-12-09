package uploadgate

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

func TestCanonicalizeRoundTripSample(t *testing.T) {
	input, err := os.ReadFile("../converter/testdata/nested_sections.fb2")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	validateXSD(t, got.FB2)
	before := parseGateDoc(t, input)
	after := parseGateDoc(t, got.FB2)
	if a, b := sectionOutline(before.Body), sectionOutline(after.Body); a != b {
		t.Fatalf("section tree changed\nbefore: %s\nafter: %s", a, b)
	}
	if a, b := paragraphTexts(before.Body), paragraphTexts(after.Body); strings.Join(a, "|") != strings.Join(b, "|") {
		t.Fatalf("paragraphs changed\nbefore: %q\nafter: %q", a, b)
	}
}

func TestCanonicalizePreservesBodyTitle(t *testing.T) {
	input := []byte(strings.Replace(
		gateFB2("Title info", `<p>Body.</p>`, "", nil),
		"<body>", "<body><title><p>Body Title Words</p></title>", 1,
	))
	got, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got.FB2, []byte("Body Title Words")) || got.Report.MissingWords != 0 {
		t.Fatalf("body title lost: %s; report %+v", got.FB2, got.Report)
	}
}

func TestCanonicalizeDuplicateSourceIDsGetDistinctOutputIDs(t *testing.T) {
	input := []byte(gateFB2("Duplicates", `<section id="same"><p>One.</p></section><section id="same"><p>Two.</p></section>`, "", nil))
	got, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	doc := parseGateDoc(t, got.FB2)
	seen := map[string]bool{}
	converter.WalkSections([]*converter.FB2BodySection{doc.Body}, 1, func(section *converter.FB2BodySection, _ int) {
		if section.ID != "" {
			if seen[section.ID] {
				t.Errorf("duplicate output id %q", section.ID)
			}
			seen[section.ID] = true
		}
	})
}

func TestCanonicalizeDropsSVGKeepsText(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><text>picture words</text></svg>`
	encoded := base64.StdEncoding.EncodeToString([]byte(svg))
	input := gateFB2("SVG book", `<p>Every word of the text stays.</p><p><image l:href="#drawing"/></p>`, `
		<coverpage><image l:href="#cover"/></coverpage>`, []string{
		`<binary id="cover" content-type="image/svg+xml">` + encoded + `</binary>`,
		`<binary id="drawing" content-type="image/svg+xml">` + encoded + `</binary>`,
	})
	got, err := Canonicalize(context.Background(), []byte(input), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Report.DroppedImages) != 2 {
		t.Fatalf("dropped images = %+v", got.Report.DroppedImages)
	}
	lower := strings.ToLower(string(got.FB2))
	for _, bad := range []string{"image/svg+xml", "<svg", "#drawing", "#cover", "alert(1)"} {
		if strings.Contains(lower, bad) {
			t.Errorf("output contains %q", bad)
		}
	}
	for _, word := range []string{"Every", "word", "text", "stays"} {
		if !bytes.Contains(got.FB2, []byte(word)) {
			t.Errorf("missing text %q", word)
		}
	}
	if got.Report.MissingWords != 0 {
		t.Errorf("MissingWords = %d", got.Report.MissingWords)
	}
}

func TestCanonicalizeStripsActiveContent(t *testing.T) {
	input := `<!DOCTYPE FictionBook>` +
		`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink" xmlns:evil="urn:evil">` +
		`<?xml-stylesheet href="http://evil/x.css"?><description><title-info><genre>prose</genre>` +
		`<author><first-name>A</first-name><last-name>B</last-name></author><book-title>Safe</book-title><lang>en</lang>` +
		`</title-info></description><stylesheet>body{background:url(http://evil/x)}</stylesheet>` +
		`<body style="background:url(http://evil/x)"><section><p style="color:red">Safe text ` +
		`<a l:href="javascript:alert(1)">one</a> <a l:href="data:text/html,x">two</a> ` +
		`<a l:href="https://example.invalid">three</a></p><image l:href="http://evil/img.png"/></section></body></FictionBook>`
	got, err := Canonicalize(context.Background(), []byte(input), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(got.FB2))
	for _, bad := range []string{"stylesheet", "style=", "evil", "javascript:", "data:", "<!doctype", "<?xml-stylesheet", "http://evil"} {
		if strings.Contains(lower, bad) {
			t.Errorf("output contains %q:\n%s", bad, got.FB2)
		}
	}
	for _, good := range []string{"Safe text", "one", "two", "three", "https://example.invalid"} {
		if !strings.Contains(string(got.FB2), good) {
			t.Errorf("output lost %q", good)
		}
	}
}

func TestCanonicalizeTruncatesWholeContributorName(t *testing.T) {
	part := strings.Repeat("n", 64)
	input := strings.Replace(gateFB2("Long name", `<p>Text.</p>`, "", nil),
		"<first-name>Test</first-name><last-name>Author</last-name>",
		"<first-name>"+part+"</first-name><middle-name>"+part+"</middle-name>"+
			"<last-name>"+part+"</last-name><nickname>"+part+"</nickname>", 1)
	got, err := Canonicalize(context.Background(), []byte(input), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	author := got.Meta.Authors[0]
	if full := len([]rune(author.First + " " + author.Middle + " " + author.Last + " " + author.Nickname)); full > 128 {
		t.Fatalf("full name is %d runes", full)
	}
}

func TestCanonicalizeMetadataCounts(t *testing.T) {
	authors := strings.Repeat(`<author><first-name>A</first-name><last-name>Author</last-name></author>`, 5000)
	input := `<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info><genre>prose</genre>` + authors +
		`<book-title>Many</book-title><annotation><p>` + strings.Repeat("x", 1<<20) +
		`</p></annotation><lang>en</lang></title-info></description><body><section><p>Text.</p></section></body></FictionBook>`
	got, err := Canonicalize(context.Background(), []byte(input), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Meta.Authors) != 10 {
		t.Fatalf("authors = %d", len(got.Meta.Authors))
	}
	if len([]rune(got.Meta.Annotation)) != 4000 {
		t.Fatalf("annotation runes = %d", len([]rune(got.Meta.Annotation)))
	}
	if len(got.Report.DroppedMeta) == 0 {
		t.Fatal("metadata cuts not reported")
	}
}

func TestCanonicalizeIsDeterministic(t *testing.T) {
	input := []byte(gateFB2("Deterministic", `<p>Text.</p>`, "", nil))
	first, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.FB2, second.FB2) {
		t.Fatal("same input produced different bytes")
	}
}

func TestApplyEditsChangesOnlyTitleInfo(t *testing.T) {
	input := []byte(gateFB2("Before", `<p>Body stays byte for byte.</p>`, "", nil))
	canonical, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	edits := canonical.Meta
	edits.Title = "After"
	edits.Authors = []Person{{First: "New", Last: "Author"}}
	edits.Series, edits.SeriesNumber = "Series", 3
	got, err := ApplyEdits(context.Background(), canonical.FB2, edits, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if before, after := bodyBytes(canonical.FB2), bodyBytes(got.FB2); !bytes.Equal(before, after) {
		t.Fatalf("body changed\n%s\n%s", before, after)
	}
	meta, err := parser.NewFB2Parser(true).Parse(bytes.NewReader(got.FB2))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "After" || len(meta.Authors) != 1 || meta.Authors[0].Name != "Author New" ||
		meta.Series == nil || meta.Series.Title != "Series" {
		t.Fatalf("edited metadata = %+v", meta)
	}
}

func TestApplyEditsRefusesBadEdits(t *testing.T) {
	input := []byte(gateFB2("Before", `<p>Body.</p>`, "", nil))
	canonical, err := Canonicalize(context.Background(), input, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	edits := canonical.Meta
	edits.Title = strings.Repeat("x", 300)
	got, err := ApplyEdits(context.Background(), canonical.FB2, edits, testOptions())
	if err == nil || got != nil {
		t.Fatal("bad edits produced output")
	}
	var fields FieldErrors
	if !errors.As(err, &fields) || !hasFieldError(fields, "title") {
		t.Fatalf("err = %v", err)
	}
}

func TestAllowlistScanRefuses(t *testing.T) {
	base := func(construct string) []byte {
		return []byte(`<?xml version="1.0"?>` +
			`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">` +
			construct + `<description/><body/></FictionBook>`)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"stylesheet", base(`<stylesheet/>`)},
		{"style", base(`<body style="x"/>`)},
		{"foreign namespace", []byte(`<FictionBook xmlns="urn:evil"><body/></FictionBook>`)},
		{"processing instruction", base(`<?xml-stylesheet href="x"?>`)},
		{"doctype", []byte(`<!DOCTYPE FictionBook>` +
			`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><body/></FictionBook>`)},
		{"javascript link", base(`<a l:href="javascript:alert(1)">x</a>`)},
		{"data link", base(`<a l:href="data:text/html,x">x</a>`)},
		{"external image", base(`<image l:href="http://example.invalid/x"/>`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := scanCanonical(tc.data, DefaultLimits()); err == nil {
				t.Fatal("forbidden construct accepted")
			}
		})
	}
}

func testOptions() Options {
	return Options{
		Limits: DefaultLimits(),
		Genres: map[string]bool{"prose": true, "prose_classic": true, "unrecognised": true, "sf": true}, //nolint:misspell // XSD spelling
		Now:    func() time.Time { return time.Now().Add(-time.Hour) },
		NewID:  func() string { return "fixed-document-id" },
	}
}

func gateFB2(title, body, cover string, binaries []string) string {
	return `<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">` +
		`<description><title-info><genre>prose</genre><author><first-name>Test</first-name><last-name>Author</last-name></author>` +
		`<book-title>` + title + `</book-title>` + cover + `<lang>en</lang></title-info></description>` +
		`<body><section>` + body + `</section></body>` + strings.Join(binaries, "") + `</FictionBook>`
}

func parseGateDoc(t *testing.T, data []byte) *converter.FB2Document {
	t.Helper()
	limits := converter.FB2ParseLimits{MaxNodes: 100000, MaxBinaries: 1000}
	doc, _, _, err := converter.ParseFB2CompleteLimited(context.Background(), data, false, limits)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func sectionOutline(s *converter.FB2BodySection) string {
	if s == nil {
		return ""
	}
	var walk func(*converter.FB2BodySection, int) string
	walk = func(s *converter.FB2BodySection, depth int) string {
		out := ""
		childDepth := depth + 1
		if depth == 0 || s.TitleText() != "" {
			out = fmt.Sprintf("%d:%s;", depth, s.TitleText())
		} else {
			childDepth = depth
		}
		for _, item := range s.Content {
			if item.Section != nil {
				out += walk(item.Section, childDepth)
			}
		}
		return out
	}
	return walk(s, 0)
}

func paragraphTexts(s *converter.FB2BodySection) []string {
	if s == nil {
		return nil
	}
	var out []string
	var walk func(*converter.FB2BodySection)
	walk = func(s *converter.FB2BodySection) {
		for _, item := range s.Content {
			if item.Paragraph != nil {
				out = append(out, item.Paragraph.Text)
			}
			if item.Section != nil {
				walk(item.Section)
			}
		}
	}
	walk(s)
	return out
}

func bodyBytes(fb2 []byte) []byte {
	start := bytes.Index(fb2, []byte("<body>"))
	end := bytes.LastIndex(fb2, []byte("</body>"))
	if start < 0 || end < start {
		return nil
	}
	return fb2[start : end+len("</body>")]
}
