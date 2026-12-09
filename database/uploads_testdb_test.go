package database

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gopds-api/internal/migrate"
	"gopds-api/internal/testdb"

	"github.com/go-pg/pg/v10"
)

// The upload tests run on databases of their own, migrated from the files on
// disk: the configured test database may sit at any older migration, and the
// race and quota tests need a table nobody else writes. One template is
// migrated per test binary; each test gets a copy of it, dropped at its end.

var uploadsTemplate struct {
	once sync.Once
	name string
	err  error
}

// uploadsTestDB returns a fresh database at the current migration.
func uploadsTestDB(t *testing.T) *pg.DB {
	t.Helper()
	requireDatabase(t)
	cfg, _ := testdb.Configured()
	uploadsTemplate.once.Do(func() {
		name := fmt.Sprintf("uploads_tmpl_%d", time.Now().UnixNano())
		uploadsTemplate.name, uploadsTemplate.err = name, migratedScratch(cfg, name, os.DirFS(".."))
	})
	if uploadsTemplate.err != nil {
		t.Fatalf("preparing the uploads template: %v", uploadsTemplate.err)
	}
	name := fmt.Sprintf("uploads_test_%d", time.Now().UnixNano())
	if _, err := db.Exec("CREATE DATABASE " + name + " TEMPLATE " + uploadsTemplate.name); err != nil {
		t.Fatalf("copying the uploads template: %v", err)
	}
	t.Cleanup(func() { dropScratch(t, name) })
	conn := pg.Connect(&pg.Options{Addr: cfg.Host, User: cfg.User, Password: cfg.Password, Database: name, PoolSize: 20})
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// emptyScratch creates an empty database and returns a connection to it.
func emptyScratch(t *testing.T) *pg.DB {
	t.Helper()
	requireDatabase(t)
	cfg, _ := testdb.Configured()
	name := fmt.Sprintf("uploads_empty_%d", time.Now().UnixNano())
	if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("creating a scratch database: %v", err)
	}
	t.Cleanup(func() { dropScratch(t, name) })
	conn := pg.Connect(&pg.Options{Addr: cfg.Host, User: cfg.User, Password: cfg.Password, Database: name})
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func dropScratch(t *testing.T, name string) {
	if _, err := db.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); err != nil {
		t.Errorf("dropping %s: %v", name, err)
	}
}

// migratedScratch creates database name and migrates it with files.
func migratedScratch(cfg testdb.Config, name string, files fs.FS) error {
	if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
		return err
	}
	conn := pg.Connect(&pg.Options{Addr: cfg.Host, User: cfg.User, Password: cfg.Password, Database: name})
	defer func() { _ = conn.Close() }()
	_, err := migrate.Run(context.Background(), conn, files, "database_migrations", migrate.AppBaseline())
	return err
}

// dropUploadsTemplate removes the template after the package's tests.
func dropUploadsTemplate() {
	if uploadsTemplate.name == "" || db == nil {
		return
	}
	_, _ = db.Exec("DROP DATABASE IF EXISTS " + uploadsTemplate.name + " WITH (FORCE)")
}

// migrationsUpTo splits the migrations on disk at the one whose name starts
// with prefix: before holds every earlier file, through those and it.
func migrationsUpTo(t *testing.T, prefix string) (before, through fstest.MapFS) {
	t.Helper()
	before, through = fstest.MapFS{}, fstest.MapFS{}
	entries, err := os.ReadDir("../database_migrations")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		data, err := os.ReadFile("../database_migrations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		file := &fstest.MapFile{Data: data}
		switch {
		case strings.HasPrefix(e.Name(), prefix):
			found = true
			through["database_migrations/"+e.Name()] = file
		case migrationNumber(e.Name()) < migrationNumber(prefix):
			before["database_migrations/"+e.Name()] = file
			through["database_migrations/"+e.Name()] = file
		}
	}
	if !found {
		t.Fatalf("no migration %s on disk", prefix)
	}
	return before, through
}

// migrationNumber is the leading number of a migration file name.
func migrationNumber(name string) int {
	n := 0
	for _, r := range name {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}
