package middlewares

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/go-redis/redis"
	"github.com/stretchr/testify/require"
)

// limiterWorld is the real limiter on a miniredis store, with one fake clock
// moving both the limiter's "now" and the store's TTLs.
type limiterWorld struct {
	store  *miniredis.Miniredis
	client *redis.Client
	now    time.Time
}

func (w *limiterWorld) advance(d time.Duration) {
	w.now = w.now.Add(d)
	w.store.FastForward(d)
}

func useLimiterStore(t *testing.T) *limiterWorld {
	t.Helper()
	store, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: store.Addr()})
	w := &limiterWorld{store: store, client: client, now: time.Now()}
	SetRateLimitRedis(client)
	restore := SetActivationClock(func() time.Time { return w.now })
	t.Cleanup(func() {
		restore()
		SetRateLimitRedis(nil)
		_ = client.Close()
		store.Close()
	})
	return w
}

// state is everything the store holds, values and TTLs, so a test can tell
// whether a call changed anything at all.
func (w *limiterWorld) state() string {
	keys := w.store.Keys()
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(w.store.Dump())
	for _, k := range keys {
		fmt.Fprintf(&b, "ttl %s=%v\n", k, w.store.TTL(k))
	}
	return b.String()
}

func reserve(t *testing.T, account string) ActivationVerdict {
	t.Helper()
	v, err := ReserveActivationEmail(account)
	require.NoError(t, err)
	return v
}

// Presses refused by the minute limit send nothing, so they do not use up
// the day's five.
func TestRefusedActivationEmailsDoNotCountTowardTheDay(t *testing.T) {
	w := useLimiterStore(t)

	require.True(t, reserve(t, "Reader").Allowed())
	for i := 0; i < 10; i++ {
		require.Equal(t, ActivationLimitMinute, reserve(t, "reader").Limit)
	}

	for i := 0; i < 4; i++ {
		w.advance(61 * time.Second)
		require.True(t, reserve(t, "reader").Allowed(), "email %d", i+2)
	}

	w.advance(61 * time.Second)
	require.Equal(t, ActivationLimitDay, reserve(t, "reader").Limit)
}

// At most five in any 24 hours, not five per day counted from the first
// email: one send, four just before the first one's day is over, and then a
// try every minute across that boundary.
func TestActivationDayLimitIsARollingWindow(t *testing.T) {
	w := useLimiterStore(t)
	start := w.now

	var allowed []time.Duration
	try := func() {
		if reserve(t, "reader").Allowed() {
			allowed = append(allowed, w.now.Sub(start))
		}
	}

	try()
	w.advance(23*time.Hour + 56*time.Minute)
	for i := 0; i < 9; i++ { // 23h56 .. 24h04
		try()
		w.advance(time.Minute)
	}

	// The first send leaves the window at exactly 24h00, which frees one slot
	// and no more.
	require.Equal(t, []time.Duration{
		0,
		23*time.Hour + 56*time.Minute,
		23*time.Hour + 57*time.Minute,
		23*time.Hour + 58*time.Minute,
		23*time.Hour + 59*time.Minute,
		24 * time.Hour,
	}, allowed)
	for _, end := range allowed {
		inWindow := 0
		for _, at := range allowed {
			if at > end-24*time.Hour && at <= end {
				inWindow++
			}
		}
		require.LessOrEqual(t, inWindow, 5, "window ending at %v", end)
	}
}

// The day refusal says when the oldest send in the window leaves it.
func TestActivationDayRefusalWaitsForTheOldestSend(t *testing.T) {
	w := useLimiterStore(t)

	for i := 0; i < 5; i++ {
		require.True(t, reserve(t, "reader").Allowed())
		w.advance(10 * time.Minute)
	}
	// The oldest send was 50 minutes ago.
	v := reserve(t, "reader")

	require.Equal(t, ActivationLimitDay, v.Limit)
	require.Equal(t, int((24*time.Hour - 50*time.Minute).Seconds()), v.RetryAfter)
}

// A store left holding five sends under a key with no TTL, which an earlier
// failure could leave behind, holds the account for no longer than a day
// after those sends; the next counted send arms the TTL again.
func TestActivationKeyWithoutTTLHealsAfterADay(t *testing.T) {
	w := useLimiterStore(t)
	key := keyPrefixActivationSends + "reader"
	for i := 5; i >= 1; i-- {
		at := w.now.Add(-time.Duration(i) * time.Minute)
		_, err := w.store.ZAdd(key, float64(at.UnixMilli()), fmt.Sprintf("seed-%d", i))
		require.NoError(t, err)
	}
	require.Zero(t, w.store.TTL(key))

	require.Equal(t, ActivationLimitDay, reserve(t, "reader").Limit)

	w.advance(24 * time.Hour)
	require.True(t, reserve(t, "reader").Allowed())
	require.Equal(t, 24*time.Hour, w.store.TTL(key))
	members, err := w.store.ZMembers(key)
	require.NoError(t, err)
	require.Len(t, members, 1, "the stale sends are gone")
}

