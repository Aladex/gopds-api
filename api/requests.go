package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopds-api/config"
	"gopds-api/database"
	"gopds-api/internal/authornorm"
	"gopds-api/internal/requestmatch"
	"gopds-api/internal/requesttext"
	"gopds-api/internal/uploadgate"
	"gopds-api/logging"
	"gopds-api/middlewares"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
	"github.com/google/uuid"
)

// Book request routes («Мам, купи», plan 2026-12-09-mom-buy, Phase 4). Every
// route answers 404 unless requests.audience admits the caller, the same as a
// route that does not exist; while the audience is off, cmd/gopds does not
// register them at all. Every response is built from a view type of
// models/request_views.go, never from the database row.

const (
	// requestPageSize is the requests of one public list page.
	requestPageSize = 20
	// catalogHitLimit is the catalog books the form's check shows.
	catalogHitLimit = 3
	// lookupLimit is the requests the search card shows.
	lookupLimit = 3
	// lookupMinWord is the shortest query word the lookup reads.
	lookupMinWord = 2
	// lookupTTL is how long the lookup keeps the open requests in memory.
	lookupTTL = time.Minute
	// maxComplaintRunes bounds a complaint's note.
	maxComplaintRunes = 300
	// maxReasonRunes bounds a moderator's reason text.
	maxReasonRunes = 1000
)

// The error codes of the request routes.
const (
	codeNotFound       = "not_found"
	codeConflict       = "conflict"
	codeInvalid        = "invalid"
	codeDailyLimit     = "daily_limit"
	codeOpenLimit      = "open_limit"
	codeUnavailable    = "unavailable"
	codeInternal       = "internal"
	codeNotClaimer     = "not_claimer"
	codeBookNotVisible = "book_not_visible"
	codeLooksPresent   = "looks_present"
	codeTextRequired   = "text_required"
	codeBadAction      = "bad_action"
)

// Field codes of a 422 invalid answer, and the result of a filing.
const (
	fieldEmpty    = "empty"
	fieldTooLong  = "too_long"
	fieldBadLink  = "bad_link"
	fieldBadLang  = "bad_lang"
	resultJoined  = "joined"
	resultCreated = "created"
)

// JSON keys the request routes share.
const (
	jsonKeyCatalog   = "catalog"
	jsonKeyChanged   = "changed"
	jsonKeyCanUpload = "can_upload"
	jsonKeyNote      = "note"
	jsonKeyOpenOwn   = "open_own"
	jsonKeyOpenLimit = "open_limit"
	jsonKeyRequest   = "request"
	jsonKeyResult    = "result"
)

// RequestsAPI serves the book request routes of readers and moderators.
type RequestsAPI struct {
	db      *pg.DB
	cfg     *config.RequestsConfig
	uploads *config.UploadsConfig
	lookup  requestLookup
}

// NewRequestsAPI builds the request routes over the pool and the two config
// sections they read.
func NewRequestsAPI(db *pg.DB, cfg *config.RequestsConfig, uploads *config.UploadsConfig) *RequestsAPI {
	return &RequestsAPI{db: db, cfg: cfg, uploads: uploads}
}

// SetupRequestRoutes registers the reader routes under /api/requests and the
// moderator routes under /api/moderation/requests. Both groups end in the
// audience guard, so a route left out of it is one a reader outside the
// audience could reach.
func SetupRequestRoutes(r gin.IRouter, h *RequestsAPI) {
	reader := r.Group("/api/requests", middlewares.AuthMiddleware(), h.Admit)
	reader.GET("/summary", h.summary)
	reader.GET("", h.list)
	reader.GET("/lookup", h.lookupRequests)
	reader.GET("/mine", h.mine)
	reader.GET("/:id", h.detail)
	write := reader.Group("", middlewares.CSRFMiddleware())
	write.POST("/check", h.check)
	write.POST("", h.create)
	write.POST("/:id/vote", h.vote)
	write.DELETE("/:id/vote", h.unvote)
	write.POST("/:id/complaint", h.complain)
	write.POST("/mine/seen", h.seen)
	write.POST("/:id/uploads", h.linkUpload)

	moderation := r.Group("/api/moderation/requests", middlewares.AuthMiddleware(),
		middlewares.ModeratorMiddleware(), h.Admit)
	moderation.GET("", h.moderationList)
	moderation.GET("/:id", h.moderationDetail)
	moderation.POST("/:id/action", middlewares.CSRFMiddleware(), middlewares.RequireModeratorNow(h.db),
		h.moderationAction)
}

