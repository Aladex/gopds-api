package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"gopds-api/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The upload's detail names its genres as the catalog does: a code with a
// title gets it, while a code the catalog does not know, or knows without
// a title, is left for the page to show as itself.
func TestModerationDetailGenreTitles(t *testing.T) {
	e := newUploadsEnv(t)
	owner, mod := e.user("owner", false), e.user("moderator", true)
	up := e.seed(owner, models.UploadPending)
	_, err := e.db.Exec(`INSERT INTO opds_catalog_genre (genre, title) VALUES ('prose_rus_classic', 'Русская классика')`)
	require.NoError(t, err)
	// The sent version is the only one with the known code, so the lookup
	// has to read every version, not just the one the page leads with.
	_, err = e.db.Exec(`UPDATE book_upload SET
		edited_meta = jsonb_set(coalesce(edited_meta, extracted_meta), '{genres}', '["zz_not_a_genre"]'),
		final_meta = jsonb_set(coalesce(final_meta, extracted_meta), '{genres}', '["prose_rus_classic"]')
		WHERE id = ?`, up.ID)
	require.NoError(t, err)

	detail := func() (models.ModeratorUploadView, string) {
		got := e.do(http.MethodGet, "/api/moderation/uploads/"+up.PublicID.String(), actor{id: mod, moderator: true},
			nil, nil)
		require.Equal(t, http.StatusOK, got.status, string(got.body))
		var v models.ModeratorUploadView
		require.NoError(t, json.Unmarshal(got.body, &v))
		return v, string(got.body)
	}

	// The extracted "sf" has a row without a title, and the edited code is
	// unknown to the catalog.
	v, _ := detail()
	assert.Equal(t, map[string]string{"prose_rus_classic": "Русская классика"}, v.GenreTitles)

	_, err = e.db.Exec(`UPDATE opds_catalog_genre SET title = 'Фантастика' WHERE genre = 'sf'`)
	require.NoError(t, err)
	v, _ = detail()
	assert.Equal(t, map[string]string{"prose_rus_classic": "Русская классика", "sf": "Фантастика"}, v.GenreTitles)

	// No genres with a title: no field at all.
	_, err = e.db.Exec(`UPDATE opds_catalog_genre SET title = '' WHERE genre IN ('sf', 'prose_rus_classic')`)
	require.NoError(t, err)
	_, body := detail()
	assert.NotContains(t, body, `"genre_titles"`)
}
