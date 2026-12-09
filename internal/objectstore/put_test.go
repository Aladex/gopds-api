package objectstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopds-api/internal/objectstore"
	"gopds-api/internal/objectstore/s3test"
)

const (
	thumbsPrefix = "thumbs/"
	jpegType     = "image/jpeg"
)

func TestPutStoresASignedObject(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, thumbsPrefix)
	// The fake server recomputes the signature over the body it received.
	key := "thumbs/Толстой/книга +1.jpg"

	if err := client.Put(context.Background(), key, []byte("picture"), jpegType); err != nil {
		t.Fatal(err)
	}

	data, kind, ok := server.Object(key)
	if !ok || string(data) != "picture" || kind != jpegType {
		t.Fatalf("stored %q as %q, found: %v", data, kind, ok)
	}
}

func TestPutReplacesAnObject(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, thumbsPrefix)
	ctx := context.Background()
	for _, content := range []string{"old", "new"} {
		if err := client.Put(ctx, "thumbs/a.jpg", []byte(content), jpegType); err != nil {
			t.Fatal(err)
		}
	}
	if data, _, _ := server.Object("thumbs/a.jpg"); string(data) != "new" {
		t.Fatalf("holds %q", data)
	}
}

func TestPutOutsideThePrefixMakesNoRequest(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, thumbsPrefix)
	for _, key := range []string{
		"archives/a.zip",
		"covers/a.jpg",
		"thumbs",
		"thumbs/",
		"thumbsX/a.jpg",
		"thumbs/../archives/a.zip",
		"thumbs/./a.jpg",
		"thumbs//a.jpg",
		"/thumbs/a.jpg",
	} {
		err := client.Put(context.Background(), key, []byte("x"), jpegType)
		if !errors.Is(err, objectstore.ErrWriteRefused) {
			t.Errorf("%q: err = %v", key, err)
		}
	}
	if n := server.Requests(); n != 0 {
		t.Fatalf("%d requests left the client", n)
	}
}

func TestClientWithoutAPrefixCannotWrite(t *testing.T) {
	server := s3test.New(t)
	client := server.Client(timeout, -1)
	for _, key := range []string{"thumbs/a.jpg", "a.jpg", ""} {
		if err := client.Put(context.Background(), key, []byte("x"), jpegType); !errors.Is(err, objectstore.ErrWriteRefused) {
			t.Errorf("%q: err = %v", key, err)
		}
	}
	if n := server.Requests(); n != 0 {
		t.Fatalf("%d requests left the client", n)
	}
}

// Requirement 6: nothing that goes through this package can remove an object.
func TestClientHasNoWayToDelete(t *testing.T) {
	client := reflect.TypeOf(&objectstore.Client{})
	for i := range client.NumMethod() {
		name := strings.ToLower(client.Method(i).Name)
		if strings.Contains(name, "delete") || strings.Contains(name, "remove") {
			t.Errorf("client has %s", client.Method(i).Name)
		}
	}
}

func TestWriteFailuresLeaveTheReadBreakerAlone(t *testing.T) {
	server := s3test.New(t)
	server.Put("a", []byte("0123456789"))
	client := server.WriterClient(timeout, thumbsPrefix)
	ctx := context.Background()

	for name, breakIt := range map[string]func(bool){
		"refused": server.SetRefuseWrites,
		"failing": server.SetFailWrites,
		"hanging": server.SetHangWrites,
	} {
		breakIt(true)
		for range 7 {
			if err := client.Put(ctx, "thumbs/a.jpg", []byte("x"), jpegType); !errors.Is(err, objectstore.ErrUnavailable) {
				t.Fatalf("%s: err = %v", name, err)
			}
		}
		breakIt(false)
	}

	if err := readAll(ctx, client); err != nil {
		t.Fatalf("failed writes rested the reads: %v", err)
	}
}

func TestWriteGoesThroughWhileReadsRest(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, thumbsPrefix)
	ctx := context.Background()
	server.SetDown(true)
	for range 5 {
		_, _ = client.Head(ctx, "a")
	}
	server.SetDown(false)
	if _, err := client.Head(ctx, "a"); !errors.Is(err, objectstore.ErrUnavailable) {
		t.Fatalf("reads should be resting: %v", err)
	}
	if err := client.Put(ctx, "thumbs/a.jpg", []byte("x"), jpegType); err != nil {
		t.Fatalf("a write has nothing to do with the read breaker: %v", err)
	}
}

