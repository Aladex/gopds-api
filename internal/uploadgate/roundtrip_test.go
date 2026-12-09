package uploadgate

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
	"sort"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/epub2fb2"
)

type roundTripResult struct {
	Book          string   `json:"book"`
	Error         string   `json:"error,omitempty"`
	Refused       bool     `json:"refused,omitempty"`
	XSD           string   `json:"xsd,omitempty"`
	MissingWords  int      `json:"missing_words"`
	MissingSample []string `json:"missing_sample,omitempty"`
	DroppedImages int      `json:"dropped_images"`
	Warnings      []string `json:"warnings,omitempty"`
}

type roundTripSummary struct {
	Books       int               `json:"books"`
	Failures    int               `json:"failures"`
	Refused     int               `json:"refused"`
	XSDFailures int               `json:"xsd_failures"`
	Missing     int               `json:"missing"`
	Classes     map[string]int    `json:"classes"`
	Results     []roundTripResult `json:"results"`
}

func TestUploadCorpusRoundTrip(t *testing.T) {
	dir := os.Getenv("UPLOADGATE_CORPUS")
	if dir == "" {
		t.Skip("UPLOADGATE_CORPUS is not set")
	}
	archives, err := filepath.Glob(filepath.Join(dir, "*.zip"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(archives)
	summary := roundTripSummary{Classes: map[string]int{}}
	for _, archive := range archives {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			t.Errorf("%s: %v", archive, err)
			continue
		}
		for _, file := range zr.File {
			if file.FileInfo().IsDir() || !strings.EqualFold(filepath.Ext(file.Name), ".fb2") {
				continue
			}
			name := filepath.Base(archive) + "/" + file.Name
			rc, err := file.Open()
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(rc, 64<<20))
			closeErr := rc.Close()
			if readErr != nil || closeErr != nil {
				t.Errorf("%s: %v %v", name, readErr, closeErr)
				continue
			}
			result := canonicalizeCorpusBook(name, data)
			summary.add(result)
		}
		_ = zr.Close()
	}
	finishCorpusReport(t, "fb2", &summary)
}

func TestUploadThirdPartyRoundTrip(t *testing.T) {
	dir := os.Getenv("UPLOADGATE_EPUB_CORPUS")
	if dir == "" {
		t.Skip("UPLOADGATE_EPUB_CORPUS is not set")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.epub"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	summary := roundTripSummary{Classes: map[string]int{}}
	for _, path := range files {
		data, err := os.ReadFile(path) // #nosec G304 -- the operator names the local corpus
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		converted, err := epub2fb2.Convert(
			context.Background(), bytes.NewReader(data), int64(len(data)), epub2fb2.Options{Limits: epub2fb2.Limits{
				MaxEntries: 2000, MaxTotalUncompressed: 256 << 20, MaxEntryUncompressed: 32 << 20,
				MaxDocumentBytes: 8 << 20, MaxHTMLDepth: 256, MaxOutputBytes: DefaultLimits().MaxFB2Bytes,
			}})
		if err != nil {
			summary.add(roundTripResult{Book: filepath.Base(path), Error: err.Error()})
			continue
		}
		summary.add(canonicalizeCorpusBook(filepath.Base(path), converted.FB2))
	}
	finishCorpusReport(t, "epub", &summary)
}

func canonicalizeCorpusBook(name string, data []byte) roundTripResult {
	result := roundTripResult{Book: name}
	canonical, err := Canonicalize(context.Background(), data, corpusOptions())
	if err != nil {
		result.Error = err.Error()
		result.Refused = errors.Is(err, ErrNoText) || errors.Is(err, ErrNoLanguage) || errors.Is(err, ErrTooLarge)
		return result
	}
	result.MissingWords = canonical.Report.MissingWords
	result.MissingSample = canonical.Report.MissingSample
	result.DroppedImages = len(canonical.Report.DroppedImages)
	result.Warnings = canonical.Report.Warnings
	if err := xsdCheck(canonical.FB2); err != nil {
		result.XSD = err.Error()
	}
	return result
}

func corpusOptions() Options {
	genres := map[string]bool{"prose": true}
	for _, genre := range epub2fb2.GenreCodes() {
		genres[genre] = true
	}
	return Options{
		Limits: DefaultLimits(), Genres: genres, Now: time.Now,
		NewID: func() string { return "corpus-document" },
	}
}

//nolint:gocritic // The result is an immutable measurement value.
func (s *roundTripSummary) add(result roundTripResult) {
	s.Books++
	s.Results = append(s.Results, result)
	if result.Error != "" {
		if result.Refused {
			s.Refused++
			s.Classes["designed_refusal"]++
		} else {
			s.Failures++
			s.Classes["conversion"]++
		}
	}
	if result.XSD != "" {
		s.XSDFailures++
		s.Classes["xsd"]++
	}
	if result.MissingWords > 0 {
		s.Missing++
		s.Classes["missing_words"]++
	}
	if result.DroppedImages > 0 {
		s.Classes["dropped_images"]++
	}
	for _, warning := range result.Warnings {
		s.Classes["warning_"+warning]++
	}
}

func finishCorpusReport(t *testing.T, kind string, summary *roundTripSummary) {
	t.Helper()
	dir := os.Getenv("UPLOADGATE_REPORT_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, kind+"-roundtrip.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf(
		"%d books: %d conversion failures, %d designed refusals, %d XSD failures, %d with missing words; report %s",
		summary.Books, summary.Failures, summary.Refused, summary.XSDFailures, summary.Missing, path,
	)
	failures := 0
	for _, result := range summary.Results {
		if (result.Error == "" || result.Refused) && result.XSD == "" && result.MissingWords == 0 {
			continue
		}
		t.Errorf("%s: error %q xsd %q missing %d", result.Book, result.Error, result.XSD, result.MissingWords)
		failures++
		if failures >= 20 {
			t.Fatalf("stopping after 20 failures (classes %v)", summary.Classes)
		}
	}
}

func (r roundTripResult) String() string { return fmt.Sprintf("%s: %s", r.Book, r.Error) }
