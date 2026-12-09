package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

// uploadsStorageEnv is a complete uploads storage section. The secret is a
// marker no error may repeat.
var uploadsStorageEnv = map[string]string{
	"GOPDS_UPLOADS_STORAGE_ENDPOINT":          "https://s3.example.test",
	"GOPDS_UPLOADS_STORAGE_REGION":            "eu-central-003",
	"GOPDS_UPLOADS_STORAGE_BUCKET":            "books",
	"GOPDS_UPLOADS_STORAGE_ACCESS_KEY_ID":     "uploads-key-id",
	"GOPDS_UPLOADS_STORAGE_SECRET_ACCESS_KEY": "MARKER-uploads-secret",
}

func withEnv(t *testing.T, sets ...map[string]string) {
	t.Helper()
	for _, set := range sets {
		setEnv(t, set)
	}
}

// Uploads ship dark: with nothing configured the section is off, admits no
// one, and carries the values the design pins.
func TestUploadsDefaultsOff(t *testing.T) {
	isolate(t)
	withEnv(t, requiredEnv)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	u := cfg.Uploads
	if u.Audience != UploadsAudienceOff || u.Enabled() || u.Admits(true) || u.Admits(false) {
		t.Fatalf("uploads are on by default: %+v", u)
	}
	const mib, gib = int64(1) << 20, int64(1) << 30
	want := UploadsConfig{
		Audience: UploadsAudienceOff, MaxUploadBytes: 64 * mib, DailyPerUser: 20, OutstandingPerUser: 20,
		RetainedBytesPerUser: gib, GlobalStoredBytes: 50 * gib, GlobalOutstanding: 500, GlobalConcurrentIntake: 4,
		IntakeDir: os.TempDir(), IntakeReadTimeout: 5 * time.Minute, ParserURL: "http://upload-parser.booksdump.svc:8090",
		ParserConcurrency: 1, JobDeadline: 4 * time.Minute, DraftExpiry: 720 * time.Hour, ApprovalPollInterval: 30 * time.Second,
		Storage: UploadStorageConfig{PathStyle: true, Prefix: "uploads/"},
	}
	if u != want {
		t.Fatalf("defaults\n got %+v\nwant %+v", u, want)
	}
}

func TestUploadsAudience(t *testing.T) {
	for _, tc := range []struct {
		audience        string
		moderator, user bool
	}{
		{"moderators", true, false},
		{"everyone", true, true},
	} {
		t.Run(tc.audience, func(t *testing.T) {
			isolate(t)
			withEnv(t, requiredEnv, uploadsStorageEnv, map[string]string{"GOPDS_UPLOADS_AUDIENCE": tc.audience})
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if !cfg.Uploads.Enabled() || cfg.Uploads.Admits(true) != tc.moderator || cfg.Uploads.Admits(false) != tc.user {
				t.Fatalf("%s: enabled=%v moderator=%v user=%v", tc.audience, cfg.Uploads.Enabled(),
					cfg.Uploads.Admits(true), cfg.Uploads.Admits(false))
			}
		})
	}
	t.Run("unknown", func(t *testing.T) {
		isolate(t)
		withEnv(t, requiredEnv, map[string]string{"GOPDS_UPLOADS_AUDIENCE": "all"})
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "uploads.audience") {
			t.Fatalf("an unknown audience: %v", err)
		}
	})
}

// Switched on, uploads need their own storage section, named key by key and
// never by value; and their limits must be positive.
func TestUploadsValidation(t *testing.T) {
	isolate(t)
	withEnv(t, requiredEnv, map[string]string{
		"GOPDS_UPLOADS_AUDIENCE":                  "moderators",
		"GOPDS_UPLOADS_STORAGE_SECRET_ACCESS_KEY": "MARKER-uploads-secret",
	})
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "uploads.storage.endpoint") ||
		!strings.Contains(err.Error(), "uploads.storage.access_key_id") || strings.Contains(err.Error(), "MARKER") {
		t.Fatalf("a half-written uploads storage section: %v", err)
	}

	for key, value := range map[string]string{
		"GOPDS_UPLOADS_MAX_UPLOAD_BYTES":     "0",
		"GOPDS_UPLOADS_DAILY_PER_USER":       "-1",
		"GOPDS_UPLOADS_JOB_DEADLINE":         "0s",
		"GOPDS_UPLOADS_PARSER_URL":           "upload-parser:8090",
		"GOPDS_UPLOADS_STORAGE_PREFIX":       "/",
		"GOPDS_UPLOADS_STORAGE_ENDPOINT":     "s3.example.test",
		"GOPDS_UPLOADS_GLOBAL_STORED_BYTES":  "-5",
		"GOPDS_UPLOADS_INTAKE_READ_TIMEOUT":  "-1s",
		"GOPDS_UPLOADS_PARSER_CONCURRENCY":   "0",
		"GOPDS_UPLOADS_DRAFT_EXPIRY":         "0s",
		"GOPDS_UPLOADS_GLOBAL_OUTSTANDING":   "0",
		"GOPDS_UPLOADS_OUTSTANDING_PER_USER": "0",
	} {
		t.Run(key, func(t *testing.T) {
			isolate(t)
			withEnv(t, requiredEnv, uploadsStorageEnv, map[string]string{"GOPDS_UPLOADS_AUDIENCE": "everyone", key: value})
			want := strings.Replace(strings.ToLower(strings.TrimPrefix(key, "GOPDS_UPLOADS_")), "storage_", "storage.", 1)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s=%s: %v, want an error naming %s", key, value, err, want)
			}
		})
	}

	t.Run("prefix is made a directory", func(t *testing.T) {
		isolate(t)
		withEnv(t, requiredEnv, uploadsStorageEnv, map[string]string{
			"GOPDS_UPLOADS_AUDIENCE": "everyone", "GOPDS_UPLOADS_STORAGE_PREFIX": "/incoming"})
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Uploads.Storage.Prefix != "incoming/" {
			t.Fatalf("prefix %q", cfg.Uploads.Storage.Prefix)
		}
	})
}

// The coordinator holds only the database and the uploads storage key: it
// starts without the site's secret, session keys or mail.
func TestLoadCoordinatorNeedsNoSessionKeys(t *testing.T) {
	coordinatorEnv := map[string]string{"GOPDS_POSTGRES_DBUSER": "coord", "GOPDS_POSTGRES_DBNAME": "books"}

	isolate(t)
	withEnv(t, coordinatorEnv, uploadsStorageEnv)
	cfg, err := LoadCoordinator()
	if err != nil {
		t.Fatalf("the coordinator's own settings: %v", err)
	}
	if cfg.Uploads.Storage.Bucket != "books" || cfg.Postgres.DBUser != "coord" {
		t.Fatalf("loaded %+v", cfg.Uploads.Storage)
	}
	if _, err := Load(); err == nil {
		t.Fatal("the site started without its secrets")
	}

	isolate(t)
	withEnv(t, coordinatorEnv)
	if _, err := LoadCoordinator(); err == nil || !strings.Contains(err.Error(), "uploads.storage") {
		t.Fatalf("a coordinator without storage: %v", err)
	}

	isolate(t)
	withEnv(t, uploadsStorageEnv)
	if _, err := LoadCoordinator(); err == nil || !strings.Contains(err.Error(), "postgres") {
		t.Fatalf("a coordinator without a database: %v", err)
	}
}