// Admit is the audience guard: 404 unless requests.audience admits the
// caller, by the moderator right the token carries.
func (h *RequestsAPI) Admit(c *gin.Context) {
	if !h.cfg.Admits(c.GetBool("is_moderator")) {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{jsonKeyError: codeNotFound})
		return
	}
	c.Next()
}

func abortCode(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{jsonKeyError: code})
}

// requestError answers a database error of a request route.
func requestError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, database.ErrRequestNotFound):
		abortCode(c, http.StatusNotFound, codeNotFound)
	case errors.Is(err, database.ErrRequestConflict):
		abortCode(c, http.StatusConflict, codeConflict)
	case errors.Is(err, database.ErrNotClaimer):
		abortCode(c, http.StatusConflict, codeNotClaimer)
	case errors.Is(err, database.ErrInvalidRequest):
		abortCode(c, http.StatusUnprocessableEntity, codeInvalid)
	case errors.Is(err, database.ErrBookNotVisible):
		abortCode(c, http.StatusUnprocessableEntity, codeBookNotVisible)
	case errors.Is(err, database.ErrOpenLimit):
		abortCode(c, http.StatusTooManyRequests, codeOpenLimit)
	default:
		logging.Errorf("book requests: %v", err)
		abortCode(c, http.StatusInternalServerError, codeInternal)
	}
}

// fieldErrors answers 422 with a code per refused field.
func fieldErrors(c *gin.Context, fields map[string]string) {
	c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{jsonKeyError: codeInvalid, "fields": fields})
}

func fieldCode(err error) string {
	switch {
	case errors.Is(err, requesttext.ErrEmpty):
		return fieldEmpty
	case errors.Is(err, requesttext.ErrTooLong):
		return fieldTooLong
	case errors.Is(err, requesttext.ErrBadLink):
		return fieldBadLink
	}
	return codeInvalid
}

// publicID reads the :id parameter; a malformed one is an unknown request.
func publicID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		abortCode(c, http.StatusNotFound, codeNotFound)
		return uuid.Nil, false
	}
	return id, true
}

// publicView is what any admitted reader may see of a request. targets maps
// the internal id of a merge target to its public id.
func publicView(r *models.Request, youWait bool, targets map[int64]uuid.UUID) models.PublicRequestView {
	v := models.PublicRequestView{ID: r.PublicID, Title: r.Title, Author: r.Author, Voters: r.Voters,
		Status: r.Status, YouWait: youWait}
	if r.Status == models.RequestAppeared {
		v.BookID, v.Source, v.ClosedAt, v.VotersAtClose = r.BookID, r.Source, r.ClosedAt, r.VotersAtClose
	}
	if r.Status == models.RequestMerged && r.MergedInto != nil {
		if target, ok := targets[*r.MergedInto]; ok {
			v.MergedInto = &target
		}
	}
	return v
}

// ownerView adds the caller's own vote and the close reason: the class to
// every owner, the text of not_possible to every owner and of removed to the
// filer only (Q10).
func ownerView(item *database.OwnRequestItem, targets map[int64]uuid.UUID) models.OwnerRequestView {
	r := &item.Request
	v := models.OwnerRequestView{PublicRequestView: publicView(r, item.Voting, targets), FiledByYou: item.Filed,
		VotedAt: item.VotedAt, StatusChangedAt: r.StatusChangedAt, Changed: item.ChangedSince}
	if r.ReasonClass != nil {
		class := string(*r.ReasonClass)
		v.ReasonClass = &class
	}
	if r.Status == models.RequestNotPossible || (r.Status == models.RequestRemoved && item.Filed) {
		v.ReasonText = r.ReasonText
	}
	return v
}

// mergeTargets maps the merge targets of the requests to their public ids.
func (h *RequestsAPI) mergeTargets(ctx context.Context, reqs ...*models.Request) (map[int64]uuid.UUID, error) {
	var ids []int64
	for _, r := range reqs {
		if r.MergedInto != nil {
			ids = append(ids, *r.MergedInto)
		}
	}
	return database.RequestPublicIDs(ctx, h.db, ids)
}

