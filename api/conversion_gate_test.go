package api

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/conversiontest"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/models"
	"gopds-api/utils"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readBudget is the archive's read budget of the tests of a queue wait, and
// readBudgetWait is longer than it and far shorter than the queue's cap: a
// download queued for that long must still read its book when admitted.
const (
	readBudget     = 300 * time.Millisecond
	readBudgetWait = 400 * time.Millisecond
	// settles is how long a test waits for something it expects to happen.
	settles = 5 * time.Second
)

// kindlegenOrSkip skips the test when the checkout has no kindlegen, as the
// MOBI conversion tests do.
func kindlegenOrSkip(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join("..", "kindlegen", "kindlegen")); err != nil {
		t.Skip("kindlegen not found")
	}
}

// gateBook is a small book that converts, where the handlers look for one.
const gateBook = `<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0">
  <description><title-info><book-title>Book</book-title><lang>ru</lang></title-info></description>
  <body><section><p>Text.</p></section></body>
</FictionBook>`

// bucketWithConvertibleBook is bucketLibrary around a book EPUB can be made
// of, and the bucket itself, to count what was read from it.
func bucketWithConvertibleBook(t *testing.T) *s3test.Server {
	t.Helper()
	entry := "0.fb2"
	server := bucketLibrary(t, 0, &entry)
	server.Put("archives/"+bucketArchive, archiveOfBook(t, gateBook))
	return server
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

// getBookFileIn is getBookFile for another format.
func getBookFileIn(t *testing.T, format string) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.GET("/files/:format/:id", GetBookFile)
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/files/"+format+"/1", http.NoBody)
	router.ServeHTTP(response, request)
	return response
}

// The EPUB download is a conversion, and conversions are admitted through
// one gate. With the gate full the download is refused on the spot as one to
// retry: 503 with Retry-After, the answer a storage outage already gets.
func TestBookFileConversionBusyIs503(t *testing.T) {
	bucketWithConvertibleBook(t)
	require.Equal(t, http.StatusOK, getBookFileIn(t, "epub").Code, "with room in the gate")

	conversiontest.HoldDefault(t)
	response := getBookFileIn(t, "epub")
	assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
	assert.Equal(t, "30", response.Header().Get("Retry-After"))
	assert.Contains(t, response.Body.String(), "conversion_busy")
}

// A MOBI conversion the gate did not admit is answered over the socket with
// its own code, so the interface can say the server is busy rather than that
// the book is broken. The reply goes the whole way: through the real
// conversion and the real gate.
func TestWSConversionRefusedByTheGateSaysBusy(t *testing.T) {
	kindlegenOrSkip(t)
	bucketWithConvertibleBook(t)
	previous := viper.GetString("app.mobi_conversion_dir")
	dir := t.TempDir()
	viper.Set("app.mobi_conversion_dir", dir)
	t.Cleanup(func() { viper.Set("app.mobi_conversion_dir", previous) })

	s, _ := setupTestServer(t, 1, "alice", false)
	client := newWSTestClient(t, s)

	conversiontest.HoldDefault(t)
	client.write(t, map[string]interface{}{"type": "convert", "bookID": 1, "format": "mobi"})
	reply := client.read(t)
	assert.Equal(t, "conversion", reply["type"])
	assert.Equal(t, float64(1), reply["bookID"])
	assert.Equal(t, "mobi", reply["format"])
	assert.Equal(t, "error", reply["status"])
	assert.Equal(t, conversionCodeBusy, reply["code"])

	// Nothing was made for it.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "a MOBI was written for a refused conversion")
}

// The EPUB conversion the socket asks for goes the same way.
func TestWSConversionRefusedByTheGateSaysBusyForEpub(t *testing.T) {
	previous := epubOf
	epubOf = func(int64, int64) (models.Book, []byte, error) {
		return models.Book{}, nil, utils.ErrConversionBusy
	}
	t.Cleanup(func() { epubOf = previous })

	s, _ := setupTestServer(t, 1, "alice", false)
	client := newWSTestClient(t, s)

	client.write(t, map[string]interface{}{"type": "convert", "bookID": 1, "format": "epub"})
	reply := client.read(t)
	assert.Equal(t, "conversion", reply["type"])
	assert.Equal(t, "error", reply["status"])
	assert.Equal(t, conversionCodeBusy, reply["code"])
}

// A conversion refused for Kindle is busy, not conversion_failed: the reader
// is asked to try again in a minute, not told the book could not be made.
func TestKindleConversionRefusedByTheGateSaysBusy(t *testing.T) {
	world := configuredReader()
	world.bookErr = fmt.Errorf("failed to generate EPUB: %w", utils.ErrConversionBusy)
	installKindleWorld(t, world)
	s, _ := setupTestServer(t, 7, "reader", false)
	conn := dialWS(t, s)

	askKindle(t, conn, 42)
	reply := readKindleReply(t, conn)

	assert.Equal(t, "error", reply["status"])
	assert.Equal(t, kindleCodeBusy, reply["code"])
	assert.Empty(t, world.mailed())
}

