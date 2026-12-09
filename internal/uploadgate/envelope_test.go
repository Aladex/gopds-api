package uploadgate

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/internal/scanfixture"
	"gopds-api/models"
	"gopds-api/services"
	"gopds-api/utils"
)

type envelopeBook struct {
	name      string
	archive   string
	entry     string
	data      []byte
	sizeBytes int64
}

type envelopeResult struct {
	Book   string `json:"book"`
	Kind   string `json:"kind"`
	Op     string `json:"op"`
	Heap   uint64 `json:"heap_bytes"`
	WallMS int64  `json:"wall_ms"`
	Out    int    `json:"out_bytes"`
	Error  string `json:"error,omitempty"`
}

func TestUploadEnvelope(t *testing.T) {
	if os.Getenv("UPLOADGATE_ENVELOPE") == "" {
		t.Skip("UPLOADGATE_ENVELOPE is not set")
	}
	dir := os.Getenv("UPLOADGATE_ENVELOPE")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	previousDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previousDir) })
	scanfixture.ScratchDB(t)
	books := syntheticEnvelopeBooks(t)
	books = append(books, largestCatalogBooks(t, 20)...)
	var results []envelopeResult
	for i, book := range books {
		kind := "synthetic"
		if i >= 30 {
			kind = "catalog"
			book.data = readEnvelopeEntry(t, book.archive, book.entry)
		}
		t.Run(kind+"/"+book.name, func(t *testing.T) {
			if kind == "synthetic" && strings.HasPrefix(book.name, "pixels-") {
				assertEnvelopePixelAdmission(t, book.data)
			}
			for _, op := range []string{"preview", "scan", "epub", "mobi"} {
				result := measureEnvelopeOperation(t, book, kind, op, dir)
				results = append(results, result)
				t.Logf("%s %s: heap %d MiB, wall %d ms, out %d, %s", kind, op, result.Heap>>20, result.WallMS, result.Out, result.Error)
				if kind == "synthetic" && result.Error != "" {
					t.Errorf("%s: %s", op, result.Error)
				}
				if kind == "synthetic" && result.Heap > 1536<<20 {
					t.Errorf("%s heap %d MiB exceeds 1536 MiB", op, result.Heap>>20)
				}
				if kind == "synthetic" && result.WallMS > 60000 {
					t.Errorf("%s wall %d ms exceeds 60000 ms", op, result.WallMS)
				}
			}
		})
	}
	writeEnvelopeReport(t, dir, results)
	checkEnvelopeConcurrency(t, results)
}