// failInsideScript makes the store refuse the first command named cmd that a
// script runs, once, the way a Redis ACL denying it would. It reports how
// many times the failure was injected.
func failInsideScript(w *limiterWorld, cmd string) *int {
	hits := 0
	w.store.Server().SetPreHook(func(peer *server.Peer, name string, _ ...string) bool {
		if name == cmd && hits == 0 {
			hits++
			peer.WriteError("NOPERM injected: " + cmd + " denied")
			return true
		}
		return false
	})
	return &hits
}

// A command failing inside the script after the send was recorded must take
// the send back: the caller answers 503 and mails nothing, so nothing may be
// counted. Checked both on an empty account and on one with an earlier send.
func TestActivationFailureInsideTheScriptLeavesNoTrace(t *testing.T) {
	for _, tc := range []struct {
		cmd     string
		earlier bool
	}{{"PEXPIRE", false}, {"PEXPIRE", true}, {"ZADD", false}, {"ZADD", true}} {
		cmd, earlier := tc.cmd, tc.earlier
		t.Run(fmt.Sprintf("%s fails, earlier send %v", cmd, earlier), func(t *testing.T) {
			w := useLimiterStore(t)
			if earlier {
				require.True(t, reserve(t, "reader").Allowed())
				w.advance(61 * time.Second)
			}
			before := w.state()

			hits := failInsideScript(w, cmd)
			_, err := ReserveActivationEmail("reader")
			w.store.Server().SetPreHook(nil)

			require.Equal(t, 1, *hits, "the injected failure was never reached")
			require.Error(t, err)
			require.Equal(t, before, w.state())
			require.True(t, reserve(t, "reader").Allowed())
		})
	}
}

// Pruning comes after the send is recorded and armed, and only saves space:
// if it fails, the send stands, and the stale sends still do not count.
func TestActivationFailedPruneStillSends(t *testing.T) {
	w := useLimiterStore(t)
	require.True(t, reserve(t, "reader").Allowed())
	w.advance(25 * time.Hour)

	hits := failInsideScript(w, "ZREMRANGEBYSCORE")
	v, err := ReserveActivationEmail("reader")
	w.store.Server().SetPreHook(nil)

	require.Equal(t, 1, *hits, "the injected failure was never reached")
	require.NoError(t, err)
	require.True(t, v.Allowed())
	require.Equal(t, 24*time.Hour, w.store.TTL(keyPrefixActivationSends+"reader"))
}

// The old failure the first review reproduced, at the script's own expiry: a
// failed expiry cannot lock the account, then or a day later.
func TestActivationFailedExpiryCannotLockTheAccount(t *testing.T) {
	w := useLimiterStore(t)
	hits := failInsideScript(w, "PEXPIRE")

	for i := 0; i < 5; i++ {
		_, _ = ReserveActivationEmail("reader")
		w.advance(61 * time.Second)
	}
	w.store.Server().SetPreHook(nil)
	require.Equal(t, 1, *hits, "the injected failure was never reached")
	w.advance(48 * time.Hour)

	require.True(t, reserve(t, "reader").Allowed())
}

// A refused request, for either limit, leaves the store exactly as it was.
func TestActivationRefusalsChangeNothing(t *testing.T) {
	w := useLimiterStore(t)

	require.True(t, reserve(t, "reader").Allowed())
	w.advance(10 * time.Second)
	before := w.state()
	require.Equal(t, ActivationLimitMinute, reserve(t, "reader").Limit)
	require.Equal(t, before, w.state())

	for i := 0; i < 4; i++ {
		w.advance(61 * time.Second)
		require.True(t, reserve(t, "reader").Allowed())
	}
	w.advance(61 * time.Second)
	before = w.state()
	require.Equal(t, ActivationLimitDay, reserve(t, "reader").Limit)
	require.Equal(t, before, w.state())
}

// A store that fails answers with an error, and the failed call leaves
// nothing behind: the next one, with the store back, is allowed.
func TestActivationStoreErrorIsAnErrorAndLeavesNothing(t *testing.T) {
	w := useLimiterStore(t)
	before := w.state()

	w.store.SetError("injected: store down")
	_, err := ReserveActivationEmail("reader")
	require.Error(t, err)
	w.store.SetError("")

	require.Equal(t, before, w.state())
	require.True(t, reserve(t, "reader").Allowed())
}

// Without a store nothing is counted, so nothing is sent.
func TestActivationLimiterFailsClosedWithoutAStore(t *testing.T) {
	SetRateLimitRedis(nil)

	_, err := ReserveActivationEmail("reader")

	require.ErrorIs(t, err, ErrRateLimitUnavailable)
}
