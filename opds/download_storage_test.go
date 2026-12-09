package opds

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/archivestore"
	"gopds-api/internal/conversiontest"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const bucketArchive = "archive.zip"

func archiveOf(t *testing.T, n int) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for i := range n {
		f, err := w.Create(fmt.Sprintf("%d.fb2", i))
		require.NoError(t, err)
		_, err = io.WriteString(f, "<FictionBook/>")
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return out.Bytes()
}

func download(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.GET("/download/:id/:format", DownloadBook)
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/download/1/fb2", http.NoBody)
	router.ServeHTTP(response, request)
	return response
}

// A book that came with a replaced archive, asked for while the store is down:
// the directory known here lacks it, and that proves nothing.
func TestNewBookDuringAnOutageIs503(t *testing.T) {
	server := s3test.New(t)
	server.Put("archives/"+bucketArchive, archiveOf(t, 1))
	root := t.TempDir() + "/"
	store, err := archivestore.New(&archivestore.Config{
		Root: root, Prefix: "archives/", CacheDir: t.TempDir(), Client: server.Client(time.Second, -1),
	})
	require.NoError(t, err)
	previous := archivestore.Default()
	archivestore.SetDefault(store)
	t.Cleanup(func() { archivestore.SetDefault(previous) })

	files := viper.GetString("app.files_path")
	viper.Set("app.files_path", root)
	t.Cleanup(func() { viper.Set("app.files_path", files) })

	entry := "0.fb2"
	getter := bookByID
	bookByID = func(int64) (models.Book, error) {
		return models.Book{Path: bucketArchive, FileName: entry, Title: "Book", Approved: true}, nil
	}
	t.Cleanup(func() { bookByID = getter })

	require.Equal(t, http.StatusOK, download(t).Code)

	server.Put("archives/"+bucketArchive, archiveOf(t, 2))
	server.SetDown(true)
	entry = "1.fb2"
	response := download(t)
	assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
	assert.Equal(t, "30", response.Header().Get("Retry-After"))

	server.SetDown(false)
	assert.Equal(t, http.StatusOK, download(t).Code)
}

// downloadIn is download for another format.
func downloadIn(t *testing.T, format string) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.GET("/download/:id/:format", DownloadBook)
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/download/1/"+format, http.NoBody)
	router.ServeHTTP(response, request)
	return response
}

// downloadInBackground runs the EPUB download on ctx until the handler
// returns, and hands the answer back.
func downloadInBackground(ctx context.Context) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		router := gin.New()
		router.GET("/download/:id/:format", DownloadBook)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/download/1/epub", http.NoBody))
		done <- response
	}()
	return done
}

// smallBook and bigBook are books EPUB can be made of; the big one takes
// long enough to be caught in the middle of its conversion.
const smallBook = `<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info>
<book-title>Book</book-title><lang>ru</lang></title-info></description><body><section><p>Text.</p></section></body>
</FictionBook>`

func bigBook() string {
	return `<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0">
  <description><title-info><book-title>Big</book-title><lang>ru</lang></title-info></description>
  <body><section>` + strings.Repeat("<p>Строка текста.</p>", 30_000) + `</section></body>
</FictionBook>`
}

// archiveOfBook is a zip holding one FB2 entry, 0.fb2, with the given text.
func archiveOfBook(t *testing.T, fb2 string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	f, err := w.Create("0.fb2")
	require.NoError(t, err)
	_, err = io.WriteString(f, fb2)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return out.Bytes()
}

// convertibleLibrary is a store over a fake bucket holding fb2 as its one
// book, approved, and every book row pointing at it.
func convertibleLibrary(t *testing.T, fb2 string) *s3test.Server {
	t.Helper()
	server := s3test.New(t)
	server.Put("archives/"+bucketArchive, archiveOfBook(t, fb2))
	root := t.TempDir() + "/"
	store, err := archivestore.New(&archivestore.Config{
		Root: root, Prefix: "archives/", CacheDir: t.TempDir(), Client: server.Client(time.Second, -1),
	})
	require.NoError(t, err)
	previousStore := archivestore.Default()
	archivestore.SetDefault(store)
	t.Cleanup(func() { archivestore.SetDefault(previousStore) })

	files := viper.GetString("app.files_path")
	viper.Set("app.files_path", root)
	t.Cleanup(func() { viper.Set("app.files_path", files) })

	getter := bookByID
	bookByID = func(int64) (models.Book, error) {
		return models.Book{Path: bucketArchive, FileName: "0.fb2", Title: "Book", Approved: true}, nil
	}
	t.Cleanup(func() { bookByID = getter })
	return server
}

// The EPUB and MOBI downloads are conversions, and the site's conversions are
// admitted through one gate. With the gate full a download is refused on the
// spot as one to retry: 503 with Retry-After, the answer a storage outage
// already gets, and not a half-made file.
func TestConversionBusyIs503(t *testing.T) {
	convertibleLibrary(t, smallBook)
	require.Equal(t, http.StatusOK, downloadIn(t, "epub").Code, "with room in the gate")

	conversiontest.HoldDefault(t)
	for _, format := range []string{"epub", "mobi"} {
		response := downloadIn(t, format)
		assert.Equal(t, http.StatusServiceUnavailable, response.Code, format, response.Body.String())
		assert.Equal(t, "30", response.Header().Get("Retry-After"), format)
		assert.Contains(t, response.Body.String(), "conversion_busy", format)
	}
}