// bigBook is a book whose EPUB takes long enough to be caught in the middle
// of: thirty thousand paragraphs, a good fraction of a second to parse and
// pack.
func bigBook(t *testing.T) string {
	t.Helper()
	return `<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0">
  <description><title-info><book-title>Big</book-title><lang>ru</lang></title-info></description>
  <body><section>` + strings.Repeat("<p>Строка текста.</p>", 30_000) + `</section></body>
</FictionBook>`
}

// getBookFileInBackground runs the EPUB download on ctx until the handler
// returns, and hands the answer back.
func getBookFileInBackground(ctx context.Context) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		router := gin.New()
		router.GET("/files/:format/:id", GetBookFile)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/files/epub/1", http.NoBody))
		done <- response
	}()
	return done
}

// A client that goes away while its download waits for a place in the
// conversion gate leaves the queue at once: its waiting place is free for
// the next reader, nothing is converted for it, and nobody is answered.
func TestDownloadLeavesTheQueueWhenTheClientIsGone(t *testing.T) {
	server := bucketWithConvertibleBook(t)
	gate, release := conversiontest.FullDefault(t, 1, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := getBookFileInBackground(ctx)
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
// only for the work done so far; stopping the conversion would free a place
// for the next reader no sooner, since the work already done is lost with it.
func TestDownloadConversionOutlivesTheClient(t *testing.T) {
	entry := "0.fb2"
	server := bucketLibrary(t, 0, &entry)
	server.Put("archives/"+bucketArchive, archiveOfBook(t, bigBook(t)))

	ctx, cancel := context.WithCancel(context.Background())
	done := getBookFileInBackground(ctx)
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

// The archive's read budget is the store's time, and a wait for a place in
// the conversion gate is not the store's: the budget is stopped while a
// download is queued. Otherwise a download queued for longer than the
// budget — well inside the queue's cap — is refused by a healthy bucket once
// it is admitted. The book is a remote one that no cache holds, so that its
// read is a request of its own at conversion time.
func TestDownloadKeepsTheReadBudgetAcrossAQueueWait(t *testing.T) {
	for _, c := range []struct {
		name  string
		queue bool
	}{{"without a queue", false}, {"queued longer than the budget", true}} {
		t.Run(c.name, func(t *testing.T) {
			remotePaddedLibrary(t)
			if !c.queue {
				require.Equal(t, http.StatusOK, getBookFileIn(t, "epub").Code)
				return
			}
			gate, release := conversiontest.FullDefault(t, 1, 1)

			done := getBookFileInBackground(context.Background())
			require.Eventually(t, func() bool { return gate.Waiting() == 1 }, settles, time.Millisecond)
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

// The socket's MOBI conversion reads the same way.
func TestMobiConversionKeepsTheReadBudgetAcrossAQueueWait(t *testing.T) {
	kindlegenOrSkip(t)
	previous := viper.GetString("app.mobi_conversion_dir")
	viper.Set("app.mobi_conversion_dir", t.TempDir())
	t.Cleanup(func() { viper.Set("app.mobi_conversion_dir", previous) })

	for _, c := range []struct {
		name  string
		queue bool
	}{{"without a queue", false}, {"queued longer than the budget", true}} {
		t.Run(c.name, func(t *testing.T) {
			remotePaddedLibrary(t)
			if !c.queue {
				require.NoError(t, ConvertBookToMobi(1))
				return
			}
			gate, release := conversiontest.FullDefault(t, 1, 1)

			done := make(chan error, 1)
			go func() { done <- ConvertBookToMobi(1) }()
			require.Eventually(t, func() bool { return gate.Waiting() == 1 }, settles, time.Millisecond)
			time.Sleep(readBudgetWait)
			require.Equal(t, 1, gate.Waiting(), "the conversion did not stay queued")
			release()

			select {
			case err := <-done:
				assert.NoError(t, err)
			case <-time.After(30 * time.Second):
				t.Fatal("the conversion did not finish")
			}
		})
	}
}

// remotePaddedLibrary is bucketLibrary over an archive whose book is followed
// by incompressible padding: outside the tail of the archive that a check
// loads, so that reading it is a request of its own. The read budget is
// short, and the queue wait that outlives it is readBudgetWait.
func remotePaddedLibrary(t *testing.T) {
	t.Helper()
	entry := "0.fb2"
	server := bucketLibrary(t, readBudget, &entry)

	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	f, err := w.Create(entry)
	require.NoError(t, err)
	_, err = io.WriteString(f, gateBook)
	require.NoError(t, err)
	padding, err := w.CreateHeader(&zip.FileHeader{Name: "padding", Method: zip.Store})
	require.NoError(t, err)
	_, err = padding.Write(make([]byte, 2<<20))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	server.Put("archives/"+bucketArchive, archive.Bytes())
}
