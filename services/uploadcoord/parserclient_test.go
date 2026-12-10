package uploadcoord

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/internal/uploadproto"
)

// countingConn counts the bytes the client reads from the parser.
type countingConn struct {
	net.Conn
	read *atomic.Int64
}

func (c countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// serveOn serves handler on ln until the test ends.
func serveOn(t *testing.T, ln net.Listener, handler http.Handler) {
	t.Helper()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// A reply announcing a 2 GiB FB2 section is refused from its length alone:
// the client reads far less than 1 MiB of it.
func TestParserClientRefusesAnOversizedSection(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveOn(t, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var head [9]byte
		head[0] = uploadproto.SectionFB2
		binary.BigEndian.PutUint64(head[1:], 2<<30)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(head[:])
		chunk := make([]byte, 64<<10)
		for range 128 {
			if _, writeErr := w.Write(chunk); writeErr != nil {
				return
			}
		}
	}))
	c := newHTTPParserClient("http://"+ln.Addr().String(), 10*time.Second)
	var read atomic.Int64
	dialer := &net.Dialer{}
	c.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, dialErr := dialer.DialContext(ctx, network, addr)
		if dialErr != nil {
			return nil, dialErr
		}
		return countingConn{Conn: conn, read: &read}, nil
	}
	_, err = c.Do(context.Background(), &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: uploadproto.KindFB2},
		[]byte("<FictionBook/>"), replyCaps())
	if !errors.Is(err, uploadproto.ErrSectionTooLarge) {
		t.Fatalf("Do = %v, want ErrSectionTooLarge", err)
	}
	if n := read.Load(); n >= 1<<20 {
		t.Fatalf("the client read %d bytes of the oversized reply", n)
	}
}

// A non-200 answer is a StatusError with its code; the request carried the
// framed job.
func TestParserClientStatusAndRequest(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var got uploadproto.RequestHeader
	var input []byte
	serveOn(t, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/job" {
			http.Error(w, "wrong route", http.StatusNotFound)
			return
		}
		var readErr error
		got, input, readErr = uploadproto.ReadRequest(r.Body, 1<<20, 1<<20)
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	c := NewHTTPParserClient("http://"+ln.Addr().String(), 10*time.Second)
	_, err = c.Do(context.Background(), &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: uploadproto.KindEPUB,
		Genres: []string{"prose"}}, []byte("book"), replyCaps())
	var status *StatusError
	if !errors.As(err, &status) || status.Code != http.StatusServiceUnavailable {
		t.Fatalf("Do = %v, want a 503 StatusError", err)
	}
	if got.Op != uploadproto.OpProcess || got.Kind != uploadproto.KindEPUB || len(got.Genres) != 1 || !bytes.Equal(input, []byte("book")) {
		t.Fatalf("the parser received %+v %q", got, input)
	}
}

// freeAddr is a loopback address nothing listens on yet.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// replyServer answers every job with reply and counts the jobs.
func replyServer(reply []byte, jobs *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jobs.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(reply)
	})
}

// Refused connects in the client's first window are retried: nothing reached
// the parser, so no job runs twice. After the window a refusal is an error at
// once.
func TestParserClientRetriesRefusedConnects(t *testing.T) {
	addr := freeAddr(t)
	c := newHTTPParserClient("http://"+addr, 10*time.Second)
	c.refusedWindow, c.retryEvery = 20*time.Second, 100*time.Millisecond
	var jobs atomic.Int64
	reply := encodeReply(t, map[byte][]byte{uploadproto.SectionFB2: []byte("fb2")})
	go func() {
		time.Sleep(time.Second)
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
		if err != nil {
			t.Errorf("listening late: %v", err)
			return
		}
		serveOn(t, ln, replyServer(reply, &jobs))
	}()
	got, err := c.Do(context.Background(), &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: uploadproto.KindFB2},
		[]byte("x"), replyCaps())
	if err != nil {
		t.Fatalf("Do across the refused start: %v", err)
	}
	if string(got.Sections[uploadproto.SectionFB2]) != "fb2" || jobs.Load() != 1 {
		t.Fatalf("reply %v after %d jobs", got.Sections, jobs.Load())
	}

	late := newHTTPParserClient("http://"+freeAddr(t), 10*time.Second)
	late.refusedWindow, late.retryEvery = 20*time.Second, 100*time.Millisecond
	late.started = time.Now().Add(-21 * time.Second)
	start := time.Now()
	_, err = late.Do(context.Background(), &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: uploadproto.KindFB2},
		[]byte("x"), replyCaps())
	if err == nil || !refusedConnect(err) {
		t.Fatalf("Do after the window = %v, want a refused connect", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("a refusal after the window was retried for %v", elapsed)
	}
}

// encodeReply is a parser reply of sections, in tag order, and its end.
func encodeReply(t *testing.T, sections map[byte][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	for _, tag := range []byte{uploadproto.SectionFB2, uploadproto.SectionMeta, uploadproto.SectionReport,
		uploadproto.SectionEPUB, uploadproto.SectionMOBI, uploadproto.SectionError} {
		if data, ok := sections[tag]; ok {
			if err := uploadproto.WriteSection(&buf, tag, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := uploadproto.WriteSection(&buf, uploadproto.SectionEnd, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A redirect after the parser read the job is not followed: following it
// would send the job again. The client makes one request, and the redirect's
// own status is the answer, handled as any other non-200.
func TestParserClientDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var jobs atomic.Int64
		serveOn(t, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, readErr := uploadproto.ReadRequest(r.Body, 1<<20, 1<<20); readErr != nil {
				http.Error(w, readErr.Error(), http.StatusBadRequest)
				return
			}
			jobs.Add(1)
			http.Redirect(w, r, "/v1/job", code)
		}))
		c := NewHTTPParserClient("http://"+ln.Addr().String(), 10*time.Second)
		_, err = c.Do(context.Background(), &uploadproto.RequestHeader{Op: uploadproto.OpProcess, Kind: uploadproto.KindFB2},
			[]byte("book"), replyCaps())
		var status *StatusError
		if !errors.As(err, &status) || status.Code != code {
			t.Errorf("%d: Do = %v, want a %d StatusError", code, err, code)
		}
		if n := jobs.Load(); n != 1 {
			t.Errorf("%d: the parser received the job %d times, want once", code, n)
		}
	}
}
