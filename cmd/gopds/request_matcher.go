package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	migrations "gopds-api/database_migrations"
	"gopds-api/internal/migrate"
	"gopds-api/services/requestmail"
	"gopds-api/services/requestmatcher"

	"github.com/go-pg/pg/v10"
)

// requestMatcherOnceCommand runs one pass of the request matcher and prints
// what it did: the operator's tool for a dry run on a copy of the catalog.
// It reads the database and requests sections of the configuration only, and
// refuses a schema that is not up to date instead of migrating it.
const requestMatcherOnceCommand = "request-matcher-once"

// exitUsage is the exit code of a command line the flags refuse.
const exitUsage = 2

// startRequestMatcher runs the request matcher while requests are on; the
// returned stop waits for the pass in progress. While they are off nothing
// starts.
func startRequestMatcher(db *pg.DB, cfg *config.RequestsConfig) (stop func()) {
	if !cfg.Enabled() {
		return func() {}
	}
	m := requestmatcher.New(db, cfg)
	m.Start(context.Background())
	return m.Stop
}

// startRequestMailer sends the request mails while requests are on, started
// and stopped beside the matcher; while they are off nothing starts.
func startRequestMailer(db *pg.DB, cfg *config.RequestsConfig, projectURL string) (stop func()) {
	if !cfg.Enabled() {
		return func() {}
	}
	m := requestmail.New(db, cfg, projectURL)
	m.Start(context.Background())
	return m.Stop
}

func requestMatcherOnce(args []string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet(requestMatcherOnceCommand, flag.ContinueOnError)
	flags.SetOutput(errOut)
	timeout := flags.Duration("timeout", time.Hour, "bound of the whole pass")
	file := flags.String("file-requests", "",
		"file the synthetic requests of `request-match-report -emit-requests` in this file instead of a pass")
	filer := flags.Int64("filer-id", 0, "the user -file-requests files them as")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if (*file == "") != (*filer == 0) {
		_, _ = fmt.Fprintf(errOut, "%s: -file-requests and -filer-id go together\n", requestMatcherOnceCommand)
		return exitUsage
	}
	c, err := config.LoadRequestMatcher()
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: %v\n", requestMatcherOnceCommand, err)
		return 1
	}
	db := pg.Connect(&pg.Options{Addr: c.Postgres.DBHost, User: c.Postgres.DBUser, Password: c.Postgres.DBPass,
		Database: c.Postgres.DBName, OnConnect: database.DisableJIT})
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	toRecord, toApply, err := migrate.Pending(ctx, db, schemaMigrationFiles, migrations.Dir, migrate.AppBaseline())
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: reading the schema: %v\n", requestMatcherOnceCommand, err)
		return 1
	}
	if n := len(toRecord) + len(toApply); n > 0 {
		_, _ = fmt.Fprintf(errOut, "%s: %d migrations pending; run cmd/migrate first\n", requestMatcherOnceCommand, n)
		return 1
	}
	if *file != "" {
		return fileSyntheticRequests(ctx, db, *file, *filer, out, errOut)
	}
	if !c.Requests.Enabled() {
		_, _ = fmt.Fprintf(errOut, "%s: requests are off in the configuration; the pass runs all the same\n",
			requestMatcherOnceCommand)
	}
	if err := requestmatcher.RunOnceReport(ctx, requestmatcher.New(db, &c.Requests), out); err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: %v\n", requestMatcherOnceCommand, err)
		return 1
	}
	return 0
}

// syntheticRequest is a line of `request-match-report -emit-requests`.
type syntheticRequest struct {
	Variant      string              `json:"variant"`
	SourceBookID int64               `json:"source_book_id"`
	Request      database.NewRequest `json:"request"`
}

// fileSyntheticRequests files the dry run's requests as one user, past the
// open limit a reader has, and prints how many were filed and joined.
func fileSyntheticRequests(ctx context.Context, db *pg.DB, path string, filer int64, out, errOut io.Writer) int {
	// The path is the operator's own argument on the command line, read with
	// the operator's rights: there is no one to traverse a path on behalf of.
	body, err := os.ReadFile(path) // #nosec G304 -- the operator's own file from the command line
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: %v\n", requestMatcherOnceCommand, err)
		return 1
	}
	var requests []syntheticRequest
	if err := json.Unmarshal(body, &requests); err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: reading %s: %v\n", requestMatcherOnceCommand, path, err)
		return 1
	}
	counts := map[string]int{}
	for i := range requests {
		r := &requests[i]
		in := r.Request
		in.FilerID = filer
		_, joined, err := database.CreateRequest(ctx, db, in, math.MaxInt32)
		switch {
		case err != nil:
			_, _ = fmt.Fprintf(errOut, "%s: request from book %d: %v\n", requestMatcherOnceCommand, r.SourceBookID, err)
			counts["refused"]++
		case joined:
			counts["joined"]++
		default:
			counts["filed"]++
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(counts); err != nil {
		return 1
	}
	if counts["refused"] > 0 {
		return 1
	}
	return 0
}
