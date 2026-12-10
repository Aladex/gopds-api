// main.go

package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"gopds-api/api"
	"gopds-api/database"
	"gopds-api/email"
	_ "gopds-api/internal/swaggerdocs" // Import to include documentation for Swagger UI
	"gopds-api/internal/uploadparser"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/services"
	"gopds-api/sessions"
	"gopds-api/tasks" // Import the tasks package for WatchDirectory
	"gopds-api/telegram"
	"gopds-api/telegram/delivery"
	"gopds-api/telegram/secrets"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis"
)

// @title GOPDS API
// @version 1.0
// @description GOPDS API for a comprehensive book management system
// @contact.name API Support
// @contact.email aladex@gmail.com
// @BasePath /api

// Global variable for the Telegram service
var telegramService *telegram.TelegramService

// previewService is the book-preview pipeline, assembled from configuration
// alongside the other dependencies. The phase-4 HTTP handlers consume it.
var previewService *services.PreviewService

// conversionWatchInterval is how often the e-book conversion directory is
// checked.
const conversionWatchInterval = 10 * time.Minute

func main() {
	if code, handled := subcommand(os.Args); handled {
		os.Exit(code)
	}
	os.Exit(run())
}

// subcommand runs the processes that share this binary with the site but not
// its configuration. It must stay ahead of loadConfiguration: the upload
// parser may never see config.yaml, which carries the JWT secret and every
// credential. request-matcher-once reads the database and requests sections
// only (config.LoadRequestMatcher).
func subcommand(args []string) (code int, handled bool) {
	if len(args) <= 1 {
		return 0, false
	}
	switch args[1] {
	case uploadparser.Command:
		return uploadparser.Main(args[2:]), true
	case uploadCoordinatorCommand:
		// The coordinator has a configuration of its own: the database and
		// the uploads key, never the site's secrets.
		return runUploadCoordinator(), true
	case requestMatcherOnceCommand:
		return requestMatcherOnce(args[2:], os.Stdout, os.Stderr), true
	}
	return 0, false
}

// run is the whole server lifetime. Its exit code goes to os.Exit only after
// it returned, so every deferred shutdown below — including the author
// metadata workers and the database pool — also runs on the error paths.
func run() (code int) {
	loadConfiguration()
	initializeStorage(&cfg.Storage, cfg.App.FilesPath)

	db := initializeDatabase()

	// The schema comes first: nothing else may touch the database — not the
	// author metadata workers, not a request — until it is up to date, and a
	// start that could not finish migrating does not serve at all.
	if !prepareSchema(db, cfg.Database.AutoMigrate) {
		closeDatabaseConnection(db)
		return 1
	}
	database.SetDB(db)

	// The author metadata workers start only once the database answers and
	// stop before its pool closes: one deferred call keeps that order, and,
	// registered first, it still runs after every other deferred shutdown.
	authorMetadata := initializeAuthorMetadata(db, cfg.App.FilesPath, &cfg.AuthorMetadata)
	initializeAuthorMetadataRunsAPI(db, &cfg.AuthorMetadata)
	initializeAuthorLLMAdminAPI(db, &cfg.AuthorMetadata, cfg.LLM)
	defer func() {
		if err := shutdownAuthorMetadataThenDatabase(authorMetadata, db, authorMetadataShutdownTimeout); err != nil && code == 0 {
			code = 1
		}
	}()

	// The request matcher and the request mailer run only while requests are
	// on, and stop before the pool closes: deferred after the shutdown above,
	// they run before it.
	defer startRequestMatcher(db, &cfg.Requests)()
	defer startRequestMailer(db, &cfg.Requests, cfg.ProjectURL)()
	defer startUploadMailer(db, &cfg.Uploads, cfg.ProjectURL)()

	// One search service for every adapter, built on the same pool the
	// package-global database helpers use.
	searchService := services.NewSearchService(database.NewPGSearchRepositoryFor(db, cfg.Authors.EntityIdentity()))

	mainRedisClient, tokenRedisClient := initializeSessionManagement()
	sessions.SetRedisConnections(mainRedisClient, tokenRedisClient)
	rateLimitRedis := sessions.RedisConnection(2, cfg)
	middlewares.SetRateLimitRedis(rateLimitRedis)

	// The preview pipeline is built where the rest of the dependencies are,
	// from the same configuration; its Redis is the preview's own (or the
	// shared instance's preview DB when preview.redis.* is unset).
	previewService = initializePreviewService()
	defer previewService.Shutdown()

	// Telegram: bot manager, service and its periodic health checks.
	stopTelegramHealthCheck := initializeTelegram(mainRedisClient, searchService,
		authorLinesOf(db, cfg.Authors))
	defer stopTelegramHealthCheck()

	// Set the Gin mode based on the application configuration.
	if !cfg.App.DevelMode {
		gin.SetMode(gin.ReleaseMode)
	}

	ensureUserPathExists(cfg.App.UsersPath)
	ensureUserPathExists(cfg.App.MobiConversionDir)

	// Initialize application services (WebSocket manager, etc.)
	initializeServices()
	email.LogKindleSenderDomain()

	// With uploads on, this process publishes approved uploads as the scan
	// owner. Started after the services the scanner reports to; deferred
	// after the database's own shutdown, so it stops before the pool closes.
	approvals := startUploadApprovals(db, &cfg.Uploads, &cfg.Storage)
	defer approvals.Stop()

	// Start watching the directory for e-book conversion tasks
	go tasks.WatchDirectory(cfg.App.MobiConversionDir, conversionWatchInterval)

	route := gin.New()
	setupMiddleware(route)
	setupRoutes(route, cfg.Donate, searchService, db, cfg.Authors)
	setupUploadRoutes(route, newUploadIntake(db, &cfg.Uploads), newUploadsAPI(db, &cfg.Uploads, previewService).WithRequests(&cfg.Requests))

	return serveUntilShutdown(route)
}

