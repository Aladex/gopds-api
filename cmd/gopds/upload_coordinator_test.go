package main

import (
	"context"
	"crypto/sha256"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopds-api/api"
	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/scanfixture"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/spf13/viper"
)

// The coordinator is its own subcommand and loads only its own section:
// without storage it refuses to start, whatever the site's config says.
func TestUploadCoordinatorSubcommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("uploads:\n  audience: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	viper.Reset()
	t.Cleanup(viper.Reset)
	code, handled := subcommand([]string{"gopds", "upload-coordinator"})
	if !handled {
		t.Fatal("upload-coordinator was not dispatched as a subcommand")
	}
	if code != 1 {
		t.Fatalf("a coordinator without its storage exited %d, want 1", code)
	}
}

// With uploads off the coordinator serves /healthz, claims nothing and
// exits cleanly when told to stop.
func TestUploadCoordinatorOffServesHealth(t *testing.T) {
	db := scanfixture.ScratchDB(t)
	s3 := s3test.New(t)
	opts := db.Options()
	conf := &config.Config{}
	conf.Postgres.DBHost, conf.Postgres.DBUser, conf.Postgres.DBPass, conf.Postgres.DBName =
		opts.Addr, opts.User, opts.Password, opts.Database
	conf.Uploads = config.UploadsConfig{Audience: config.UploadsAudienceOff, ParserURL: "http://parser.invalid",
		ParserConcurrency: 1, JobDeadline: time.Minute, DraftExpiry: time.Hour, MaxUploadBytes: 1 << 20,
		Storage: config.UploadStorageConfig{Endpoint: s3.URL, Region: s3test.Region, Bucket: s3test.Bucket,
			AccessKeyID: s3test.AccessKey, SecretAccessKey: s3test.SecretKey, PathStyle: true, Prefix: "uploads/"}}
	// Intake left receiving long ago: off, the coordinator still sweeps.
	user := insertCoordinatorUser(t, db)
	sha := sha256.Sum256([]byte("lost"))
	up, _, err := database.CreateUploadReceiving(context.Background(), db, &database.NewUpload{UploaderID: user,
		OriginalName: "lost.fb2", Kind: models.UploadKindFB2, Size: 4, SHA256: sha[:], MD5: "m"},
		database.Quotas{DailyPerUser: 1, OutstandingPerUser: 1, RetainedBytesPerUser: 1 << 20, GlobalStoredBytes: 1 << 20,
			GlobalOutstanding: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, execErr := db.Exec(`UPDATE book_upload SET created_at = now() - interval '1 hour' WHERE id = ?`, up.ID); execErr != nil {
		t.Fatal(execErr)
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- serveCoordinator(ctx, conf, ln) }()
	url := "http://" + ln.Addr().String() + "/healthz"
	var status int
	client := &http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
		if resp, getErr := client.Do(req); getErr == nil {
			status = resp.StatusCode
			_ = resp.Body.Close()
			break
		}
	}
	if status != http.StatusOK {
		t.Fatalf("/healthz answered %d", status)
	}
	var state string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := db.QueryOne(pg.Scan(&state), `SELECT status FROM book_upload WHERE id = ?`, up.ID); err != nil {
			t.Fatal(err)
		}
		if state != string(models.UploadReceiving) {
			break
		}
	}
	if state != string(models.UploadFailed) {
		t.Fatalf("uploads off: the lost intake is %s, want failed by the sweeper", state)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("the coordinator exited %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the coordinator did not stop")
	}
}

func insertCoordinatorUser(t *testing.T, db *pg.DB) int64 {
	t.Helper()
	var id int64
	if _, err := db.QueryOne(pg.Scan(&id), `INSERT INTO auth_user
		(password, username, first_name, last_name, email, is_superuser, date_joined, last_login, active)
		VALUES ('x', 'uploader', '', '', 'uploader@example.test', false, now(), now(), true) RETURNING id`); err != nil {
		t.Fatal(err)
	}
	return id
}

// The site serves /api/uploads only with uploads on, and then behind the
// session: off, no intake is built and the path is not an API route.
func TestUploadRoutesOnlyWhenEnabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := scanfixture.ScratchDB(t)
	s3 := s3test.New(t)
	uploads := config.UploadsConfig{Audience: config.UploadsAudienceOff, MaxUploadBytes: 1 << 20,
		IntakeDir: t.TempDir(), IntakeReadTimeout: time.Second,
		Storage: config.UploadStorageConfig{Endpoint: s3.URL, Region: s3test.Region, Bucket: s3test.Bucket,
			AccessKeyID: s3test.AccessKey, SecretAccessKey: s3test.SecretKey, PathStyle: true, Prefix: "uploads/"}}
	post := func(intake *api.UploadIntake) int {
		route := gin.New()
		setupUploadRoutes(route, intake, nil)
		rec := httptest.NewRecorder()
		route.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/uploads", strings.NewReader("x")))
		return rec.Code
	}
	if intake := newUploadIntake(db, &uploads); intake != nil {
		t.Fatal("uploads off built an intake")
	}
	if code := post(nil); code != http.StatusNotFound {
		t.Fatalf("uploads off: POST /api/uploads answered %d", code)
	}
	uploads.Audience = config.UploadsAudienceModerators
	intake := newUploadIntake(db, &uploads)
	if intake == nil {
		t.Fatal("uploads on built no intake")
	}
	if code := post(intake); code != http.StatusUnauthorized {
		t.Fatalf("uploads on without a session: POST /api/uploads answered %d", code)
	}
}

// uploadRoutes lists the registered routes of uploads and their moderation.
func uploadRoutes(engine *gin.Engine) []string {
	var out []string
	for _, r := range engine.Routes() {
		if strings.HasPrefix(r.Path, "/api/uploads") || strings.HasPrefix(r.Path, "/api/moderation/uploads") {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

// Off, not one uploader, reader or moderation route of uploads exists; on,
// all sixteen do.
func TestUploadRouteTableFollowsTheAudience(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := scanfixture.ScratchDB(t)
	s3 := s3test.New(t)
	uploads := config.UploadsConfig{Audience: config.UploadsAudienceOff, MaxUploadBytes: 1 << 20,
		IntakeDir: t.TempDir(), IntakeReadTimeout: time.Second,
		Storage: config.UploadStorageConfig{Endpoint: s3.URL, Region: s3test.Region, Bucket: s3test.Bucket,
			AccessKeyID: s3test.AccessKey, SecretAccessKey: s3test.SecretKey, PathStyle: true, Prefix: "uploads/"}}
	for _, audience := range []string{config.UploadsAudienceOff, config.UploadsAudienceModerators,
		config.UploadsAudienceEveryone} {
		uploads.Audience = audience
		engine := gin.New()
		setupUploadRoutes(engine, newUploadIntake(db, &uploads), newUploadsAPI(db, &uploads, nil))
		want := 16
		if audience == config.UploadsAudienceOff {
			want = 0
		}
		if got := uploadRoutes(engine); len(got) != want {
			t.Errorf("%s: %d upload routes %v, want %d", audience, len(got), got, want)
		}
	}
}
