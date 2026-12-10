package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"gopds-api/config"
	"gopds-api/internal/requestmatch"
	"gopds-api/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fileRequest writes an open request straight into the table, as the
// filing would leave it.
func (e *uploadsEnv) fileRequest(title, author string, voters int) *models.Request {
	e.t.Helper()
	key, ok := requestmatch.TitleKey(title)
	require.True(e.t, ok, "a title key for %q", title)
	req := &models.Request{}
	_, err := e.db.QueryOne(req, `INSERT INTO book_request (title, author, lang, title_key, search_text, status, voters)
		VALUES (?, ?, 'ru', ?, ?, 'waiting', ?) RETURNING *`, title, author, key, title, voters)
	require.NoError(e.t, err)
	return req
}

// The upload's detail tells the moderator which request the file answers,
// and which open ones it looks like, while requests are open to them; with
// requests off the field is not there at all.
func TestModerationDetailRequests(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	up := e.seed(owner, models.UploadPending)
	linked := e.fileRequest("Мастер и Маргарита (полная версия)", "Михаил Булгаков", 3)
	_, err := e.db.Exec(`INSERT INTO book_request_upload (upload_id, request_id, user_id) VALUES (?, ?, ?)`,
		up.ID, linked.ID, owner)
	require.NoError(t, err)
	similar := e.fileRequest("Мастер и Маргарита", "Булгаков", 2)
	e.fileRequest("Белая гвардия", "Булгаков", 5)

	detail := func() (models.ModeratorUploadView, string) {
		got := e.do(http.MethodGet, "/api/moderation/uploads/"+up.PublicID.String(), actor{id: mod, moderator: true},
			nil, nil)
		require.Equal(t, http.StatusOK, got.status, string(got.body))
		var v models.ModeratorUploadView
		require.NoError(t, json.Unmarshal(got.body, &v))
		return v, string(got.body)
	}

	// Off by default: no field, not even an empty one.
	_, body := detail()
	assert.NotContains(t, body, `"requests"`)

	e.h.WithRequests(&config.RequestsConfig{Audience: config.RequestsAudienceModerators})
	v, _ := detail()
	require.NotNil(t, v.Requests)
	require.NotNil(t, v.Requests.Linked)
	assert.Equal(t, linked.PublicID, v.Requests.Linked.ID)
	assert.Equal(t, "Мастер и Маргарита (полная версия)", v.Requests.Linked.Title)
	assert.Equal(t, 3, v.Requests.Linked.Voters)
	require.Len(t, v.Requests.Similar, 1)
	assert.Equal(t, similar.PublicID, v.Requests.Similar[0].ID)
	assert.Equal(t, 2, v.Requests.Similar[0].Voters)

	// Nothing linked and nothing alike: an empty block, not a missing one.
	other := e.seed(owner, models.UploadPending)
	_, err = e.db.Exec(`UPDATE book_upload SET final_meta = jsonb_set(coalesce(final_meta, extracted_meta), '{title}', '"Записки юного врача"')
		WHERE id = ?`, other.ID)
	require.NoError(t, err)
	got := e.do(http.MethodGet, "/api/moderation/uploads/"+other.PublicID.String(), actor{id: mod, moderator: true},
		nil, nil)
	require.Equal(t, http.StatusOK, got.status, string(got.body))
	assert.Contains(t, string(got.body), `"requests":{"linked":null,"similar":[]}`)

	// Requests switched off again: the field goes with them.
	e.h.WithRequests(&config.RequestsConfig{Audience: config.RequestsAudienceOff})
	_, body = detail()
	assert.NotContains(t, body, `"requests"`)
}
