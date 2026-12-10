package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"gopds-api/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// moderationPage is the list's answer.
type moderationPage struct {
	Uploads []models.ModeratorUploadView `json:"uploads"`
	HasMore bool                         `json:"has_more"`
}

func (e *uploadsEnv) moderationList(who actor, query string) moderationPage {
	e.t.Helper()
	got := e.do(http.MethodGet, "/api/moderation/uploads"+query, who, nil, nil)
	require.Equal(e.t, http.StatusOK, got.status, string(got.body))
	var page moderationPage
	require.NoError(e.t, json.Unmarshal(got.body, &page))
	return page
}

func (e *uploadsEnv) age(up *models.Upload, minutes int) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE book_upload SET created_at = now() - ? * interval '1 minute' WHERE id = ?`, minutes, up.ID)
	require.NoError(e.t, err)
}

// The queue lists pending uploads by default, oldest first, and any other
// status on request; a deleted uploader is null (an open upload of a deleted
// account is withdrawn, so only a decided one can be listed without one).
func TestModerationListOldestFirst(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	moderator := actor{id: mod, moderator: true}
	newest, oldest, middle := e.seed(owner, models.UploadPending), e.seed(owner, models.UploadPending),
		e.seed(owner, models.UploadPending)
	e.age(newest, 1)
	e.age(oldest, 30)
	e.age(middle, 10)
	failed := e.seed(0, models.UploadApprovalFailed)
	e.seed(owner, models.UploadDraft)

	page := e.moderationList(moderator, "")
	require.Len(t, page.Uploads, 3)
	assert.Equal(t, oldest.PublicID, page.Uploads[0].ID)
	assert.Equal(t, middle.PublicID, page.Uploads[1].ID)
	assert.Equal(t, newest.PublicID, page.Uploads[2].ID)
	require.NotNil(t, page.Uploads[0].Uploader)
	assert.Equal(t, "owner", page.Uploads[0].Uploader.Username)
	assert.Equal(t, owner, page.Uploads[0].Uploader.ID)
	assert.Nil(t, page.Uploads[0].Report, "the list leaves the report out")
	assert.False(t, page.HasMore)

	failedPage := e.moderationList(moderator, "?status=approval_failed")
	require.Len(t, failedPage.Uploads, 1)
	assert.Equal(t, failed.PublicID, failedPage.Uploads[0].ID)
	assert.True(t, failedPage.Uploads[0].CanRetry)
	assert.Nil(t, failedPage.Uploads[0].Uploader, "a deleted account")

	bad := e.do(http.MethodGet, "/api/moderation/uploads?status=nonsense", moderator, nil, nil)
	assert.Equal(t, http.StatusBadRequest, bad.status)
	reader := e.do(http.MethodGet, "/api/moderation/uploads", actor{id: owner}, nil, nil)
	assert.Equal(t, http.StatusNotFound, reader.status)
}

// The detail shows the moderator everything that becomes public, the three
// metadata sets, the report, the same-file note by its public id and the
// signature of a verdict.
func TestModerationDetail(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	first := e.seed(e.user("first", false), models.UploadDraft)
	up := e.seed(owner, models.UploadRejected)
	_, err := e.db.Exec(`UPDATE book_upload SET same_file_upload_id = ? WHERE id = ?`, first.ID, up.ID)
	require.NoError(t, err)
	got := e.do(http.MethodGet, "/api/moderation/uploads/"+up.PublicID.String(), actor{id: mod, moderator: true}, nil, nil)
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	var v models.ModeratorUploadView
	require.NoError(t, json.Unmarshal(got.body, &v))
	require.NotNil(t, v.SameFileUploadID)
	assert.Equal(t, first.PublicID, *v.SameFileUploadID)
	require.NotNil(t, v.ExtractedMeta)
	require.NotNil(t, v.FinalMeta)
	assert.Equal(t, "Мастер и Маргарита", v.FinalMeta.Title)
	assert.Contains(t, string(v.Report), "cover.svg")
	require.NotNil(t, v.DecidedByName)
	assert.Equal(t, "moderator", *v.DecidedByName)
	require.NotNil(t, v.DecisionReason)
	assert.Equal(t, "Плохой скан", *v.DecisionReason)
	assert.NotContains(t, string(got.body), "uploads/", "no storage names")
	missing := e.do(http.MethodGet, "/api/moderation/uploads/"+strings.Repeat("0", 8)+"-0000-0000-0000-000000000000",
		actor{id: mod, moderator: true}, nil, nil)
	assert.Equal(t, http.StatusNotFound, missing.status)
}

// The original is a download only, never something a browser renders.
func TestOriginalDownloadHeaders(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	up := e.seed(owner, models.UploadPending)
	path := "/api/moderation/uploads/" + up.PublicID.String() + "/original"
	got := e.do(http.MethodGet, path, actor{id: mod, moderator: true}, nil, nil)
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	assert.Equal(t, "the uploaded bytes", string(got.body))
	assert.Equal(t, "application/octet-stream", got.header.Get("Content-Type"))
	assert.Equal(t, `attachment; filename="upload-`+up.PublicID.String()+`.epub"`, got.header.Get("Content-Disposition"))
	assert.Equal(t, "nosniff", got.header.Get("X-Content-Type-Options"))
	assert.Equal(t, "sandbox; default-src 'none'", got.header.Get("Content-Security-Policy"))
	assert.Contains(t, got.header.Get("Cache-Control"), "no-store")

	assert.Equal(t, http.StatusNotFound, e.do(http.MethodGet, path, actor{id: owner}, nil, nil).status,
		"not even its uploader downloads the original")
	_, err := e.db.Exec(`UPDATE auth_user SET is_moderator = false WHERE id = ?`, mod)
	require.NoError(t, err)
	e.s3.Reset()
	assert.Equal(t, http.StatusNotFound, e.do(http.MethodGet, path, actor{id: mod, moderator: true}, nil, nil).status,
		"the token still says moderator, the database no longer does")
	assert.Zero(t, e.s3.Requests())
}

func (e *uploadsEnv) verdict(up *models.Upload, who actor, body map[string]any) response {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/moderation/uploads/"+up.PublicID.String()+"/verdict", who, body, nil)
}

func (e *uploadsEnv) mails(up *models.Upload) []string {
	e.t.Helper()
	var kinds []string
	_, err := e.db.Query(&kinds, `SELECT kind FROM book_upload_mail WHERE upload_id = ? ORDER BY id`, up.ID)
	require.NoError(e.t, err)
	return kinds
}

// A verdict asks the database whether the caller is still a moderator; a
// cleared flag is a 404 and the record stays as it was.
func TestVerdictRechecksRole(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	up := e.seed(owner, models.UploadPending)
	_, err := e.db.Exec(`UPDATE auth_user SET is_moderator = false WHERE id = ?`, mod)
	require.NoError(t, err)
	got := e.verdict(up, actor{id: mod, moderator: true}, map[string]any{"decision": "approve"})
	assert.Equal(t, http.StatusNotFound, got.status)
	fresh := e.reload(up)
	assert.Equal(t, models.UploadPending, fresh.Status)
	assert.Nil(t, fresh.DecidedAt)
}

// A rejection needs a reason of at most 1 000 characters, and queues its
// mail; approval records the moderator and moves to approving.
func TestRejectNeedsReason(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	moderator := actor{id: mod, moderator: true}
	up := e.seed(owner, models.UploadPending)
	for _, reason := range []string{"", "   ", strings.Repeat("я", 1001)} {
		got := e.verdict(up, moderator, map[string]any{"decision": "reject", "reason": reason})
		assert.Equal(t, http.StatusUnprocessableEntity, got.status, "reason of %d runes", len([]rune(reason)))
	}
	assert.Equal(t, models.UploadPending, e.reload(up).Status)
	assert.Empty(t, e.mails(up))

	got := e.verdict(up, moderator, map[string]any{"decision": "reject", "reason": strings.Repeat("я", 1000)})
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	fresh := e.reload(up)
	assert.Equal(t, models.UploadRejected, fresh.Status)
	require.NotNil(t, fresh.DecidedBy)
	assert.Equal(t, mod, *fresh.DecidedBy)
	assert.Equal(t, []string{"rejected"}, e.mails(up))

	approved := e.seed(owner, models.UploadPending)
	got = e.verdict(approved, moderator, map[string]any{"decision": "approve"})
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	fresh = e.reload(approved)
	assert.Equal(t, models.UploadApproving, fresh.Status)
	assert.Equal(t, fresh.SentSHA256, fresh.DecidedSHA256)
	assert.Equal(t, "approving", got.json(t)["status"])

	unknown := e.verdict(e.seed(owner, models.UploadPending), moderator, map[string]any{"decision": "publish"})
	assert.Equal(t, http.StatusUnprocessableEntity, unknown.status)
}

// Retry is for a failed publish only; approve and reject of a withdrawn
// upload lose to the withdrawal.
func TestVerdictOnWithdrawn(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	moderator := actor{id: mod, moderator: true}
	for _, body := range []map[string]any{{"decision": "approve"}, {"decision": "reject", "reason": "нет"},
		{"decision": "retry"}} {
		up := e.seed(owner, models.UploadWithdrawn)
		got := e.verdict(up, moderator, body)
		assert.Equal(t, http.StatusConflict, got.status, "%v", body)
		assert.Equal(t, models.UploadWithdrawn, e.reload(up).Status)
		assert.Empty(t, e.mails(up))
	}
	pending := e.seed(owner, models.UploadPending)
	assert.Equal(t, http.StatusConflict, e.verdict(pending, moderator, map[string]any{"decision": "retry"}).status)
	failed := e.seed(0, models.UploadApprovalFailed)
	got := e.verdict(failed, moderator, map[string]any{"decision": "retry"})
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	assert.Equal(t, models.UploadApproving, e.reload(failed).Status)
}

// A moderator's token opens no uploader route of someone else's upload.
func TestModeratorCannotEditOrWithdraw(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	for _, route := range ownerRoutes() {
		up := e.seed(owner, models.UploadDraft)
		got := e.do(route.method, route.path(up.PublicID.String()), actor{id: mod, moderator: true}, route.body,
			route.header)
		assert.Equal(t, http.StatusNotFound, got.status, route.name)
		fresh := e.reload(up)
		assert.Equal(t, models.UploadDraft, fresh.Status, route.name)
		assert.Nil(t, fresh.EditedMeta, route.name)
	}
}

// The verdict is a cookie-authenticated mutation: without the CSRF token it
// is refused and nothing is decided.
func TestVerdictNeedsCSRF(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	up := e.seed(owner, models.UploadPending)
	got := e.do(http.MethodPost, "/api/moderation/uploads/"+up.PublicID.String()+"/verdict",
		actor{id: mod, moderator: true}, map[string]any{"decision": "approve"}, map[string]string{"X-CSRF-Token": "forged"})
	assert.Equal(t, http.StatusForbidden, got.status)
	assert.Equal(t, models.UploadPending, e.reload(up).Status)
}
