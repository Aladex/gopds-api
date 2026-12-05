package epub2fb2

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// xsdPath is the FictionBook 2.0 schema the tests validate output against;
// testdata/xsd/SOURCE.md records where its files came from.
var xsdPath = filepath.Join("testdata", "xsd", "FictionBook.xsd")

// validateXSD checks fb2 against the FictionBook 2.0 schema with xmllint.
// Without xmllint the check is skipped locally and fails in CI, where the
// workflow installs it, so the schema gate can never go quiet there.
func validateXSD(t testing.TB, fb2 []byte) {
	t.Helper()
	bin, err := exec.LookPath("xmllint")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("xmllint is not installed; CI must install libxml2-utils")
		}
		t.Skip("xmllint is not installed; schema validation skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// --nonet keeps xmllint from fetching anything; the schema imports are
	// all local files next to FictionBook.xsd.
	cmd := exec.CommandContext(ctx, bin, "--noout", "--nonet", "--schema", xsdPath, "-")
	cmd.Stdin = bytes.NewReader(fb2)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("FB2 is not valid against FictionBook 2.0 XSD: %v\n%s\n--- document ---\n%s", err, out.String(), clip(fb2, 4000))
	}
}

// clip shortens a document for a failure message.
func clip(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "\n…"
}
