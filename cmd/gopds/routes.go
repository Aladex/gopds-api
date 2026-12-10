package main

import (
	"net/http"
	"path"
	"strings"

	assets "gopds-api"
	"gopds-api/api"
	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/opds"
	"gopds-api/services"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// setupRoutes defines all route handlers and groups them by their functionality.
// It includes routes for Swagger UI, file handling, default operations, OPDS feed, API, admin, and Telegram bot interactions.
// authors switches the author line of listed books on, for the web list
// and the OPDS feeds alike, and the identity every surface names authors by.
func setupRoutes(
	route *gin.Engine, donate []config.DonateMethod, search services.PublicSearch, db pg.DBI, authors config.AuthorsConfig,
) {
	route.GET("/swagger/*any", swaggerUI())
	setupFileRoutes(route.Group("/files", middlewares.AuthMiddleware()))
	setupFileRoutes(route.Group("/api/files", middlewares.AuthMiddleware()))
	setupDefaultRoutes(route, donate)
	setupOpdsRoutes(route.Group("/opds", middlewares.BasicAuth()), search, db, authors)
	// Add public auth routes (no auth middleware)
	setupPublicAuthRoutes(route.Group("/api"))
	// The intake job's scan route answers to its own token, not to a session
	api.SetupIntakeRoutes(route.Group("/api/intake"))
	// WebSocket: Origin check BEFORE auth, so evil origins get 403 not 401
	route.GET("/api/ws", api.OriginCheckMiddleware(), middlewares.AuthMiddleware(), api.UnifiedWebSocketHandler)
	// Add authenticated API routes with CSRF protection for state-changing operations
	setupApiRoutes(route.Group("/api", middlewares.AuthMiddleware()), search, db, authors)
	setupLogoutRoutes(route.Group("/api", middlewares.AuthMiddleware()))
	// Book requests: while requests.audience is off, not one of their routes
	// exists.
	setupRequestRoutes(route, db, cfg)
	// Add Telegram webhook routes (public, no auth required)
	setupTelegramWebhookRoutes(route.Group("/telegram"))
	// Add Telegram API routes (requires authentication for bot management)
	setupTelegramApiRoutes(route.Group("/api/telegram", middlewares.AuthMiddleware()))
	setupFrontend(route, NewHTTPFS(assets.Assets))
}

// setupRequestRoutes registers the book request routes of readers and
// moderators while requests are on. Their transitions open transactions, so
// they need the pool itself, not any pg.DBI.
func setupRequestRoutes(route *gin.Engine, db pg.DBI, c *config.Config) {
	if c == nil || !c.Requests.Enabled() {
		return
	}
	pool, ok := db.(*pg.DB)
	if !ok || pool == nil {
		logging.Errorf("book requests are on but have no database pool; their routes stay off")
		return
	}
	api.SetupRequestRoutes(route, api.NewRequestsAPI(pool, &c.Requests, &c.Uploads))
}

// swaggerUI is the API documentation, with one of its documents left out.
//
// swagger-ui ships an OAuth2 redirect page whose one script is inline, and
// the site's Content-Security-Policy refuses inline script: served, the page
// would load dead. The API declares no OAuth2 flow that could reach it. So
// every HTML document under /swagger but the documentation's own page is a
// 404, which keeps true that no HTML the site serves carries inline script.
//
// The rule is applied to the path the documentation's filesystem would open,
// cleaned as it cleans it: "/oauth2-redirect.html/", "/./oauth2-redirect.html"
// and "/oauth2-redirect.html/./" are all that one file, and a rule on the raw
// path would refuse the name and serve the aliases.
func swaggerUI() gin.HandlerFunc {
	ui := ginSwagger.WrapHandler(swaggerFiles.Handler)
	return func(c *gin.Context) {
		name := path.Clean("/" + c.Param("any"))
		if strings.HasSuffix(name, ".html") && name != "/index.html" {
			c.Status(http.StatusNotFound)
			return
		}
		ui(c)
	}
}

// setupFrontend serves the frontend build: the static middleware, a route per
// file of the build's root, and the SPA shell for every other path.
func setupFrontend(route *gin.Engine, files http.FileSystem) {
	route.Use(serveStaticFilesMiddleware(files))
	serveRootFiles(route, files)
	route.NoRoute(spaFallbackHandler(files))
}

// spaFallbackHandler distinguishes API/service requests from SPA navigation for
// paths no route matched. Browsers must receive the application shell so that
// client-side routing can take over on a deep link or a reload, while backend
// namespaces keep reporting a missing resource.
func spaFallbackHandler(fs http.FileSystem) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := c.Request.URL.Path

		// 1. Known service prefixes — always JSON 404.
		if strings.HasPrefix(p, "/api/") ||
			strings.HasPrefix(p, "/opds/") ||
			strings.HasPrefix(p, "/files/") ||
			strings.HasPrefix(p, "/telegram/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}

		// 2. Client explicitly wants JSON (e.g. mobile app, curl) — JSON 404.
		accept := c.GetHeader("Accept")
		if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}

		// 3. Everything else — SPA fallback (client-side routing).
		indexFile, err := fs.Open("booksdump-frontend/build/index.html")
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		defer indexFile.Close()

		setStaticCacheHeaders(c, "index.html")
		http.ServeContent(c.Writer, c.Request, "index.html", buildTime, indexFile)
		c.Abort()
	}
}

