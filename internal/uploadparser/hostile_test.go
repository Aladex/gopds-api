//go:build linux

package uploadparser

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"gopds-api/internal/converter"
	"gopds-api/internal/uploadproto"
)

//nolint:lll // Complete hostile XML documents are clearer as single-line fixtures.
func TestHostileCorpus(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><image href="http://evil/x"/></svg>`
	pngPayload := hostilePNG(t)
	gifPayload := hostileGIF(t, 5000)
	validFB2 := func(body, description string, binaries map[string]string) []byte {
		var bins strings.Builder
		for id, payload := range binaries {
			fmt.Fprintf(&bins, `<binary id="%s" content-type="application/octet-stream">%s</binary>`, id, base64.StdEncoding.EncodeToString([]byte(payload)))
		}
		return []byte(`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0" xmlns:l="http://www.w3.org/1999/xlink"><description><title-info><genre>prose_classic</genre><author><first-name>Test</first-name><last-name>Author</last-name></author><book-title>Hostile</book-title>` + description + `<lang>en</lang></title-info></description><body><section><p>Safe text.</p>` + body + `</section></body>` + bins.String() + `</FictionBook>`)
	}
	epub := func(body string, extra map[string]string) []byte {
		return rewriteEPUB(t, testEPUB(t, false), `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Hostile</title></head><body><p>Safe text.</p>`+body+`</body></html>`, extra)
	}
	deep := strings.Repeat("<section>", 10000) + "<p>deep</p>" + strings.Repeat("</section>", 10000)
	binaryRef := `<p><image l:href="#img"/></p>`
	cases := []struct {
		name        string
		kind        string
		input       []byte
		rawBinaries [][]byte
	}{
		{"xhtml script", uploadproto.KindEPUB, epub(`<script>alert(1)</script><p>Words stay.</p>`, nil), nil},
		{"event handlers", uploadproto.KindEPUB, epub(`<p onclick="alert(1)" onload="alert(2)">Words stay.</p>`, nil), nil},
		{"svg illustration and unreferenced", uploadproto.KindEPUB, epub(`<img src="img.svg"/><p>Words stay.</p>`, map[string]string{"OEBPS/img.svg": svg, "OEBPS/unreferenced.svg": svg}), [][]byte{[]byte(svg)}},
		{"css external url", uploadproto.KindEPUB, epub(`<style>p{background:url(http://evil/x)}</style><p style="background:url(http://evil/y)">Words stay.</p>`, nil), nil},
		{"foreign namespace", uploadproto.KindFB2, validFB2(`<evil:script xmlns:evil="urn:evil">alert(1)</evil:script><p>Words stay.</p>`, "", nil), nil},
		{"xml stylesheet PI", uploadproto.KindFB2, append([]byte(`<?xml-stylesheet href="http://evil/x"?>`), validFB2(`<p>Words stay.</p>`, "", nil)...), nil},
		{"doctype nested entities", uploadproto.KindFB2, []byte(`<!DOCTYPE FictionBook [<!ENTITY a "x"><!ENTITY b "&a;&a;">]><FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info><genre>prose_classic</genre><author><last-name>A</last-name></author><book-title>&b;</book-title><lang>en</lang></title-info></description><body><p>Safe</p></body></FictionBook>`), nil},
		{"bad links", uploadproto.KindFB2, validFB2(`<p><a l:href="javascript:alert(1)">One</a><a l:href="data:text/html,x">Two</a><a l:href="vbscript:x">Three</a></p>`, "", nil), nil},
		{"fb2 zip bomb", uploadproto.KindFB2Zip, opsZip(t, map[string]string{"book.fb2": strings.Repeat("x", 33<<20)}), nil},
		{"epub zip bomb", uploadproto.KindEPUB, epub(strings.Repeat("x", 33<<20), nil), nil},
		{"fb2 path traversal", uploadproto.KindFB2Zip, opsZip(t, map[string]string{"../book.fb2": opsFB2("Bad", "Text")}), nil},
		{"epub path traversal", uploadproto.KindEPUB, opsZip(t, map[string]string{"../evil.xhtml": "<p>x</p>"}), nil},
		{"png trailing zip", uploadproto.KindFB2, validFB2(binaryRef, "", map[string]string{"img": string(append(pngPayload, []byte("PK\x03\x04TRAILING")...))}), [][]byte{append(pngPayload, []byte("PK\x03\x04TRAILING")...)}},
		{"huge png", uploadproto.KindFB2, validFB2(binaryRef, "", map[string]string{"img": string(pngHeaderForHostile(20000, 20000))}), nil},
		{"animated gif", uploadproto.KindFB2, validFB2(binaryRef, "", map[string]string{"img": string(gifPayload)}), [][]byte{gifPayload}},
		{"deep nesting", uploadproto.KindFB2, validFB2(deep, "", nil), nil},
		{"many authors", uploadproto.KindFB2, validFB2(`<p>Words stay.</p>`, strings.Repeat(`<author><first-name>A</first-name><last-name>B</last-name></author>`, 5000), nil), nil},
		{"many genres", uploadproto.KindFB2, validFB2(`<p>Words stay.</p>`, strings.Repeat(`<genre>sf</genre>`, 50000), nil), nil},
		{"huge title", uploadproto.KindFB2, validFB2(`<p>Words stay.</p>`, `<book-title>`+strings.Repeat("x", 1<<20)+`</book-title>`, nil), nil},
		{"bidi names", uploadproto.KindFB2, validFB2(`<p>Words stay.</p>`, `<author><first-name>A`+"\u202e"+`</first-name><last-name>B</last-name></author>`, nil), nil},
		{"NUL bytes", uploadproto.KindFB2, bytes.Replace(validFB2(`<p>Words stay.</p>`, "", nil), []byte("Words"), []byte("W\x00ords"), 1), nil},
		{"overlong UTF-8", uploadproto.KindFB2, []byte("\xef\xbb\xbf<\xc0\xafFictionBook>"), nil},
		{"svg cover and drawing", uploadproto.KindFB2, validFB2(binaryRef, `<coverpage><image l:href="#cover"/></coverpage>`, map[string]string{"img": svg, "cover": svg}), [][]byte{[]byte(svg)}},
		{"plain svg comment prefix", uploadproto.KindFB2, validFB2(binaryRef, "", map[string]string{"img": "<!--x-->" + svg}), [][]byte{[]byte(svg)}},
	}
	s := newOpsDispatcher(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			reply := postOps(t, s, &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: tc.kind, Genres: opsGenres(), Limits: opsLimits(t)}, tc.input)
			if took := time.Since(start); took > s.cfg.JobDeadline+time.Second {
				t.Fatalf("job exceeded deadline: %s", took)
			}
			if !s.d.Healthy() {
				t.Fatal("dispatcher unhealthy")
			}
			if kids := childrenOfTest(t); len(kids) != 0 {
				t.Fatalf("processes survived: %v", kids)
			}
			if len(reply.Sections[uploadproto.SectionError]) > 0 {
				var x struct {
					Class string `json:"class"`
				}
				if err := jsonUnmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil {
					t.Fatal(err)
				}
				if x.Class == "" || x.Class == classProcessingFailed {
					t.Fatalf("unclassified failure: %s", reply.Sections[uploadproto.SectionError])
				}
				return
			}
			assertHostileOutputs(t, reply, tc.rawBinaries)
		})
	}
}

