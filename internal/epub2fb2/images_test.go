package epub2fb2

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"reflect"
	"strings"
	"testing"

	"gopds-api/internal/fb2image"
)

// pngBytes is a w×h PNG.
func pngBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// jpegBytes is a w×h JPEG.
func jpegBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImageStore(t *testing.T) {
	files := testImages(t)
	reads := map[string]int{}
	rep := &reportBuilder{}
	s := newImageStore(func(p string) ([]byte, error) {
		reads[p]++
		if p == "OEBPS/huge.png" {
			return nil, ErrTooLarge
		}
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, errors.New("no such file")
	}, rep)

	cover, ok := s.SetCover("OEBPS/cover.png")
	if !ok || cover != "cover.png" {
		t.Fatalf("SetCover = %q, %v; want cover.png", cover, ok)
	}
	a1, ok1 := s.Add("OEBPS/img/a.png")
	a2, ok2 := s.Add("OEBPS/img/a.png")
	if !ok1 || !ok2 || a1 != "img1.png" || a2 != a1 || reads["OEBPS/img/a.png"] != 1 {
		t.Errorf("same path twice: %q %v, %q %v, %d reads; want img1.png once", a1, ok1, a2, ok2, reads["OEBPS/img/a.png"])
	}
	if id, ok := s.Add("OEBPS/img/bad.png"); ok || id != "" {
		t.Errorf("refused image: %q, %v", id, ok)
	}
	if id, ok := s.Add("OEBPS/img/bad.png"); ok || id != "" {
		t.Errorf("refused image again: %q, %v", id, ok)
	}
	if id, ok := s.Add("OEBPS/img/missing.png"); ok || id != "" {
		t.Errorf("missing image: %q, %v", id, ok)
	}
	if b, ok := s.Add("OEBPS/img/b.jpg"); !ok || b != "img2.jpg" {
		t.Errorf("second image = %q, %v; want img2.jpg", b, ok)
	}
	if id, ok := s.Add("OEBPS/cover.png"); !ok || id != cover {
		t.Errorf("cover added again = %q, %v; want %s", id, ok, cover)
	}

	var ids []string
	for _, b := range s.Binaries() {
		ids = append(ids, b.ID+" "+b.ContentType)
		if len(b.Data) == 0 {
			t.Errorf("binary %s is empty", b.ID)
		}
	}
	if want := []string{"cover.png image/png", "img1.png image/png", "img2.jpg image/jpeg"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("binaries = %q, want %q", ids, want)
	}

	dropped := rep.report().Dropped
	if len(dropped) != 2 || dropped[0].Kind != DropImage || dropped[0].Path != "OEBPS/img/bad.png" ||
		!strings.Contains(dropped[0].Reason, "not recognized") || dropped[1].Path != "OEBPS/img/missing.png" {
		t.Errorf("dropped = %+v, want the refused image once with its reason, then the missing one", dropped)
	}
	if s.Err() != nil {
		t.Errorf("Err = %v before any budget overflow", s.Err())
	}
	if _, ok := s.Add("OEBPS/huge.png"); ok || !errors.Is(s.Err(), ErrTooLarge) {
		t.Errorf("a read past the budget: ok %v, Err %v; want ErrTooLarge kept", ok, s.Err())
	}
}

func TestImageStoreCoverAfterAdd(t *testing.T) {
	files := testImages(t)
	s := newImageStore(func(p string) ([]byte, error) { return files[p], nil }, &reportBuilder{})
	a, _ := s.Add("OEBPS/img/a.png")
	c, _ := s.Add("OEBPS/cover.png")
	id, ok := s.SetCover("OEBPS/cover.png")
	if !ok || id != c {
		t.Fatalf("SetCover after Add = %q, %v; want the id already given, %s", id, ok, c)
	}
	bins := s.Binaries()
	if len(bins) != 2 || bins[0].ID != c || bins[1].ID != a {
		t.Errorf("binaries = %+v, want the cover first", bins)
	}
}

// TestImageStoreSVG: an SVG is refused and reported, as a cover and as an
// illustration alike, whichever is asked first: fb2image refuses SVG for
// every caller, because it can carry script into whatever opens the book.
func TestImageStoreSVG(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><text id="source-id">Cover</text></svg>`)
	reason := fb2image.ErrUnsafeFormat.Error()

	for _, order := range []string{"cover first", "illustration first"} {
		t.Run(order, func(t *testing.T) {
			rep := &reportBuilder{}
			s := newImageStore(func(string) ([]byte, error) { return svg, nil }, rep)
			calls := []func() (string, bool){
				func() (string, bool) { return s.SetCover("OEBPS/cover.svg") },
				func() (string, bool) { return s.Add("OEBPS/cover.svg") },
			}
			if order == "illustration first" {
				calls[0], calls[1] = calls[1], calls[0]
			}
			for _, call := range calls {
				if id, ok := call(); ok || id != "" {
					t.Errorf("an SVG was kept as %q", id)
				}
			}
			if bins := s.Binaries(); len(bins) != 0 {
				t.Errorf("binaries = %+v, want none", bins)
			}
			got := rep.report().Dropped
			if len(got) != 1 || got[0].Kind != DropImage || got[0].Path != "OEBPS/cover.svg" || got[0].Reason != reason {
				t.Errorf("dropped = %+v, want the SVG once, for %q", got, reason)
			}
		})
	}
}