func catalogViews(hits []database.CatalogHit) []models.CatalogHitView {
	out := make([]models.CatalogHitView, 0, len(hits))
	for _, h := range hits {
		out = append(out, models.CatalogHitView{BookID: h.BookID, Title: h.Title, Authors: h.Authors, Lang: h.Lang,
			Added: h.RegisterDate})
	}
	return out
}

// summary is what the frontend asks first: a 404 hides the section.
func (h *RequestsAPI) summary(c *gin.Context) {
	ctx, user := c.Request.Context(), c.GetInt64("user_id")
	open, err := database.OwnOpenCount(ctx, h.db, user)
	if err != nil {
		requestError(c, err)
		return
	}
	own, err := database.ListOwnRequests(ctx, h.db, user)
	if err != nil {
		requestError(c, err)
		return
	}
	changed := 0
	for i := range own {
		if own[i].ChangedSince {
			changed++
		}
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyOpenOwn: open, jsonKeyOpenLimit: h.cfg.OpenPerUser, jsonKeyChanged: changed,
		jsonKeyCanUpload: h.uploads.Admits(c.GetBool("is_moderator"))})
}

// pageOf reads the 1-based page parameter.
func pageOf(c *gin.Context) database.Page {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}
	return database.Page{Limit: requestPageSize, Offset: (page - 1) * requestPageSize}
}

// list is one public tab and the sizes of all three.
func (h *RequestsAPI) list(c *gin.Context) {
	ctx := c.Request.Context()
	tab := c.DefaultQuery("tab", database.RequestTabWaiting)
	items, err := database.ListPublicRequests(ctx, h.db, tab, c.GetInt64("user_id"), pageOf(c), h.cfg.AppearedWindow)
	if err != nil {
		requestError(c, err)
		return
	}
	counts, err := database.PublicTabCounts(ctx, h.db, h.cfg.AppearedWindow)
	if err != nil {
		requestError(c, err)
		return
	}
	views := make([]models.PublicRequestView, 0, len(items))
	for i := range items {
		views = append(views, publicView(&items[i].Request, items[i].Voted, nil))
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyItems: views, jsonKeyCounts: gin.H{
		database.RequestTabWaiting: counts.Waiting, database.RequestTabBuying: counts.Buying,
		database.RequestTabAppeared: counts.Appeared}})
}

// detail is one request. A removed or abandoned one is only its owners'.
func (h *RequestsAPI) detail(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	ctx, user := c.Request.Context(), c.GetInt64("user_id")
	req, err := database.GetRequestByPublicID(ctx, h.db, id)
	if err != nil {
		requestError(c, err)
		return
	}
	voted, err := database.VotedRequestIDs(ctx, h.db, user, []int64{req.ID})
	if err != nil {
		requestError(c, err)
		return
	}
	filed := req.FilerID != nil && *req.FilerID == user
	if (req.Status == models.RequestRemoved || req.Status == models.RequestAbandoned) && !voted[req.ID] && !filed {
		abortCode(c, http.StatusNotFound, codeNotFound)
		return
	}
	targets, err := h.mergeTargets(ctx, req)
	if err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, publicView(req, voted[req.ID], targets))
}

// requestLookup keeps the open requests for a minute: there are hundreds,
// and the search card asks on every search.
type requestLookup struct {
	mu     sync.Mutex
	at     time.Time
	open   []models.Request
	loaded bool
}

func (l *requestLookup) requests(ctx context.Context, db pg.DBI) ([]models.Request, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.loaded && time.Since(l.at) < lookupTTL {
		return l.open, nil
	}
	open, err := database.ListOpenRequests(ctx, db)
	if err != nil {
		return nil, err
	}
	l.open, l.at, l.loaded = open, time.Now(), true
	return open, nil
}

// lookupWords are the query's words the lookup reads: two runes or more,
// after the search key's folding.
func lookupWords(q string) []string {
	var out []string
	for _, w := range strings.Fields(authornorm.SearchKey(q)) {
		if utf8.RuneCountInString(w) >= lookupMinWord {
			out = append(out, w)
		}
	}
	return out
}

