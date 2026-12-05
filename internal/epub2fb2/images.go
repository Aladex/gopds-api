package epub2fb2

import (
	"errors"
	"fmt"

	"gopds-api/internal/fb2image"
)

// imageStore turns the archive's images into FB2 binaries: each image is
// read once, normalized, and given a generated id. An image that cannot be
// read or normalized is dropped with a report entry naming it.
type imageStore struct {
	read func(path string) ([]byte, error)
	rep  *reportBuilder

	ids   map[string]string // archive path -> binary id; "" when refused
	bins  map[string]Binary // archive path -> binary
	order []string          // archive paths in the order they were added
	cover string            // archive path of the cover image
	n     int
	err   error
}

// newImageStore returns a store that reads archive files with read.
func newImageStore(read func(path string) ([]byte, error), rep *reportBuilder) *imageStore {
	return &imageStore{read: read, rep: rep, ids: map[string]string{}, bins: map[string]Binary{}}
}

// Add returns the binary id of the image at path, loading it the first
// time; ok is false when the image is refused.
func (s *imageStore) Add(path string) (id string, ok bool) {
	if known, seen := s.ids[path]; seen {
		return known, known != ""
	}
	return s.load(path, "")
}

// reasonSVGCover is why an SVG cover is dropped: the design refuses SVG
// covers, though fb2image accepts SVG illustrations.
const reasonSVGCover = "SVG cover"

// SetCover marks the image at path as the cover: it gets the id cover.<ext>
// and is listed first. An image added before keeps the id it was given. An
// SVG cover is refused and reported; the same file stays usable as an
// illustration.
func (s *imageStore) SetCover(path string) (id string, ok bool) {
	if known, seen := s.ids[path]; seen {
		if known != "" && s.bins[path].ContentType == fb2image.MimeSVG {
			s.rep.drop(DropImage, path, 0, reasonSVGCover)
			return "", false
		}
		if known != "" {
			s.cover = path
		}
		return known, known != ""
	}
	id, ok = s.load(path, coverBase)
	if ok {
		s.cover = path
	}
	return id, ok
}

// Binaries returns the loaded images, the cover first, then in the order
// they were added.
func (s *imageStore) Binaries() []Binary {
	out := make([]Binary, 0, len(s.order))
	if s.cover != "" {
		out = append(out, s.bins[s.cover])
	}
	for _, p := range s.order {
		if p != s.cover {
			out = append(out, s.bins[p])
		}
	}
	return out
}

// Err returns the first read that failed on a limit: such a book is
// refused rather than converted without its images.
func (s *imageStore) Err() error {
	return s.err
}

// coverBase is the id base of the cover image.
const coverBase = "cover"

func (s *imageStore) load(path, base string) (string, bool) {
	data, err := s.read(path)
	if err == nil {
		var mime string
		data, mime, err = fb2image.Normalize(data)
		if err == nil && base == coverBase && mime == fb2image.MimeSVG {
			s.rep.drop(DropImage, path, 0, reasonSVGCover)
			return "", false
		}
		if err == nil {
			ext := fb2image.ExtensionFor(mime)
			if base == "" {
				s.n++
				base = fmt.Sprintf("img%d", s.n)
			}
			// ExtensionFor gives the extension with its dot.
			id := base + ext
			s.ids[path] = id
			s.bins[path] = Binary{ID: id, ContentType: mime, Data: data}
			s.order = append(s.order, path)
			return id, true
		}
	}
	if errors.Is(err, ErrTooLarge) && s.err == nil {
		s.err = err
	}
	s.ids[path] = ""
	s.rep.drop(DropImage, path, 0, err.Error())
	return "", false
}
