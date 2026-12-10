package middlewares

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/go-redis/redis"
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

// The form's last check, per reader: the catalog books it showed. A create
// records an information pair only for a book its filer's last check showed,
// so a client cannot plant pairs for books it never saw.
const (
	keyPrefixRequestCheck = "request_check:"
	requestCheckTTL       = 30 * time.Minute
)

// RememberRequestCheck replaces the reader's last check with the books it
// showed, for half an hour.
func RememberRequestCheck(userID int64, bookIDs []int64) error {
	if rateLimitRedis == nil {
		return ErrRateLimitUnavailable
	}
	body, err := json.Marshal(bookIDs)
	if err != nil {
		return fmt.Errorf("encoding a request check: %w", err)
	}
	key := keyPrefixRequestCheck + strconv.FormatInt(userID, 10)
	if err := rateLimitRedis.Set(key, body, requestCheckTTL).Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrRateLimitUnavailable, err)
	}
	return nil
}

// LastRequestCheck is the books the reader's last check showed; none when it
// is older than half an hour.
func LastRequestCheck(userID int64) ([]int64, error) {
	if rateLimitRedis == nil {
		return nil, ErrRateLimitUnavailable
	}
	body, err := rateLimitRedis.Get(keyPrefixRequestCheck + strconv.FormatInt(userID, 10)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRateLimitUnavailable, err)
	}
	var ids []int64
	if err := json.Unmarshal(body, &ids); err != nil {
		return nil, fmt.Errorf("decoding a request check: %w", err)
	}
	return ids, nil
}
