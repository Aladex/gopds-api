//go:build linux

package uploadparser

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopds-api/internal/uploadproto"
)

// startNamespacedDispatcher runs this test binary as `upload-parser serve` as
// PID 1 of fresh user, PID, IPC and mount namespaces, which is what the
// dispatcher is inside its pod. It skips where unprivileged user namespaces
// are not allowed.
func startNamespacedDispatcher(t *testing.T, serveFlags ...string) *testServer {
	t.Helper()
	if err := exec.CommandContext(t.Context(), "unshare", "-Urpif", "--mount-proc", "true").Run(); err != nil {
		t.Skipf("unprivileged namespaces unavailable: %v", err)
	}
	scratch := t.TempDir()
	// A private mqueue mount, so the queue files the probe and the sweep see
	// belong to the new IPC namespace and not to the host's.
	script := `mount -t mqueue mqueue /dev/mqueue || exit 3; ` +
		`scratch=$1; shift; exec "$0" upload-parser serve --addr 127.0.0.1:0 --print-addr --scratch "$scratch" --child-memlimit 512MiB "$@"`
	args := append([]string{"-Urpif", "--mount-proc", "--kill-child", "sh", "-c", script, os.Args[0], scratch}, serveFlags...)
	// Not tied to the test context, which ends before Cleanup stops it.
	cmd := exec.Command("unshare", args...) //nolint:noctx // stopped by t.Cleanup
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if addr, ok := strings.CutPrefix(sc.Text(), "listening on "); ok {
				lines <- addr
				return
			}
		}
		close(lines)
	}()
	select {
	case addr, ok := <-lines:
		if !ok {
			t.Fatal("namespaced dispatcher exited before listening")
		}
		cfg := DefaultConfig()
		cfg.ScratchDir = scratch
		return &testServer{url: "http://" + addr, cfg: cfg}
	case <-time.After(10 * time.Second):
		t.Fatal("namespaced dispatcher did not start")
	}
	return nil
}

func TestNamespacedJobLeavesNoIPCOrProcess(t *testing.T) {
	s := startNamespacedDispatcher(t)
	first := s.probe(t, &uploadproto.ProbeTargets{Leave: true, IPC: true})
	if first.PPID != 1 {
		t.Fatalf("job parent is %d, want the dispatcher as PID 1", first.PPID)
	}
	// Every IPC family that outlives its process: SysV shared memory,
	// semaphores and message queues, and POSIX message queues.
	if first.IPC == nil || !first.IPC.ShmCreated || !first.IPC.SemCreated || !first.IPC.MsgCreated || !first.IPC.QueueCreated {
		t.Fatalf("first job could not leave every IPC marker: %+v", first.IPC)
	}
	if first.LeftPID == 0 || first.LeftMarker == "" {
		t.Fatalf("first job left nothing: %+v", first)
	}
	second := s.probe(t, &uploadproto.ProbeTargets{Leave: true, IPC: true})
	if second.IPC.ShmSeen || second.IPC.SemSeen || second.IPC.MsgSeen || second.IPC.QueueSeen {
		t.Fatalf("second job saw the first one's IPC markers: %+v", second.IPC)
	}
	if len(second.PreviousMarkers) != 0 || len(second.ForeignPIDs) != 0 {
		t.Fatalf("second job saw markers %v and processes %v", second.PreviousMarkers, second.ForeignPIDs)
	}
}

// The proof's verdict on a real dispatcher, not a fixture: the trace checks
// must come out clean, and what this namespace really leaves open, a usable
// keyring and a writable /dev/shm, must fail the proof.
func TestProofReadsARealDispatcher(t *testing.T) {
	const maxProcs = 4096
	s := startNamespacedDispatcher(t, "--child-max-procs="+strconv.Itoa(maxProcs))
	exp := &proofExpect{
		UID: 0, GID: 0, PPID: 1,
		CPUSeconds: defaultChildCPUSeconds, MaxFileBytes: defaultChildMaxFileBytes, MaxProcs: maxProcs,
		TCP: []string{"127.0.0.1:1"}, DNS: []string{"upload-proof.invalid"}, Files: []string{"/etc/shadow"},
	}
	violations, reports := proveAllowed(t.Context(), s.url, exp, 0)
	all := strings.Join(violations, "\n")
	t.Logf("violations in this namespace:\n%s", all)
	if len(reports) != 2 {
		t.Fatalf("got %d reports", len(reports))
	}
	for _, clean := range []string{"found an earlier", "left no", "could not create", "another pod", "no fresh process",
		"not probed", "not checked", "not tried", "did not answer"} {
		if strings.Contains(all, clean) {
			t.Errorf("a property that holds here was reported broken (%q)", clean)
		}
	}
	for _, broken := range []string{
		"first probe: keyring key creation was not denied (added)",
		"second probe: keyring search was not denied (found)",
		`"/dev/shm" is writable`,
	} {
		if !strings.Contains(all, broken) {
			t.Errorf("the proof missed %q", broken)
		}
	}
}
