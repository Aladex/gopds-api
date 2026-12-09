package uploadgate

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestExtractedMetadataLimitsAfterNormalization(t *testing.T) {
	for _, name := range []string{"contributors", "isbn_bytes", "normalized_title"} {
		t.Run(name, func(t *testing.T) {
			opt := testOptions()
			input := gateFB2("Title", `<p>Safe text.</p>`, "", nil)
			switch name {
			case "contributors":
				opt.Limits.Meta.MaxContributors = 1
				input = strings.Replace(input, "</author>", `</author><author><first-name>Other</first-name><last-name>Writer</last-name></author>`, 1)
			case "isbn_bytes":
				input = strings.Replace(
					input, "</description>",
					`<publish-info><isbn>`+strings.Repeat("я", 32)+`</isbn></publish-info></description>`, 1,
				)
			case "normalized_title":
				input = strings.Replace(input, "<book-title>Title</book-title>", "<book-title>"+strings.Repeat("\u0958", 256)+"</book-title>", 1)
			}
			got, err := Canonicalize(context.Background(), []byte(input), opt)
			if err != nil {
				t.Fatal(err)
			}
			lim := ClampLimits(opt.Limits)
			if len(got.Meta.Authors)+len(got.Meta.Translators) > lim.Meta.MaxContributors {
				t.Error("contributors limit bypassed")
			}
			if len(got.Meta.ISBN) > lim.Meta.MaxISBNBytes {
				t.Errorf("ISBN has %d bytes, cap is %d", len(got.Meta.ISBN), lim.Meta.MaxISBNBytes)
			}
			if utf8.RuneCountInString(got.Meta.Title) > lim.Meta.MaxTitleRunes {
				t.Errorf("title has %d runes, cap is %d", utf8.RuneCountInString(got.Meta.Title), lim.Meta.MaxTitleRunes)
			}
		})
	}
}

func TestAggregateImagePixelsLimitOnly(t *testing.T) {
	var payload bytes.Buffer
	if err := png.Encode(&payload, testImage()); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(payload.Bytes())
	input := gateFB2("Images", `<p>Text<image l:href="#a"/><image l:href="#b"/></p>`, "", []string{
		`<binary id="a" content-type="image/png">` + encoded + `</binary>`,
		`<binary id="b" content-type="image/png">` + encoded + `</binary>`,
	})
	opt := testOptions()
	opt.Limits.MaxTotalPixels = 16
	got, err := Canonicalize(context.Background(), []byte(input), opt)
	if err != nil {
		t.Fatal(err)
	}
	doc := parseGateDoc(t, got.FB2)
	if len(doc.Binary) != 1 || len(got.Report.DroppedImages) != 1 {
		t.Fatalf("aggregate pixels not enforced: binaries=%d drops=%+v", len(doc.Binary), got.Report.DroppedImages)
	}
}

func TestImageSideLimitOnly(t *testing.T) {
	var payload bytes.Buffer
	if err := png.Encode(&payload, testImage()); err != nil {
		t.Fatal(err)
	}
	lim := DefaultLimits()
	lim.MaxImageSide = 3
	_, _, err := ReencodeImage(payload.Bytes(), lim)
	if !errors.Is(err, ErrImageRefused) {
		t.Fatalf("4x4 image accepted with side cap 3: %v", err)
	}
}

func TestEnvelopePixelFixtureCanonicalAdmission(t *testing.T) {
	assertEnvelopePixelAdmission(t, syntheticEnvelopeFB2(t, "pixels", 0))
}

func assertEnvelopePixelAdmission(t *testing.T, data []byte) {
	t.Helper()
	got, err := Canonicalize(context.Background(), data, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	doc := parseGateDoc(t, got.FB2)
	if len(doc.Binary) != 16 {
		t.Fatalf("canonical fixture has %d binaries, want 16; drops=%+v", len(doc.Binary), got.Report.DroppedImages)
	}
	var total int64
	for id, binary := range doc.Binary {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(binary.Data))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Width != 4000 || cfg.Height != 4000 {
			t.Errorf("%s dimensions are %dx%d, want 4000x4000", id, cfg.Width, cfg.Height)
		}
		total += int64(cfg.Width) * int64(cfg.Height)
	}
	if total != 256_000_000 {
		t.Fatalf("total pixels = %d, want 256000000", total)
	}
}
