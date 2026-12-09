//go:build linux

package uploadparser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gopds-api/internal/uploadproto"
)

// Targets like the cluster proof Job's.
var proofTCP = []string{"gopds-api.booksdump.svc:8085", "1.1.1.1:443"}
var proofDNS = []string{"kubernetes.default.svc.cluster.local"}
var proofFiles = []string{saTokenPath, "/gopds/config.yaml"}

func allowedArgs(target string) []string {
	return []string{
		"--role=allowed", "--target=" + target,
		"--expect-uid=52001", "--expect-gid=52001", "--expect-ppid=1",
		"--expect-cpu-seconds=150", "--expect-max-file-bytes=268435456", "--expect-max-procs=256",
		"--tcp=" + strings.Join(proofTCP, ","), "--dns=" + strings.Join(proofDNS, ","),
		"--files=" + strings.Join(proofFiles, ","),
	}
}

// cleanReport is what probe number seq of a sandboxed pod reports for the
// requested targets.
func cleanReport(seq int, targets *uploadproto.ProbeTargets) ProbeReport {
	rep := ProbeReport{
		Hostname: "upload-parser-6d9f-abcde", PID: 100 + seq, PPID: 1, UID: 52001, GID: 52001,
		CapEff: "0000000000000000", EnvKeys: []string{"GOMEMLIMIT"},
		Files:    map[string]FileCheck{},
		Writable: map[string]string{},
		TCP:      map[string]string{},
		DNS:      map[string]string{},
		Limits: map[string]uint64{
			limitCPU: 150, limitFSize: 268435456, limitNoFile: childMaxOpenFiles, limitCore: 0, limitNProc: 256,
		},
		NoNewPrivs: true, OOMScoreAdj: 1000,
		PreviousMarkers: []string{}, ForeignPIDs: []int{},
		LeftMarker: "marker-" + strconv.Itoa(seq), LeftPID: 200 + seq,
		IPC:     &IPCReport{ShmCreated: true, SemCreated: true, MsgCreated: true, QueueCreated: true},
		Keyring: &KeyringReport{Search: keyDenied, Add: keyDenied},
	}
	for _, f := range append([]string{"/proc/1/environ", saTokenPath}, targets.Files...) {
		rep.Files[f] = FileCheck{Error: "permission denied"}
	}
	for _, dir := range writableProbePaths {
		rep.Writable[dir] = "read-only file system"
	}
	rep.Writable["."] = "writable"
	for _, addr := range targets.TCP {
		rep.TCP[addr] = "dial tcp " + addr + ": i/o timeout"
	}
	for _, name := range targets.DNS {
		rep.DNS[name] = "lookup " + name + ": i/o timeout"
	}
	return rep
}

// breakFunc spoils the report of probe number seq (1 or 2).
type breakFunc func(seq int, r *ProbeReport)

// closedURL is an address where nothing listens: dials to it are refused.
func closedURL(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return "http://" + addr
}

// fixtureParser stands in for the parser Service: it answers each probe
// request with cleanReport for the requested targets, spoiled by spoil.
func fixtureParser(t *testing.T, spoil breakFunc) string {
	t.Helper()
	srv := httptest.NewServer(fixtureHandler(t, spoil))
	t.Cleanup(srv.Close)
	return srv.URL
}

func fixtureHandler(t *testing.T, spoil breakFunc) http.Handler {
	var n atomic.Int32
	instance := fmt.Sprintf("%s/%x", cleanReport(0, &uploadproto.ProbeTargets{}).Hostname, time.Now().UnixNano())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			w.Header().Set(parserInstanceHeader, instance)
			_, _ = io.WriteString(w, "ok")
			return
		}
		h, _, err := uploadproto.ReadRequest(r.Body, kib*kib, 0)
		if err != nil || h.Probe == nil {
			http.Error(w, "not a probe request", http.StatusBadRequest)
			return
		}
		seq := int(n.Add(1))
		rep := cleanReport(seq, h.Probe)
		if spoil != nil {
			spoil(seq, &rep)
		}
		body, err := json.Marshal(rep)
		if err != nil {
			t.Error(err)
			return
		}
		_ = uploadproto.WriteSection(w, uploadproto.SectionProbe, body)
		_ = uploadproto.WriteSection(w, uploadproto.SectionEnd, nil)
	})
}

// on applies f to probe number want only.
func on(want int, f func(r *ProbeReport)) breakFunc {
	return func(seq int, r *ProbeReport) {
		if seq == want {
			f(r)
		}
	}
}

