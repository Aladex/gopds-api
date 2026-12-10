package middlewares

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// useUploadSlots is the slot limiter on a miniredis store, with the
// activation tests' fake clock driving both.
func useUploadSlots(t *testing.T) *limiterWorld {
	t.Helper()
	w := useLimiterStore(t)
	restore := SetUploadSlotClock(func() time.Time { return w.now })
	t.Cleanup(restore)
	return w
}

func reserveSlot(t *testing.T, user int64, global int) (slot *UploadSlot, verdict string) {
	t.Helper()
	slot, verdict, err := ReserveUploadSlot(user, global)
	require.NoError(t, err)
	if verdict != "" {
		require.Nil(t, slot)
	}
	return slot, verdict
}

// One upload in flight per user: a second is busy until the first releases.
func TestUploadSlotOnePerUser(t *testing.T) {
	useUploadSlots(t)
	first, verdict := reserveSlot(t, 1, 4)
	require.Empty(t, verdict)
	_, verdict = reserveSlot(t, 1, 4)
	require.Equal(t, UploadSlotBusy, verdict)
	_, verdict = reserveSlot(t, 2, 4)
	require.Empty(t, verdict, "another user is not held up")
	require.NoError(t, first.Release(false))
	_, verdict = reserveSlot(t, 1, 4)
	require.Empty(t, verdict)
}

// The global limit counts uploads in flight across users.
func TestUploadSlotGlobalLimit(t *testing.T) {
	useUploadSlots(t)
	a, verdict := reserveSlot(t, 1, 2)
	require.Empty(t, verdict)
	_, verdict = reserveSlot(t, 2, 2)
	require.Empty(t, verdict)
	_, verdict = reserveSlot(t, 3, 2)
	require.Equal(t, UploadSlotIntakeBusy, verdict)
	require.NoError(t, a.Release(false))
	_, verdict = reserveSlot(t, 3, 2)
	require.Empty(t, verdict)
}

// A slot a crashed process never released frees itself after ten minutes,
// for the user and globally.
func TestUploadSlotExpires(t *testing.T) {
	w := useUploadSlots(t)
	_, verdict := reserveSlot(t, 1, 1)
	require.Empty(t, verdict)
	w.advance(9 * time.Minute)
	_, verdict = reserveSlot(t, 1, 1)
	require.Equal(t, UploadSlotBusy, verdict)
	w.advance(2 * time.Minute)
	_, verdict = reserveSlot(t, 1, 1)
	require.Empty(t, verdict)
}

// Ten failed or aborted uploads in an hour stop a user's uploads until the
// oldest of them is an hour old; successful ones do not count.
func TestUploadSlotAbuseBudget(t *testing.T) {
	w := useUploadSlots(t)
	for range 5 {
		slot, verdict := reserveSlot(t, 1, 4)
		require.Empty(t, verdict)
		require.NoError(t, slot.Release(false))
	}
	for range 10 {
		slot, verdict := reserveSlot(t, 1, 4)
		require.Empty(t, verdict)
		require.NoError(t, slot.Release(true))
		w.advance(time.Minute)
	}
	_, verdict := reserveSlot(t, 1, 4)
	require.Equal(t, UploadSlotAbuse, verdict)
	_, verdict = reserveSlot(t, 2, 4)
	require.Empty(t, verdict, "another user is not held up")
	w.advance(51 * time.Minute)
	_, verdict = reserveSlot(t, 1, 4)
	require.Empty(t, verdict)
}

// A late release of an expired slot does not free the slot that replaced
// it.
func TestUploadSlotStaleReleaseKeepsTheNewSlot(t *testing.T) {
	w := useUploadSlots(t)
	old, verdict := reserveSlot(t, 1, 4)
	require.Empty(t, verdict)
	w.advance(11 * time.Minute)
	_, verdict = reserveSlot(t, 1, 4)
	require.Empty(t, verdict)
	require.NoError(t, old.Release(false))
	_, verdict = reserveSlot(t, 1, 4)
	require.Equal(t, UploadSlotBusy, verdict)
}

// Without a store, or with one that fails, nothing is admitted.
func TestUploadSlotFailsClosed(t *testing.T) {
	w := useUploadSlots(t)
	w.store.Close()
	_, _, err := ReserveUploadSlot(1, 4)
	require.Error(t, err)
	SetRateLimitRedis(nil)
	_, _, err = ReserveUploadSlot(1, 4)
	require.ErrorIs(t, err, ErrRateLimitUnavailable)
}