// inboxSweepInterval is how often a process looks for updates another one
// left unfinished.
const inboxSweepInterval = 30 * time.Second

// initializeTelegram sets up the Telegram bot manager and service and starts
// the bots' periodic health checks. It returns the function that stops them;
// run defers it at the point where the health checks used to be deferred.
// The bots name the authors of the books they list by lines.
func initializeTelegram(
	mainRedisClient *redis.Client, searchService *services.SearchService, lines *services.AuthorLines,
) (stopHealthCheck func()) {
	// Initialize the Telegram bot manager
	box, err := secrets.NewBox(cfg.SecretKey)
	if err != nil {
		logging.Errorf("Telegram is disabled: %v", err)
		return func() {}
	}
	telegramConfig := &telegram.Config{
		BaseURL:        cfg.GetTelegramWebhookBaseURL(),
		SiteURL:        cfg.GetServerBaseURL(),
		Secrets:        box,
		Donate:         cfg.Donate,
		PublicMediaURL: cfg.TelegramPublicMediaURL,
		AuthorLines:    lines,
		AuthorEntities: cfg.Authors.EntityIdentity(),
		Sources:        database.NewPGBookSourceRepository(database.GetDB()),
		Cards:          cfg.Telegram.Cards,
	}
	telegramBotManager := telegram.NewBotManager(telegramConfig, mainRedisClient, searchService)

	// Initialize Telegram service
	telegramService, err = telegram.NewTelegramService(telegramBotManager)
	if err != nil {
		logging.Errorf("Failed to initialize Telegram service: %v", err)
		// Continue without Telegram functionality
		telegramService = nil
	}

	// Start periodic health checks for Telegram bots, and the sweeper that
	// hands this process the updates a stopped one left unfinished.
	healthCheckCtx, healthCheckCancel := context.WithCancel(context.Background())
	var deliveries *delivery.Service
	if telegramService != nil {
		telegramService.GetBotManager().StartHealthCheck(healthCheckCtx, 24*time.Hour)
		telegramService.GetBotManager().StartInboxSweeper(healthCheckCtx, inboxSweepInterval)
		// Book files go out as durable jobs, from the bot and from the site.
		deliveries = delivery.New(&delivery.Config{SiteURL: cfg.GetServerBaseURL(), Redis: mainRedisClient},
			telegramService.GetBotManager())
		telegramService.GetBotManager().SetDelivery(deliveries)
		api.SetTelegramDelivery(deliveries)
		deliveries.Start(healthCheckCtx)
		// Managed Bots: on only with a manager token Telegram lets manage
		// bots; otherwise a reader connects a bot by its token.
		if err := telegramService.GetBotManager().StartManager(healthCheckCtx, cfg.Telegram.Manager.Token); err != nil {
			logging.Errorf("Telegram manager is off: %v", err)
		}
	}
	return func() {
		healthCheckCancel()
		// Jobs in hand finish their send rather than turn uncertain.
		if deliveries != nil {
			deliveries.Stop()
		}
	}
}

// serveUntilShutdown serves HTTP until a shutdown signal arrives, then shuts
// the server down with a timeout of 5 seconds. It returns the exit code.
func serveUntilShutdown(route *gin.Engine) int {
	server := &http.Server{
		Addr:           cfg.GetServerAddress(),
		Handler:        route,
		ReadTimeout:    time.Duration(cfg.Server.ReadTimeout) * time.Second,
		WriteTimeout:   time.Duration(cfg.Server.WriteTimeout) * time.Second,
		MaxHeaderBytes: cfg.Server.MaxHeaderBytes,
	}

	// Channel to listen for server start errors
	serverErrors := make(chan error, 1)

	// Start the server in a goroutine
	go func() {
		logging.Infof("Server is starting at http://%s", cfg.GetServerAddress())
		serverErrors <- server.ListenAndServe()
	}()

	// Wait for server to start and then log successful start message
	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Errorf("Could not listen on %s: %v\n", server.Addr, err)
			return 1
		}
	case <-time.After(1 * time.Second):
		logging.Info("Server started successfully")
	}

	// Wait for a shutdown signal to gracefully shutdown the server with
	// a timeout of 5 seconds.
	quit := notifyShutdown()

	<-quit
	logging.Info("Server is shutting down...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		logging.Errorf("Server forced to shutdown: %v", err)
		return 1
	}

	logging.Info("Server exited")
	return 0
}
