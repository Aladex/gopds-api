//go:build linux

package uploadparser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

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
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	t.Cleanup(srv.Close)
	return srv.URL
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
		{"denied, no listener behind the target", denied, closed, exitFailed},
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
