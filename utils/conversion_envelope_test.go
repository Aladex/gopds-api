package utils

// conversion_envelope_test.go measures what an EPUB or MOBI conversion costs
// on real books, for whoever sets the gate's deadline and parse limits next.
// The numbers in utils/conversion_gate.go came from a run of these over the
// local book samples.
//
// Both tests do nothing unless their variable says where the books are, so
// the ordinary test run pays a skip. Each converts one book at a time.

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/internal/converter"
	"gopds-api/internal/safeio"
)

// heapSampleInterval is how often the heap is read while a conversion runs.
const heapSampleInterval = 2 * time.Millisecond

// measuredBook names one FB2 entry of one archive.
type measuredBook struct{ archive, entry string }

// zipEntries lists every FB2 entry of every zip under dir.
func zipEntries(t *testing.T, dir string) []measuredBook {
	t.Helper()
	archives, err := filepath.Glob(filepath.Join(dir, "*.zip"))
	if err != nil || len(archives) == 0 {
		t.Fatalf("no zip archives under %s (%v)", dir, err)
	}
	var books []measuredBook
	for _, archive := range archives {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			t.Errorf("%s: %v", archive, err)
			continue
		}
		for _, f := range zr.File {
			if strings.HasSuffix(strings.ToLower(f.Name), ".fb2") {
				books = append(books, measuredBook{archive, f.Name})
			}
		}
		_ = zr.Close()
	}
	return books
}

