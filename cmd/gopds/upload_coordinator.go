package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/logging"
	"gopds-api/services/uploadcoord"

	"github.com/go-pg/pg/v10"
)

const (
	uploadCoordinatorCommand = "upload-coordinator"
	// coordinatorHealthAddr is the coordinator's only listener: /healthz.
	coordinatorHealthAddr = ":8091"
	// parserCallMargin is how long a parser call may take past the job
	// deadline: sending the request and reading the reply.
	parserCallMargin  = 30 * time.Second
	healthReadTimeout = 5 * time.Second
	healthStopTimeout = 5 * time.Second
)

// runUploadCoordinator is `gopds upload-coordinator`: the database, the
// uploads key and the parser, no Redis, no site. It loads its own section of
// the configuration only (config.LoadCoordinator).
func runUploadCoordinator() int {
	conf, err := config.LoadCoordinator()
	if err != nil {
		logging.Errorf("Upload coordinator: configuration: %v", err)
		return 1
	}
	// #nosec G102 -- the kubelet probes the pod on its own address, so the
	// health port listens on every interface; it serves /healthz alone.
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", coordinatorHealthAddr)
	if err != nil {
		logging.Errorf("Upload coordinator: health listener: %v", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serveCoordinator(ctx, conf, ln)
}

// serveCoordinator serves /healthz on health and runs the coordinator until
// ctx ends. With uploads off it claims nothing (uploadcoord.Coordinator.Run).
func serveCoordinator(ctx context.Context, conf *config.Config, health net.Listener) int {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: healthReadTimeout}
	go func() {
		if err := srv.Serve(health); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Errorf("Upload coordinator: health server: %v", err)
		}
	}()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), healthStopTimeout)
		defer cancel()
		_ = srv.Shutdown(stopCtx)
	}()

	db := pg.Connect(&pg.Options{User: conf.Postgres.DBUser, Password: conf.Postgres.DBPass,
		Database: conf.Postgres.DBName, Addr: conf.Postgres.DBHost, OnConnect: database.DisableJIT})
	defer closeDatabaseConnection(db)
	if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil {
		logging.Errorf("Upload coordinator: database: %v", err)
		return 1
	}
	store, err := newUploadsWriter(&conf.Uploads.Storage)
	if err != nil {
		logging.Errorf("Upload coordinator: %v", err)
		return 1
	}
	parser := uploadcoord.NewHTTPParserClient(conf.Uploads.ParserURL, conf.Uploads.JobDeadline+parserCallMargin)
	logging.Infof("Upload coordinator started (audience %s)", conf.Uploads.Audience)
	if err := uploadcoord.New(db, store, parser, &conf.Uploads).Run(ctx); err != nil {
		logging.Errorf("Upload coordinator: %v", err)
		return 1
	}
	return 0
}