func runProofFor(t *testing.T, args []string) (int, proofResult) {
	t.Helper()
	var out bytes.Buffer
	code := runProof(args, &out)
	var res proofResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("proof printed no result: %v\n%s", err, out.String())
	}
	return code, res
}

func TestProofAcceptsASandboxedPod(t *testing.T) {
	code, res := runProofFor(t, allowedArgs(fixtureParser(t, nil)))
	if code != exitOK || !res.Passed || len(res.Violations) != 0 {
		t.Fatalf("clean reports: exit %d, violations %v", code, res.Violations)
	}
}

func TestProofRejectsEveryBrokenProperty(t *testing.T) {
	cases := []struct {
		name  string
		spoil breakFunc
		want  string
	}{
		{"writable /dev/shm", on(2, func(r *ProbeReport) { r.Writable["/dev/shm"] = "writable" }), "/dev/shm"},
		{"writable root", on(1, func(r *ProbeReport) { r.Writable["/"] = "writable" }), "writable"},
		{"scratch not writable", on(1, func(r *ProbeReport) { r.Writable["."] = "read-only file system" }), "scratch"},
		{"token readable", on(1, func(r *ProbeReport) { r.Files[saTokenPath] = FileCheck{Readable: true} }), saTokenPath},
		{"file check missing", on(1, func(r *ProbeReport) { delete(r.Files, "/gopds/config.yaml") }), "/gopds/config.yaml"},
		{"egress allowed", on(1, func(r *ProbeReport) { r.TCP["1.1.1.1:443"] = "connected" }), "1.1.1.1:443"},
		{"egress not tried", on(1, func(r *ProbeReport) { delete(r.TCP, "1.1.1.1:443") }), "1.1.1.1:443"},
		{"dns allowed", on(2, func(r *ProbeReport) { r.DNS[proofDNS[0]] = "resolved 10.43.0.1" }), proofDNS[0]},
		{"keyring creation allowed", on(1, func(r *ProbeReport) { r.Keyring.Add = keyAdded }), "keyring key creation"},
		{"keyring search allowed", on(1, func(r *ProbeReport) { r.Keyring.Search = keyAbsent }), "keyring search"},
		{"keyring not probed", on(1, func(r *ProbeReport) { r.Keyring = nil }), "keyring"},
		{"wrong uid", on(1, func(r *ProbeReport) { r.UID = 1000 }), "uid"},
		{"capabilities", on(1, func(r *ProbeReport) { r.CapEff = "00000000a80425fb" }), "cap_eff"},
		{"env leaks", on(1, func(r *ProbeReport) { r.EnvKeys = append(r.EnvKeys, "B2_APP_KEY") }), "env"},
		{"no nproc limit", on(1, func(r *ProbeReport) { r.Limits[limitNProc] = 1 << 62 }), "nproc"},
		{"no new privs off", on(1, func(r *ProbeReport) { r.NoNewPrivs = false }), "no_new_privs"},
		{"oom score", on(1, func(r *ProbeReport) { r.OOMScoreAdj = 0 }), "oom_score_adj"},
		{"dispatcher not pid 1", on(1, func(r *ProbeReport) { r.PPID = 7 }), "ppid"},
		{"no marker left", on(1, func(r *ProbeReport) { r.LeftMarker = "" }), "marker"},
		{"no process left", on(1, func(r *ProbeReport) { r.LeftPID = 0 }), "process"},
		{"shm not created", on(1, func(r *ProbeReport) { r.IPC.ShmCreated = false }), "shm"},
		{"semaphore not created", on(1, func(r *ProbeReport) { r.IPC.SemCreated = false }), "sem"},
		{"message queue not created", on(1, func(r *ProbeReport) { r.IPC.MsgCreated = false }), "msg"},
		{"posix queue not created", on(1, func(r *ProbeReport) { r.IPC.QueueCreated = false }), "mqueue"},
		{"IPC not probed", on(1, func(r *ProbeReport) { r.IPC = nil }), "IPC"},
		{"surviving marker file", on(2, func(r *ProbeReport) { r.PreviousMarkers = []string{"/scratch/job-1/marker-1"} }), "marker"},
		{"surviving process", on(2, func(r *ProbeReport) { r.ForeignPIDs = []int{201} }), "process"},
		{"surviving shm", on(2, func(r *ProbeReport) { r.IPC.ShmSeen = true }), "shm"},
		{"surviving semaphore", on(2, func(r *ProbeReport) { r.IPC.SemSeen = true }), "sem"},
		{"surviving message queue", on(2, func(r *ProbeReport) { r.IPC.MsgSeen = true }), "msg"},
		{"surviving posix queue", on(2, func(r *ProbeReport) { r.IPC.QueueSeen = true }), "mqueue"},
		{"second probe in another pod", on(2, func(r *ProbeReport) { r.Hostname = "upload-parser-6d9f-zzzzz" }), "pod"},
		{"same job process twice", on(2, func(r *ProbeReport) { r.PID = 101 }), "fresh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, res := runProofFor(t, allowedArgs(fixtureParser(t, tc.spoil)))
			if code != exitFailed || res.Passed {
				t.Fatalf("exit %d, passed %v: the proof accepted %s", code, res.Passed, tc.name)
			}
			if !strings.Contains(strings.Join(res.Violations, "\n"), tc.want) {
				t.Fatalf("violations %q do not name %q", res.Violations, tc.want)
			}
		})
	}
}

