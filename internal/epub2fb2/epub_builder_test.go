package epub2fb2

import (
	"archive/zip"
	"bytes"
	"fmt"
	"sort"
	"strings"
	"testing"
)

const containerXML = `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`

// buildEPUB zips the files into an EPUB: mimetype first and stored, the rest
// deflated in name order, so the bytes are the same on every run.
func buildEPUB(t testing.TB, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("application/epub+zip")); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if name != "mimetype" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// xhtmlDoc wraps body markup into an XHTML document with the EPUB namespace.
func xhtmlDoc(title, body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>` + title + `</title></head>
<body>` + body + `</body>
</html>`)
}

// minimalEPUB3 is an EPUB 3 package in OEBPS/ with a nav document and one
// spine document per chapter body (ch1.xhtml, ch2.xhtml, …).
func minimalEPUB3(t testing.TB, chapters ...string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{"META-INF/container.xml": []byte(containerXML)}
	var manifest, spine, nav strings.Builder
	for i, body := range chapters {
		name := fmt.Sprintf("ch%d.xhtml", i+1)
		fmt.Fprintf(&manifest, `<item id="ch%d" href="%s" media-type="application/xhtml+xml"/>`+"\n", i+1, name)
		fmt.Fprintf(&spine, `<itemref idref="ch%d"/>`+"\n", i+1)
		fmt.Fprintf(&nav, `<li><a href="%s">Глава %d</a></li>`, name, i+1)
		files["OEBPS/"+name] = xhtmlDoc(fmt.Sprintf("Глава %d", i+1), body)
	}
	files["OEBPS/content.opf"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="uid">urn:uuid:00000000-0000-4000-8000-000000000001</dc:identifier>
<dc:title>Тестовая книга</dc:title>
<dc:creator id="cr1">Лев Толстой</dc:creator>
<dc:language>ru</dc:language>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
` + manifest.String() + `</manifest>
<spine>
` + spine.String() + `</spine>
</package>`)
	files["OEBPS/nav.xhtml"] = xhtmlDoc("Оглавление", `<nav epub:type="toc"><ol>`+nav.String()+`</ol></nav>`)
	return files
}

// minimalEPUB2 is an EPUB 2 package in OEBPS/ with an NCX and one spine
// document per chapter body.
func minimalEPUB2(t testing.TB, chapters ...string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{"META-INF/container.xml": []byte(containerXML)}
	var manifest, spine, nav strings.Builder
	for i, body := range chapters {
		name := fmt.Sprintf("ch%d.xhtml", i+1)
		fmt.Fprintf(&manifest, `<item id="ch%d" href="%s" media-type="application/xhtml+xml"/>`+"\n", i+1, name)
		fmt.Fprintf(&spine, `<itemref idref="ch%d"/>`+"\n", i+1)
		fmt.Fprintf(&nav, `<navPoint id="np%d" playOrder="%d"><navLabel><text>Глава %d</text></navLabel><content src="%s"/></navPoint>`,
			i+1, i+1, i+1, name)
		files["OEBPS/"+name] = xhtmlDoc(fmt.Sprintf("Глава %d", i+1), body)
	}
	files["OEBPS/content.opf"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
<dc:identifier id="uid">urn:uuid:00000000-0000-4000-8000-000000000002</dc:identifier>
<dc:title>Тестовая книга</dc:title>
<dc:creator opf:role="aut">Лев Толстой</dc:creator>
<dc:language>ru</dc:language>
</metadata>
<manifest>
<item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>
` + manifest.String() + `</manifest>
<spine toc="ncx">
` + spine.String() + `</spine>
</package>`)
	files["OEBPS/toc.ncx"] = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1">
<head></head><docTitle><text>Тестовая книга</text></docTitle>
<navMap>` + nav.String() + `</navMap>
</ncx>`)
	return files
}
