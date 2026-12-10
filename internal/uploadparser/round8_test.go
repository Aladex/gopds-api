//go:build linux

package uploadparser

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"gopds-api/internal/uploadproto"
)

func TestKindlegenLogLineStrictlyFiltered(t *testing.T) {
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
	valid := "upload-parser: kindlegen failed: E21027,E21017 exit=2\n"
	counter := &discardCounter{}
	inputs := []string{
		"prefix upload-parser: kindlegen failed: E1 exit=1\n",
		valid,
		"upload-parser: kindlegen failed: E1 exit=1 extra\n",
		"upload-parser: kindlegen failed: E1234567 exit=1\n",
		valid,
		"upload-parser: kindlegen failed: E1 exit=1" + strings.Repeat("x", 5000) + "\n",
	}
	for _, input := range inputs {
		if _, err := counter.Write([]byte(input)); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(logs.String(), valid) != 1 {
		t.Fatalf("valid line was not logged exactly once:\n%s", logs.String())
	}
	for _, forbidden := range []string{"prefix upload-parser", "extra", "E1234567", "xxxxx"} {
		if strings.Contains(logs.String(), forbidden) {
			t.Errorf("log contains %q:\n%s", forbidden, logs.String())
		}
	}
	if counter.n != int64(len(strings.Join(inputs, ""))) {
		t.Fatalf("counted %d bytes, want %d", counter.n, len(strings.Join(inputs, "")))
	}
}

func TestProofRefusesDangerousScratchRoots(t *testing.T) {
	targets := &uploadproto.ProbeTargets{TCP: proofTCP, DNS: proofDNS, Files: proofFiles}
	exp := &proofExpect{UID: 52001, GID: 52001, PPID: 1, CPUSeconds: 150,
		MaxFileBytes: 268435456, MaxProcs: 256, TCP: proofTCP, DNS: proofDNS, Files: proofFiles}
	for _, root := range []string{rootScratch, gopdsScratch, varTmpScratch, shmDir, runScratch, homeGopdsScratch} {
		t.Run(root, func(t *testing.T) {
			rep := cleanReport(1, targets)
			rep.Scratch = root
			violations := checkReport(&rep, exp, "probe")
			if !strings.Contains(strings.Join(violations, "\n"), "scratch root") ||
				!strings.Contains(strings.Join(violations, "\n"), root) {
				t.Fatalf("scratch root %q accepted: %v", root, violations)
			}
		})
	}
}