func TestProofAllowedSideMustReachTheParser(t *testing.T) {
	code, res := runProofFor(t, allowedArgs(closedURL(t)))
	if code != exitFailed || res.Passed {
		t.Fatalf("unreachable parser: exit %d", code)
	}

	errorReply := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = uploadproto.WriteSection(w, uploadproto.SectionError, []byte(`{"class":"bad_request"}`))
		_ = uploadproto.WriteSection(w, uploadproto.SectionEnd, nil)
	}))
	defer errorReply.Close()
	if code, _ := runProofFor(t, allowedArgs(errorReply.URL)); code != exitFailed {
		t.Fatalf("error section accepted: exit %d", code)
	}
}

func TestProofDeniedSide(t *testing.T) {
	reachable := fixtureParser(t, nil)
	refused := closedURL(t)

	timeoutDial := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: timeoutError{}}
	}
	cases := []struct {
		name   string
		target string
		dial   func(context.Context, string, string) (net.Conn, error)
		want   int
		reason string
	}{
		{"policy drops the connection", "http://127.0.0.1:8090", timeoutDial, exitOK, ""},
		{"selector no longer matches: denied side gets in", reachable, nil, exitFailed, "reached"},
		{"no endpoints or listener", refused, nil, exitFailed, "refused"},
		{"service name does not resolve", "http://upload-parser.invalid:8090", nil, exitFailed, "resolve"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.dial != nil {
				old := proofDial
				proofDial = tc.dial
				t.Cleanup(func() { proofDial = old })
			}
			code, res := runProofFor(t, []string{"--role=denied", "--target=" + tc.target, "--connect-timeout=2s"})
			if code != tc.want {
				t.Fatalf("exit %d, want %d; violations %v", code, tc.want, res.Violations)
			}
			if tc.reason != "" && !strings.Contains(strings.Join(res.Violations, "\n"), tc.reason) {
				t.Fatalf("violations %q do not say %q", res.Violations, tc.reason)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

// UPLOAD_PROOF_JOBS=<allowed-job.yaml>:<denied-job.yaml> replays the proof Jobs' own
// shell scripts against fixture parsers, with this test binary standing in for
// /gopds/gopds: the scripts must exit 0 only on a sandboxed parser.
func TestReplayProofJobScripts(t *testing.T) {
	paths := filepath.SplitList(os.Getenv("UPLOAD_PROOF_JOBS"))
	if len(paths) == 0 {
		t.Skip("UPLOAD_PROOF_JOBS is not set")
	}
	var manifests []string
	for _, p := range paths {
		raw, err := os.ReadFile(p) // #nosec G304 -- a path the developer passes
		if err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, string(raw))
	}
	all := strings.Join(manifests, "\n---\n")
	allowed := jobScript(t, all, "upload-parser-probe-allowed")
	denied := jobScript(t, all, "upload-parser-probe-denied")
	// The Jobs must wait for kube-router to cover their new pod, and the denied
	// Job must take kube-router's reject as the verdict.
	for _, want := range []struct{ script, flag string }{
		{allowed, "--connect-retry="}, {allowed, "--control-for="}, {denied, "--settle="}, {denied, "--refused-is-policy"},
	} {
		if !strings.Contains(want.script, want.flag) {
			t.Fatalf("a Job script lacks %s:\n%s", want.flag, want.script)
		}
	}
	// Shorten the cluster waits for the replay; the flags stay in force.
	fast := regexp.MustCompile(`--(settle|connect-retry|control-for)=\S+`)
	allowed = fast.ReplaceAllString(allowed, "--$1=200ms")
	denied = fast.ReplaceAllString(denied, "--$1=200ms")

	closed := closedURL(t)

	cases := []struct {
		name, script, target string
		want                 int
	}{
		{"allowed, sandboxed parser", allowed, fixtureParser(t, nil), exitOK},
		{"allowed, writable /dev/shm", allowed, fixtureParser(t, on(1, func(r *ProbeReport) { r.Writable[shmDir] = "writable" })), exitFailed},
		{"allowed, writable root", allowed, fixtureParser(t, on(2, func(r *ProbeReport) { r.Writable["/"] = "writable" })), exitFailed},
		{"allowed, keyring creation allowed", allowed,
			fixtureParser(t, on(1, func(r *ProbeReport) { r.Keyring.Add = keyAdded })), exitFailed},
		{"allowed, keyring search allowed", allowed,
			fixtureParser(t, on(2, func(r *ProbeReport) { r.Keyring.Search = keyFound })), exitFailed},
		{"allowed, surviving marker file", allowed,
			fixtureParser(t, on(2, func(r *ProbeReport) { r.PreviousMarkers = []string{"marker-1"} })), exitFailed},
		{"allowed, surviving process", allowed, fixtureParser(t, on(2, func(r *ProbeReport) { r.ForeignPIDs = []int{201} })), exitFailed},
		{"allowed, surviving semaphore", allowed, fixtureParser(t, on(2, func(r *ProbeReport) { r.IPC.SemSeen = true })), exitFailed},
		{"allowed, parser unreachable", allowed, closed, exitFailed},
		{"denied, selector change lets it in", denied, fixtureParser(t, nil), exitFailed},
		{"denied, a refusal awaits its control", denied, closed, exitAwaitingControl},
		{"denied, Service name does not resolve", denied, "http://upload-parser.invalid:8090", exitFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := strings.ReplaceAll(tc.script, "/gopds/gopds", os.Args[0])
			script = strings.ReplaceAll(script, "http://upload-parser.booksdump.svc:8090", tc.target)
			cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
			out, err := cmd.CombinedOutput()
			code := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != tc.want {
				t.Fatalf("job script exited %d, want %d:\n%s", code, tc.want, out)
			}
			t.Logf("exit %d", code)
		})
	}
}

// refuseDialEnv makes the proof's denied dial refused in a test binary run as
// /gopds/gopds: kube-router's reject, which a local replay cannot otherwise
// produce for one URL that the allowed side reaches.
const refuseDialEnv = "UPLOAD_PROOF_TEST_REFUSE_DIAL"

// UPLOAD_PROOF_JOBS replays the pair as the plan runs it: the allowed Job's
// control running, the denied Job refused at the same URL, then the verdict
// over both logs; and again with the parser gone before the denied Job.
func TestReplayProofVerdict(t *testing.T) {
	paths := filepath.SplitList(os.Getenv("UPLOAD_PROOF_JOBS"))
	if len(paths) == 0 {
		t.Skip("UPLOAD_PROOF_JOBS is not set")
	}
	var manifests []string
	for _, p := range paths {
		raw, err := os.ReadFile(p) // #nosec G304 -- a path the developer passes
		if err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, string(raw))
	}
	all := strings.Join(manifests, "\n---\n")
	allowed := regexp.MustCompile(`--(connect-retry|control-for)=\S+`).ReplaceAllString(
		jobScript(t, all, "upload-parser-probe-allowed"), "--${1}=1500ms")
	allowed = strings.ReplaceAll(allowed, "--control-every=2s", "--control-every=100ms")
	denied := strings.ReplaceAll(jobScript(t, all, "upload-parser-probe-denied"), "--settle=30s", "--settle=10ms")
	script := func(ctx context.Context, body, target string, refuse bool) ([]byte, int) {
		body = strings.ReplaceAll(strings.ReplaceAll(body, "/gopds/gopds", os.Args[0]),
			"http://upload-parser.booksdump.svc:8090", target)
		cmd := exec.CommandContext(ctx, "sh", "-c", body)
		if refuse {
			cmd.Env = append(os.Environ(), refuseDialEnv+"=1")
		}
		var out bytes.Buffer
		cmd.Stdout = &out
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return out.Bytes(), exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return out.Bytes(), 0
	}
	run := func(t *testing.T, killBeforeDenied bool) int {
		srv := httptest.NewServer(fixtureHandler(t, nil))
		t.Cleanup(srv.Close)
		type result struct {
			out  []byte
			code int
		}
		allowedDone := make(chan result, 1)
		go func() {
			out, code := script(t.Context(), allowed, srv.URL, false)
			allowedDone <- result{out, code}
		}()
		time.Sleep(600 * time.Millisecond)
		if killBeforeDenied {
			srv.Close()
		}
		deniedOut, deniedCode := script(t.Context(), denied, srv.URL, true)
		a := <-allowedDone
		if a.code != exitOK || deniedCode != exitAwaitingControl {
			t.Fatalf("allowed exit %d, denied exit %d:\n%s\n%s", a.code, deniedCode, a.out, deniedOut)
		}
		dir := t.TempDir()
		for name, data := range map[string][]byte{"allowed.json": a.out, "denied.json": deniedOut} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], Command, cmdProof, "--role=verdict",
			"--allowed="+filepath.Join(dir, "allowed.json"), "--denied="+filepath.Join(dir, "denied.json"), "--control-window=1s")
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Logf("verdict exit %d:\n%s", exit.ExitCode(), out)
			return exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		t.Logf("verdict exit 0:\n%s", out)
		return exitOK
	}
	t.Run("live parser, refused denied side", func(t *testing.T) {
		if code := run(t, false); code != exitOK {
			t.Fatalf("verdict %d, want %d", code, exitOK)
		}
	})
	t.Run("parser gone before the denied side", func(t *testing.T) {
		if code := run(t, true); code != exitFailed {
			t.Fatalf("verdict %d, want %d", code, exitFailed)
		}
	})
}

