package epub2fb2

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopds-api/internal/converter"
)

// thirdPartyBook is one third-party EPUB's conversion in thirdparty.json.
type thirdPartyBook struct {
	File     string         `json:"file"`
	Version  string         `json:"epub_version"`
	Error    string         `json:"error,omitempty"`
	Refused  string         `json:"refused,omitempty"`
	XSD      string         `json:"xsd,omitempty"`
	Reparse  string         `json:"reparse,omitempty"`
	Coverage Coverage       `json:"coverage"`
	Counts   Counts         `json:"counts"`
	Warnings map[string]int `json:"warnings"`
	Dropped  map[string]int `json:"dropped"`
}

// TestThirdPartyEPUBs converts every EPUB that EPUB2FB2_THIRD_PARTY names,
// a list of directories and files joined like PATH, one at a time. Each
// book must convert, pass the FB2 schema, parse back and lose no word; a
// designed refusal is listed, not failed.
// Each book's FB2 and report, and thirdparty.json, go to
// EPUB2FB2_REPORT_DIR. It runs only when EPUB2FB2_THIRD_PARTY is set.
func TestThirdPartyEPUBs(t *testing.T) {
	list := os.Getenv("EPUB2FB2_THIRD_PARTY")
	if list == "" {
		t.Skip("EPUB2FB2_THIRD_PARTY is not set")
	}
	outDir := os.Getenv("EPUB2FB2_REPORT_DIR")
	if outDir == "" {
		outDir = t.TempDir()
	}
	var books []thirdPartyBook
	for _, p := range thirdPartyFiles(t, list) {
		b := convertThirdParty(t, p, outDir)
		if b.Error != "" || b.XSD != "" || b.Reparse != "" || b.Coverage.MissingWords > 0 {
			t.Errorf("%s: error %q; xsd %q; reparse %q; missing %d %q", b.File, b.Error, b.XSD, b.Reparse,
				b.Coverage.MissingWords, b.Coverage.MissingSample)
		}
		books = append(books, b)
	}
	writeJSON(t, filepath.Join(outDir, "thirdparty.json"), books)
}

// thirdPartyFiles lists the EPUBs of the directories and files in list.
func thirdPartyFiles(t *testing.T, list string) []string {
	var files []string
	for _, p := range filepath.SplitList(list) {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !st.IsDir() {
			files = append(files, p)
			continue
		}
		found, err := filepath.Glob(filepath.Join(p, "*.epub"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	sort.Strings(files)
	return files
}

// convertThirdParty converts one EPUB and saves its FB2 and report.
func convertThirdParty(t *testing.T, path, outDir string) thirdPartyBook {
	b := thirdPartyBook{File: filepath.Base(path), Warnings: map[string]int{}, Dropped: map[string]int{}}
	data, err := os.ReadFile(path) // #nosec G304 -- the operator names the books to run
	if err != nil {
		b.Error = err.Error()
		return b
	}
	if pkg, perr := openPackage(bytes.NewReader(data), int64(len(data)), Limits{}); perr == nil {
		b.Version = pkg.Version
	}
	ctx := context.Background()
	res, err := Convert(ctx, bytes.NewReader(data), int64(len(data)), Options{SourceName: b.File})
	if err != nil {
		if convertStage(err) == stageRefused {
			b.Refused = err.Error()
		} else {
			b.Error = err.Error()
		}
		return b
	}
	b.Coverage, b.Counts = res.Report.Coverage, res.Report.Counts
	for _, w := range res.Report.Warnings {
		b.Warnings[w.Code]++
	}
	for _, d := range res.Report.Dropped {
		b.Dropped[d.Kind]++
	}
	if err := xsdCheck(res.FB2); err != nil {
		b.XSD = err.Error()
	}
	if _, _, _, err := converter.ParseFB2CompleteLimited(ctx, res.FB2, true, converter.FB2ParseLimits{}); err != nil {
		b.Reparse = err.Error()
	}
	base := filepath.Join(outDir, strings.TrimSuffix(b.File, filepath.Ext(b.File)))
	if err := os.WriteFile(base+".fb2", res.FB2, 0o600); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, base+".report.json", res.Report)
	return b
}
