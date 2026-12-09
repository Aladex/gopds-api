package middlewares

import (
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis"
	"github.com/stretchr/testify/require"
)

func useRequestLimiterStore(t *testing.T) *limiterWorld {
	t.Helper()
	w := useLimiterStore(t)
	restore := SetRequestClock(func() time.Time { return w.now })
	t.Cleanup(restore)
	return w
}

func reserveCreate(t *testing.T, user int64) (v ActivationVerdict, member string) {
	t.Helper()
	v, member, err := ReserveRequestCreate(user, 3)
	require.NoError(t, err)
	return v, member
}

// Three new requests a day; the fourth waits until the first leaves the
// window, counted by score and not by key lifetime.
func TestReserveRequestCreate(t *testing.T) {
	w := useRequestLimiterStore(t)
	for i := range 3 {
		v, member := reserveCreate(t, 7)
		require.True(t, v.Allowed(), "create %d", i+1)
		require.NotEmpty(t, member)
		w.advance(time.Minute)
	}
	v, member := reserveCreate(t, 7)
	require.False(t, v.Allowed())
	require.Empty(t, member)
	require.Equal(t, ActivationLimitDay, v.Limit)
	require.Greater(t, v.RetryAfter, 0)

	// Another reader is not held back, and creates come one after another
	// with no minute limit.
	for range 3 {
		other, _ := reserveCreate(t, 8)
		require.True(t, other.Allowed())
	}

	w.advance(24*time.Hour - 3*time.Minute + time.Second)
	v, _ = reserveCreate(t, 7)
	require.True(t, v.Allowed(), "after the first create left the day")
}

// The key's lifetime does not count: a key whose TTL was lost still holds
// the day's creates.
func TestReserveRequestCreateCountsByScore(t *testing.T) {
	w := useRequestLimiterStore(t)
	for range 3 {
		v, _ := reserveCreate(t, 9)
		require.True(t, v.Allowed())
	}
	require.NoError(t, w.client.Persist(keyPrefixRequestCreates+"9").Err())
	require.Equal(t, time.Duration(0), w.store.TTL(keyPrefixRequestCreates+"9"))
	w.advance(time.Hour)
	v, _ := reserveCreate(t, 9)
	require.False(t, v.Allowed())
}

func TestReleaseGivesBack(t *testing.T) {
	useRequestLimiterStore(t)
	var members []string
	for range 3 {
		v, member := reserveCreate(t, 11)
		require.True(t, v.Allowed())
		members = append(members, member)
	}
	v, _ := reserveCreate(t, 11)
	require.False(t, v.Allowed())
	ReleaseRequestCreate(11, members[1])
	v, _ = reserveCreate(t, 11)
	require.True(t, v.Allowed(), "a released create frees its slot")
	// Releasing a member twice, or one never given, takes nothing more.
	ReleaseRequestCreate(11, members[1])
	ReleaseRequestCreate(11, "not-a-member")
	v, _ = reserveCreate(t, 11)
	require.False(t, v.Allowed())
}

func TestReserveRequestCreateRedisDown(t *testing.T) {
	SetRateLimitRedis(nil)
	_, _, err := ReserveRequestCreate(1, 3)
	require.ErrorIs(t, err, ErrRateLimitUnavailable)

	store, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: store.Addr()})
	SetRateLimitRedis(client)
	t.Cleanup(func() {
		SetRateLimitRedis(nil)
		_ = client.Close()
	})
	store.Close()
	_, _, err = ReserveRequestCreate(1, 3)
	require.ErrorIs(t, err, ErrRateLimitUnavailable)
}
