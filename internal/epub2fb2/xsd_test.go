package epub2fb2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	if _, err := exec.LookPath("xmllint"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("xmllint is not installed; CI must install libxml2-utils")
		}
		t.Skip("xmllint is not installed; schema validation skipped")
	}
	if err := xsdCheck(fb2); err != nil {
		t.Fatalf("FB2 is not valid against FictionBook 2.0 XSD: %v\n--- document ---\n%s", err, clip(fb2, 4000))
	}
}

// errNoXmllint is xsdCheck's answer when xmllint is not installed.
var errNoXmllint = errors.New("xmllint is not installed")

// xsdCheck validates fb2 against the schema and returns xmllint's
// complaint, for runs that record failures instead of stopping.
func xsdCheck(fb2 []byte) error {
	bin, err := exec.LookPath("xmllint")
	if err != nil {
		return errNoXmllint
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// --nonet keeps xmllint from fetching anything; the schema imports are
	// all local files next to FictionBook.xsd.
	cmd := exec.CommandContext(ctx, bin, "--noout", "--nonet", "--schema", xsdPath, "-")
	cmd.Stdin = bytes.NewReader(fb2)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, clip(out.Bytes(), 2000))
	}
	return nil
}

// clip shortens a document for a failure message.
func clip(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "\n…"
}
