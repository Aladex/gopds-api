package epub2fb2

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/rand"
	"errors"
	"fmt"
	"hash/crc32"
	"reflect"
	"strings"
	"testing"
	"time"
)

// openBytes opens an in-memory EPUB.
func openBytes(data []byte, lim Limits) (*epubPackage, error) {
	return openPackage(bytes.NewReader(data), int64(len(data)), lim)
}

// mustOpen opens an in-memory EPUB with default limits or fails the test.
func mustOpen(t *testing.T, files map[string][]byte) *epubPackage {
	t.Helper()
	p, err := openBytes(buildEPUB(t, files), DefaultLimits())
	if err != nil {
		t.Fatalf("openPackage: %v", err)
	}
	return p
}

// withOPF replaces the package document of files.
func withOPF(files map[string][]byte, opf string) map[string][]byte {
	files["OEBPS/content.opf"] = []byte(opf)
	return files
}

const opfHead3 = `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid"
 prefix="rendition: http://www.idpf.org/vocab/rendition/#">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="uid">urn:uuid:00000000-0000-4000-8000-000000000003</dc:identifier>
`

func TestOpenPackageEPUB3(t *testing.T) {
	files := minimalEPUB3(t, "<p>один</p>", "<p>два</p>", "<p>три</p>")
	files["OEBPS/images/cover.jpg"] = []byte("jpeg")
	withOPF(files, opfHead3+`<dc:title>Книга</dc:title><dc:language>ru</dc:language>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="cover" href="images/cover.jpg" media-type="image/jpeg" properties="cover-image"/>
<item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
<item id="ch2" href="ch2.xhtml" media-type="application/xhtml+xml"/>
<item id="ch3" href="ch3.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine>
<itemref idref="ch1"/>
<itemref idref="ch2" linear="no"/>
<itemref idref="ch3"/>
</spine>
</package>`)
	files["OEBPS/nav.xhtml"] = xhtmlDoc("Оглавление", `
<nav epub:type="toc"><h1>Оглавление</h1><ol>
  <li><a href="ch1.xhtml">Часть   первая</a>
    <ol><li><a href="ch2.xhtml#s1">Глава <em>1</em></a></li></ol>
  </li>
  <li><a href="ch3.xhtml">Часть вторая</a></li>
</ol></nav>
<nav epub:type="landmarks"><ol><li><a epub:type="bodymatter" href="ch1.xhtml">Начало</a></li></ol></nav>`)

	p := mustOpen(t, files)

	if p.Version != "3.0" {
		t.Errorf("version = %q, want 3.0", p.Version)
	}
	wantSpine := []spineItem{
		{Path: "OEBPS/ch1.xhtml", MediaType: "application/xhtml+xml", Linear: true},
		{Path: "OEBPS/ch2.xhtml", MediaType: "application/xhtml+xml", Linear: false},
		{Path: "OEBPS/ch3.xhtml", MediaType: "application/xhtml+xml", Linear: true},
	}
	if !reflect.DeepEqual(p.Spine, wantSpine) {
		t.Errorf("spine = %+v, want %+v", p.Spine, wantSpine)
	}
	wantTOC := []tocEntry{
		{Title: "Часть первая", Path: "OEBPS/ch1.xhtml", Depth: 1},
		{Title: "Глава 1", Path: "OEBPS/ch2.xhtml", Fragment: "s1", Depth: 2},
		{Title: "Часть вторая", Path: "OEBPS/ch3.xhtml", Depth: 1},
	}
	if !reflect.DeepEqual(p.TOC, wantTOC) {
		t.Errorf("toc = %+v, want %+v", p.TOC, wantTOC)
	}
	if p.NavPath != "OEBPS/nav.xhtml" {
		t.Errorf("nav = %q", p.NavPath)
	}
	if p.CoverImagePath != "OEBPS/images/cover.jpg" {
		t.Errorf("cover = %q", p.CoverImagePath)
	}
	if got := p.Landmarks["bodymatter"]; !reflect.DeepEqual(got, []string{"OEBPS/ch1.xhtml"}) {
		t.Errorf("landmarks = %v", p.Landmarks)
	}
}

