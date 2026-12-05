package middlewares

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-redis/redis"
)

// Per-account limits on activation emails. They sit behind the per-IP login
// limiter and count what was actually sent to one mailbox, wherever the
// requests came from: at most one a minute and five in any 24 hours.
const (
	activationMinuteWindow = time.Minute
	activationDayWindow    = 24 * time.Hour
	activationDayLimit     = 5

	// One sorted set per account: a member per counted send, scored with its
	// time in milliseconds.
	keyPrefixActivationSends = "activation_rl:sends:"
)

// Which limit refused an activation email.
const (
	ActivationLimitMinute = "minute"
	ActivationLimitDay    = "day"
)

// ErrRateLimitUnavailable means the limiter has no store to count in. An
// email is not sent uncounted.
var ErrRateLimitUnavailable = errors.New("rate limit store unavailable")

// ActivationVerdict is the limiter's answer: an empty Limit means the email
// may go, otherwise RetryAfter says how many seconds until it may.
type ActivationVerdict struct {
	Limit      string
	RetryAfter int
}

// Allowed reports whether the email may be sent.
func (v ActivationVerdict) Allowed() bool { return v.Limit == "" }

// reserveScript decides and records one activation email in a single atomic
// step, so no failure can leave half a reservation behind.
//
// Both windows are counted by score, never by key lifetime: a send older than
// the window does not count, whatever TTL its key has or lacks. A refused
// request only reads. An allowed one adds its send, drops the sends that left
// the day window and sets the key to live a day past this send, which also
// repairs a key an earlier failure left without a TTL. A failure after the
// send was added takes it back out, so a reservation that errors leaves no
// trace.
//
// KEYS[1] the account's set.
// ARGV[1] now, ARGV[2] start of the day window, ARGV[3] start of the minute
// window (all ms, windows exclusive of their start), ARGV[4] the day window
// length (ms), ARGV[5] the day limit, ARGV[6] a unique member for this send.
// Returns {limit, retry_ms}; limit is "" when the send is recorded.
var reserveScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local dayFloor = '(' .. ARGV[2]
local minuteFloor = '(' .. ARGV[3]
local day = tonumber(ARGV[4])
local minute = now - tonumber(ARGV[3])
local limit = tonumber(ARGV[5])

if redis.call('ZCOUNT', key, dayFloor, '+inf') >= limit then
	local oldest = redis.call('ZRANGEBYSCORE', key, dayFloor, '+inf', 'WITHSCORES', 'LIMIT', 0, 1)
	return {'day', tonumber(oldest[2]) + day - now}
end

local latest = redis.call('ZREVRANGEBYSCORE', key, '+inf', minuteFloor, 'WITHSCORES', 'LIMIT', 0, 1)
if #latest > 0 then
	return {'minute', tonumber(latest[2]) + minute - now}
end

-- Lua does not roll back: a command that fails after the ZADD would leave
-- this send counted while the caller answers 503 and mails nothing. So every
-- write after the first is a pcall, and a failure takes the send back out
-- before the error is returned.
local function failed(reply)
	return type(reply) == 'table' and reply.err ~= nil
end

local added = redis.pcall('ZADD', key, ARGV[1], ARGV[6])
if failed(added) then
	return added
end
local armed = redis.pcall('PEXPIRE', key, ARGV[4])
if failed(armed) then
	redis.pcall('ZREM', key, ARGV[6])
	return armed
end
-- Last, and allowed to fail: a send older than the window is never counted,
-- so dropping it only saves space. It is also what heals a key that an earlier
-- failure left holding old sends.
redis.pcall('ZREMRANGEBYSCORE', key, '-inf', ARGV[2])
return {'', 0}
`)

// ReserveActivationEmail counts one activation email for account, or refuses
// it: one a minute, five in any 24 hours. A refused request changes nothing,
// and a store error, before or inside the script, is returned with nothing
// recorded.
func ReserveActivationEmail(account string) (ActivationVerdict, error) {
	if rateLimitRedis == nil {
		return ActivationVerdict{}, ErrRateLimitUnavailable
	}
	key := keyPrefixActivationSends + strings.ToLower(account)
	// The window runs on this process's clock, not Redis TIME, so the tests
	// can move it. That is sound while one backend replica writes these keys
	// (production runs replicas: 1); with several, skewed clocks would bend
	// the minute and the day, and the script should read TIME instead.
	now := activationNow().UnixMilli()
	ms := func(v int64) string { return strconv.FormatInt(v, 10) }

	res, err := reserveScript.Run(rateLimitRedis, []string{key},
		ms(now),
		ms(now-activationDayWindow.Milliseconds()),
		ms(now-activationMinuteWindow.Milliseconds()),
		ms(activationDayWindow.Milliseconds()),
		activationDayLimit,
		ms(now)+"-"+rand.Text(),
	).Result()
	if err != nil {
		return ActivationVerdict{}, err
	}

	reply, ok := res.([]interface{})
	if !ok || len(reply) != 2 {
		return ActivationVerdict{}, fmt.Errorf("activation limiter: unexpected reply %v", res)
	}
	limit, _ := reply[0].(string)
	if limit == "" {
		return ActivationVerdict{}, nil
	}
	retryMs, _ := reply[1].(int64)
	return ActivationVerdict{Limit: limit, RetryAfter: ceilSeconds(retryMs)}, nil
}

// ceilSeconds rounds a wait up to whole seconds, at least one.
func ceilSeconds(ms int64) int {
	secs := int((ms + 999) / 1000)
	if secs < 1 {
		return 1
	}
	return secs
}

// activationNow is the limiter's clock.
var activationNow = time.Now

// SetActivationClock replaces the limiter's clock and returns a function that
// restores the previous one. For tests, which move it by hand.
func SetActivationClock(now func() time.Time) (restore func()) {
	previous := activationNow
	activationNow = now
	return func() { activationNow = previous }
}
