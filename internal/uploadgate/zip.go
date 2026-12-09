package uploadgate

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"
)

// ErrBadArchive marks an FB2 zip outside the narrow accepted shape.
var ErrBadArchive = errors.New("uploadgate: bad FB2 archive")

// ZipLimits bounds entry count and actual inflated FB2 bytes.
type ZipLimits struct {
	MaxEntries  int
	MaxFB2Bytes int64
}

// ReadFB2Zip reads exactly one regular .fb2 entry and no other files.
//
//nolint:gocyclo // Every archive invariant is checked explicitly.
func ReadFB2Zip(r io.ReaderAt, size int64, lim ZipLimits) ([]byte, error) {
	if lim.MaxEntries <= 0 {
		lim.MaxEntries = 16
	}
	if lim.MaxFB2Bytes <= 0 {
		lim.MaxFB2Bytes = DefaultLimits().MaxFB2Bytes
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	if len(zr.File) == 0 || len(zr.File) > lim.MaxEntries {
		return nil, fmt.Errorf("%w: %d entries", ErrBadArchive, len(zr.File))
	}
	var selected *zip.File
	for _, f := range zr.File {
		if !safeArchivePath(f.Name) {
			return nil, fmt.Errorf("%w: unsafe path", ErrBadArchive)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || !strings.EqualFold(path.Ext(f.Name), ".fb2") || selected != nil {
			return nil, fmt.Errorf("%w: unexpected entry %q", ErrBadArchive, f.Name)
		}
		selected = f
	}
	if selected == nil {
		return nil, fmt.Errorf("%w: no FB2 entry", ErrBadArchive)
	}
	maxFB2Bytes := uint64(0)
	if lim.MaxFB2Bytes > 0 {
		maxFB2Bytes = uint64(lim.MaxFB2Bytes)
	}
	if selected.UncompressedSize64 > maxFB2Bytes {
		return nil, fmt.Errorf("%w: declared entry size", ErrBadArchive)
	}
	rc, err := selected.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, lim.MaxFB2Bytes+1))
	closeErr := rc.Close()
	if readErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadArchive, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("%w: checksum: %v", ErrBadArchive, closeErr)
	}
	if int64(len(data)) > lim.MaxFB2Bytes {
		return nil, fmt.Errorf("%w: inflated entry size", ErrBadArchive)
	}
	return data, nil
}

func safeArchivePath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || (len(name) >= 2 && name[1] == ':') {
		return false
	}
	for _, r := range name {
		if r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return false
	}
	clean := path.Clean(trimmed)
	return clean == trimmed && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}