func TestOpenPackageEPUB2(t *testing.T) {
	files := minimalEPUB2(t, "<p>один</p>", "<p>два</p>")
	files["OEBPS/cover.jpeg"] = []byte("jpeg")
	files["OEBPS/toc.xhtml"] = xhtmlDoc("Содержание", `<p><a href="ch1.xhtml">Глава 1</a></p>`)
	withOPF(files, `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
<dc:identifier id="uid">x</dc:identifier><dc:title>Книга</dc:title><dc:language>ru</dc:language>
<meta name="cover" content="cover-img"/>
</metadata>
<manifest>
<item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>
<item id="cover-img" href="cover.jpeg" media-type="image/jpeg"/>
<item id="toc" href="toc.xhtml" media-type="application/xhtml+xml"/>
<item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
<item id="ch2" href="ch2.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine toc="ncx"><itemref idref="toc"/><itemref idref="ch1"/><itemref idref="ch2"/></spine>
<guide><reference type="toc" title="Содержание" href="toc.xhtml"/></guide>
</package>`)
	files["OEBPS/toc.ncx"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head/>
<navMap>
<navPoint id="p1" playOrder="1"><navLabel><text>Часть первая</text></navLabel><content src="ch1.xhtml"/>
  <navPoint id="p2" playOrder="2"><navLabel><text>Глава 1</text></navLabel><content src="ch1.xhtml#c1"/></navPoint>
</navPoint>
<navPoint id="p3" playOrder="3"><navLabel><text>Часть вторая</text></navLabel><content src="ch2.xhtml"/></navPoint>
</navMap></ncx>`)

	p := mustOpen(t, files)

	if p.Version != "2.0" {
		t.Errorf("version = %q", p.Version)
	}
	wantTOC := []tocEntry{
		{Title: "Часть первая", Path: "OEBPS/ch1.xhtml", Depth: 1},
		{Title: "Глава 1", Path: "OEBPS/ch1.xhtml", Fragment: "c1", Depth: 2},
		{Title: "Часть вторая", Path: "OEBPS/ch2.xhtml", Depth: 1},
	}
	if !reflect.DeepEqual(p.TOC, wantTOC) {
		t.Errorf("toc = %+v, want %+v", p.TOC, wantTOC)
	}
	if p.CoverImagePath != "OEBPS/cover.jpeg" {
		t.Errorf("cover = %q", p.CoverImagePath)
	}
	if got := p.Landmarks["toc"]; !reflect.DeepEqual(got, []string{"OEBPS/toc.xhtml"}) {
		t.Errorf("landmarks = %v", p.Landmarks)
	}
	if p.NavPath != "" {
		t.Errorf("nav = %q, want none in EPUB 2", p.NavPath)
	}
}

func TestOpenPackageResolvesPaths(t *testing.T) {
	files := minimalEPUB3(t)
	files["OEBPS/Text/ch 1.xhtml"] = xhtmlDoc("x", "<p>пробел в имени</p>")
	withOPF(files, opfHead3+`<dc:title>Книга</dc:title><dc:language>ru</dc:language></metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="c" href="Text/ch%201.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="c"/></spine></package>`)

	p := mustOpen(t, files)

	if len(p.Spine) != 1 || p.Spine[0].Path != "OEBPS/Text/ch 1.xhtml" {
		t.Fatalf("spine = %+v", p.Spine)
	}
	data, err := p.ReadFile(p.Spine[0].Path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(data, files["OEBPS/Text/ch 1.xhtml"]) {
		t.Errorf("ReadFile returned other bytes")
	}
}

func TestOpenPackageRefusesTraversal(t *testing.T) {
	t.Run("entry name", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		files["../evil.xhtml"] = []byte("evil")
		_, err := openBytes(buildEPUB(t, files), DefaultLimits())
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})
	t.Run("manifest href", func(t *testing.T) {
		files := minimalEPUB3(t)
		withOPF(files, opfHead3+`<dc:title>Книга</dc:title><dc:language>ru</dc:language></metadata>
<manifest><item id="x" href="../../x.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="x"/></spine></package>`)
		_, err := openBytes(buildEPUB(t, files), DefaultLimits())
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})
	t.Run("ReadFile", func(t *testing.T) {
		p := mustOpen(t, minimalEPUB3(t, "<p>x</p>"))
		if _, err := p.ReadFile("../OEBPS/ch1.xhtml"); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})
}

// addLyingEntry adds a deflated entry whose header claims claimed bytes
// while the data inflates to data.
func addLyingEntry(t *testing.T, zw *zip.Writer, name string, data []byte, claimed uint64) {
	t.Helper()
	var comp bytes.Buffer
	fw, err := flate.NewWriter(&comp, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = fw.Close(); err != nil {
		t.Fatal(err)
	}
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name:               name,
		Method:             zip.Deflate,
		CRC32:              crc32.ChecksumIEEE(data),
		CompressedSize64:   uint64(comp.Len()),
		UncompressedSize64: claimed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(comp.Bytes()); err != nil {
		t.Fatal(err)
	}
}

// epubWithExtra builds a minimal EPUB 3 and lets add write more entries.
func epubWithExtra(t *testing.T, add func(zw *zip.Writer)) []byte {
	t.Helper()
	base := buildEPUB(t, minimalEPUB3(t, "<p>текст</p>"))
	zr, err := zip.NewReader(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		if err := zw.Copy(f); err != nil {
			t.Fatal(err)
		}
	}
	add(zw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestOpenPackageZipBomb(t *testing.T) {
	const bomb = 50 << 20
	zeros := make([]byte, bomb)

	t.Run("entry budget", func(t *testing.T) {
		data := epubWithExtra(t, func(zw *zip.Writer) {
			addLyingEntry(t, zw, "OEBPS/bomb.xhtml", zeros, 1024)
		})
		lim := DefaultLimits()
		lim.MaxEntryUncompressed = 1 << 20
		p, err := openBytes(data, lim)
		if err != nil {
			t.Fatalf("openPackage: %v", err)
		}
		before := p.inflated
		_, err = p.ReadFile("OEBPS/bomb.xhtml")
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
		if got := p.inflated - before; got > lim.MaxEntryUncompressed+1 {
			t.Errorf("inflated %d bytes, limit %d", got, lim.MaxEntryUncompressed)
		}
	})

	t.Run("total budget", func(t *testing.T) {
		chunk := make([]byte, 600<<10)
		data := epubWithExtra(t, func(zw *zip.Writer) {
			addLyingEntry(t, zw, "OEBPS/a.xhtml", chunk, uint64(len(chunk)))
			addLyingEntry(t, zw, "OEBPS/b.xhtml", chunk, uint64(len(chunk)))
		})
		lim := DefaultLimits()
		lim.MaxEntryUncompressed = 1 << 20
		lim.MaxTotalUncompressed = 1 << 20
		p, err := openBytes(data, lim)
		if err != nil {
			t.Fatalf("openPackage: %v", err)
		}
		if _, err = p.ReadFile("OEBPS/a.xhtml"); err != nil {
			t.Fatalf("first entry: %v", err)
		}
		_, err = p.ReadFile("OEBPS/b.xhtml")
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
		if p.inflated > lim.MaxTotalUncompressed+1 {
			t.Errorf("inflated %d bytes in all, limit %d", p.inflated, lim.MaxTotalUncompressed)
		}
	})
}

func TestOpenPackageTooManyEntries(t *testing.T) {
	files := minimalEPUB3(t, "<p>x</p>")
	// container, opf, nav, ch1 and mimetype are five entries.
	for i := 0; len(files)+1 < 51; i++ {
		files[fmt.Sprintf("OEBPS/f%02d.css", i)] = []byte("p{}")
	}
	lim := DefaultLimits()
	lim.MaxEntries = 50
	_, err := openBytes(buildEPUB(t, files), lim)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	delete(files, "OEBPS/f00.css")
	if _, err := openBytes(buildEPUB(t, files), lim); err != nil {
		t.Fatalf("50 entries: %v", err)
	}
}

// encryptionXML wraps EncryptedData records into META-INF/encryption.xml.
func encryptionXML(records ...string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">
` + strings.Join(records, "\n") + `
</encryption>`)
}

// encrypted is one EncryptedData record. method is the whole
// EncryptionMethod element, or empty for none; uri empty leaves out the
// cipher reference.
func encrypted(method, uri string) string {
	ref := ""
	if uri != "" {
		ref = `<enc:CipherData><enc:CipherReference URI="` + uri + `"/></enc:CipherData>`
	}
	return `<enc:EncryptedData>` + method + ref + `</enc:EncryptedData>`
}

// method is an EncryptionMethod element naming alg.
func method(alg string) string {
	return `<enc:EncryptionMethod Algorithm="` + alg + `"/>`
}

func TestOpenPackageDRM(t *testing.T) {
	const font = "OEBPS/font.otf"
	const chapter = "OEBPS/ch1.xhtml"
	idpf := method(algIDPFFontObfuscation)
	aes := method("http://www.w3.org/2001/04/xmlenc#aes128-cbc")
	refused := map[string][]byte{
		"aes on a chapter":                encryptionXML(encrypted(aes, chapter)),
		"no method":                       encryptionXML(encrypted("", chapter)),
		"no method on a font":             encryptionXML(encrypted("", font)),
		"unknown algorithm on a font":     encryptionXML(encrypted(method("urn:example:custom"), font)),
		"obfuscation of a missing font":   encryptionXML(encrypted(idpf, "OEBPS/missing.otf")),
		"method without an algorithm":     encryptionXML(encrypted(`<enc:EncryptionMethod/>`, chapter)),
		"allowed and unspecified records": encryptionXML(encrypted(idpf, font), encrypted("", chapter)),
		"obfuscation without a resource":  encryptionXML(encrypted(idpf, "")),
		"obfuscation of a chapter":        encryptionXML(encrypted(idpf, chapter)),
		"encrypted key": encryptionXML(
			`<enc:EncryptedKey><enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#rsa-1_5"/></enc:EncryptedKey>`,
			encrypted(idpf, font)),
		"unreadable": []byte("<encryption><enc:EncryptedData"),
		// A record must hold exactly one method and one reference, and
		// neither may stand outside a record: a later field must never
		// stand in for an earlier, refused one.
		"record nested in a refused record": encryptionXML(`<enc:EncryptedData>` + aes +
			`<enc:CipherData><enc:CipherReference URI="` + chapter + `"/></enc:CipherData>` +
			encrypted(idpf, font) + `</enc:EncryptedData>`),
		"refused method followed by an allowed one": encryptionXML(encrypted(aes+idpf, font)),
		"allowed method followed by a refused one":  encryptionXML(encrypted(idpf+aes, font)),
		"chapter reference followed by a font one": encryptionXML(`<enc:EncryptedData>` + idpf +
			`<enc:CipherData><enc:CipherReference URI="` + chapter + `"/><enc:CipherReference URI="` + font +
			`"/></enc:CipherData></enc:EncryptedData>`),
		"method outside a record":    encryptionXML(aes, encrypted(idpf, font)),
		"reference outside a record": encryptionXML(`<enc:CipherReference URI="`+chapter+`"/>`, encrypted(idpf, font)),
	}
	for name, enc := range refused {
		t.Run(name, func(t *testing.T) {
			files := minimalEPUB3(t, "<p>x</p>")
			files[font] = []byte("font")
			files["META-INF/encryption.xml"] = enc
			_, err := openBytes(buildEPUB(t, files), DefaultLimits())
			if !errors.Is(err, ErrDRM) {
				t.Fatalf("err = %v, want ErrDRM", err)
			}
		})
	}
	// The extension speaks for a resource only when the manifest says
	// nothing specific; a declared non-font type, or a place in the spine,
	// is never an obfuscated font.
	t.Run("font extension on a spine chapter declared XHTML", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		files["OEBPS/ch1.otf"] = files[chapter]
		delete(files, chapter)
		withOPF(files, strings.ReplaceAll(string(files["OEBPS/content.opf"]), "ch1.xhtml", "ch1.otf"))
		files["META-INF/encryption.xml"] = encryptionXML(encrypted(idpf, "OEBPS/ch1.otf"))
		if _, err := openBytes(buildEPUB(t, files), DefaultLimits()); !errors.Is(err, ErrDRM) {
			t.Fatalf("err = %v, want ErrDRM", err)
		}
	})
	t.Run("font extension on an image", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		files[font] = []byte("font")
		withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), "</manifest>",
			`<item id="f" href="font.otf" media-type="image/png"/></manifest>`, 1))
		files["META-INF/encryption.xml"] = encryptionXML(encrypted(idpf, font))
		if _, err := openBytes(buildEPUB(t, files), DefaultLimits()); !errors.Is(err, ErrDRM) {
			t.Fatalf("err = %v, want ErrDRM", err)
		}
	})
	t.Run("spine document declared as a font", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		withOPF(files, strings.Replace(string(files["OEBPS/content.opf"]), `href="ch1.xhtml" media-type="application/xhtml+xml"`,
			`href="ch1.xhtml" media-type="font/otf"`, 1))
		files["META-INF/encryption.xml"] = encryptionXML(encrypted(idpf, chapter))
		if _, err := openBytes(buildEPUB(t, files), DefaultLimits()); !errors.Is(err, ErrDRM) {
			t.Fatalf("err = %v, want ErrDRM", err)
		}
	})
	t.Run("font listed under a generic media type", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		files["OEBPS/fonts/a.bin"] = []byte("font")
		opf := strings.Replace(string(files["OEBPS/content.opf"]), "</manifest>",
			`<item id="f" href="fonts/a.bin" media-type="font/otf"/>
<item id="g" href="font.otf" media-type="application/octet-stream"/></manifest>`, 1)
		withOPF(files, opf)
		files[font] = []byte("font")
		files["META-INF/encryption.xml"] = encryptionXML(encrypted(idpf, "OEBPS/fonts/a.bin"), encrypted(idpf, font))
		if _, err := openBytes(buildEPUB(t, files), DefaultLimits()); err != nil {
			t.Fatalf("err = %v, want none", err)
		}
	})
	for name, alg := range map[string]string{
		"idpf font obfuscation":  algIDPFFontObfuscation,
		"adobe font obfuscation": algAdobeFontObfuscation,
	} {
		t.Run(name, func(t *testing.T) {
			files := minimalEPUB3(t, "<p>x</p>")
			files[font] = []byte("font")
			files["META-INF/encryption.xml"] = encryptionXML(encrypted(method(alg), font))
			if _, err := openBytes(buildEPUB(t, files), DefaultLimits()); err != nil {
				t.Fatalf("err = %v, want none", err)
			}
		})
	}
}