// setupFileRoutes configures routes related to file operations.
func setupFileRoutes(group *gin.RouterGroup) {
	group.GET("/books/get/:format/:id", api.GetBookFile)
	group.HEAD("/books/get/:format/:id", api.HeadBookFile)
	group.GET("/books/conversion/:id", api.DownloadConvertedBook)
	group.HEAD("/books/conversion/:id", api.HeadConvertedBook)
	group.GET("/books/conversion/epub/:id", api.DownloadConvertedEpub)
	group.HEAD("/books/conversion/epub/:id", api.HeadConvertedEpub)
}

// setupDefaultRoutes configures default routes for the application.
func setupDefaultRoutes(route *gin.Engine, donate []config.DonateMethod) {
	route.GET("/books-posters/*filepath", api.Posters)
	route.GET("/books-thumbs/*filepath", api.Thumbs(api.NewThumbs()))
	route.GET("/api/status", api.StatusCheck)
	// Public: every value served here is an address meant to be handed out.
	route.GET("/api/donate", api.DonateMethods(donate))
	route.GET("/opds-opensearch.xml", opds.OpenSearch)
	// Add CSRF protection to password change endpoints
	route.POST("/api/change-password", middlewares.CSRFMiddleware(), api.ChangeUserState)
	route.POST("/api/change-request", middlewares.CSRFMiddleware(), api.ChangeRequest)
	route.POST("/api/token", api.TokenValidation)
}

// setupOpdsRoutes configures routes for OPDS feed interactions; authors
// gives the listed books their author lines (the legacy authors when the
// layer is off) and names authors by the identity in force.
func setupOpdsRoutes(group *gin.RouterGroup, search services.PublicSearch, db pg.DBI, authors config.AuthorsConfig) {
	var entities opds.AuthorEntityReader
	if authors.EntityIdentity() {
		entities = database.NewPGBookSourceRepository(db)
	}
	opds.SetupOpdsRoutes(group, search, authorLinesOf(db, authors), entities, database.NewPGBookEntries(db))
}

// authorLinesOf is the author lines of listed books for the surfaces outside
// the web list — OPDS and the bot — read from the author layer on db when
// the layer is on, and nil, the legacy authors, when it is off; under the
// entity identity they link to entities.
func authorLinesOf(db pg.DBI, authors config.AuthorsConfig) *services.AuthorLines {
	if !authors.DisplayFromLayer() {
		return nil
	}
	repo := database.NewPGBookSourceRepository(db)
	lines := &services.AuthorLines{Lookup: repo}
	if authors.EntityIdentity() {
		lines.Entities = repo
	}
	return lines
}

func setupLogoutRoutes(group *gin.RouterGroup) {
	api.SetupLogoutRoute(group)
}

// setupApiRoutes configures API routes for book operations and other functionalities.
// The book list reads the card's publisher and ISBN from the source layer on db,
// and the author line too when the layer is on; under the entity identity
// the book routes name authors by their entities.
func setupApiRoutes(group *gin.RouterGroup, search services.PublicSearch, db pg.DBI, authors config.AuthorsConfig) {
	booksGroup := group.Group("/books")
	sources := database.NewPGBookSourceRepository(db)
	books := &api.SearchHandler{Search: search, Sources: sources}
	if authors.DisplayFromLayer() {
		books.AuthorLines = sources
	}
	if authors.EntityIdentity() {
		books.Entities = sources
	}
	api.SetupBookRoutes(booksGroup, books)
	// Preview routes are registered separately: they need the service, and
	// widening SetupBookRoutes to carry it would make every caller — tests
	// included — supply a dependency none of the other routes use.
	api.SetupPreviewRoutes(booksGroup, previewService)

	publicCollections := &api.PublicCollectionsHandler{
		Svc: services.NewPublicCuratedCollectionsService(),
	}
	publicCollections.Register(group.Group("/collections"))

	// Setup admin routes with admin middleware
	adminGroup := group.Group("/admin", middlewares.AdminMiddleware())
	setupAdminRoutes(adminGroup)
}

// setupAdminRoutes configures routes for administrative functionalities.
func setupAdminRoutes(group *gin.RouterGroup) {
	api.SetupAdminRoutes(group)

	curatedHandler := &api.CuratedCollectionsHandler{
		Svc: services.NewCuratedCollectionsService(),
	}
	curatedHandler.Register(group.Group("/collections"))
}

// setupPublicAuthRoutes configures public authentication routes that do not require middleware authorization.
func setupPublicAuthRoutes(group *gin.RouterGroup) {
	api.SetupAuthRoutes(group)
}

// setupTelegramWebhookRoutes configures routes for Telegram webhook interactions.
func setupTelegramWebhookRoutes(group *gin.RouterGroup) {
	if telegramService != nil {
		telegramService.SetupWebhookRoutes(group)
	}
}

// setupTelegramApiRoutes configures Telegram API routes (authenticated).
func setupTelegramApiRoutes(group *gin.RouterGroup) {
	if telegramService != nil {
		telegramService.SetupApiRoutes(group)
	}
}

// setupUploadRoutes serves user uploads behind the session when intake is
// built, that is, when uploads are on: intake, and with uploads the
// uploader's routes and, behind the moderator right, the moderators'.
func setupUploadRoutes(route *gin.Engine, intake *api.UploadIntake, uploads *api.UploadsAPI) {
	if intake == nil {
		return
	}
	group := route.Group("/api/uploads", middlewares.AuthMiddleware())
	api.SetupUploadRoutes(group, intake)
	if uploads == nil {
		return
	}
	api.SetupUploadOwnerRoutes(group, uploads)
	api.SetupUploadModerationRoutes(route.Group("/api/moderation/uploads", middlewares.AuthMiddleware(),
		middlewares.ModeratorMiddleware()), uploads)
}