// lookupMatches reports a request the search card offers for the query:
// every query word starts a word of the request's title or author, and one
// of them starts a word of its title.
func lookupMatches(words []string, r *models.Request) bool {
	if len(words) == 0 {
		return false
	}
	text := strings.Fields(r.SearchText)
	title := strings.Fields(authornorm.SearchKey(r.Title))
	starts := func(set []string, w string) bool {
		return slices.ContainsFunc(set, func(s string) bool { return strings.HasPrefix(s, w) })
	}
	inTitle := false
	for _, w := range words {
		if !starts(text, w) {
			return false
		}
		inTitle = inTitle || starts(title, w)
	}
	return inTitle
}

// lookupRequests is the search card's «эту книгу уже просили купить».
func (h *RequestsAPI) lookupRequests(c *gin.Context) {
	ctx := c.Request.Context()
	open, err := h.lookup.requests(ctx, h.db)
	if err != nil {
		requestError(c, err)
		return
	}
	words := lookupWords(c.Query("q"))
	var found []*models.Request
	for i := range open {
		if len(found) == lookupLimit {
			break
		}
		if lookupMatches(words, &open[i]) {
			found = append(found, &open[i])
		}
	}
	ids := make([]int64, 0, len(found))
	for _, r := range found {
		ids = append(ids, r.ID)
	}
	voted, err := database.VotedRequestIDs(ctx, h.db, c.GetInt64("user_id"), ids)
	if err != nil {
		requestError(c, err)
		return
	}
	views := make([]models.PublicRequestView, 0, len(found))
	for _, r := range found {
		views = append(views, publicView(r, voted[r.ID], nil))
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyItems: views})
}

// requestForm is the request form's text, cleaned: what the check and the
// create read.
type requestForm struct {
	Title   string  `json:"title"`
	Author  string  `json:"author"`
	Link    string  `json:"link"`
	Comment string  `json:"comment"`
	SawBook []int64 `json:"saw_book_ids"`
	// Lang is the language the reader wants the book in; empty means their
	// books language.
	Lang string `json:"lang"`
}

// clean cleans the form's fields, answering 422 when any is refused.
func (f *requestForm) clean(c *gin.Context) bool {
	fields := map[string]string{}
	var err error
	if f.Title, err = requesttext.Title(f.Title); err != nil {
		fields["title"] = fieldCode(err)
	}
	if f.Author, err = requesttext.Author(f.Author); err != nil {
		fields["author"] = fieldCode(err)
	}
	if f.Link, err = requesttext.Link(f.Link); err != nil {
		fields["link"] = fieldCode(err)
	}
	if f.Comment, err = requesttext.Comment(f.Comment); err != nil {
		fields["comment"] = fieldCode(err)
	}
	if len(f.SawBook) > catalogHitLimit {
		fields["saw_book_ids"] = fieldTooLong
	}
	if f.Lang = strings.ToLower(strings.TrimSpace(f.Lang)); f.Lang != "" && !uploadgate.KnownLanguage(f.Lang) {
		fields["lang"] = fieldBadLang
	}
	if len(fields) > 0 {
		fieldErrors(c, fields)
		return false
	}
	return true
}

// bindForm reads and cleans the request form.
func bindForm(c *gin.Context) (*requestForm, bool) {
	var f requestForm
	if err := c.ShouldBindJSON(&f); err != nil {
		abortCode(c, http.StatusBadRequest, codeInvalid)
		return nil, false
	}
	return &f, f.clean(c)
}

// titleKey is the card title key a request is grouped by; ” for a title
// that may not be grouped.
func titleKey(title string) string {
	key, ok := requestmatch.TitleKey(title)
	if !ok {
		return ""
	}
	return key
}

