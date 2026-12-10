package utils

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMobiFromEPUBLegacyCWD(t *testing.T) {
	cwd := t.TempDir()
	kg := fakeKindlegen(t, "printf BOOKMOBI > \"$3\"")
	input := tinyEPUB(t)
	t.Chdir(cwd)
	t.Setenv("TMPDIR", filepath.Join(cwd, "absent-tmp"))
	data, err := MobiFromEPUB(context.Background(), input, "", kg, 0)
	if err != nil || string(data) != "BOOKMOBI" {
		t.Errorf("legacy working-directory conversion now depends on TMPDIR: data=%q error=%v", data, err)
	}
	entries, readErr := os.ReadDir(cwd)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("working directory not cleaned: %v", entries)
	}
}
