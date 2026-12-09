package database

import (
	"testing"

	"gopds-api/models"
)

// The admin's user form is the only way to grant or revoke the moderator
// flag: its update must carry the flag in both directions.
func TestAdminUpdateCarriesTheModeratorFlag(t *testing.T) {
	for _, want := range []bool{true, false} {
		stored := models.User{ID: 4, Login: "reader", IsModerator: !want}
		got := updateUserDetails(stored, models.User{Login: "reader", IsModerator: want})
		if got.IsModerator != want {
			t.Errorf("the admin set is_moderator=%v, the update holds %v", want, got.IsModerator)
		}
	}
}