//nolint:gocritic // Measurement inputs are read-only values.
func measureEnvelopeOperation(t *testing.T, book envelopeBook, kind, op, dir string) envelopeResult {
	t.Helper()
	result := envelopeResult{Book: book.name, Kind: kind, Op: op}
	archive := book.archive
	if archive == "" {
		archive = writeEnvelopeZip(t, dir, book)
	}
	zr, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var entry *zip.File
	for _, f := range zr.File {
		if f.Name == book.entry {
			entry = f
			break
		}
	}
	if entry == nil {
		t.Fatalf("entry %s not in %s", book.entry, archive)
	}
	runtime.GC()
	stop := envelopeHeapPeak()
	start := time.Now()
	var out []byte
	switch op {
	case "preview":
		repo := envelopeRepo{book: &models.Book{ID: 1, Format: "fb2", Approved: true, MD5: book.name, Path: archive, FileName: book.entry}}
		limits := services.PreviewLimits{MaxFB2Bytes: int(DefaultLimits().MaxFB2Bytes), MaxBinaries: DefaultLimits().MaxBinaries,
			MaxNodes: DefaultLimits().MaxNodes, MaxPreparedImageBytes: 24 << 20}
		if kind == "catalog" {
			limits = services.PreviewLimits{MaxFB2Bytes: config.PreviewMaxFB2Bytes, MaxBinaries: config.PreviewMaxBinaries,
				MaxNodes: config.PreviewMaxNodes, MaxPreparedImageBytes: config.PreviewMaxPreparedImageBytes}
		}
		svc := services.NewPreviewService(repo, envelopeLoader{data: book.data}, envelopeCache{}, 2,
			limits, 60*time.Second, time.Hour)
		out, err = svc.Load(context.Background(), 1, false)
		svc.Shutdown()
	case "scan":
		scanner := services.NewBookScanService(dir, dir, nil, false, nil)
		_, err = scanner.ProcessBook(entry, filepath.Base(archive))
	case "epub":
		processor := utils.NewBookProcessor(book.entry, archive)
		var rc io.ReadCloser
		rc, err = processor.Epub()
		if err == nil {
			out, err = io.ReadAll(rc)
			_ = rc.Close()
		}
	case "mobi":
		processor := utils.NewBookProcessor(book.entry, archive)
		var rc io.ReadCloser
		rc, err = processor.Mobi()
		if err == nil {
			out, err = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	result.WallMS = time.Since(start).Milliseconds()
	result.Heap = stop()
	result.Out = len(out)
	if err != nil {
		result.Error = err.Error()
	}
	return result
}

func syntheticEnvelopeBooks(t *testing.T) []envelopeBook {
	t.Helper()
	var books []envelopeBook
	for _, shape := range []string{"text", "nodes", "binaries", "pixels", "notes", "metadata"} {
		for variant := 0; variant < 5; variant++ {
			name := fmt.Sprintf("%s-%d.fb2", shape, variant+1)
			books = append(books, envelopeBook{name: name, entry: name, data: syntheticEnvelopeFB2(t, shape, variant)})
		}
	}
	return books
}

func syntheticEnvelopeFB2(t *testing.T, shape string, variant int) []byte {
	t.Helper()
	var body, binaries strings.Builder
	switch shape {
	case "text":
		chunk := strings.Repeat("ordinary words for the text envelope ", 800)
		for len(body.String()) < 27<<20 {
			body.WriteString("<p>")
			body.WriteString(chunk)
			body.WriteString("</p>")
		}
	case "nodes":
		for i := 0; i < 59900; i++ {
			fmt.Fprintf(&body, "<p>node %d</p>", i)
		}
	case "binaries":
		payload := base64.StdEncoding.EncodeToString(envelopePNG(t, 1, 1))
		for i := 0; i < 500; i++ {
			fmt.Fprintf(&body, `<p>image %d<image l:href="#i%d"/></p>`, i, i)
			fmt.Fprintf(&binaries, `<binary id="i%d" content-type="image/png">%s</binary>`, i, payload)
		}
	case "pixels":
		payload := base64.StdEncoding.EncodeToString(envelopeJPEG(t, 4000, 4000))
		for i := 0; i < 16; i++ {
			fmt.Fprintf(&body, `<p>image %d<image l:href="#i%d"/></p>`, i, i)
			fmt.Fprintf(&binaries, `<binary id="i%d" content-type="image/jpeg">%s</binary>`, i, payload)
		}
	case "notes":
		body.WriteString(`<section><title><p>Notes</p></title>`)
		for i := 0; i < 10000; i++ {
			fmt.Fprintf(&body, `<p>reference %d <a l:href="#n%d" type="note">%d</a></p>`, i, i, i)
		}
		body.WriteString(`</section></body><body name="notes">`)
		for i := 0; i < 10000; i++ {
			fmt.Fprintf(&body, `<section id="n%d"><p>short note %d</p></section>`, i, i)
		}
	case "metadata":
		body.WriteString(`<p>metadata envelope</p>`)
	}
	if shape != "notes" {
		body.WriteString(`</section>`)
	}
	authors := `<author><first-name>Test</first-name><last-name>Author</last-name></author>`
	translators, genres := "", "<genre>prose_classic</genre>"
	annotation := strings.Repeat("annotation ", 300)
	title := fmt.Sprintf("Envelope %s %d", shape, variant)
	publisher, year, isbn, sequence := "", "", "", ""
	if shape == "metadata" {
		authors = strings.Repeat(authors, 10)
		translators = strings.Repeat(`<translator><first-name>Test</first-name><last-name>Translator</last-name></translator>`, 10)
		genres = strings.Repeat("<genre>prose_classic</genre><genre>sf</genre><genre>poetry</genre><genre>detective</genre>", 2)
		annotation = strings.Repeat("a", 4000)
		title = strings.Repeat("t", 256)
		publisher, year, isbn = strings.Repeat("p", 128), time.Now().Format("2006"), strings.Repeat("i", 32)
		sequence = `<sequence name="` + strings.Repeat("s", 128) + `" number="9999"/>`
	}
	return []byte(`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink">` +
		`<description><title-info>` + genres + authors + `<book-title>` + title + `</book-title><annotation><p>` +
		annotation + `</p></annotation><lang>en</lang>` + translators + sequence +
		`</title-info><document-info><author><nickname>booksdump</nickname></author><date>` +
		time.Now().Format("2006-01-02") + `</date><id>envelope-` + shape + `</id><version>1.0</version></document-info>` +
		`<publish-info><publisher>` + publisher + `</publisher><year>` + year + `</year><isbn>` + isbn +
		`</isbn></publish-info></description><body><section>` + body.String() + `</body>` + binaries.String() + `</FictionBook>`)
}

func envelopePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func envelopeJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 80, G: 80, B: 80, A: 255}), image.Point{}, draw.Src)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func largestCatalogBooks(t *testing.T, count int) []envelopeBook {
	t.Helper()
	var candidates []envelopeBook
	for _, dir := range filepath.SplitList(os.Getenv("UPLOADGATE_CATALOG")) {
		archives, err := filepath.Glob(filepath.Join(dir, "*.zip"))
		if err != nil {
			t.Fatal(err)
		}
		for _, archive := range archives {
			zr, err := zip.OpenReader(archive)
			if err != nil {
				t.Errorf("%s: %v", archive, err)
				continue
			}
			for _, f := range zr.File {
				if !f.FileInfo().IsDir() && strings.EqualFold(filepath.Ext(f.Name), ".fb2") {
					candidates = append(candidates, envelopeBook{
						name: fmt.Sprintf("%s/%s", filepath.Base(archive), f.Name), archive: archive,
						entry: f.Name, sizeBytes: int64(f.UncompressedSize64),
					})
				}
			}
			_ = zr.Close()
		}
	}
	if len(candidates) == 0 {
		t.Fatal("UPLOADGATE_CATALOG names no books")
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].sizeBytes > candidates[j].sizeBytes })
	if len(candidates) > count {
		candidates = candidates[:count]
	}
	return candidates
}

