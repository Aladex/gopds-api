package router

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopds-api/internal/coverstore"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/posters"
	"gopds-api/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jpegCover starts like a JPEG, which is all the cover check reads.
var jpegCover = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, "cover"...)

func coverRouter(dir string) *Router {
	return &Router{cfg: Config{PostersPath: func() string { return dir }}}
}

func TestCoverOnDisk(t *testing.T) {
	dir := t.TempDir()
	book := &models.Book{Cover: true, Path: "a.zip", FileName: "b.fb2"}
	path := posters.FilePath(dir, book.Path, book.FileName)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, jpegCover, 0o600))
	r := coverRouter(dir)

	assert.Equal(t, path, r.coverPath(context.Background(), book))
	assert.Equal(t, jpegCover, r.readCover(context.Background(), path))
}

func TestCoverMissingAndEmptyAreNotFitToSend(t *testing.T) {
	dir := t.TempDir()
	book := &models.Book{Cover: true, Path: "a.zip", FileName: "b.fb2"}
	r := coverRouter(dir)
	assert.Empty(t, r.coverPath(context.Background(), book))

	path := posters.FilePath(dir, book.Path, book.FileName)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	assert.Empty(t, r.coverPath(context.Background(), book))
}

func TestCoverOnlyInObjectStorage(t *testing.T) {
	server := s3test.New(t)
	previous := coverstore.Default()
	coverstore.SetDefault(coverstore.New(server.Client(200*time.Millisecond, -1), "covers/"))
	t.Cleanup(func() { coverstore.SetDefault(previous) })
	book := &models.Book{Cover: true, Path: "a.zip", FileName: "b.fb2"}
	server.Put("covers/"+posters.RelativePath(book.Path, book.FileName), jpegCover)
	dir := t.TempDir()
	r := coverRouter(dir)

	path := r.coverPath(context.Background(), book)

	require.NotEmpty(t, path)
	assert.Equal(t, jpegCover, r.readCover(context.Background(), path))
}

// A stored cover that is not a picture is not uploaded to Telegram: the card
// goes without a photo, as for a missing cover. Covers stored before the
// scanner refused SVG are still stored, on disk and in the bucket.
func TestCoverThatIsNotAPictureIsNotSent(t *testing.T) {
	book := &models.Book{Cover: true, Path: "a.zip", FileName: "b.fb2"}
	hostile := map[string][]byte{
		"svg":  []byte(`<!-- x --><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
		"html": []byte(`<!DOCTYPE html><html><script>alert(1)</script></html>`),
	}
	for name, data := range hostile {
		t.Run("disk/"+name, func(t *testing.T) {
			dir := t.TempDir()
			path := posters.FilePath(dir, book.Path, book.FileName)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, data, 0o600))
			assert.Empty(t, coverRouter(dir).readCover(context.Background(), path))
		})
		t.Run("bucket/"+name, func(t *testing.T) {
			server := s3test.New(t)
			previous := coverstore.Default()
			coverstore.SetDefault(coverstore.New(server.Client(200*time.Millisecond, -1), "covers/"))
			t.Cleanup(func() { coverstore.SetDefault(previous) })
			server.Put("covers/"+posters.RelativePath(book.Path, book.FileName), data)
			dir := t.TempDir()
			r := coverRouter(dir)
			assert.Empty(t, r.readCover(context.Background(), r.coverPath(context.Background(), book)))
		})
	}
}