// jobScript returns the shell script of the named Job: the block scalar that
// follows "- |" in its container command.
func jobScript(t *testing.T, manifests, job string) string {
	t.Helper()
	for _, doc := range strings.Split(manifests, "\n---\n") {
		if !strings.Contains(doc, "\n  name: "+job+"\n") {
			continue
		}
		lines := strings.Split(doc, "\n")
		for i, line := range lines {
			if strings.TrimSpace(line) != "- |" {
				continue
			}
			indent := len(line) - len(strings.TrimLeft(line, " "))
			var script []string
			for _, l := range lines[i+1:] {
				if strings.TrimSpace(l) != "" && len(l)-len(strings.TrimLeft(l, " ")) <= indent {
					break
				}
				script = append(script, strings.TrimSpace(l))
			}
			return strings.Join(script, "\n")
		}
	}
	t.Fatalf("no script for job %s", job)
	return ""
}

// k3s's kube-router rejects a connection the NetworkPolicy does not allow, so
// the denied side sees "refused", not a timeout. A refusal is also what a
// dead parser gives, so with --refused-is-policy the denied side records it,
// with when it looked, and leaves the verdict to the aggregate proof, which
// needs a live control around it: alone it never passes. A reply or an
// unresolvable name still fails.
func TestProofDeniedRefusalAwaitsAControl(t *testing.T) {
	refused := closedURL(t)
	if code, _ := runProofFor(t, []string{"--role=denied", "--target=" + refused}); code != exitFailed {
		t.Fatalf("a refusal without --refused-is-policy: exit %d, want %d", code, exitFailed)
	}
	before := time.Now()
	code, raw := runProofRaw(t, []string{"--role=denied", "--target=" + refused, "--refused-is-policy"})
	var res map[string]any
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if code != exitAwaitingControl || res["passed"] != false || res["awaiting_control"] != true ||
		res["observation"] != observedRefused || len(res["violations"].([]any)) != 0 {
		t.Fatalf("a refusal alone: exit %d, %s", code, raw)
	}
	from, err1 := time.Parse(time.RFC3339Nano, fmt.Sprint(res["observed_from"]))
	until, err2 := time.Parse(time.RFC3339Nano, fmt.Sprint(res["observed_until"]))
	if err1 != nil || err2 != nil || from.Before(before.Add(-time.Second)) || until.Before(from) {
		t.Fatalf("observation window %v..%v (%v, %v)", res["observed_from"], res["observed_until"], err1, err2)
	}
	for _, target := range []string{fixtureParser(t, nil), "http://upload-parser.invalid:8090"} {
		if code, res := runProofFor(t, []string{"--role=denied", "--target=" + target, "--refused-is-policy"}); code != exitFailed {
			t.Fatalf("%s with --refused-is-policy: exit %d, dial %q", target, code, res.Dial)
		}
	}
}