func readEnvelopeEntry(t *testing.T, archive, entry string) []byte {
	t.Helper()
	zr, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != entry {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(io.LimitReader(rc, 256<<20))
		if err != nil {
			t.Fatal(err)
		}
		if err := rc.Close(); err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Fatalf("%s not in %s", entry, archive)
	return nil
}

//nolint:gocritic // Measurement inputs are read-only values.
func writeEnvelopeZip(t *testing.T, dir string, book envelopeBook) string {
	t.Helper()
	path := filepath.Join(dir, strings.TrimSuffix(book.name, ".fb2")+".zip")
	file, err := os.Create(path) // #nosec G304 -- fixed scratch directory and generated entry name
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(file)
	header := &zip.FileHeader{Name: book.entry, Method: zip.Store}
	w, err := zw.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(book.data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	return path
}

func envelopeHeapPeak() func() uint64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	var high atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(2 * time.Millisecond)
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
	return func() uint64 { close(stop); <-done; return high.Load() }
}

func writeEnvelopeReport(t *testing.T, dir string, results []envelopeResult) {
	t.Helper()
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "envelope.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkEnvelopeConcurrency(t *testing.T, results []envelopeResult) {
	t.Helper()
	peaks := map[string]uint64{}
	for _, result := range results {
		if result.Heap > peaks[result.Op] {
			peaks[result.Op] = result.Heap
		}
	}
	weighted := 2*peaks["preview"] + peaks["scan"] + 2*max(peaks["epub"], peaks["mobi"])
	t.Logf(
		"envelope concurrency: preview 2 x %d, scan %d, conversion 2 x %d = %d bytes",
		peaks["preview"], peaks["scan"], max(peaks["epub"], peaks["mobi"]), weighted,
	)
	if weighted > 6<<30 {
		t.Errorf("permitted concurrency needs %d MiB, above 6 GiB", weighted>>20)
	}
}

type envelopeRepo struct{ book *models.Book }

func (r envelopeRepo) GetBook(int64) (*models.Book, error) { return r.book, nil }

type envelopeLoader struct{ data []byte }

func (l envelopeLoader) Load(_ context.Context, _, _ string, maxBytes int64) ([]byte, error) {
	if maxBytes > 0 && int64(len(l.data)) > maxBytes {
		return nil, fmt.Errorf("book over cap")
	}
	return bytes.Clone(l.data), nil
}

type envelopeCache struct{}

func (envelopeCache) Ping(context.Context) error { return nil }
func (envelopeCache) GetManifest(context.Context, string) ([]byte, error) {
	return nil, services.ErrCacheMiss
}
func (envelopeCache) PutManifest(context.Context, string, []byte, time.Duration) error { return nil }
func (envelopeCache) GetChunk(context.Context, string, int) ([]byte, error) {
	return nil, services.ErrCacheMiss
}
func (envelopeCache) PutChunk(context.Context, string, int, []byte, time.Duration) error { return nil }
func (envelopeCache) GetImage(context.Context, string, int) (payload []byte, mime string, err error) {
	return nil, "", services.ErrCacheMiss
}
func (envelopeCache) PutImage(context.Context, string, int, []byte, string, time.Duration) error {
	return nil
}