// readEntry is the book's bytes, read straight out of its archive.
func readEntry(t *testing.T, b measuredBook) []byte {
	t.Helper()
	zr, err := zip.OpenReader(b.archive)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != b.entry {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := safeio.ReadAll(rc, safeio.MaxBookBytes)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Fatalf("%s has no entry %s", b.archive, b.entry)
	return nil
}

// tsv is the table a measurement writes, to GOPDS_CONVERSION_REPORT.
type tsv struct{ file *os.File }

func openTSV(t *testing.T, columns ...string) *tsv {
	t.Helper()
	file, err := os.Create(os.Getenv("GOPDS_CONVERSION_REPORT"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	_, _ = fmt.Fprintln(file, strings.Join(columns, "\t"))
	return &tsv{file}
}

func (tb *tsv) row(fields ...any) {
	parts := make([]string, len(fields))
	for i, field := range fields {
		parts[i] = strings.ReplaceAll(fmt.Sprint(field), "\t", " ")
	}
	_, _ = fmt.Fprintln(tb.file, strings.Join(parts, "\t"))
}

// firstLine is an error's first line.
func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

// heapPeak starts reading the size of the heap's objects every
// heapSampleInterval. The function it returns stops that and gives the
// largest size seen.
func heapPeak() func() uint64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	var high atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(heapSampleInterval)
		defer ticker.Stop()
		for {
			metrics.Read(sample)
			if used := sample[0].Value.Uint64(); used > high.Load() {
				high.Store(used)
			}
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() uint64 {
		close(stop)
		<-done
		return high.Load()
	}
}

// measured is one conversion as measured: what it made, and what it cost.
type measured struct {
	data []byte
	err  error
	took time.Duration
	heap uint64
}

// measureConversion runs one conversion the way its callers read the result
// — whole, into a buffer of their own — and says how long it took and how
// large the heap grew meanwhile.
func measureConversion(convert func() (io.ReadCloser, error)) measured {
	var res measured
	runtime.GC()
	peak := heapPeak()
	started := time.Now()
	rc, err := convert()
	if err == nil {
		res.data, err = io.ReadAll(rc)
		_ = rc.Close()
	}
	res.err, res.took, res.heap = err, time.Since(started), peak()
	return res
}

// censusCounts is what the gate's parser counts in a book, and how long
// walking it took. err is the parser's refusal, when it refuses.
func censusCounts(data []byte) (nodes, binaries int, walk time.Duration, err error) {
	started := time.Now()
	_, _, stats, err := converter.ParseFB2CompleteLimited(context.Background(), data, true, converter.FB2ParseLimits{})
	return stats.Nodes, stats.Binaries, time.Since(started), err
}

// bareCounts counts start elements, and the <binary> ones among them, with a
// token scan that builds nothing: for a book the parser refused.
func bareCounts(data []byte) (nodes, binaries int) {
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	for {
		token, err := dec.Token()
		if err != nil {
			return nodes, binaries
		}
		if start, ok := token.(xml.StartElement); ok {
			nodes++
			if strings.EqualFold(start.Name.Local, "binary") {
				binaries++
			}
		}
	}
}

// TestConversionCensus counts, for every FB2 of every zip under the
// directories in GOPDS_CONVERSION_CENSUS (separated by os.PathListSeparator),
// what the gate's parser sees: bytes, element nodes and binaries. A book the
// parser refuses is counted by the bare token scan instead and marked with the
// refusal. The table is written as TSV to GOPDS_CONVERSION_REPORT.
//
//	GOPDS_CONVERSION_CENSUS=/path/.books-sample-big:/path/.books-sample \
//	GOPDS_CONVERSION_REPORT=census.tsv GOPDS_CONVERSION_CENSUS_EPUB=1 \
//	go test ./utils -run TestConversionCensus -count=1 -timeout 2h -v
func TestConversionCensus(t *testing.T) {
	dirs := os.Getenv("GOPDS_CONVERSION_CENSUS")
	if dirs == "" || os.Getenv("GOPDS_CONVERSION_REPORT") == "" {
		t.Skip("set GOPDS_CONVERSION_CENSUS and GOPDS_CONVERSION_REPORT")
	}
	// With GOPDS_CONVERSION_CENSUS_EPUB set, every book is also converted to
	// EPUB exactly as the site converts it, under the limits in force: the
	// one way to know that no book of a sample is refused by them.
	alsoEPUB := os.Getenv("GOPDS_CONVERSION_CENSUS_EPUB") != ""
	tb := openTSV(t, "archive", "entry", "bytes", "nodes", "binaries", "parse_ms", "note", "epub_ms", "epub_note")

	count, refused, unconverted := 0, 0, 0
	for _, dir := range filepath.SplitList(dirs) {
		for _, b := range zipEntries(t, dir) {
			data := readEntry(t, b)
			nodes, binaries, walk, err := censusCounts(data)
			note := ""
			if err != nil {
				refused++
				nodes, binaries = bareCounts(data)
				note = "parser refused: " + firstLine(err)
			}
			var epubMS, epubNote any = "", ""
			if alsoEPUB {
				res := measureConversion(NewBookProcessor(b.entry, b.archive).Epub)
				epubMS = res.took.Milliseconds()
				if res.err != nil {
					unconverted++
					epubNote = firstLine(res.err)
				}
			}
			tb.row(b.archive, b.entry, len(data), nodes, binaries, walk.Milliseconds(), note, epubMS, epubNote)
			count++
		}
	}
	t.Logf("%d books, %d the parser refuses, %d do not convert to EPUB; the table is in %s",
		count, refused, unconverted, os.Getenv("GOPDS_CONVERSION_REPORT"))
}

// TestConversionEnvelope converts books one at a time, EPUB and then MOBI,
// and records for each the wall time, the peak of the heap and the size of
// what came out.
//
// GOPDS_CONVERSION_BOOKS is a file with one book per line, an archive path
// and an entry name separated by a tab. GOPDS_CONVERSION_REPORT is where the
// TSV goes. GOPDS_CONVERSION_KEEP, when set, is a directory to leave each
// book's EPUB and MOBI in, for a kindlegen measured on its own.
// GOPDS_CONVERSION_UNBOUNDED lifts the gate's parse limits and deadline, for
// books meant to show what a ceiling should be.
//
//	GOPDS_CONVERSION_BOOKS=books.tsv GOPDS_CONVERSION_REPORT=envelope.tsv \
//	go test ./utils -run TestConversionEnvelope -count=1 -timeout 4h -v
func TestConversionEnvelope(t *testing.T) {
	list, keep := os.Getenv("GOPDS_CONVERSION_BOOKS"), os.Getenv("GOPDS_CONVERSION_KEEP")
	if list == "" || os.Getenv("GOPDS_CONVERSION_REPORT") == "" {
		t.Skip("set GOPDS_CONVERSION_BOOKS and GOPDS_CONVERSION_REPORT")
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	tb := openTSV(t, "archive", "entry", "bytes", "nodes", "binaries", "format", "heap_peak_bytes", "wall_ms", "out_bytes", "note")

	// The books that decide the limits must not be stopped by them: with
	// GOPDS_CONVERSION_UNBOUNDED set, the parse has no limits and the
	// conversion no deadline. Without it, everything runs exactly as the site
	// runs it, which is how a book is checked against the limits in force.
	if os.Getenv("GOPDS_CONVERSION_UNBOUNDED") != "" {
		limits, gate := conversionParseLimits, DefaultConversionGate
		conversionParseLimits, DefaultConversionGate = converter.FB2ParseLimits{}, NewConversionGate(1, 0, 0)
		t.Cleanup(func() { conversionParseLimits, DefaultConversionGate = limits, gate })
	}

	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		archive, entry, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			t.Fatalf("%q is not an archive path and an entry name", line)
		}
		b := measuredBook{archive, entry}
		data := readEntry(t, b)
		nodes, binaries, _, _ := censusCounts(data)
		size := len(data)
		bp := NewBookProcessor(entry, archive)

		for _, step := range []struct {
			format  string
			convert func() (io.ReadCloser, error)
		}{{"epub", bp.Epub}, {"mobi", bp.Mobi}} {
			res := measureConversion(step.convert)
			note := ""
			if res.err != nil {
				note = firstLine(res.err)
			}
			tb.row(archive, entry, size, nodes, binaries, step.format, res.heap, res.took.Milliseconds(), len(res.data), note)
			if keep != "" && res.err == nil {
				_ = os.WriteFile(filepath.Join(keep, entry+"."+step.format), res.data, 0o600)
			}
			t.Logf("%s %s: %s, %d MiB of heap, %d MiB out %s",
				entry, step.format, res.took.Round(time.Millisecond), res.heap>>20, len(res.data)>>20, note)
		}
	}
}