func TestOpenPackageNotEPUB(t *testing.T) {
	random := make([]byte, 4096)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	noContainer := minimalEPUB3(t, "<p>x</p>")
	delete(noContainer, "META-INF/container.xml")
	missingOPF := minimalEPUB3(t, "<p>x</p>")
	delete(missingOPF, "OEBPS/content.opf")

	cases := map[string][]byte{
		"random bytes":     random,
		"no container":     buildEPUB(t, noContainer),
		"missing opf":      buildEPUB(t, missingOPF),
		"broken container": buildEPUB(t, map[string][]byte{"META-INF/container.xml": []byte("<container><rootfiles>")}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := openBytes(data, DefaultLimits())
			if !errors.Is(err, ErrNotEPUB) {
				t.Fatalf("err = %v, want ErrNotEPUB", err)
			}
		})
	}
}

func TestOpenPackageEntityExpansion(t *testing.T) {
	var dtd strings.Builder
	dtd.WriteString(`<!ENTITY lol0 "lol">`)
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&dtd, `<!ENTITY lol%d "%s">`, i, strings.Repeat(fmt.Sprintf("&lol%d;", i-1), 10))
	}
	files := minimalEPUB3(t, "<p>x</p>")
	withOPF(files, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE package [`+dtd.String()+`]>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="uid">x</dc:identifier>
<dc:title>&lol9;</dc:title><dc:language>ru</dc:language>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="ch1"/></spine></package>`)

	start := time.Now()
	p, err := openBytes(buildEPUB(t, files), DefaultLimits())
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if errors.Is(err, ErrNotEPUB) {
		return
	}
	if err != nil {
		t.Fatalf("err = %v, want ErrNotEPUB or a short title", err)
	}
	for _, title := range p.Meta.Titles {
		if len(title) > 1024 {
			t.Fatalf("title expanded to %d bytes", len(title))
		}
	}
}

func TestOpenPackageFixedLayout(t *testing.T) {
	files := minimalEPUB3(t, "<p>x</p>")
	withOPF(files, opfHead3+`<dc:title>Книга</dc:title><dc:language>ru</dc:language>
<meta property="rendition:layout">pre-paginated</meta>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="ch1"/></spine></package>`)
	if p := mustOpen(t, files); !p.FixedLayout {
		t.Errorf("FixedLayout = false, want true")
	}
	if p := mustOpen(t, minimalEPUB3(t, "<p>x</p>")); p.FixedLayout {
		t.Errorf("reflowable book read as fixed layout")
	}
}

func TestOpenPackageCreators(t *testing.T) {
	t.Run("epub3 refines", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		withOPF(files, opfHead3+`<dc:title>Книга</dc:title><dc:language>ru</dc:language>
<dc:creator id="a1">Лев Толстой</dc:creator>
<meta refines="#a1" property="file-as">Толстой, Лев Николаевич</meta>
<meta refines="#a1" property="role" scheme="marc:relators">aut</meta>
<dc:creator id="t1">Пётр Переводчик</dc:creator>
<meta refines="#t1" property="role" scheme="marc:relators">trl</meta>
<dc:contributor id="c1">Иван Художник</dc:contributor>
<meta refines="#c1" property="role" scheme="marc:relators">ill</meta>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="ch1"/></spine></package>`)
		p := mustOpen(t, files)
		want := []opfCreator{
			{Name: "Лев Толстой", FileAs: "Толстой, Лев Николаевич", Role: "aut"},
			{Name: "Пётр Переводчик", Role: "trl"},
		}
		if !reflect.DeepEqual(p.Meta.Creators, want) {
			t.Errorf("creators = %+v, want %+v", p.Meta.Creators, want)
		}
		if want := []opfCreator{{Name: "Иван Художник", Role: "ill"}}; !reflect.DeepEqual(p.Meta.Contributors, want) {
			t.Errorf("contributors = %+v, want %+v", p.Meta.Contributors, want)
		}
	})
	t.Run("epub2 attributes", func(t *testing.T) {
		files := minimalEPUB2(t, "<p>x</p>")
		opf := strings.Replace(string(files["OEBPS/content.opf"]),
			`<dc:creator opf:role="aut">Лев Толстой</dc:creator>`,
			`<dc:creator opf:role="aut" opf:file-as="Толстой, Лев">Лев Толстой</dc:creator>
<dc:creator>Без Роли</dc:creator>`, 1)
		p := mustOpen(t, withOPF(files, opf))
		want := []opfCreator{
			{Name: "Лев Толстой", FileAs: "Толстой, Лев", Role: "aut"},
			{Name: "Без Роли"},
		}
		if !reflect.DeepEqual(p.Meta.Creators, want) {
			t.Errorf("creators = %+v, want %+v", p.Meta.Creators, want)
		}
	})
}

func TestOpenPackageSeries(t *testing.T) {
	t.Run("series meta pair", func(t *testing.T) {
		files := minimalEPUB2(t, "<p>x</p>")
		opf := strings.Replace(string(files["OEBPS/content.opf"]), "</metadata>",
			`<meta name="`+metaSeries+`" content="Война и мир"/><meta name="`+metaSeriesIndex+`" content="2.0"/></metadata>`, 1)
		p := mustOpen(t, withOPF(files, opf))
		if p.Meta.Series != "Война и мир" || p.Meta.SeriesIndex != "2.0" {
			t.Errorf("series = %q #%q", p.Meta.Series, p.Meta.SeriesIndex)
		}
	})
	t.Run("epub3 collection", func(t *testing.T) {
		files := minimalEPUB3(t, "<p>x</p>")
		opf := strings.Replace(string(files["OEBPS/content.opf"]), "</metadata>",
			`<meta property="belongs-to-collection" id="c01">Хроники</meta>
<meta refines="#c01" property="collection-type">series</meta>
<meta refines="#c01" property="group-position">3</meta></metadata>`, 1)
		p := mustOpen(t, withOPF(files, opf))
		if p.Meta.Series != "Хроники" || p.Meta.SeriesIndex != "3" {
			t.Errorf("series = %q #%q", p.Meta.Series, p.Meta.SeriesIndex)
		}
	})
}

func TestOpenPackageDuplicateItemref(t *testing.T) {
	files := minimalEPUB3(t, "<p>один</p>", "<p>два</p>")
	opf := strings.Replace(string(files["OEBPS/content.opf"]),
		`<itemref idref="ch2"/>`, `<itemref idref="ch2"/>
<itemref idref="ch1"/>
<itemref idref="missing"/>`, 1)
	p := mustOpen(t, withOPF(files, opf))

	var paths []string
	for _, s := range p.Spine {
		paths = append(paths, s.Path)
	}
	if want := []string{"OEBPS/ch1.xhtml", "OEBPS/ch2.xhtml"}; !reflect.DeepEqual(paths, want) {
		t.Errorf("spine = %v, want %v", paths, want)
	}
	if want := []string{"ch1", "missing"}; !reflect.DeepEqual(p.SkippedItemrefs, want) {
		t.Errorf("skipped = %v, want %v", p.SkippedItemrefs, want)
	}
}

func TestOpenPackageMeta(t *testing.T) {
	published := time.Now().AddDate(-25, 0, 0).Format(time.DateOnly)
	files := minimalEPUB2(t, "<p>x</p>")
	opf := strings.Replace(string(files["OEBPS/content.opf"]), "</metadata>",
		`<dc:description>&lt;p&gt;Аннотация&lt;/p&gt;</dc:description>
<dc:subject>Фантастика</dc:subject><dc:subject>Science Fiction</dc:subject>
<dc:date opf:event="publication">`+published+`</dc:date>
<dc:publisher>Издательство</dc:publisher>
<dc:identifier opf:scheme="ISBN">978-5-17-000000-0</dc:identifier>
<dc:language>en</dc:language>
</metadata>`, 1)
	p := mustOpen(t, withOPF(files, opf))
	m := p.Meta
	if m.Description != "<p>Аннотация</p>" {
		t.Errorf("description = %q", m.Description)
	}
	if want := []string{"Фантастика", "Science Fiction"}; !reflect.DeepEqual(m.Subjects, want) {
		t.Errorf("subjects = %v", m.Subjects)
	}
	if want := []string{published}; !reflect.DeepEqual(m.Dates, want) {
		t.Errorf("dates = %v", m.Dates)
	}
	if m.Publisher != "Издательство" {
		t.Errorf("publisher = %q", m.Publisher)
	}
	if want := []string{"ru", "en"}; !reflect.DeepEqual(m.Languages, want) {
		t.Errorf("languages = %v", m.Languages)
	}
	if want := []string{"Тестовая книга"}; !reflect.DeepEqual(m.Titles, want) {
		t.Errorf("titles = %v", m.Titles)
	}
	found := false
	for _, id := range m.Identifiers {
		if id.Scheme == "ISBN" && id.Value == "978-5-17-000000-0" {
			found = true
		}
	}
	if !found {
		t.Errorf("identifiers = %+v, want the ISBN", m.Identifiers)
	}
}
