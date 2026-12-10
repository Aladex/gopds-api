//go:build linux

package uploadparser

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopds-api/internal/uploadproto"
)

// The dispatcher re-executes /proc/self/exe; under `go test` that is this test
// binary, so it must behave like the gopds binary when called as a child.
func TestMain(m *testing.M) {
	registerTestOps()
	if os.Getenv(refuseDialEnv) == "1" {
		proofDial = func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}
	}
	if len(os.Args) > 1 && os.Args[1] == Command {
		os.Exit(Main(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// registerTestOps adds test-only job operations. They live in a _test.go file,
// so the production binary never has them; the child is this test binary, so
// it does.
func registerTestOps() {
	jobOps["test-hang"] = func(ctx context.Context, _ *uploadproto.RequestHeader, _ []byte, _ io.Writer) error {
		// A grandchild in its own session that keeps the reply pipe open, the
		// way a hostile decoder would try to outlive its job.
		if _, err := startLinger(true); err != nil {
			return err
		}
		select {}
	}
	jobOps["test-flood"] = func(_ context.Context, _ *uploadproto.RequestHeader, _ []byte, w io.Writer) error {
		chunk := bytes.Repeat([]byte{'a'}, 1<<20)
		if err := uploadproto.WriteSection(w, uploadproto.SectionFB2, nil); err != nil {
			return err
		}
		for i := 0; i < 256; i++ {
			if _, err := w.Write(chunk); err != nil {
				return err
			}
		}
		select {}
	}
	jobOps["test-locked-tree"] = func(_ context.Context, _ *uploadproto.RequestHeader, input []byte, w io.Writer) error {
		// Leave a tree the dispatcher cannot simply unlink: a read-only
		// directory holding a file, an unreadable, unsearchable one, and a
		// symlink to a directory outside the scratch space (the input).
		if err := os.MkdirAll("locked/inner", 0o700); err != nil {
			return err
		}
		if err := os.Symlink(string(input), "locked/outside"); err != nil {
			return err
		}
		if err := os.WriteFile("locked/marker-locked", []byte("x"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile("locked/inner/marker-inner", []byte("x"), 0o600); err != nil {
			return err
		}
		if err := os.Chmod("locked/inner", 0); err != nil {
			return err
		}
		if err := os.Chmod("locked", 0o500); err != nil {
			return err
		}
		return uploadproto.WriteSection(w, uploadproto.SectionProbe, []byte("{}"))
	}
	jobOps["round9-forged-tail"] = func(_ context.Context, _ *uploadproto.RequestHeader, _ []byte, _ io.Writer) error {
		_, _ = os.Stderr.WriteString(strings.Repeat("x", 5000))
		time.Sleep(100 * time.Millisecond)
		_, _ = os.Stderr.WriteString(kindlegenLogPrefix + "E999 exit=2\n")
		return nil
	}
}

type testServer struct {
	d   *Dispatcher
	url string
	cfg Config
}

func newTestDispatcher(t *testing.T, mod func(*Config)) *testServer {
	t.Helper()
	cfg := DefaultConfig()
	cfg.ScratchDir = t.TempDir()
	cfg.JobDeadline = 20 * time.Second
	cfg.ChildMemLimit = "512MiB"
	if mod != nil {
		mod(&cfg)
	}
	d, err := NewDispatcher(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(d.Handler())
	t.Cleanup(srv.Close)
	return &testServer{d: d, url: srv.URL, cfg: cfg}
}

type jobResult struct {
	status int
	body   []byte
}

func (s *testServer) post(t *testing.T, h *uploadproto.RequestHeader, input []byte) jobResult {
	t.Helper()
	var buf bytes.Buffer
	if err := uploadproto.WriteRequest(&buf, h, input); err != nil {
		t.Fatal(err)
	}
	resp := s.do(t, http.MethodPost, "/v1/job", &buf)
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		t.Fatal(err)
	}
	return jobResult{status: resp.StatusCode, body: body}
}

// do sends one request; the caller closes the body.
func (s *testServer) do(t *testing.T, method, path string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.url+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (s *testServer) probe(t *testing.T, targets *uploadproto.ProbeTargets) ProbeReport {
	t.Helper()
	res := s.post(t, &uploadproto.RequestHeader{Op: uploadproto.OpProbe, Probe: targets}, nil)
	if res.status != http.StatusOK {
		t.Fatalf("probe status %d: %s", res.status, res.body)
	}
	reply, err := uploadproto.ReadReply(bytes.NewReader(res.body), uploadproto.ReplyCaps{
		uploadproto.SectionProbe: 1 << 20,
		uploadproto.SectionError: 1 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if x, ok := reply.Sections[uploadproto.SectionError]; ok {
		t.Fatalf("probe failed: %s", x)
	}
	var rep ProbeReport
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionProbe], &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

// childrenOfTest lists processes whose parent is this test process. The test
// process is a child subreaper (the dispatcher sets it), so any surviving
// descendant of a job ends up here.
func childrenOfTest(t *testing.T) []int {
	t.Helper()
	self := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(raw)
		fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(fields) > 1 && fields[1] == strconv.Itoa(self) {
			out = append(out, pid)
		}
	}
	return out
}

// killStrayLinger kills pid only if it is still a probe's lingering process.
func killStrayLinger(pid int) {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || !bytes.Contains(cmdline, []byte("upload-parser\x00linger")) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func scratchEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestChildGetsNoEnvironment(t *testing.T) {
	t.Setenv("MARKER_SECRET", fmt.Sprintf("secret-%d", time.Now().UnixNano()))
	s := newTestDispatcher(t, nil)
	rep := s.probe(t, &uploadproto.ProbeTargets{})
	if len(rep.EnvKeys) != 1 || rep.EnvKeys[0] != "GOMEMLIMIT" {
		t.Fatalf("child environment keys = %v, want only GOMEMLIMIT", rep.EnvKeys)
	}
	parent := fmt.Sprintf("/proc/%d/environ", rep.PPID)
	if rep.PPID != os.Getpid() {
		t.Fatalf("job parent = %d, want the dispatcher %d", rep.PPID, os.Getpid())
	}
	if c := rep.Files[parent]; c.Readable {
		t.Fatalf("job could read the dispatcher's %s", parent)
	}
}

func TestChildRunsUnderLimits(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) {
		c.ChildCPUSeconds = 77
		c.ChildMaxFileBytes = 5 << 20
	})
	rep := s.probe(t, &uploadproto.ProbeTargets{})
	want := map[string]uint64{limitCPU: 77, limitFSize: 5 << 20, limitNoFile: 64, limitCore: 0}
	for k, v := range want {
		if rep.Limits[k] != v {
			t.Errorf("limit %s = %d, want %d", k, rep.Limits[k], v)
		}
	}
	if !rep.NoNewPrivs {
		t.Error("job runs without no_new_privs")
	}
	if rep.OOMScoreAdj != 1000 {
		t.Errorf("job oom_score_adj = %d, want 1000", rep.OOMScoreAdj)
	}
}

func TestJobLeavesNothingForTheNext(t *testing.T) {
	s := newTestDispatcher(t, nil)
	first := s.probe(t, &uploadproto.ProbeTargets{Leave: true})
	if first.LeftMarker == "" || first.LeftPID == 0 {
		t.Fatalf("first probe left nothing to find: %+v", first)
	}
	// If the dispatcher lets it escape, do not leave it sleeping on the host.
	t.Cleanup(func() { killStrayLinger(first.LeftPID) })
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", first.LeftPID)); err == nil {
		t.Fatalf("lingering process %d survived the job", first.LeftPID)
	}
	if left := scratchEntries(t, s.cfg.ScratchDir); len(left) != 0 {
		t.Fatalf("scratch not empty after the job: %v", left)
	}
	second := s.probe(t, &uploadproto.ProbeTargets{Leave: true})
	if len(second.PreviousMarkers) != 0 {
		t.Fatalf("second job saw markers %v", second.PreviousMarkers)
	}
	if len(second.ForeignPIDs) != 0 {
		t.Fatalf("second job saw foreign processes %v", second.ForeignPIDs)
	}
	if kids := childrenOfTest(t); len(kids) != 0 {
		t.Fatalf("processes left under the dispatcher: %v", kids)
	}
}

func TestLockedTreeIsWiped(t *testing.T) {
	s := newTestDispatcher(t, nil)
	outside := t.TempDir()
	kept := filepath.Join(outside, "kept")
	if err := os.WriteFile(kept, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o700) })
	res := s.post(t, &uploadproto.RequestHeader{Op: "test-locked-tree"}, []byte(outside))
	if res.status != http.StatusOK {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	if left := scratchEntries(t, s.cfg.ScratchDir); len(left) != 0 {
		t.Fatalf("scratch not empty: %v", left)
	}
	if !s.d.Healthy() {
		t.Fatal("dispatcher unhealthy after wiping a locked tree")
	}
	info, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o500 {
		t.Fatalf("the wipe followed a symlink out of scratch and changed %s to %v", outside, info.Mode().Perm())
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the wipe reached outside scratch: %v", err)
	}
}

func TestDeadlineKillsWholeTree(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.JobDeadline = 300 * time.Millisecond })
	start := time.Now()
	res := s.post(t, &uploadproto.RequestHeader{Op: "test-hang"}, nil)
	if res.status != http.StatusGatewayTimeout {
		t.Fatalf("status %d, want 504: %s", res.status, res.body)
	}
	// A grandchild holding the reply pipe must not hold the answer up either.
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("deadline answer took %v", took)
	}
	if kids := childrenOfTest(t); len(kids) != 0 {
		t.Fatalf("processes survived the deadline: %v", kids)
	}
	if !s.d.Healthy() {
		t.Fatal("dispatcher unhealthy after a clean deadline kill")
	}
}

func TestReplyOverCapIsRefused(t *testing.T) {
	const replyCap = 4 << 20
	s := newTestDispatcher(t, func(c *Config) { c.MaxReplyBytes = replyCap })
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res := s.post(t, &uploadproto.RequestHeader{Op: "test-flood"}, nil)
	runtime.ReadMemStats(&after)
	if res.status != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", res.status)
	}
	// The flood writes 256 MiB; reading it unbounded would allocate at least that.
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<20 {
		t.Fatalf("dispatcher allocated %d MiB reading a capped reply", grew>>20)
	}
	if kids := childrenOfTest(t); len(kids) != 0 {
		t.Fatalf("flooding job survived: %v", kids)
	}
}