func assertHostileOutputs(t *testing.T, reply uploadproto.Reply, rawBinaries [][]byte) {
	t.Helper()
	fb2 := reply.Sections[uploadproto.SectionFB2]
	assertSafeMarkup(t, string(fb2))
	limits := converter.FB2ParseLimits{MaxNodes: 60000, MaxBinaries: 500}
	doc, _, _, err := converter.ParseFB2CompleteLimited(context.Background(), fb2, false, limits)
	if err != nil {
		t.Fatal(err)
	}
	for id, bin := range doc.Binary {
		for _, raw := range rawBinaries {
			if bytes.Equal(bin.Data, raw) {
				t.Errorf("binary %s is byte-identical to an input binary", id)
			}
		}
	}
	zr, err := zip.NewReader(bytes.NewReader(reply.Sections[uploadproto.SectionEPUB]), int64(len(reply.Sections[uploadproto.SectionEPUB])))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, openErr := f.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, 64<<20))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if closeErr := rc.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		assertSafeMarkup(t, string(data))
		for _, raw := range rawBinaries {
			if bytes.Equal(data, raw) {
				t.Errorf("EPUB entry %s is an input binary", f.Name)
			}
		}
	}
	base, err := converter.NewPreviewImageBase(1, "hostile")
	if err != nil {
		t.Fatal(err)
	}
	images, err := converter.BuildPreviewImages(context.Background(), converter.UsedBinaries(doc), base,
		converter.PreviewImagePolicy{MaxBytes: 4 << 20, MaxPixels: 16000000, MaxSide: 4096}, 24<<20)
	if err != nil {
		t.Fatal(err)
	}
	policy := converter.PreviewPolicy{MaxChunkBytes: 64 << 10, MaxPortionBytes: 1 << 20, MaxTotalBytes: 48 << 20}
	chunks, err := converter.ChunkPreview(context.Background(), doc, images.Projection(), policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range chunks {
		rendered, err := converter.RenderChunkHTML(chunk, images.Projection(), policy)
		if err != nil {
			t.Fatal(err)
		}
		assertSafeMarkup(t, rendered)
	}
}

