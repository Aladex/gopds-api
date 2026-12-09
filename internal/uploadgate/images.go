package uploadgate

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// ErrImageRefused marks bytes that are not a bounded raster image we can re-encode.
var ErrImageRefused = errors.New("uploadgate: image refused")

// ReencodeImage decodes one bounded raster and creates a new PNG or JPEG. No
// source metadata, trailing payload, animation frame or original byte sequence is retained.
//
//nolint:gocritic,gocyclo // Limits are values in the phase interface; raster checks stay explicit.
func ReencodeImage(data []byte, lim Limits) ([]byte, string, error) {
	lim = ClampLimits(lim)
	if len(data) == 0 || int64(len(data)) > lim.MaxImageBytes {
		return nil, "", fmt.Errorf("%w: encoded size %d", ErrImageRefused, len(data))
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrImageRefused, err)
	}
	switch format {
	case "jpeg", "png", "gif", "webp", "bmp", "tiff":
	default:
		return nil, "", fmt.Errorf("%w: format %q", ErrImageRefused, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > lim.MaxImageSide || cfg.Height > lim.MaxImageSide ||
		int64(cfg.Width)*int64(cfg.Height) > int64(lim.MaxImagePixels) {
		return nil, "", fmt.Errorf("%w: dimensions %dx%d", ErrImageRefused, cfg.Width, cfg.Height)
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil || decodedFormat != format {
		return nil, "", fmt.Errorf("%w: full decode", ErrImageRefused)
	}
	bounds := img.Bounds()
	if bounds.Dx() != cfg.Width || bounds.Dy() != cfg.Height {
		return nil, "", fmt.Errorf("%w: inconsistent dimensions", ErrImageRefused)
	}
	var out bytes.Buffer
	_, paletted := img.(*image.Paletted)
	opaque := false
	if o, ok := img.(interface{ Opaque() bool }); ok {
		opaque = o.Opaque()
	}
	mime := mimeJPEG
	if paletted || !opaque {
		mime = mimePNG
		err = png.Encode(&out, img)
	} else {
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: jpegQuality})
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: encode: %v", ErrImageRefused, err)
	}
	if out.Len() == 0 || int64(out.Len()) > lim.MaxImageBytes {
		return nil, "", fmt.Errorf("%w: re-encoded size %d", ErrImageRefused, out.Len())
	}
	return out.Bytes(), mime, nil
}