func TestOneJobAtATime(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.JobDeadline = 3 * time.Second })
	done := make(chan jobResult, 1)
	go func() { done <- s.post(t, &uploadproto.RequestHeader{Op: "test-hang"}, nil) }()
	deadline := time.Now().Add(2 * time.Second)
	for len(childrenOfTest(t)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("first job never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	second := s.post(t, &uploadproto.RequestHeader{Op: uploadproto.OpProbe, Probe: &uploadproto.ProbeTargets{}}, nil)
	if second.status != http.StatusServiceUnavailable || !strings.Contains(string(second.body), "busy") {
		t.Fatalf("second job: status %d body %s, want 503 busy", second.status, second.body)
	}
	if first := <-done; first.status != http.StatusGatewayTimeout {
		t.Fatalf("first job status %d, want 504", first.status)
	}
}

func TestWipeFailureStopsService(t *testing.T) {
	s := newTestDispatcher(t, nil)
	s.d.wipe = func(string) error { return fmt.Errorf("injected wipe failure") }
	res := s.post(t, &uploadproto.RequestHeader{Op: uploadproto.OpProbe, Probe: &uploadproto.ProbeTargets{}}, nil)
	if res.status != http.StatusInternalServerError {
		t.Fatalf("job with a failed wipe: status %d, want 500", res.status)
	}
	health := s.do(t, http.MethodGet, "/healthz", http.NoBody)
	health.Body.Close()
	if health.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("healthz %d after a failed wipe, want 503", health.StatusCode)
	}
	next := s.post(t, &uploadproto.RequestHeader{Op: uploadproto.OpProbe, Probe: &uploadproto.ProbeTargets{}}, nil)
	if next.status != http.StatusServiceUnavailable {
		t.Fatalf("next job status %d, want 503", next.status)
	}
	if kids := childrenOfTest(t); len(kids) != 0 {
		t.Fatalf("a job ran after the failed wipe: %v", kids)
	}
}

