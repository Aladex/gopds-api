package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopds-api/internal/epub2fb2"
)

// epubFiles is a small EPUB 3 book.
func epubFiles() map[string]string {
	return map[string]string{
		"META-INF/container.xml": `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OEBPS/content.opf": `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="uid">x</dc:identifier><dc:title>Книга</dc:title><dc:creator>Лев Толстой</dc:creator><dc:language>ru</dc:language>
</metadata>
<manifest><item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="ch1"/></spine>
</package>`,
		"OEBPS/ch1.xhtml": `<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Глава</title></head>
<body><h1>Глава первая</h1><p>Текст главы.</p></body></html>`,
	}
}

// writeEPUB zips files into dir/name, mimetype first.
func writeEPUB(t *testing.T, dir, name string, files map[string]string) string {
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
	for n, body := range files {
		w, err := zw.Create(n)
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
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunCLI(t *testing.T) {
	dir := t.TempDir()
	in := writeEPUB(t, dir, "book.epub", epubFiles())

	t.Run("converts", func(t *testing.T) {
		out := filepath.Join(dir, "out", "book.fb2")
		if err := os.Mkdir(filepath.Dir(out), 0o700); err != nil {
			t.Fatal(err)
		}
		rep := filepath.Join(dir, "report.json")
		var stdout, stderr bytes.Buffer
		if code := run([]string{"--report", rep, "--source-name", "Книга.epub", in, out}, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		fb2, err := os.ReadFile(out)
		if err != nil || !bytes.Contains(fb2, []byte("Текст главы.")) {
			t.Fatalf("fb2: %v\n%s", err, fb2)
		}
		var r epub2fb2.Report
		data, err := os.ReadFile(rep)
		if err != nil {
			t.Fatal(err)
		}
		if jerr := json.Unmarshal(data, &r); jerr != nil || r.Coverage.SourceWords != 4 || r.Coverage.MissingWords != 0 {
			t.Errorf("report: %v %+v", jerr, r)
		}
		entries, err := os.ReadDir(filepath.Dir(out))
		if err != nil || len(entries) != 1 {
			t.Errorf("target dir holds %v (%v), want only the FB2", entries, err)
		}
	})
	// A book with no title is named after the source file: the given name,
	// else the input file's own.
	t.Run("source name", func(t *testing.T) {
		files := epubFiles()
		files["OEBPS/content.opf"] = strings.Replace(files["OEBPS/content.opf"], "<dc:title>Книга</dc:title>", "", 1)
		untitled := writeEPUB(t, dir, "untitled.epub", files)
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"--source-name", "Имя книги.epub"}, "<book-title>Имя книги</book-title>"},
			{nil, "<book-title>untitled</book-title>"},
		} {
			out := filepath.Join(dir, "untitled.fb2")
			var stdout, stderr bytes.Buffer
			if code := run(append(c.args, untitled, out), &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			if fb2, err := os.ReadFile(out); err != nil || !bytes.Contains(fb2, []byte(c.want)) {
				t.Errorf("%q: no %s in the FB2 (%v)", c.args, c.want, err)
			}
		}
	})
	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{nil, {in}, {"--bogus", in, "x.fb2"}, {in, "a", "b"}} {
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage") {
				t.Errorf("%q: exit %d, stderr %q", args, code, stderr.String())
			}
		}
	})
	t.Run("refused", func(t *testing.T) {
		files := epubFiles()
		files["META-INF/encryption.xml"] = `<?xml version="1.0"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">
<enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/>
<enc:CipherData><enc:CipherReference URI="OEBPS/ch1.xhtml"/></enc:CipherData></enc:EncryptedData></encryption>`
		drm := writeEPUB(t, dir, "drm.epub", files)
		out := filepath.Join(dir, "drm.fb2")
		var stdout, stderr bytes.Buffer
		if code := run([]string{drm, out}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "DRM") {
			t.Errorf("exit %d, stderr %q", code, stderr.String())
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("an FB2 was written for a refused book: %v", err)
		}
	})
	// The report and the FB2 must not name the same file: spelled the
	// same, spelled differently, or through a link to an existing file.
	// Nothing is written, and the command is a usage error.
	t.Run("output and report collide", func(t *testing.T) {
		out := filepath.Join(dir, "same.fb2")
		link := filepath.Join(dir, "alias.json")
		if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(out, link); err != nil {
			t.Fatal(err)
		}
		for _, rep := range []string{out, filepath.Join(dir, "sub", "..", "same.fb2"), link} {
			var stdout, stderr bytes.Buffer
			code := run([]string{"--report", rep, in, out}, &stdout, &stderr)
			if code != exitUsage || !strings.Contains(stderr.String(), "same file") {
				t.Errorf("%s: exit %d, stderr %q", rep, code, stderr.String())
			}
			if data, err := os.ReadFile(out); err != nil || string(data) != "old" {
				t.Errorf("%s: the output was written: %q %v", rep, data, err)
			}
		}
		// Before either file exists the spellings decide.
		fresh := filepath.Join(dir, "fresh.fb2")
		var stdout, stderr bytes.Buffer
		sep := string(filepath.Separator)
		if code := run([]string{"--report", dir + sep + "." + sep + "fresh.fb2", in, fresh}, &stdout, &stderr); code != exitUsage {
			t.Errorf("fresh: exit %d, stderr %q", code, stderr.String())
		}
		if _, err := os.Stat(fresh); !os.IsNotExist(err) {
			t.Errorf("fresh: a file was written: %v", err)
		}
		// A directory reached through a link is the same directory, also
		// before either file, or a subdirectory below the link, exists.
		realDir := filepath.Join(dir, "real")
		if err := os.MkdirAll(filepath.Join(realDir, "deep"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realDir, filepath.Join(dir, "alias")); err != nil {
			t.Fatal(err)
		}
		for _, c := range [][2]string{
			{filepath.Join(dir, "alias", "book.fb2"), filepath.Join(realDir, "book.fb2")},
			{filepath.Join(realDir, "deep", "book.fb2"), filepath.Join(dir, "alias", "deep", "book.fb2")},
			{filepath.Join(dir, "alias", "new", "..", "book.fb2"), filepath.Join(realDir, "book.fb2")},
		} {
			var stdout, stderr bytes.Buffer
			if code := run([]string{"--report", c[0], in, c[1]}, &stdout, &stderr); code != exitUsage {
				t.Errorf("%s and %s: exit %d, stderr %q", c[0], c[1], code, stderr.String())
			}
			for _, p := range c {
				if _, err := os.Lstat(p); !os.IsNotExist(err) {
					t.Errorf("%s: a file was written: %v", p, err)
				}
			}
		}
		// A hard link is another name of the same existing file.
		hard := filepath.Join(dir, "hard.json")
		if err := os.Link(out, hard); err != nil {
			t.Fatal(err)
		}
		var out1, err1 bytes.Buffer
		if code := run([]string{"--report", hard, in, out}, &out1, &err1); code != exitUsage {
			t.Errorf("hard link: exit %d, stderr %q", code, err1.String())
		}
		// Paths that part in the part that does not exist yet are distinct:
		// the command goes on, and fails to write into missing directories.
		var out3, err3 bytes.Buffer
		missingA := filepath.Join(dir, "alias", "a", "x", "book.fb2")
		missingB := filepath.Join(realDir, "a", "y", "book.fb2")
		if code := run([]string{"--report", missingA, in, missingB}, &out3, &err3); code != exitRefused {
			t.Errorf("distinct missing directories: exit %d, stderr %q", code, err3.String())
		}
		// Different files in one aliased directory are no collision.
		var out2, err2 bytes.Buffer
		if code := run([]string{"--report", filepath.Join(dir, "alias", "book.json"), in, filepath.Join(realDir, "book.fb2")},
			&out2, &err2); code != exitOK {
			t.Errorf("distinct files: exit %d, stderr %q", code, err2.String())
		}
	})
	t.Run("missing input", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := run([]string{filepath.Join(dir, "none.epub"), filepath.Join(dir, "none.fb2")}, &stdout, &stderr); code != 1 {
			t.Errorf("exit %d, stderr %q", code, stderr.String())
		}
	})
}

// TestWriteAtomicFailureKeepsDestination: a write that fails before the
// rename leaves an existing destination as it was, and no temporary file.
func TestWriteAtomicFailureKeepsDestination(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "book.fb2")
	if err := os.WriteFile(dest, []byte("old book"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := writeTemp
	defer func() { writeTemp = old }()
	writeTemp = func(f *os.File, data []byte) error {
		if _, err := f.Write(data[:len(data)/2]); err != nil {
			return err
		}
		return errors.New("disk full")
	}
	if err := writeAtomic(dest, []byte("new book, written in full")); err == nil {
		t.Fatal("the failed write reported success")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "old book" {
		t.Errorf("destination = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("dir holds %v (%v), want only the destination", entries, err)
	}
}
