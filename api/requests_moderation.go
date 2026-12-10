package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"gopds-api/database"
	"gopds-api/internal/requestmatch"
	"gopds-api/internal/requesttext"
	"gopds-api/logging"
	"gopds-api/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// The moderators' request routes. The group admits only a token with the
// moderator right (ModeratorMiddleware); an action asks the database again
// (RequireModeratorNow), so a revoked moderator stops at once.

// The moderation actions.
const (
	actionClaim             = "claim"
	actionRelease           = "release"
	actionBought            = "bought"
	actionLink              = "link"
	actionConfirmMatch      = "confirm_match"
	actionRejectMatch       = "reject_match"
	actionNotPossible       = "not_possible"
	actionRemove            = "remove"
	actionMerge             = "merge"
	actionDismissComplaints = "dismiss_complaints"
)

// The two tabs of the moderation list: the queue and the history.
const (
	moderationOpen   = "open"
	moderationClosed = "closed"
)

// moderationAction is the body of POST /:id/action; each action reads its
// own fields.
type moderationAction struct {
	Action  string `json:"action"`
	BookID  int64  `json:"book_id"`
	Source  string `json:"source"`
	MatchID int64  `json:"match_id"`
	Class   string `json:"class"`
	Text    string `json:"text"`
	Into    string `json:"into"`
	Force   bool   `json:"force"`
}

// moderationPeople reads the logins of the filers and claimers of reqs.
func (h *RequestsAPI) moderationPeople(ctx context.Context, reqs []models.Request,
	more ...int64) (map[int64]string, error) {
	ids := append([]int64(nil), more...)
	for i := range reqs {
		for _, id := range []*int64{reqs[i].FilerID, reqs[i].ClaimedBy} {
			if id != nil {
				ids = append(ids, *id)
			}
		}
	}
	return database.Usernames(ctx, h.db, ids)
}

func moderationUser(id *int64, names map[int64]string) *models.ModerationUser {
	if id == nil {
		return nil
	}
	return &models.ModerationUser{ID: *id, Username: names[*id]}
}

// moderationView is the list's part of a moderator's view: the public
// fields, the people, the counts and the close.
func moderationView(r *models.Request, names map[int64]string, pending int,
	targets map[int64]uuid.UUID) models.ModerationRequestView {
	v := models.ModerationRequestView{PublicRequestView: publicView(r, false, targets), Lang: r.Lang,
		Filer: moderationUser(r.FilerID, names), ClaimedBy: moderationUser(r.ClaimedBy, names),
		ClaimedAt: r.ClaimedAt, BoughtAt: r.BoughtAt, CreatedAt: r.CreatedAt, OpenComplaints: r.OpenComplaints,
		PendingMatches: pending, ReasonText: r.ReasonText, DecidedBy: r.DecidedByName}
	if r.ReasonClass != nil {
		class := string(*r.ReasonClass)
		v.ReasonClass = &class
	}
	// A moderator sees the book and the close of every closed request, not
	// only of an appeared one.
	v.BookID, v.Source, v.ClosedAt, v.VotersAtClose = r.BookID, r.Source, r.ClosedAt, r.VotersAtClose
	return v
}

// moderationList is the moderators' queue (open) or history (closed).
func (h *RequestsAPI) moderationList(c *gin.Context) {
	ctx := c.Request.Context()
	open := c.DefaultQuery("state", moderationOpen) != moderationClosed
	reqs, err := database.ListModerationRequests(ctx, h.db, open, pageOf(c))
	if err != nil {
		requestError(c, err)
		return
	}
	counts, err := database.CountModerationRequests(ctx, h.db)
	if err != nil {
		requestError(c, err)
		return
	}
	names, err := h.moderationPeople(ctx, reqs)
	if err != nil {
		requestError(c, err)
		return
	}
	ids := make([]int64, 0, len(reqs))
	ptrs := make([]*models.Request, 0, len(reqs))
	for i := range reqs {
		ids = append(ids, reqs[i].ID)
		ptrs = append(ptrs, &reqs[i])
	}
	pending, err := database.PendingMatchCounts(ctx, h.db, ids)
	if err != nil {
		requestError(c, err)
		return
	}
	targets, err := h.mergeTargets(ctx, ptrs...)
	if err != nil {
		requestError(c, err)
		return
	}
	views := make([]models.ModerationRequestView, 0, len(reqs))
	for i := range reqs {
		views = append(views, moderationView(&reqs[i], names, pending[reqs[i].ID], targets))
	}
	c.JSON(http.StatusOK, gin.H{jsonKeyItems: views, jsonKeyCounts: gin.H{moderationOpen: counts.Open, moderationClosed: counts.Closed,
		"queue": counts.Queue}})
}

