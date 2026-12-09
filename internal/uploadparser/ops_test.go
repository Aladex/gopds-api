//go:build linux

package uploadparser

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadproto"
)

func TestProcessEPUB(t *testing.T) {
	s := newOpsDispatcher(t)
	reply := postOps(t, s, opsRequest(uploadproto.KindEPUB, opsLimits(t)), testEPUB(t, false))
	if x := reply.Sections[uploadproto.SectionError]; len(x) > 0 {
		t.Fatalf("process failed: %s", x)
	}
	for _, tag := range []byte{uploadproto.SectionFB2, uploadproto.SectionMeta, uploadproto.SectionReport, uploadproto.SectionEPUB} {
		if len(reply.Sections[tag]) == 0 {
			t.Fatalf("section %q missing", tag)
		}
	}
	var meta uploadgate.Metadata
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionMeta], &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Title != "Parser Book" || meta.Lang != "en" || len(meta.Authors) != 1 {
		t.Fatalf("meta = %+v", meta)
	}
	assertEPUBUnzips(t, reply.Sections[uploadproto.SectionEPUB])
	if _, err := os.Stat("../../kindlegen/kindlegen"); err == nil && len(reply.Sections[uploadproto.SectionMOBI]) == 0 {
		t.Fatal("MOBI missing although kindlegen exists")
	}
}

func TestProcessFB2Zip(t *testing.T) {
	s := newOpsDispatcher(t)
	input := opsZip(t, map[string]string{"book.fb2": opsFB2("Parser Book", "Text in a zip.")})
	reply := postOps(t, s, opsRequest(uploadproto.KindFB2Zip, opsLimits(t)), input)
	if x := reply.Sections[uploadproto.SectionError]; len(x) > 0 {
		t.Fatalf("process failed: %s", x)
	}
	if !bytes.Contains(reply.Sections[uploadproto.SectionFB2], []byte("Text in a zip.")) {
		t.Fatal("FB2 text missing")
	}
}

func TestProcessDRMClass(t *testing.T) {
	s := newOpsDispatcher(t)
	reply := postOps(t, s, opsRequest(uploadproto.KindEPUB, opsLimits(t)), testEPUB(t, true))
	var x struct {
		Class string `json:"class"`
	}
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil {
		t.Fatal(err)
	}
	if x.Class != "drm" {
		t.Fatalf("error class = %q, body %s", x.Class, reply.Sections[uploadproto.SectionError])
	}
	if len(reply.Sections[uploadproto.SectionFB2]) != 0 {
		t.Fatal("DRM input produced FB2")
	}
}

func TestSendAppliesEdits(t *testing.T) {
	s := newOpsDispatcher(t)
	first := postOps(t, s, opsRequest(uploadproto.KindFB2, opsLimits(t)), []byte(opsFB2("Before", "Body text.")))
	if x := first.Sections[uploadproto.SectionError]; len(x) > 0 {
		t.Fatalf("process failed: %s", x)
	}
	var meta uploadgate.Metadata
	if err := json.Unmarshal(first.Sections[uploadproto.SectionMeta], &meta); err != nil {
		t.Fatal(err)
	}
	meta.Title = "After"
	edits, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	header := opsRequest(uploadproto.KindFB2, opsLimits(t))
	header.Op, header.Edits = uploadproto.OpSend, edits
	reply := postOps(t, s, header, first.Sections[uploadproto.SectionFB2])
	if x := reply.Sections[uploadproto.SectionError]; len(x) > 0 {
		t.Fatalf("send failed: %s", x)
	}
	if !bytes.Contains(reply.Sections[uploadproto.SectionFB2], []byte("<book-title>After</book-title>")) {
		t.Fatal("edit not applied")
	}
	if !bytes.Contains(reply.Sections[uploadproto.SectionFB2], []byte("Body text.")) {
		t.Fatal("body lost")
	}
}

func TestRequestOptionsClampsEveryLimit(t *testing.T) {
	lim := uploadgate.DefaultLimits()
	lim.MaxFB2Bytes *= 2
	lim.MaxEPUBBytes *= 2
	lim.MaxMOBIBytes *= 2
	lim.Meta.MaxAuthors *= 2
	raw, err := json.Marshal(lim)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := requestOptions(&uploadproto.RequestHeader{Limits: raw})
	if err != nil {
		t.Fatal(err)
	}
	defaults := uploadgate.DefaultLimits()
	if got.MaxFB2Bytes != defaults.MaxFB2Bytes || got.MaxEPUBBytes != defaults.MaxEPUBBytes ||
		got.MaxMOBIBytes != defaults.MaxMOBIBytes || got.Meta.MaxAuthors != defaults.Meta.MaxAuthors {
		t.Fatalf("limits were raised: got %+v, defaults %+v", got, defaults)
	}
}