func TestStartRefusesDirtyScratchItCannotClean(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ScratchDir = filepath.Join(t.TempDir(), "missing")
	if _, err := NewDispatcher(&cfg); err == nil {
		t.Fatal("dispatcher started on a scratch dir that does not exist")
	}
}

func TestStartWipesScratch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker-before-restart"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	newTestDispatcher(t, func(c *Config) { c.ScratchDir = dir })
	if left := scratchEntries(t, dir); len(left) != 0 {
		t.Fatalf("scratch kept %v across a restart", left)
	}
}

func TestBadRequestsAnswerWithoutRunningAnything(t *testing.T) {
	s := newTestDispatcher(t, func(c *Config) { c.MaxRequestBytes = 1 << 10 })
	resp := s.do(t, http.MethodPost, "/v1/job", bytes.NewReader(make([]byte, 2<<10)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: status %d, want 413", resp.StatusCode)
	}
	get := s.do(t, http.MethodGet, "/v1/job", http.NoBody)
	get.Body.Close()
	if get.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /v1/job: status %d, want 405", get.StatusCode)
	}
}

func TestUnknownOpAnswersErrorSection(t *testing.T) {
	s := newTestDispatcher(t, nil)
	res := s.post(t, &uploadproto.RequestHeader{Op: "rm -rf"}, nil)
	if res.status != http.StatusOK {
		t.Fatalf("status %d", res.status)
	}
	reply, err := uploadproto.ReadReply(bytes.NewReader(res.body), uploadproto.ReplyCaps{uploadproto.SectionError: 1 << 10})
	if err != nil {
		t.Fatal(err)
	}
	var x struct {
		Class string `json:"class"`
	}
	if err := json.Unmarshal(reply.Sections[uploadproto.SectionError], &x); err != nil || x.Class != "bad_request" {
		t.Fatalf("error section %q (%v), want class bad_request", reply.Sections[uploadproto.SectionError], err)
	}
}