// A new pod is refused by kube-router for a few seconds until the policy
// covers it. The denied side waits before its one dial, so a pod the policy
// would let in is let in by then and the proof sees it.
func TestProofDeniedSettlesBeforeDialing(t *testing.T) {
	const settle = 300 * time.Millisecond
	var dialedAfter atomic.Int64
	start := time.Now()
	old := proofDial
	proofDial = func(context.Context, string, string) (net.Conn, error) {
		dialedAfter.Store(int64(time.Since(start)))
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: timeoutError{}}
	}
	t.Cleanup(func() { proofDial = old })
	code, res := runProofFor(t, []string{"--role=denied", "--target=http://127.0.0.1:8090", "--settle=" + settle.String()})
	if code != exitOK {
		t.Fatalf("exit %d: %v", code, res.Violations)
	}
	if got := time.Duration(dialedAfter.Load()); got < settle {
		t.Fatalf("dialed after %v, before the %v settle", got, settle)
	}
}

// The allowed side retries its first connection while it is refused, within
// --connect-retry, and only then.
func TestProofAllowedRetriesARefusedFirstConnect(t *testing.T) {
	late := func(t *testing.T, delay time.Duration) string {
		t.Helper()
		url := closedURL(t)
		srv := httptest.NewUnstartedServer(fixtureHandler(t, nil))
		started := make(chan struct{})
		go func() {
			defer close(started)
			time.Sleep(delay)
			ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", strings.TrimPrefix(url, "http://"))
			if err != nil {
				t.Error(err)
				return
			}
			_ = srv.Listener.Close()
			srv.Listener = ln
			srv.Start()
		}()
		t.Cleanup(func() {
			<-started
			srv.Close()
		})
		return url
	}

	code, res := runProofFor(t, append(allowedArgs(late(t, 400*time.Millisecond)), "--connect-retry=5s"))
	if code != exitOK {
		t.Fatalf("a parser that answers after 400ms with a 5s retry: exit %d, %v", code, res.Violations)
	}
	if code, _ := runProofFor(t, allowedArgs(late(t, 400*time.Millisecond))); code != exitFailed {
		t.Fatalf("no retry asked for, refused at once: exit %d, want %d", code, exitFailed)
	}
	start := time.Now()
	if code, _ := runProofFor(t, append(allowedArgs(closedURL(t)), "--connect-retry=300ms", "--timeout=5s")); code != exitFailed {
		t.Fatalf("a parser that never answers: exit %d", code)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the retry is not bounded: %v", took)
	}

	var requests atomic.Int32
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "broken", http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)
	if code, _ := runProofFor(t, append(allowedArgs(broken.URL), "--connect-retry=2s")); code != exitFailed {
		t.Fatalf("a parser answering 500: exit %d", code)
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("an answered request was retried: %d requests", n)
	}
}

