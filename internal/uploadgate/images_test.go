package uploadgate

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"runtime"
	"testing"
)

func TestReencodeStripsTrailingPayload(t *testing.T) {
	var src bytes.Buffer
	if err := png.Encode(&src, testImage()); err != nil {
		t.Fatal(err)
	}
	input := append(src.Bytes(), bytes.Repeat([]byte("ZIP"), 400)...)
	out, mime, err := ReencodeImage(input, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("mime = %q", mime)
	}
	if bytes.Equal(input, out) {
		t.Fatal("source bytes survived re-encoding")
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("ZIPZIPZIP")) {
		t.Fatal("trailing payload survived")
	}
}

func TestReencodeDropsExif(t *testing.T) {
	var src bytes.Buffer
	if err := jpeg.Encode(&src, testImage(), nil); err != nil {
		t.Fatal(err)
	}
	exif := append([]byte{0xe1, 0, 20}, []byte("Exif\x00\x00PRIVATE")...)
	input := append([]byte{0xff, 0xd8, 0xff}, exif...)
	input = append(input, src.Bytes()[2:]...)
	out, mime, err := ReencodeImage(input, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("mime = %q", mime)
	}
	if bytes.Contains(out, []byte("PRIVATE")) || bytes.Contains(out, []byte("Exif")) {
		t.Fatal("EXIF survived")
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}
}

func TestReencodeRefusesSVG(t *testing.T) {
	for _, input := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
		`<!-- hello --><svg xmlns="http://www.w3.org/2000/svg"/>`,
	} {
		if _, _, err := ReencodeImage([]byte(input), DefaultLimits()); err == nil {
			t.Fatal("SVG accepted")
		}
	}
}

func TestReencodeRefusesPNGSignatureOnly(t *testing.T) {
	if _, _, err := ReencodeImage([]byte("\x89PNG\r\n\x1a\n"), DefaultLimits()); err == nil {
		t.Fatal("signature-only PNG accepted")
	}
}

func TestReencodeDecompressionBomb(t *testing.T) {
	data := pngHeader(20000, 20000)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, _, err := ReencodeImage(data, DefaultLimits())
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("huge canvas accepted")
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 16<<20 {
		t.Fatalf("allocated %d bytes before refusal", grew)
	}
}

func TestReencodeAnimatedGIFFirstFrame(t *testing.T) {
	first := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	second := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	first.SetColorIndex(0, 0, 1)
	second.SetColorIndex(0, 0, 1)
	second.SetColorIndex(1, 1, 1)
	var src bytes.Buffer
	if err := gif.EncodeAll(&src, &gif.GIF{Image: []*image.Paletted{first, second}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	out, _, err := ReencodeImage(src.Bytes(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	got, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := got.At(1, 1).RGBA()
	if r != 0 || g != 0 || b != 0 {
		t.Fatal("output is not the first frame")
	}
	if bytes.Contains(out, []byte("NETSCAPE")) {
		t.Fatal("animation metadata survived")
	}
}

func testImage() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 40), G: uint8(y * 40), B: 80, A: 255})
		}
	}
	return img
}

func pngHeader(width, height uint32) []byte {
	var out bytes.Buffer
	out.Write([]byte("\x89PNG\r\n\x1a\n"))
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], 13)
	out.Write(length[:])
	chunk := []byte("IHDR")
	var dims [13]byte
	binary.BigEndian.PutUint32(dims[0:4], width)
	binary.BigEndian.PutUint32(dims[4:8], height)
	dims[8], dims[9] = 8, 0
	chunk = append(chunk, dims[:]...)
	crc := crc32.ChecksumIEEE(chunk)
	var sum [4]byte
	binary.BigEndian.PutUint32(sum[:], crc)
	out.Write(chunk)
	out.Write(sum[:])
	return out.Bytes()
}
