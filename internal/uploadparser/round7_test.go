//go:build linux

package uploadparser

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopds-api/internal/uploadproto"
)

func TestProbeReportsScratchRoot(t *testing.T) {
	s := newTestDispatcher(t, nil)
	rep := s.probe(t, &uploadproto.ProbeTargets{})
	if rep.Scratch != s.cfg.ScratchDir {
		t.Fatalf("scratch root = %q, want %q", rep.Scratch, s.cfg.ScratchDir)
	}
}

func TestProofScratchRoot(t *testing.T) {
	targets := &uploadproto.ProbeTargets{TCP: proofTCP, DNS: proofDNS, Files: proofFiles}
	exp := &proofExpect{UID: 52001, GID: 52001, PPID: 1, CPUSeconds: 150,
		MaxFileBytes: 268435456, MaxProcs: 256, TCP: proofTCP, DNS: proofDNS, Files: proofFiles}
	for _, tc := range []struct {
		name     string
		scratch  string
		writable string
		want     string
	}{
		{name: "tmp scratch allows tmp", scratch: "/tmp", writable: "/tmp"},
		{name: "other scratch forbids tmp", scratch: "/scratch", writable: "/tmp", want: "/tmp"},
		{name: "tmp scratch forbids var tmp", scratch: "/tmp", writable: "/var/tmp", want: "/var/tmp"},
		{name: "other scratch forbids var tmp", scratch: "/scratch", writable: "/var/tmp", want: "/var/tmp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := cleanReport(1, targets)
			rep.Scratch = tc.scratch
			rep.Writable[tc.writable] = verdictWritable
			violations := checkReport(&rep, exp, "probe")
			if tc.want == "" && len(violations) != 0 {
				t.Fatalf("unexpected violations: %v", violations)
			}
			if tc.want != "" && !strings.Contains(strings.Join(violations, "\n"), tc.want) {
				t.Fatalf("violations %q do not name %q", violations, tc.want)
			}
		})
	}
}

func TestMobiFailureLoggedByDispatcher(t *testing.T) {
	var logs bytes.Buffer
	previousWriter, previousPrefix, previousFlags := log.Writer(), log.Prefix(), log.Flags()
	log.SetOutput(&logs)
	log.SetPrefix("")
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetPrefix(previousPrefix)
		log.SetFlags(previousFlags)
	})
	script := filepath.Join(t.TempDir(), "kindlegen")
	body := "#!/bin/sh\nprintf 'Error(prcgen):E21027: first title\\nError(prcgen):E21017: second title\\nsecond error line\\n'\nexit 2\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	s := newTestDispatcher(t, func(c *Config) { c.Kindlegen = script })
	reply := postOps(t, s, opsRequest(uploadproto.KindFB2, opsLimits(t)), []byte(opsFB2("Title", "Safe text")))
	var report parserReport
	if err := jsonUnmarshal(reply.Sections[uploadproto.SectionReport], &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Warnings) != 1 || report.Warnings[0] != "mobi_unavailable" {
		t.Fatalf("warnings = %v", report.Warnings)
	}
	if strings.Count(logs.String(), "upload-parser: kindlegen failed: E21027,E21017 exit=2\n") != 1 {
		t.Fatalf("want one kindlegen error log:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "second error line") {
		t.Fatalf("log contains more than the first error line:\n%s", logs.String())
	}
}