func TestWriteRefusedInSilenceIsBounded(t *testing.T) {
	server := httptest.NewServer(silent(http.StatusServiceUnavailable))
	defer server.Close()
	client, err := objectstore.New(&objectstore.Config{
		Endpoint: server.URL, Region: s3test.Region, Bucket: s3test.Bucket,
		AccessKeyID: s3test.AccessKey, SecretAccessKey: s3test.SecretKey,
		PathStyle: true, RequestTimeout: timeout, WritePrefix: thumbsPrefix,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = within(t, settled, func() error {
		return client.Put(context.Background(), "thumbs/a.jpg", []byte("x"), jpegType)
	})
	if !errors.Is(err, objectstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestHangingWriteIsBounded(t *testing.T) {
	server := s3test.New(t)
	server.SetHangWrites(true)
	client := server.WriterClient(timeout, thumbsPrefix)
	err := within(t, settled, func() error {
		return client.Put(context.Background(), "thumbs/a.jpg", []byte("x"), jpegType)
	})
	if !errors.Is(err, objectstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

// zeros is a seekable body of n zero bytes that holds none of them.
func zeros(n int64) io.ReadSeeker {
	return io.NewSectionReader(zeroReader{}, 0, n)
}

type zeroReader struct{}

func (zeroReader) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

func hexSHA(t *testing.T, r io.ReadSeeker) string {
	t.Helper()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestPutReaderStoresASignedObject(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, "uploads/")
	body := strings.NewReader("книга целиком")
	key := "uploads/0193b7e0-0000-7000-8000-000000000088/7/original"
	if err := client.PutReader(context.Background(), key, body, body.Size(), hexSHA(t, body), "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if data, kind, ok := server.Object(key); !ok || string(data) != "книга целиком" || kind != "application/octet-stream" {
		t.Fatalf("stored %q as %q, found: %v", data, kind, ok)
	}

	// A body read halfway before the call is still sent whole.
	if _, err := body.Seek(5, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	whole := hexSHA(t, strings.NewReader("книга целиком"))
	if err := client.PutReader(context.Background(), key+"2", body, body.Size(), whole, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if data, _, _ := server.Object(key + "2"); string(data) != "книга целиком" {
		t.Fatalf("a body read halfway stored %q", data)
	}
}

// The 64 MiB upload cap goes through without the client ever holding it:
// the body streams from the reader to the socket.
func TestPutReaderStreams(t *testing.T) {
	const size = 64 << 20
	var received int64
	var sum string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received, sum = n, hex.EncodeToString(h.Sum(nil))
		if r.Header.Get("X-Amz-Content-Sha256") != sum || r.ContentLength != size {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}))
	t.Cleanup(server.Close)
	client, err := objectstore.New(&objectstore.Config{
		Endpoint: server.URL, Region: s3test.Region, Bucket: s3test.Bucket, AccessKeyID: s3test.AccessKey,
		SecretAccessKey: s3test.SecretKey, PathStyle: true, RequestTimeout: time.Minute, Retries: -1, WritePrefix: "uploads/",
	})
	if err != nil {
		t.Fatal(err)
	}
	body := zeros(size)
	want := hexSHA(t, body)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := client.PutReader(context.Background(), "uploads/x/1/original", body, size, want, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if received != size || sum != want {
		t.Fatalf("the server received %d bytes hashing %s", received, sum)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew >= 8<<20 {
		t.Fatalf("a 64 MiB put allocated %d MiB: the body was buffered", grew>>20)
	}
}

func TestPutReaderRefusesOutsidePrefix(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, "uploads/")
	for _, key := range []string{"archives/upload-x.zip", "uploads", "uploads/", "uploadsX/a", "uploads/../archives/a.zip", "thumbs/a.jpg"} {
		err := client.PutReader(context.Background(), key, strings.NewReader("x"), 1, hexSHA(t, strings.NewReader("x")), "text/plain")
		if !errors.Is(err, objectstore.ErrWriteRefused) {
			t.Errorf("%q: %v, want ErrWriteRefused", key, err)
		}
	}
	if n := server.Requests(); n != 0 {
		t.Fatalf("%d requests left for refused keys", n)
	}
}

// A body that is not what the caller described never goes out as if it were.
func TestPutReaderRefusesABadDescription(t *testing.T) {
	server := s3test.New(t)
	client := server.WriterClient(timeout, "uploads/")
	good := hexSHA(t, strings.NewReader("abc"))
	for name, call := range map[string]func() error{
		"short body": func() error {
			return client.PutReader(context.Background(), "uploads/a", strings.NewReader("ab"), 3, good, "text/plain")
		},
		"long body": func() error {
			return client.PutReader(context.Background(), "uploads/b", strings.NewReader("abcd"), 3, good, "text/plain")
		},
		"bad hash": func() error {
			return client.PutReader(context.Background(), "uploads/c", strings.NewReader("abc"), 3, "zz", "text/plain")
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s: stored", name)
		}
	}
	for _, key := range []string{"uploads/a", "uploads/b", "uploads/c"} {
		if _, _, ok := server.Object(key); ok {
			t.Errorf("%s was stored", key)
		}
	}
}
