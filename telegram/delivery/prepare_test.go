package delivery

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/archivestore"
	"gopds-api/internal/conversiontest"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/models"
	"gopds-api/utils"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// archiveOf writes a library archive holding one FB2 entry of size zero
// bytes and points app.files_path at it.
func archiveOf(t *testing.T, size int64) *models.Book {
	t.Helper()
	return archiveWith(t, func(w io.Writer) error {
		_, err := io.CopyN(w, zeros{}, size)
		return err
	})
}

// archiveWith writes a library archive holding one FB2 entry that write
// fills, and points app.files_path at it.
func archiveWith(t *testing.T, write func(io.Writer) error) *models.Book {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "book.zip"))
	require.NoError(t, err)
	z := zip.NewWriter(f)
	w, err := z.Create("book.fb2")
	require.NoError(t, err)
	require.NoError(t, write(w))
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	old := viper.GetString("app.files_path")
	viper.Set("app.files_path", dir+"/")
	t.Cleanup(func() { viper.Set("app.files_path", old) })
	return &models.Book{Path: "book.zip", FileName: "book.fb2", Title: "Book"}
}

// allocated is how many bytes f allocates.
func allocated(f func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// A 4 MiB book against a 1 KiB limit: refused as too large, with memory
// spent near the limit, not near the book.
func TestPreparingUnderALimitDoesNotBufferTheBook(t *testing.T) {
	book := archiveOf(t, 4<<20)
	for format, bound := range map[string]uint64{
		FormatFB2: 256 << 10,
		// The zip writer's compressor costs about 1 MiB on its own,
		// whatever the book.
		FormatZIP: 2 << 20,
	} {
		var err error
		spent := allocated(func() { _, err = PrepareFile(context.Background(), book, format, 1024) })
		require.ErrorIs(t, err, ErrTooLarge, format)
		t.Logf("%s: 4 MiB book, 1 KiB limit, %d bytes allocated", format, spent)
		assert.Less(t, spent, bound, format)
	}
}

// A conversion is bound to the context it is given.
func TestAConversionStopsWithItsContext(t *testing.T) {
	book := archiveWith(t, func(w io.Writer) error {
		if _, err := io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>`+
			`<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0"><description><title-info>`+
			`<book-title>Book</book-title></title-info></description><body><section>`); err != nil {
			return err
		}
		if _, err := io.WriteString(w, strings.Repeat("<p>Строка книги.</p>", 100_000)); err != nil {
			return err
		}
		_, err := io.WriteString(w, `</section></body></FictionBook>`)
		return err
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := PrepareFile(ctx, book, FormatEPUB, 50<<20)
	require.ErrorIs(t, err, context.Canceled)
}

// remoteBook is a book whose archive exists only in object storage.
func remoteBook(t *testing.T) (*models.Book, *s3test.Server) {
	t.Helper()
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	w, err := z.Create("book.fb2")
	require.NoError(t, err)
	_, err = w.Write([]byte("<FictionBook/>"))
	require.NoError(t, err)
	require.NoError(t, z.Close())

	server := s3test.New(t)
	server.Put("archives/book.zip", archive.Bytes())
	dir := t.TempDir() + "/"
	store, err := archivestore.New(&archivestore.Config{
		Root: dir, Client: server.Client(200*time.Millisecond, -1),
		Prefix: "archives/", CacheDir: t.TempDir(),
	})
	require.NoError(t, err)
	previousStore := archivestore.Default()
	archivestore.SetDefault(store)
	old := viper.GetString("app.files_path")
	viper.Set("app.files_path", dir)
	t.Cleanup(func() {
		archivestore.SetDefault(previousStore)
		viper.Set("app.files_path", old)
	})
	return &models.Book{ID: 1, Path: "book.zip", FileName: "book.fb2", Title: "T"}, server
}

func TestPrepareFileFromObjectStorage(t *testing.T) {
	book, _ := remoteBook(t)
	file, err := PrepareFile(context.Background(), book, FormatFB2, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, "<FictionBook/>", string(file.Data))
}

func TestPrepareFileSaysWhatWentWrong(t *testing.T) {
	book, server := remoteBook(t)
	missing := *book
	missing.Path = "absent.zip"
	_, err := PrepareFile(context.Background(), &missing, FormatFB2, 1<<20)
	assert.ErrorIs(t, err, ErrFileMissing)

	server.SetDown(true)
	_, err = PrepareFile(context.Background(), book, FormatFB2, 1<<20)
	assert.ErrorIs(t, err, archivestore.ErrUnavailable)
	assert.NotErrorIs(t, err, ErrFileMissing)
}

// The EPUB and MOBI files are conversions, and the site's conversions are
// admitted through one gate. With the gate full the file is refused, and the
// refusal reaches the job as it was.
func TestPreparingIsRefusedWhileTheGateIsFull(t *testing.T) {
	book, _ := remoteBook(t)

	conversiontest.HoldDefault(t)
	for _, format := range []string{FormatEPUB, FormatMOBI} {
		_, err := PrepareFile(context.Background(), book, format, 1<<20)
		assert.ErrorIs(t, err, utils.ErrConversionBusy, format)
	}
}

// A file the site can convert, the bot must be able to deliver: the time a
// job gives its conversion is longer than the longest the conversion gate can
// keep it — waiting for a place, then the work up to its deadline. Pinned as
// a relation, so that the gate's numbers can move and this follows.
func TestPrepareTimeoutOutlastsTheConversionGate(t *testing.T) {
	got := Config{}.withDefaults().PrepareTimeout
	if got <= utils.ConversionLongest {
		t.Fatalf("PrepareTimeout = %s, want more than the gate's longest %s", got, utils.ConversionLongest)
	}
	if got > utils.ConversionLongest+time.Minute {
		t.Errorf("PrepareTimeout = %s, want the gate's longest %s plus a small margin", got, utils.ConversionLongest)
	}
}

// remotePaddedBook is a book whose archive exists only in object storage and
// whose entry is followed by incompressible padding: outside the tail of the
// archive that a check loads, so that reading it is a request of its own.
// The store's read budget is budget.
func remotePaddedBook(t *testing.T, budget time.Duration) *models.Book {
	t.Helper()
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	w, err := z.Create("book.fb2")
	require.NoError(t, err)
	_, err = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><FictionBook><body><section><p>Text</p></section></body></FictionBook>`)
	require.NoError(t, err)
	padding, err := z.CreateHeader(&zip.FileHeader{Name: "padding", Method: zip.Store})
	require.NoError(t, err)
	_, err = padding.Write(make([]byte, 2<<20))
	require.NoError(t, err)
	require.NoError(t, z.Close())

	server := s3test.New(t)
	server.Put("archives/book.zip", archive.Bytes())
	dir := t.TempDir() + "/"
	store, err := archivestore.New(&archivestore.Config{
		Root: dir, Client: server.Client(time.Second, -1), ReadBudget: budget,
		Prefix: "archives/", CacheDir: t.TempDir(),
	})
	require.NoError(t, err)
	previousStore := archivestore.Default()
	archivestore.SetDefault(store)
	old := viper.GetString("app.files_path")
	viper.Set("app.files_path", dir)
	t.Cleanup(func() {
		archivestore.SetDefault(previousStore)
		viper.Set("app.files_path", old)
	})
	return &models.Book{ID: 1, Path: "book.zip", FileName: "book.fb2", Title: "T"}
}

// readBudget is the archive's read budget of the test of a queue wait, and
// readBudgetWait is longer than it and far shorter than the queue's cap: a
// job queued for that long must still read its book when admitted.
const (
	readBudget     = 300 * time.Millisecond
	readBudgetWait = 400 * time.Millisecond
)

// The archive's read budget is the store's time, and a wait for a place in
// the conversion gate is not the store's: the budget is stopped while the
// job is queued. Otherwise a job queued for longer than the budget ends
// conversion_failed, for a healthy bucket, once it is admitted.
func TestPreparingKeepsTheReadBudgetAcrossAQueueWait(t *testing.T) {
	for _, c := range []struct {
		name  string
		queue bool
	}{{"without a queue", false}, {"queued longer than the budget", true}} {
		t.Run(c.name, func(t *testing.T) {
			book := remotePaddedBook(t, readBudget)
			if !c.queue {
				file, err := PrepareFile(context.Background(), book, FormatEPUB, 50<<20)
				require.NoError(t, err)
				assert.NotEmpty(t, file.Data)
				return
			}
			gate, release := conversiontest.FullDefault(t, 1, 1)

			done := make(chan error, 1)
			var file File
			go func() {
				f, err := PrepareFile(context.Background(), book, FormatEPUB, 50<<20)
				file = f
				done <- err
			}()
			require.Eventually(t, func() bool { return gate.Waiting() == 1 }, 5*time.Second, time.Millisecond)
			time.Sleep(readBudgetWait)
			require.Equal(t, 1, gate.Waiting(), "the job did not stay queued")
			release()

			select {
			case err := <-done:
				require.NoError(t, err)
				assert.NotEmpty(t, file.Data)
			case <-time.After(10 * time.Second):
				t.Fatal("the job did not finish")
			}
		})
	}
}