var eventAttribute = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)

func assertSafeMarkup(t *testing.T, data string) {
	t.Helper()
	lower := strings.ToLower(data)
	for _, bad := range []string{
		"<script", "javascript:", "data:", "vbscript:", "<svg", "<!doctype",
		"<?xml-stylesheet", "xmlns:evil", "stylesheet", "style=",
	} {
		if strings.Contains(lower, bad) {
			t.Errorf("output contains %q", bad)
		}
	}
	if eventAttribute.MatchString(data) {
		t.Error("output contains an event handler")
	}
	root, err := html.Parse(strings.NewReader(data))
	if err == nil {
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.ElementNode {
				for _, a := range n.Attr {
					external := strings.HasPrefix(strings.ToLower(a.Val), "http:") ||
						strings.HasPrefix(strings.ToLower(a.Val), "https:")
					if (a.Key == "src" || a.Key == "href") && external && n.Data != "a" {
						t.Errorf("external resource on <%s>: %s", n.Data, a.Val)
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(root)
	}
}

func rewriteEPUB(t *testing.T, input []byte, chapter string, extra map[string]string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(input), int64(len(input)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"OEBPS/chapter.xhtml": chapter}
	for _, f := range zr.File {
		rc, openErr := f.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		data, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		_ = rc.Close()
		if f.Name != "OEBPS/chapter.xhtml" {
			files[f.Name] = string(data)
		}
	}
	for name, body := range extra {
		files[name] = body
	}
	return opsZip(t, files)
}

func hostilePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func hostileGIF(t *testing.T, frames int) []byte {
	t.Helper()
	palette := color.Palette{color.Black, color.White}
	g := &gif.GIF{}
	for i := 0; i < frames; i++ {
		frame := image.NewPaletted(image.Rect(0, 0, 1, 1), palette)
		frame.SetColorIndex(0, 0, uint8(i%2))
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, 1)
	}
	var out bytes.Buffer
	if err := gif.EncodeAll(&out, g); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func pngHeaderForHostile(width, height uint32) []byte {
	return []byte(fmt.Sprintf(
		"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR%c%c%c%c%c%c%c%c\x08\x00\x00\x00\x00",
		byte(width>>24), byte(width>>16), byte(width>>8), byte(width),
		byte(height>>24), byte(height>>16), byte(height>>8), byte(height),
	))
}

func jsonUnmarshal(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	return dec.Decode(target)
}
