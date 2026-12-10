package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	migrations "gopds-api/database_migrations"
	"gopds-api/internal/migrate"

	"github.com/go-pg/pg/v10"
	"github.com/spf13/viper"
)

// The parser runs from the same binary as the site but must never read the
// site's configuration: config.yaml carries the JWT secret and every
// credential. A config file that would make the site panic proves it.
func TestUploadParserSubcommandSkipsConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("app: [this is not a mapping\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	viper.Reset()

	code, handled := subcommand([]string{"gopds", "upload-parser", "health", "--addr", "127.0.0.1:1"})
	if !handled {
		t.Fatal("upload-parser was not dispatched as a subcommand")
	}
	if code != 1 {
		t.Fatalf("health against a closed port: exit %d, want 1", code)
	}
	if used := viper.ConfigFileUsed(); used != "" {
		t.Fatalf("subcommand loaded configuration from %s", used)
	}
}

func TestNoSubcommandFallsThroughToTheSite(t *testing.T) {
	for _, args := range [][]string{{"gopds"}, {"gopds", "--help"}, {"gopds", "serve"}} {
		if _, handled := subcommand(args); handled {
			t.Fatalf("%v was taken as a subcommand", args)
		}
	}
}

// One pass of the request matcher from the binary: refused on a schema that
// is not up to date (nothing migrated), a JSON report on a current one.
func TestRequestMatcherOnceSubcommand(t *testing.T) {
	db, name, cfg := emptyScratchDB(t)
	dir := t.TempDir()
	t.Chdir(dir)
	viper.Reset()
	t.Setenv("GOPDS_POSTGRES_DBHOST", cfg.Host)
	t.Setenv("GOPDS_POSTGRES_DBUSER", cfg.User)
	t.Setenv("GOPDS_POSTGRES_DBPASS", cfg.Password)
	t.Setenv("GOPDS_POSTGRES_DBNAME", name)

	var out, errOut strings.Builder
	if code := requestMatcherOnce(nil, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "pending") {
		t.Fatalf("on an empty schema: exit %d, %q", code, errOut.String())
	}
	if got := ledger(t, db); len(got) != 0 {
		t.Fatalf("the subcommand migrated: %v", got)
	}

	if _, err := migrate.Run(context.Background(), db, schemaMigrationFiles, migrations.Dir,
		migrate.AppBaseline()); err != nil {
		t.Fatal(err)
	}
	// The dry run's requests, filed as one user.
	var filer int64
	if _, err := db.QueryOne(pg.Scan(&filer), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', 'dry-run', '', '', 'dry-run@example.test', false, now(), now(), true) RETURNING id`); err != nil {
		t.Fatal(err)
	}
	synthetic := filepath.Join(dir, "requests.json")
	body := `[{"variant":"a_as_stored","source_book_id":1,"request":{"Title":"Сто лет","Author":"Анна Смирнова",` +
		`"Lang":"ru","TitleKey":"сто лет","SearchText":"сто лет анна смирнова"}},` +
		`{"variant":"d_no_author","source_book_id":2,"request":{"Title":"Справочник садовода Сибири",` +
		`"Lang":"ru","TitleKey":"справочник садовода сибири","SearchText":"справочник садовода сибири"}}]`
	if err := os.WriteFile(synthetic, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	viper.Reset()
	code := requestMatcherOnce([]string{"-file-requests", synthetic, "-filer-id", strconv.FormatInt(filer, 10)},
		&out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"filed": 2`) {
		t.Fatalf("filing: exit %d, %q, %q", code, out.String(), errOut.String())
	}
	var open int
	if _, err := db.QueryOne(pg.Scan(&open), `SELECT count(*) FROM book_request WHERE filer_id = ?`, filer); err != nil ||
		open != 2 {
		t.Fatalf("%d requests filed, %v", open, err)
	}

	out.Reset()
	errOut.Reset()
	viper.Reset()
	code, handled := subcommand([]string{"gopds", requestMatcherOnceCommand, "-timeout", "5m"})
	if !handled {
		t.Fatal("request-matcher-once was not dispatched as a subcommand")
	}
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	viper.Reset()
	code = requestMatcherOnce(nil, &out, &errOut)
	var report struct {
		Result struct {
			Held  bool `json:"held"`
			Books *int `json:"books"`
		} `json:"result"`
		Drain string `json:"drain"`
	}
	if err := json.Unmarshal([]byte(out.String()), &report); code != 0 || err != nil ||
		report.Result.Books == nil || report.Drain == "" {
		t.Fatalf("exit %d, %v, report %q, stderr %q", code, err, out.String(), errOut.String())
	}
	var passes int
	if _, err := db.QueryOne(pg.Scan(&passes), `SELECT count(*) FROM book_request_matcher
		WHERE last_pass_at IS NOT NULL`); err != nil || passes != 1 {
		t.Errorf("the pass was not recorded: %d, %v", passes, err)
	}
}