// check is the form's «похоже, она уже есть»: up to three catalog books, and
// the open request a create would join. The catalog read runs on the pool:
// it has a statement deadline, and a timed-out statement ends the
// connection it ran on.
func (h *RequestsAPI) check(c *gin.Context) {
	f, ok := bindForm(c)
	if !ok {
		return
	}
	ctx, user := c.Request.Context(), c.GetInt64("user_id")
	lang, err := h.requestLang(ctx, user, f)
	if err != nil {
		requestError(c, err)
		return
	}
	hits, err := database.RequestCatalogCandidates(ctx, h.db, f.Title, requestmatch.Persons(f.Author), lang,
		catalogHitLimit)
	if err != nil {
		requestError(c, err)
		return
	}
	shown := make([]int64, 0, len(hits))
	for _, hit := range hits {
		shown = append(shown, hit.BookID)
	}
	// The create keeps only the seen books this answer showed; without the
	// store it keeps none, which costs an information pair, not a request.
	if storeErr := middlewares.RememberRequestCheck(user, shown); storeErr != nil {
		logging.Warnf("book requests: remembering a check: %v", storeErr)
	}
	var offer *models.PublicRequestView
	join, err := database.JoinableRequest(ctx, h.db, titleKey(f.Title), lang, f.Author)
	if err != nil {
		requestError(c, err)
		return
	}
	if join != nil {
		voted, verr := database.VotedRequestIDs(ctx, h.db, user, []int64{join.ID})
		if verr != nil {
			requestError(c, verr)
			return
		}
		v := publicView(join, voted[join.ID], nil)
		offer = &v
	}
	open, err := database.OwnOpenCount(ctx, h.db, user)
	if err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyCatalog: catalogViews(hits), jsonKeyRequest: offer, jsonKeyOpenOwn: open,
		jsonKeyOpenLimit: h.cfg.OpenPerUser})
}

// sawBooks keeps the seen books the caller's last check showed.
func sawBooks(user int64, asked []int64) []int64 {
	if len(asked) == 0 {
		return nil
	}
	shown, err := middlewares.LastRequestCheck(user)
	if err != nil {
		logging.Warnf("book requests: reading the last check: %v", err)
		return nil
	}
	var out []int64
	for _, id := range asked {
		if slices.Contains(shown, id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// create files a request, or joins the open one it agrees with. The daily
// reservation comes first and fails closed; a create the database refuses
// or turns into a vote gives it back.
func (h *RequestsAPI) create(c *gin.Context) {
	f, ok := bindForm(c)
	if !ok {
		return
	}
	ctx, user := c.Request.Context(), c.GetInt64("user_id")
	verdict, member, err := middlewares.ReserveRequestCreate(user, h.cfg.NewPerDay)
	if err != nil {
		logging.Errorf("book requests: the daily limit is unavailable: %v", err)
		abortCode(c, http.StatusServiceUnavailable, codeUnavailable)
		return
	}
	if !verdict.Allowed() {
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{jsonKeyError: codeDailyLimit,
			"retry_after": verdict.RetryAfter})
		return
	}
	req, joined, err := h.file(ctx, user, f)
	if err != nil || joined {
		middlewares.ReleaseRequestCreate(user, member)
	}
	if err != nil {
		requestError(c, err)
		return
	}
	item, err := database.GetOwnRequest(ctx, h.db, user, req.PublicID)
	if err != nil {
		requestError(c, err)
		return
	}
	view := ownerView(item, nil)
	if joined {
		c.JSON(http.StatusOK, gin.H{jsonKeyResult: resultJoined, jsonKeyRequest: view})
		return
	}
	c.JSON(http.StatusCreated, gin.H{jsonKeyResult: resultCreated, jsonKeyRequest: view})
}

// fallbackRequestLang is the language of a request when neither the form
// nor the reader names one: the library's own language.
const fallbackRequestLang = "ru"

// requestLang is the language a request is in: the form's, else the
// caller's books language (dogfood 10.12: a reader asks for books in other
// languages than the one they browse in). A books language that is no
// language, such as the catalog filter "all" (review 10.12) or none, gives
// way to the interface language, then to the library's.
func (h *RequestsAPI) requestLang(ctx context.Context, user int64, f *requestForm) (string, error) {
	if f.Lang != "" {
		return f.Lang, nil
	}
	books, iface, err := database.UserLanguages(ctx, h.db, user)
	if err != nil {
		return "", err
	}
	for _, lang := range []string{books, iface} {
		if uploadgate.KnownLanguage(lang) {
			return lang, nil
		}
	}
	return fallbackRequestLang, nil
}

// file builds the create from the cleaned form and runs it: the language is
// the form's or the caller's books language, the persons resolve to author
// entities on the pool.
func (h *RequestsAPI) file(ctx context.Context, user int64, f *requestForm) (*models.Request, bool, error) {
	lang, err := h.requestLang(ctx, user, f)
	if err != nil {
		return nil, false, err
	}
	in := database.NewRequest{FilerID: user, Title: f.Title, Author: f.Author, Lang: lang, Link: f.Link,
		Comment: f.Comment, TitleKey: titleKey(f.Title), SearchText: authornorm.SearchKey(f.Title + " " + f.Author),
		SawBookIDs: sawBooks(user, f.SawBook)}
	if persons := requestmatch.Persons(f.Author); len(persons) > 0 {
		if in.EntityIDs, err = database.ResolveAuthorEntities(ctx, h.db, persons); err != nil {
			return nil, false, err
		}
	}
	return database.CreateRequest(ctx, h.db, in, h.cfg.OpenPerUser)
}

// voteBody is a vote's optional link and comment.
type voteBody struct {
	Link    string `json:"link"`
	Comment string `json:"comment"`
}

// bindOptional reads an optional JSON body; an empty one is the zero value.
func bindOptional(c *gin.Context, dst any) bool {
	if c.Request.ContentLength == 0 {
		return true
	}
	if err := c.ShouldBindJSON(dst); err != nil {
		abortCode(c, http.StatusBadRequest, codeInvalid)
		return false
	}
	return true
}

// vote is «Я тоже жду».
func (h *RequestsAPI) vote(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	var b voteBody
	if !bindOptional(c, &b) {
		return
	}
	fields := map[string]string{}
	var err error
	if b.Link, err = requesttext.Link(b.Link); err != nil {
		fields["link"] = fieldCode(err)
	}
	if b.Comment, err = requesttext.Comment(b.Comment); err != nil {
		fields["comment"] = fieldCode(err)
	}
	if len(fields) > 0 {
		fieldErrors(c, fields)
		return
	}
	ctx, user := c.Request.Context(), c.GetInt64("user_id")
	if _, err = database.Vote(ctx, h.db, id, user, b.Link, b.Comment); err != nil {
		requestError(c, err)
		return
	}
	item, err := database.GetOwnRequest(ctx, h.db, user, id)
	if err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyRequest: ownerView(item, nil)})
}

