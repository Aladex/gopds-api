package fb2image_test

import (
	"bytes"
	"errors"
	"testing"

	"gopds-api/internal/fb2image"
)

// webpHeader is the RIFF/WEBP magic and nothing else: enough for every check
// that decides by leading bytes.
func webpHeader() []byte {
	return []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")
}

// activeSVGs are SVG payloads as books carry them, each able to run script
// in whatever renders it. A comment before the root is what makes a browser's
// content sniffing call the bytes text/html.
var activeSVGs = map[string]string{
	"bare":            `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
	"comment first":   `<!-- cover --><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`,
	"prolog first":    `<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg"/>`,
	"byte-order mark": "\ufeff<svg xmlns=\"http://www.w3.org/2000/svg\"/>",
	"doctype first":   `<!DOCTYPE svg><svg/>`,
}

// SVG is a document, not a picture: it can carry script and fetch from the
// network, and it would do so in the site's origin when a cover is opened,
// or in a reader's software inside an EPUB. Normalize refuses it for every
// caller, with its own reason, so the caller drops it as it drops any
// picture it cannot place. Nothing tries to clean it.
func TestNormalize_RefusesSVG(t *testing.T) {
	for name, svg := range activeSVGs {
		t.Run(name, func(t *testing.T) {
			out, mime, err := fb2image.Normalize([]byte(svg))
			if !errors.Is(err, fb2image.ErrUnsafeFormat) {
				t.Fatalf("err = %v, want ErrUnsafeFormat", err)
			}
			if out != nil || mime != "" {
				t.Fatalf("Normalize gave %d bytes as %q, want nothing", len(out), mime)
			}
		})
	}
}

// RasterType is what a stored cover may be served as: one of the four
// raster types, by its leading bytes alone, or nothing. It never names a
// type a browser would treat as a document, and never trusts a name.
func TestRasterType(t *testing.T) {
	jpeg, png, gif := encodeJPEG(t), encodePNG(t), encodeGIF(t)
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"jpeg", jpeg, fb2image.MimeJPEG},
		{"png", png, fb2image.MimePNG},
		{"gif", gif, fb2image.MimeGIF},
		{"webp", webpHeader(), fb2image.MimeWEBP},
		{"svg", []byte(activeSVGs["bare"]), ""},
		{"comment-prefixed svg", []byte(activeSVGs["comment first"]), ""},
		{"html", []byte("<!DOCTYPE html><html><script>alert(1)</script></html>"), ""},
		{"xml", []byte(`<?xml version="1.0"?><x/>`), ""},
		{"bmp", encodeBMP(t), ""},
		{"text", []byte("plain text"), ""},
		{"empty", nil, ""},
		{"riff that is not webp", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fb2image.RasterType(tc.data); got != tc.want {
				t.Fatalf("RasterType = %q, want %q", got, tc.want)
			}
		})
	}
	// The raster types still pass Normalize byte for byte.
	for _, data := range [][]byte{jpeg, png, gif, webpHeader()} {
		out, mime, err := fb2image.Normalize(data)
		if err != nil || !bytes.Equal(out, data) || mime != fb2image.RasterType(data) {
			t.Errorf("a %s was not passed through: %v", mime, err)
		}
	}
}

// bmpHeader is a BMP file header and the size field of a BITMAPINFOHEADER:
// enough for every check that decides by leading bytes.
func bmpHeader() []byte {
	return append([]byte("BM\x46\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00"), 40, 0, 0, 0)
}

// CoverType is what a stored cover may be served as: the four rasters, and
// BMP and TIFF as themselves, which are not active content and which old
// covers, stored before the scanner normalised them, still are. Each is
// named by its leading bytes; a text that merely starts with "BM" is not a
// bitmap.
func TestCoverType(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"jpeg", encodeJPEG(t), fb2image.MimeJPEG},
		{"png", encodePNG(t), fb2image.MimePNG},
		{"gif", encodeGIF(t), fb2image.MimeGIF},
		{"webp", webpHeader(), fb2image.MimeWEBP},
		{"bmp encoded", encodeBMP(t), fb2image.MimeBMP},
		{"bmp header", bmpHeader(), fb2image.MimeBMP},
		{"tiff little-endian", []byte("II*\x00\x08\x00\x00\x00"), fb2image.MimeTIFF},
		{"tiff big-endian", []byte("MM\x00*\x00\x00\x00\x08"), fb2image.MimeTIFF},
		{"prose starting with BM", []byte("BMW is a car, and this is a page <script>alert(1)</script>"), ""},
		{"svg", []byte(activeSVGs["comment first"]), ""},
		{"html", []byte("<!DOCTYPE html><html><script>alert(1)</script></html>"), ""},
		{"xml", []byte(`<?xml version="1.0"?><x/>`), ""},
		{"empty", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fb2image.CoverType(tc.data); got != tc.want {
				t.Fatalf("CoverType = %q, want %q", got, tc.want)
			}
		})
	}
}