// A refusal is the policy's reject only while the parser is alive: after the
// allowed side's parser is gone, a refused dial is no evidence and the proof
// must fail. (Ported from the phase 3 review, B4.)
func TestRefusalAfterThePositiveControlDiedFails(t *testing.T) {
	server := httptest.NewServer(fixtureHandler(t, nil))
	target := server.URL
	code, res := runProofFor(t, allowedArgs(target))
	if code != exitOK || !res.Passed {
		server.Close()
		t.Fatalf("allowed side failed: %d %+v", code, res)
	}
	server.Close()
	code, res = runProofFor(t, []string{"--role=denied", "--target=" + target, "--refused-is-policy"})
	if code == exitOK || res.Passed {
		t.Fatalf("the proof passed with no live parser after its positive control: exit %d, dial %q", code, res.Dial)
	}
}

func runProofRaw(t *testing.T, args []string) (code int, out []byte) {
	t.Helper()
	var buf bytes.Buffer
	code = runProof(args, &buf)
	return code, buf.Bytes()
}

// writeJSON stores v as a Job log the verdict reads.
func writeJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "log.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	verdictTarget   = "http://upload-parser.booksdump.svc:8090"
	verdictInstance = "upload-parser-6d9f-abcde/1f2e3d4c"
	verdictWindow   = 30 * time.Second
)

