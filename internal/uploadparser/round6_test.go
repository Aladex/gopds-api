//go:build linux

package uploadparser

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopds-api/internal/uploadproto"
)

func TestDefaultKindlegenIsBinary(t *testing.T) {
	if got := DefaultConfig().Kindlegen; got != "/gopds/kindlegen/kindlegen" {
		t.Fatalf("default kindlegen = %q", got)
	}
}

func TestServeKindlegenPaths(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "kindlegen")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf 'BOOKMOBI' > \"$3\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct {
		name     string
		path     string
		wantLog  string
		wantMOBI bool
	}{
		{name: "executable", path: executable, wantMOBI: true},
		{name: "missing", path: missing, wantLog: kindlegenReasonMissing},
		{name: "directory", path: dir, wantLog: kindlegenReasonDirectory},
		{name: "not executable", path: plain, wantLog: kindlegenReasonNotExecutable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startRealServe(t, tc.path)
			reply := postOps(t, &testServer{url: s.addr}, opsRequest(uploadproto.KindFB2, opsLimits(t)), []byte(opsFB2("Title", "Safe text")))
			output := s.stop(t)
			if tc.wantLog != "" && !strings.Contains(output, tc.path) || !strings.Contains(output, tc.wantLog) {
				t.Errorf("startup log does not name path and reason %q:\n%s", tc.wantLog, output)
			}
			if tc.wantLog == "" && strings.Contains(output, "MOBI disabled") {
				t.Errorf("MOBI disabled for an executable: %s", output)
			}
			mobi := len(reply.Sections[uploadproto.SectionMOBI]) > 0
			if mobi != tc.wantMOBI {
				t.Errorf("MOBI present = %v, want %v; output %s", mobi, tc.wantMOBI, output)
			}
			if tc.wantLog != "" && strings.Count(output, "MOBI disabled") != 1 {
				t.Errorf("want one MOBI-disabled line:\n%s", output)
			}
		})
	}
}

type realServe struct {
	cmd    *exec.Cmd
	addr   string
	stdout io.ReadCloser
	stderr *bytes.Buffer
	done   chan error
}

func startRealServe(t *testing.T, kindlegen string) *realServe {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "/proc/self/exe", Command, cmdServe,
		"--addr", "127.0.0.1:0", "--scratch", t.TempDir(), "--kindlegen", kindlegen, "--print-addr") // #nosec G204 -- fixed test-binary re-exec
	cmd.Env = []string{}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &realServe{cmd: cmd, stdout: stdout, stderr: stderr, done: make(chan error, 1)}
	go func() { s.done <- cmd.Wait() }()
	lines := make(chan string, 1)
	readErr := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			readErr <- err
			return
		}
		lines <- line
	}()
	select {
	case line := <-lines:
		if !strings.HasPrefix(line, "listening on ") {
			t.Fatalf("unexpected serve output %q", line)
		}
		s.addr = "http://" + strings.TrimSpace(strings.TrimPrefix(line, "listening on "))
	case err := <-readErr:
		t.Fatalf("reading serve address: %v", err)
	case err := <-s.done:
		t.Fatalf("serve exited before listening: %v; %s", err, stderr.String())
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("serve did not print its address")
	}
	t.Cleanup(func() {
		if s.cmd.ProcessState == nil {
			_ = s.cmd.Process.Kill()
			<-s.done
		}
		_ = s.stdout.Close()
	})
	return s
}

func (s *realServe) stop(t *testing.T) string {
	t.Helper()
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("serve exit: %v", err)
		}
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		t.Fatal("serve did not stop")
	}
	return s.stderr.String()
}