func TestProcessRefusesOverLimitsFromRequest(t *testing.T) {
	s := newOpsDispatcher(t)
	lim := uploadgate.DefaultLimits()
	lim.MaxFB2Bytes *= 2
	raw, err := json.Marshal(lim)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("word ", int(uploadgate.DefaultLimits().MaxFB2Bytes/5)+100)
	input := []byte(strings.Replace(opsFB2("Large", text), "</FictionBook>", "", 1) + "</FictionBook>")
	if int64(len(input)) <= uploadgate.DefaultLimits().MaxFB2Bytes {
		t.Fatal("fixture does not cross the default")
	}
	reply := postOps(t, s, opsRequest(uploadproto.KindFB2, raw), input)
	var x struct {
		Class string `json:"class"`
	}
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil {
		t.Fatal(err)
	}
	if x.Class != "too_large" {
		t.Fatalf("error class = %q, want too_large", x.Class)
	}
}

func newOpsDispatcher(t *testing.T) *testServer {
	t.Helper()
	return newTestDispatcher(t, func(c *Config) {
		path, err := filepath.Abs("../../kindlegen/kindlegen")
		if err != nil {
			t.Fatal(err)
		}
		c.Kindlegen = path
		c.MaxReplyBytes = 160 << 20
	})
}

func opsRequest(kind string, limits json.RawMessage) *uploadproto.RequestHeader {
	return &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: kind, Genres: opsGenres(), Limits: limits}
}

func postOps(t *testing.T, s *testServer, h *uploadproto.RequestHeader, input []byte) uploadproto.Reply {
	t.Helper()
	res := s.post(t, h, input)
	if res.status != 200 {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	lim := uploadgate.DefaultLimits()
	reply, err := uploadproto.ReadReply(bytes.NewReader(res.body), uploadproto.ReplyCaps{
		uploadproto.SectionFB2: lim.MaxFB2Bytes, uploadproto.SectionMeta: 64 << 10,
		uploadproto.SectionReport: 256 << 10, uploadproto.SectionEPUB: lim.MaxEPUBBytes,
		uploadproto.SectionMOBI: lim.MaxMOBIBytes, uploadproto.SectionError: 1 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func opsLimits(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(uploadgate.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func opsGenres() []string { return []string{"prose_classic", "unrecognised", "sf"} } //nolint:misspell // XSD spelling

func opsFB2(title, text string) string {
	return `<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info>` +
		`<genre>prose_classic</genre><author><first-name>Test</first-name><last-name>Author</last-name></author>` +
		`<book-title>` + title + `</book-title><lang>en</lang></title-info></description>` +
		`<body><section><p>` + text + `</p></section></body></FictionBook>`
}

//nolint:lll // The package and encryption documents are complete single-line XML fixtures.
func testEPUB(t *testing.T, drm bool) []byte {
	t.Helper()
	files := map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OEBPS/content.opf":      `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" unique-identifier="id" version="2.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Parser Book</dc:title><dc:creator>Test Author</dc:creator><dc:language>en</dc:language><dc:identifier id="id">test-id</dc:identifier></metadata><manifest><item id="chapter" href="chapter.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="chapter"/></spine></package>`,
		"OEBPS/chapter.xhtml":    `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter</title></head><body><h1>Chapter</h1><p>Text from an EPUB chapter.</p></body></html>`,
	}
	if drm {
		files["META-INF/encryption.xml"] = `<?xml version="1.0"?><encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><EncryptedData xmlns="http://www.w3.org/2001/04/xmlenc#"><EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes256-cbc"/><CipherData><CipherReference URI="OEBPS/chapter.xhtml"/></CipherData></EncryptedData></encryption>`
	}
	return opsZip(t, files)
}

func opsZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	if body, ok := files["mimetype"]; ok {
		h := &zip.FileHeader{Name: "mimetype", Method: zip.Store}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range files {
		if name == "mimetype" {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func assertEPUBUnzips(t *testing.T, data []byte) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		if err := rc.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