// unvote is «Мне уже не нужно».
func (h *RequestsAPI) unvote(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	if err := database.Unvote(c.Request.Context(), h.db, id, c.GetInt64("user_id")); err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyResult: "withdrawn"})
}

// complain is «Пожаловаться».
func (h *RequestsAPI) complain(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	var b struct {
		Note string `json:"note"`
	}
	if !bindOptional(c, &b) {
		return
	}
	note, err := requesttext.Note(b.Note, maxComplaintRunes)
	if err != nil {
		fieldErrors(c, map[string]string{jsonKeyNote: fieldCode(err)})
		return
	}
	if err := database.Complain(c.Request.Context(), h.db, id, c.GetInt64("user_id"), note); err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyResult: "complained"})
}

// mine is «Мои заявки».
func (h *RequestsAPI) mine(c *gin.Context) {
	ctx, user := c.Request.Context(), c.GetInt64("user_id")
	own, err := database.ListOwnRequests(ctx, h.db, user)
	if err != nil {
		requestError(c, err)
		return
	}
	reqs := make([]*models.Request, 0, len(own))
	for i := range own {
		reqs = append(reqs, &own[i].Request)
	}
	targets, err := h.mergeTargets(ctx, reqs...)
	if err != nil {
		requestError(c, err)
		return
	}
	open, err := database.OwnOpenCount(ctx, h.db, user)
	if err != nil {
		requestError(c, err)
		return
	}
	views := make([]models.OwnerRequestView, 0, len(own))
	for i := range own {
		views = append(views, ownerView(&own[i], targets))
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyItems: views, jsonKeyOpenOwn: open, jsonKeyOpenLimit: h.cfg.OpenPerUser})
}

// seen clears the «изменилось» badge.
func (h *RequestsAPI) seen(c *gin.Context) {
	if err := database.MarkOwnSeen(c.Request.Context(), h.db, c.GetInt64("user_id")); err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyResult: "seen"})
}
