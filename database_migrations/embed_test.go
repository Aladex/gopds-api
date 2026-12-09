package migrations

import (
	"bytes"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

// sqlNames lists the .sql files at the root of fsys, sorted.
func sqlNames(t *testing.T, fsys fs.FS) []string {
	t.Helper()
	entries, err := fs.ReadDir(fsys, Dir)
	if err != nil {
		t.Fatalf("listing migrations: %v", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// The binary carries every migration on disk, byte for byte. A file left out
// of the embed would never run on a server start, and the ledger would not
// even know it exists; a stale copy would run the wrong statements.
func TestEmbeddedMigrationsMatchTheDirectory(t *testing.T) {
	onDisk := os.DirFS(".")
	want := sqlNames(t, onDisk)
	got := sqlNames(t, FS())

	if len(want) == 0 {
		t.Fatal("no .sql files on disk: the comparison would prove nothing")
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("embedded migrations differ from the directory\nembedded: %v\non disk:  %v", got, want)
	}
	for _, name := range want {
		disk, err := fs.ReadFile(onDisk, name)
		if err != nil {
			t.Fatalf("reading %s from disk: %v", name, err)
		}
		embedded, err := fs.ReadFile(FS(), name)
		if err != nil {
			t.Fatalf("reading %s from the binary: %v", name, err)
		}
		if !bytes.Equal(disk, embedded) {
			t.Errorf("%s: embedded content differs from the file on disk", name)
		}
	}
}

// Only migrations travel in the binary: the initdb helper script beside them
// is not a migration and must never be fed to the runner.
func TestEmbeddedMigrationsHoldOnlySQL(t *testing.T) {
	entries, err := fs.ReadDir(FS(), Dir)
	if err != nil {
		t.Fatalf("listing migrations: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			t.Errorf("embedded a non-migration entry %q", e.Name())
		}
	}
}

// historicSharedPrefixes are the prefixes two migrations already share on
// every database: renaming either file would make the ledger run it again.
var historicSharedPrefixes = map[string][]string{
	"02": {"02-favorites.sql", "02-timestamp_last_login.sql"},
}

// sharedPrefixes lists the numeric prefixes held by more than one migration,
// except a historic pair exactly as it stands.
func sharedPrefixes(names []string) []string {
	byPrefix := map[string][]string{}
	for _, name := range names {
		prefix, _, _ := strings.Cut(name, "-")
		byPrefix[prefix] = append(byPrefix[prefix], name)
	}
	var shared []string
	for prefix, files := range byPrefix {
		if len(files) < 2 {
			continue
		}
		sort.Strings(files)
		if allowed, ok := historicSharedPrefixes[prefix]; ok && strings.Join(allowed, ",") == strings.Join(files, ",") {
			continue
		}
		shared = append(shared, prefix)
	}
	sort.Strings(shared)
	return shared
}

// Two branches that each add the next migration would both name it N. The
// runner orders files by name and records them by name, so both would run,
// in an order nobody chose: the second branch renumbers before it merges.
func TestMigrationPrefixesAreUnique(t *testing.T) {
	if shared := sharedPrefixes(sqlNames(t, FS())); len(shared) > 0 {
		t.Fatalf("migrations share a numeric prefix: %v; renumber the newer file to the next free number", shared)
	}
}

// The guard sees a collision, and a third file under the historic prefix.
func TestMigrationPrefixGuardCatchesCollisions(t *testing.T) {
	fsys := fstest.MapFS{
		"02-favorites.sql":            {Data: []byte("--")},
		"02-timestamp_last_login.sql": {Data: []byte("--")},
		"89-book-requests.sql":        {Data: []byte("--")},
		"90-book-requests.sql":        {Data: []byte("--")},
		"90-user-uploads-more.sql":    {Data: []byte("--")},
	}
	if got := sharedPrefixes(sqlNames(t, fsys)); strings.Join(got, ",") != "90" {
		t.Fatalf("shared prefixes = %v, want [90]", got)
	}
	fsys["02-third.sql"] = &fstest.MapFile{Data: []byte("--")}
	if got := sharedPrefixes(sqlNames(t, fsys)); strings.Join(got, ",") != "02,90" {
		t.Fatalf("shared prefixes = %v, want [02 90]", got)
	}
}