// A client that goes away while its download waits for a place in the
// conversion gate leaves the queue at once: its waiting place is free for
// the next reader, nothing is converted for it, and nobody is answered.
func TestDownloadLeavesTheQueueWhenTheClientIsGone(t *testing.T) {
	server := convertibleLibrary(t, smallBook)
	gate, release := conversiontest.FullDefault(t, 1, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := downloadInBackground(ctx)
	require.Eventually(t, func() bool { return gate.Waiting() == 1 }, 5*time.Second, 5*time.Millisecond,
		"the download never reached the gate's queue")

	cancel()
	select {
	case response := <-done:
		assert.Empty(t, response.Body.Bytes(), "an answer was written for a client that is gone")
	case <-time.After(5 * time.Second):
		t.Fatal("the download is still waiting after its client went away")
	}
	require.Eventually(t, func() bool { return gate.Waiting() == 0 }, 5*time.Second, 5*time.Millisecond,
		"the gone client kept its waiting place")

	// The place it waited for goes to nobody: once the holder leaves, no
	// book is read and no conversion runs.
	release()
	require.Eventually(t, func() bool { return gate.Running() == 0 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, 2, server.Requests(), "the check before the gate, and then no book read")
}

// Once a place is taken, the conversion runs to its end whatever becomes of
// the client. A conversion is atomic, and a client that closed mid-way pays
// only for the work done so far.
func TestDownloadConversionOutlivesTheClient(t *testing.T) {
	server := convertibleLibrary(t, bigBook())

	ctx, cancel := context.WithCancel(context.Background())
	done := downloadInBackground(ctx)
	// The place is taken and the book has been read: the bucket served the
	// check and the book, and the conversion is now parsing.
	require.Eventually(t, func() bool { return server.Requests() >= 3 }, 5*time.Second, 5*time.Millisecond,
		"the conversion never reached the book")
	time.Sleep(20 * time.Millisecond)

	cancel()
	select {
	case response := <-done:
		assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
		assert.Greater(t, response.Body.Len(), 1<<10, "no EPUB came out of the conversion")
	case <-time.After(30 * time.Second):
		t.Fatal("the conversion did not finish")
	}
}

// remotePaddedLibrary is convertibleLibrary over an archive whose book is
// followed by incompressible padding: outside the tail of the archive that a
// check loads, so that reading it is a request of its own. The read budget is
// short, and the queue wait that outlives it is readBudgetWait.
func remotePaddedLibrary(t *testing.T) {
	t.Helper()
	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	f, err := w.Create("0.fb2")
	require.NoError(t, err)
	_, err = io.WriteString(f, smallBook)
	require.NoError(t, err)
	padding, err := w.CreateHeader(&zip.FileHeader{Name: "padding", Method: zip.Store})
	require.NoError(t, err)
	_, err = padding.Write(make([]byte, 2<<20))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	server := s3test.New(t)
	server.Put("archives/"+bucketArchive, archive.Bytes())
	root := t.TempDir() + "/"
	store, err := archivestore.New(&archivestore.Config{
		Root: root, Prefix: "archives/", CacheDir: t.TempDir(), Client: server.Client(time.Second, -1),
		ReadBudget: readBudget,
	})
	require.NoError(t, err)
	previousStore := archivestore.Default()
	archivestore.SetDefault(store)
	t.Cleanup(func() { archivestore.SetDefault(previousStore) })

	files := viper.GetString("app.files_path")
	viper.Set("app.files_path", root)
	t.Cleanup(func() { viper.Set("app.files_path", files) })

	getter := bookByID
	bookByID = func(int64) (models.Book, error) {
		return models.Book{Path: bucketArchive, FileName: "0.fb2", Title: "Book", Approved: true}, nil
	}
	t.Cleanup(func() { bookByID = getter })
}

// readBudget is the archive's read budget of the test of a queue wait, and
// readBudgetWait is longer than it and far shorter than the queue's cap: a
// download queued for that long must still read its book when admitted.
const (
	readBudget     = 300 * time.Millisecond
	readBudgetWait = 400 * time.Millisecond
)

// The archive's read budget is the store's time, and a wait for a place in
// the conversion gate is not the store's: the budget is stopped while a
// download is queued. Otherwise a download queued for longer than the
// budget is refused by a healthy bucket once it is admitted.
func TestDownloadKeepsTheReadBudgetAcrossAQueueWait(t *testing.T) {
	for _, c := range []struct {
		name  string
		queue bool
	}{{"without a queue", false}, {"queued longer than the budget", true}} {
		t.Run(c.name, func(t *testing.T) {
			remotePaddedLibrary(t)
			if !c.queue {
				require.Equal(t, http.StatusOK, downloadIn(t, "epub").Code)
				return
			}
			gate, release := conversiontest.FullDefault(t, 1, 1)

			done := downloadInBackground(context.Background())
			require.Eventually(t, func() bool { return gate.Waiting() == 1 }, 5*time.Second, time.Millisecond)
			time.Sleep(readBudgetWait)
			require.Equal(t, 1, gate.Waiting(), "the download did not stay queued")
			release()

			select {
			case response := <-done:
				assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
			case <-time.After(10 * time.Second):
				t.Fatal("the download did not finish")
			}
		})
	}
}