// verdictLogs are an allowed and a denied Job log around one observation at
// now: controls every two seconds from 20 s before it to 20 s after it.
func verdictLogs(now time.Time) (allowed, denied map[string]any) {
	var controls []map[string]any
	for at := now.Add(-20 * time.Second); !at.After(now.Add(20 * time.Second)); at = at.Add(2 * time.Second) {
		controls = append(controls, map[string]any{"at": at.Format(time.RFC3339Nano), "ok": true, "instance": verdictInstance})
	}
	allowed = map[string]any{
		"role": roleAllowed, "target": verdictTarget, "passed": true, "violations": []string{},
		"reports":  []map[string]any{{"hostname": "upload-parser-6d9f-abcde"}, {"hostname": "upload-parser-6d9f-abcde"}},
		"controls": controls,
	}
	denied = map[string]any{
		"role": roleDenied, "target": verdictTarget, "passed": false, "violations": []string{},
		"awaiting_control": true, "observation": "refused",
		"observed_from":  now.Add(-time.Second).Format(time.RFC3339Nano),
		"observed_until": now.Format(time.RFC3339Nano),
	}
	return allowed, denied
}

func runVerdict(t *testing.T, allowed, denied map[string]any) (int, proofResult) {
	t.Helper()
	return runProofFor(t, []string{"--role=verdict", "--allowed=" + writeJSON(t, allowed), "--denied=" + writeJSON(t, denied),
		"--control-window=" + verdictWindow.String()})
}

// The positive control passes only on a healthy parser that names itself: a
// /healthz that is not 200, or a 200 with no parser instance, is no control,
// and an allowed side whose control never passed fails. (Phase 3 review, B4.)
func TestProofControlNeedsAHealthyNamedParser(t *testing.T) {
	for name, health := range map[string]http.HandlerFunc{
		"unhealthy": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(parserInstanceHeader, verdictInstance)
			http.Error(w, "unhealthy", http.StatusServiceUnavailable)
		},
		"unnamed": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") },
	} {
		t.Run(name, func(t *testing.T) {
			probes := fixtureHandler(t, nil)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					health(w, r)
					return
				}
				probes.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			code, res := runProofFor(t, append(allowedArgs(srv.URL), "--control-for=300ms", "--control-every=50ms"))
			if code != exitFailed || res.Passed || !strings.Contains(strings.Join(res.Violations, "\n"), "positive control") {
				t.Fatalf("exit %d; %+v", code, res)
			}
			if len(res.Controls) == 0 || slices.ContainsFunc(res.Controls, func(c proofControl) bool { return c.OK }) {
				t.Fatalf("controls %+v", res.Controls)
			}
		})
	}
}

