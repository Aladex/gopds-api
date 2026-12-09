package middlewares

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"time"
)

// The daily limit on new book requests: at most limit creates by one reader in
// any 24 hours. A vote is not a create, and a create the database refuses or
// turns into a vote is given back.
const (
	requestDayWindow = 24 * time.Hour

	// One sorted set per reader: a member per counted create, scored with
	// its time in milliseconds.
	keyPrefixRequestCreates = "request_rl:new:"
)

// ReserveRequestCreate counts one new request for userID, or refuses it with
// how long until a slot frees. It runs the activation limiter's script with
// the minute window empty, so only the day counts, by score and never by the
// key's lifetime. member identifies the counted create for
// ReleaseRequestCreate; it is empty when refused. A store error is
// ErrRateLimitUnavailable with nothing recorded.
func ReserveRequestCreate(userID int64, limit int) (v ActivationVerdict, member string, err error) {
	if rateLimitRedis == nil {
		return ActivationVerdict{}, "", ErrRateLimitUnavailable
	}
	key := keyPrefixRequestCreates + strconv.FormatInt(userID, 10)
	now := requestNow().UnixMilli()
	ms := func(v int64) string { return strconv.FormatInt(v, 10) }
	member = ms(now) + "-" + rand.Text()
	res, err := reserveScript.Run(rateLimitRedis, []string{key},
		ms(now),
		ms(now-requestDayWindow.Milliseconds()),
		// The minute window starts at now: nothing scored after now exists,
		// so the minute limit never answers.
		ms(now),
		ms(requestDayWindow.Milliseconds()),
		limit,
		member,
	).Result()
	if err != nil {
		return ActivationVerdict{}, "", fmt.Errorf("%w: %v", ErrRateLimitUnavailable, err)
	}
	reply, ok := res.([]interface{})
	if !ok || len(reply) != 2 {
		return ActivationVerdict{}, "", fmt.Errorf("%w: unexpected reply %v", ErrRateLimitUnavailable, res)
	}
	if l, _ := reply[0].(string); l != "" {
		retryMs, _ := reply[1].(int64)
		return ActivationVerdict{Limit: l, RetryAfter: ceilSeconds(retryMs)}, "", nil
	}
	return ActivationVerdict{}, member, nil
}

// ReleaseRequestCreate gives a counted create back: the database refused it
// (ErrOpenLimit) or it joined an existing request. Best effort; a failure
// leaves the slot used until it leaves the window.
func ReleaseRequestCreate(userID int64, member string) {
	if rateLimitRedis == nil || member == "" {
		return
	}
	_ = rateLimitRedis.ZRem(keyPrefixRequestCreates+strconv.FormatInt(userID, 10), member).Err()
}

// requestNow is the request limiter's clock.
var requestNow = time.Now

// SetRequestClock replaces the request limiter's clock and returns a function
// that restores the previous one. For tests.
func SetRequestClock(now func() time.Time) (restore func()) {
	previous := requestNow
	requestNow = now
	return func() { requestNow = previous }
}