// A client that starts a body and never finishes it must not hold the answer,
// or the job slot, past the job deadline (review S1).
func TestUnfinishedBodyEndsAtTheDeadline(t *testing.T) {
	const deadline = 100 * time.Millisecond
	s := newTestDispatcher(t, func(c *Config) { c.JobDeadline = deadline })
	// Twice: the second answer is 504 and not 503 busy only if the first
	// request gave its slot back.
	for round := 0; round < 2; round++ {
		sendUnfinishedBody(t, s, deadline)
	}
	if kids := childrenOfTest(t); len(kids) != 0 {
		t.Fatalf("a job process was started for an unfinished body: %v", kids)
	}
	if !s.d.Healthy() {
		t.Fatal("dispatcher unhealthy after an unfinished body")
	}
}

func sendUnfinishedBody(t *testing.T, s *testServer, deadline time.Duration) {
	t.Helper()
	body, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.url+"/v1/job", body)
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		status int
		err    error
	}
	done := make(chan answer, 1)
	start := time.Now()
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- answer{err: err}
			return
		}
		_ = resp.Body.Close()
		done <- answer{status: resp.StatusCode}
	}()
	if _, err := writer.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-done:
		if a.err != nil || a.status != http.StatusGatewayTimeout {
			t.Fatalf("unfinished body: status %d err %v, want 504", a.status, a.err)
		}
		if took := time.Since(start); took > deadline+time.Second {
			t.Fatalf("answer took %v", took)
		}
	case <-time.After(deadline + 2*time.Second):
		t.Fatal("an unfinished body held the answer past the job deadline")
	}
}

// /healthz names the parser instance: the pod (its hostname) and this
// process, so a proof can tell one live parser from a restarted or another.
func TestHealthNamesTheParserInstance(t *testing.T) {
	instance := func(s *testServer) string {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.url+"/healthz", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.Header.Get(parserInstanceHeader)
	}
	one, other := newTestDispatcher(t, nil), newTestDispatcher(t, nil)
	host, _ := os.Hostname()
	first := instance(one)
	if !strings.HasPrefix(first, host+"/") || len(first) <= len(host)+8 || instance(one) != first {
		t.Fatalf("instance %q, want a stable %q/<random>", first, host)
	}
	if instance(other) == first {
		t.Fatal("two dispatchers share an instance")
	}
}