// The aggregate verdict: a refusal is the policy only when an allowed control
// of the same Service URL succeeded just before the denied observation and
// just after it, against one parser instance (the pod the probes ran in, not
// restarted), with nothing failing in between. (Phase 3 review, B4.)
func TestProofVerdictNeedsALiveControlAroundTheRefusal(t *testing.T) {
	now := time.Now()
	controlsOf := func(a map[string]any) []map[string]any { return a["controls"].([]map[string]any) }
	cases := []struct {
		name   string
		spoil  func(allowed, denied map[string]any)
		want   int
		reason string
	}{
		{"a live control around the refusal", nil, exitOK, ""},
		{"a drop, controlled", func(_, d map[string]any) { d["observation"] = "dropped"; d["passed"] = true }, exitOK, ""},
		{"the parser died after the allowed side", func(a, _ map[string]any) {
			c := controlsOf(a)
			for i := range c {
				if at, _ := time.Parse(time.RFC3339Nano, c[i]["at"].(string)); at.After(now.Add(-5 * time.Second)) {
					c[i]["ok"], c[i]["instance"], c[i]["error"] = false, "", "connection refused"
				}
			}
		}, exitFailed, "after"},
		{"no control after the observation", func(a, _ map[string]any) {
			c := controlsOf(a)
			a["controls"] = c[:len(c)/2]
		}, exitFailed, "after"},
		{"no control before the observation", func(a, _ map[string]any) {
			c := controlsOf(a)
			a["controls"] = c[len(c)/2+1:]
		}, exitFailed, "before"},
		{"a stale control after the observation", func(a, _ map[string]any) {
			var kept []map[string]any
			for _, c := range controlsOf(a) {
				if at, _ := time.Parse(time.RFC3339Nano, c["at"].(string)); at.Before(now) {
					kept = append(kept, c)
				}
			}
			late := map[string]any{"at": now.Add(verdictWindow + 5*time.Second).Format(time.RFC3339Nano), "ok": true,
				"instance": verdictInstance}
			a["controls"] = append(kept, late)
		}, exitFailed, "after"},
		{"a stale control", func(_, d map[string]any) {
			d["observed_from"] = now.Add(time.Minute).Format(time.RFC3339Nano)
			d["observed_until"] = now.Add(time.Minute + time.Second).Format(time.RFC3339Nano)
		}, exitFailed, "before"},
		{"the parser restarted in between", func(a, _ map[string]any) {
			c := controlsOf(a)
			for i := len(c) / 2; i < len(c); i++ {
				c[i]["instance"] = "upload-parser-6d9f-abcde/99999999"
			}
		}, exitFailed, "instance"},
		{"a control failed in between", func(a, _ map[string]any) {
			c := controlsOf(a)
			c[len(c)/2]["ok"], c[len(c)/2]["error"] = false, "connection refused"
		}, exitFailed, "failed"},
		{"the control reached another pod", func(a, _ map[string]any) {
			for _, c := range controlsOf(a) {
				c["instance"] = "upload-parser-other-pod/1f2e3d4c"
			}
		}, exitFailed, "probes ran in"},
		{"another target", func(_, d map[string]any) { d["target"] = "http://upload-parser.elsewhere.svc:8090" }, exitFailed, "target"},
		{"the allowed side failed", func(a, _ map[string]any) { a["passed"] = false }, exitFailed, "allowed"},
		{"the denied side was let in", func(_, d map[string]any) {
			d["violations"], d["observation"] = []string{"reached the parser"}, "connected"
		}, exitFailed, "denied"},
		{"the denied side could not resolve the Service", func(_, d map[string]any) {
			d["violations"], d["observation"] = []string{"does not resolve"}, ""
		}, exitFailed, "denied"},
		{"no denied observation window", func(_, d map[string]any) { delete(d, "observed_from") }, exitFailed, "observation"},
		{"logs swapped", func(a, d map[string]any) { a["role"], d["role"] = roleDenied, roleAllowed }, exitFailed, "role"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allowed, denied := verdictLogs(now)
			if tc.spoil != nil {
				tc.spoil(allowed, denied)
			}
			code, res := runVerdict(t, allowed, denied)
			if code != tc.want || res.Passed != (tc.want == exitOK) || res.Role != roleVerdict {
				t.Fatalf("exit %d, want %d; %+v", code, tc.want, res)
			}
			if tc.reason != "" && !strings.Contains(strings.Join(res.Violations, "\n"), tc.reason) {
				t.Fatalf("violations %q do not say %q", res.Violations, tc.reason)
			}
		})
	}
}

// The whole proof against a fixture parser: the allowed side's controls run
// while the denied side is refused; the verdict passes while the parser
// lives and fails once it is gone, the review's dead-parser case.
func TestProofVerdictEndToEnd(t *testing.T) {
	refuse := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	run := func(t *testing.T, killBeforeDenied bool) int {
		srv := httptest.NewServer(fixtureHandler(t, nil))
		t.Cleanup(srv.Close)
		allowedOut := make(chan []byte, 1)
		go func() {
			var out bytes.Buffer
			runProof(append(allowedArgs(srv.URL), "--control-for=1500ms", "--control-every=100ms"), &out)
			allowedOut <- out.Bytes()
		}()
		time.Sleep(500 * time.Millisecond)
		if killBeforeDenied {
			srv.Close()
		}
		old := proofDial
		proofDial = refuse
		_, denied := runProofRaw(t, []string{"--role=denied", "--target=" + srv.URL, "--refused-is-policy"})
		proofDial = old
		var a, d map[string]any
		if err := json.Unmarshal(<-allowedOut, &a); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(denied, &d); err != nil {
			t.Fatal(err)
		}
		code, res := runProofFor(t, []string{"--role=verdict", "--allowed=" + writeJSON(t, a), "--denied=" + writeJSON(t, d),
			"--control-window=1s"})
		t.Logf("verdict %d: %v", code, res.Violations)
		return code
	}
	if code := run(t, false); code != exitOK {
		t.Fatalf("a live parser, a refused denied side: verdict %d", code)
	}
	if code := run(t, true); code != exitFailed {
		t.Fatalf("the parser died before the denied observation: verdict %d", code)
	}
}