// moderationDetail is everything a moderator sees of one request.
func (h *RequestsAPI) moderationDetail(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	view, err := h.moderationDetailView(c.Request.Context(), id)
	if err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func (h *RequestsAPI) moderationDetailView(ctx context.Context, id uuid.UUID) (*models.ModerationRequestView, error) {
	d, err := database.GetRequestForModeration(ctx, h.db, id)
	if err != nil {
		return nil, err
	}
	var complainers []int64
	for _, cm := range d.Complaints {
		complainers = append(complainers, cm.UserID)
	}
	names, err := h.moderationPeople(ctx, []models.Request{d.Request}, complainers...)
	if err != nil {
		return nil, err
	}
	pending := 0
	books := make([]int64, 0, len(d.Matches))
	for _, m := range d.Matches {
		books = append(books, m.BookID)
		if m.State == models.MatchPending {
			pending++
		}
	}
	targets, err := h.mergeTargets(ctx, &d.Request)
	if err != nil {
		return nil, err
	}
	v := moderationView(&d.Request, names, pending, targets)
	v.Votes = voteViews(d.Votes)
	if v.Matches, err = h.matchViews(ctx, d.Matches, books); err != nil {
		return nil, err
	}
	for _, cm := range d.Complaints {
		v.Complaints = append(v.Complaints, models.ModerationComplaintView{Username: names[cm.UserID], Note: cm.Note,
			At: cm.CreatedAt, Resolved: cm.ResolvedAt != nil})
	}
	if v.Uploads, err = h.uploadViews(ctx, d.Uploads); err != nil {
		return nil, err
	}
	for _, e := range d.Events {
		ev := models.ModerationEventView{Actor: e.ActorName, Action: e.Action, At: e.At}
		if len(e.Detail) > 0 {
			if err := json.Unmarshal(e.Detail, &ev.Detail); err != nil {
				logging.Warnf("book requests: event %d has an unreadable detail: %v", e.ID, err)
			}
		}
		v.Events = append(v.Events, ev)
	}
	return &v, nil
}

func voteViews(votes []database.ModerationVote) []models.ModerationVoteView {
	out := make([]models.ModerationVoteView, 0, len(votes))
	for _, vt := range votes {
		out = append(out, models.ModerationVoteView{UserID: vt.UserID, Username: vt.Username, Link: vt.Link,
			Comment: vt.Comment, At: vt.CreatedAt})
	}
	return out
}

func (h *RequestsAPI) matchViews(ctx context.Context, matches []models.RequestMatch,
	books []int64) ([]models.ModerationMatchView, error) {
	found, err := database.ProposedBooks(ctx, h.db, books)
	if err != nil {
		return nil, err
	}
	out := make([]models.ModerationMatchView, 0, len(matches))
	for _, m := range matches {
		mv := models.ModerationMatchView{ID: m.ID, BookID: m.BookID, Verdict: m.Verdict, State: m.State}
		if b, ok := found[m.BookID]; ok {
			added := b.Added
			mv.Title, mv.Authors, mv.Lang, mv.Added = b.Title, b.Authors, b.Lang, &added
		}
		out = append(out, mv)
	}
	return out, nil
}

func (h *RequestsAPI) uploadViews(ctx context.Context, links []models.RequestUploadLink) ([]models.ModerationUploadView, error) {
	ids := make([]int64, 0, len(links))
	for _, l := range links {
		ids = append(ids, l.UploadID)
	}
	refs, err := database.UploadRefs(ctx, h.db, ids)
	if err != nil {
		return nil, err
	}
	out := make([]models.ModerationUploadView, 0, len(links))
	for _, l := range links {
		if ref, ok := refs[l.UploadID]; ok {
			out = append(out, models.ModerationUploadView{UploadID: ref.PublicID, Status: ref.Status})
		}
	}
	return out, nil
}

// moderationAction runs one decision. The answer is the request as it is
// after it, or the reason it did not happen.
func (h *RequestsAPI) moderationAction(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	var a moderationAction
	if err := c.ShouldBindJSON(&a); err != nil {
		abortCode(c, http.StatusBadRequest, codeInvalid)
		return
	}
	ctx := c.Request.Context()
	hits, err := h.act(ctx, id, c.GetInt64("user_id"), &a)
	switch {
	case errors.Is(err, database.ErrLooksPresent):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{jsonKeyError: codeLooksPresent, jsonKeyCatalog: catalogViews(hits)})
		return
	case errors.Is(err, errBadAction):
		abortCode(c, http.StatusUnprocessableEntity, codeBadAction)
		return
	case errors.Is(err, errTextRequired):
		abortCode(c, http.StatusUnprocessableEntity, codeTextRequired)
		return
	case err != nil:
		requestError(c, err)
		return
	}
	view, err := h.moderationDetailView(ctx, id)
	if err != nil {
		requestError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

var (
	errBadAction    = errors.New("unknown moderation action")
	errTextRequired = errors.New("the reason class other needs a text")
)

// act dispatches one action to its guarded transition.
func (h *RequestsAPI) act(ctx context.Context, id uuid.UUID, moderator int64,
	a *moderationAction) ([]database.CatalogHit, error) {
	switch a.Action {
	case actionClaim:
		return nil, database.Claim(ctx, h.db, id, moderator)
	case actionRelease:
		return nil, database.Release(ctx, h.db, id, moderator)
	case actionBought:
		return h.bought(ctx, id, moderator, a.Force)
	case actionLink:
		return nil, database.LinkBook(ctx, h.db, id, moderator, a.BookID, models.RequestSource(a.Source))
	case actionConfirmMatch, actionRejectMatch:
		return nil, h.decideMatch(ctx, id, moderator, a)
	case actionNotPossible, actionRemove:
		return nil, h.close(ctx, id, moderator, a)
	case actionMerge:
		into, err := uuid.Parse(a.Into)
		if err != nil {
			return nil, database.ErrInvalidRequest
		}
		return nil, database.Merge(ctx, h.db, id, moderator, into)
	case actionDismissComplaints:
		return nil, database.DismissComplaints(ctx, h.db, id, moderator)
	}
	return nil, errBadAction
}

// decideMatch confirms or rejects one of the request's own proposals.
func (h *RequestsAPI) decideMatch(ctx context.Context, id uuid.UUID, moderator int64, a *moderationAction) error {
	if err := h.ownMatch(ctx, id, a.MatchID); err != nil {
		return err
	}
	if a.Action == actionConfirmMatch {
		return database.ConfirmMatch(ctx, h.db, a.MatchID, moderator)
	}
	return database.RejectMatch(ctx, h.db, a.MatchID, moderator)
}

// close is «Не получится» or «Снять»: the class other needs a text.
func (h *RequestsAPI) close(ctx context.Context, id uuid.UUID, moderator int64, a *moderationAction) error {
	class := models.RequestReasonClass(a.Class)
	text, err := requesttext.Note(a.Text, maxReasonRunes)
	if err != nil {
		return database.ErrInvalidRequest
	}
	if class == models.ReasonOther && text == "" {
		return errTextRequired
	}
	if a.Action == actionNotPossible {
		return database.NotPossible(ctx, h.db, id, moderator, class, text)
	}
	return database.Remove(ctx, h.db, id, moderator, class, text)
}

// bought is «Купили». The recheck reads the catalog on the pool, before and
// outside the transition's transaction.
func (h *RequestsAPI) bought(ctx context.Context, id uuid.UUID, moderator int64, force bool) ([]database.CatalogHit, error) {
	req, err := database.GetRequestByPublicID(ctx, h.db, id)
	if err != nil {
		return nil, err
	}
	recheck := func() ([]database.CatalogHit, error) {
		return database.RequestCatalogCandidates(ctx, h.db, req.Title, requestmatch.Persons(req.Author), req.Lang,
			catalogHitLimit)
	}
	return database.MarkBought(ctx, h.db, id, moderator, force, recheck)
}

// ownMatch refuses a proposal of another request: the route names the
// request, and a decision on another one through it is an unknown proposal.
func (h *RequestsAPI) ownMatch(ctx context.Context, id uuid.UUID, matchID int64) error {
	owner, err := database.RequestOfMatch(ctx, h.db, matchID)
	if err != nil {
		return err
	}
	if owner != id {
		return database.ErrRequestNotFound
	}
	return nil
}
