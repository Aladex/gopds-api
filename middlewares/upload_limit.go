package middlewares

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"time"

	"github.com/go-redis/redis"
)

// Admission of upload bodies, before a byte of one is read: one upload in
// flight per user, at most a global number at once, and a budget of failed or
// aborted uploads per user and hour. A slot lives at most uploadSlotTTL, so a
// process that dies holding one cannot keep it.
const (
	uploadSlotTTL         = 10 * time.Minute
	uploadAbuseWindow     = time.Hour
	uploadAbuseLimit      = 10
	keyPrefixUploadUser   = "upload_rl:inflight:"
	keyUploadGlobal       = "upload_rl:global"
	keyPrefixUploadAbuses = "upload_rl:abuse:"
)

// Upload slot verdicts: why a slot was refused.
const (
	// UploadSlotBusy: this user already has an upload in flight.
	UploadSlotBusy = "busy"
	// UploadSlotIntakeBusy: the global number of uploads in flight is reached.
	UploadSlotIntakeBusy = "intake_busy"
	// UploadSlotAbuse: this user's failed uploads of the last hour used up
	// the budget.
	UploadSlotAbuse = "too_many_attempts"
)

// reserveSlotScript decides and takes one slot in a single step.
//
// KEYS[1] the user's in-flight key, KEYS[2] the global set (a member per
// slot, scored with its expiry in ms), KEYS[3] the user's failures (scored
// with their time).
// ARGV[1] now (ms), ARGV[2] the slot TTL (ms), ARGV[3] the global limit,
// ARGV[4] the start of the failure window (ms, exclusive), ARGV[5] the
// failure budget, ARGV[6] this slot's token.
// Returns "" when the slot is taken, else the verdict. A failure after the
// first write takes it back out.
var reserveSlotScript = redis.NewScript(`
local function failed(reply)
	return type(reply) == 'table' and reply.err ~= nil
end
if redis.call('ZCOUNT', KEYS[3], '(' .. ARGV[4], '+inf') >= tonumber(ARGV[5]) then
	return 'too_many_attempts'
end
if redis.call('EXISTS', KEYS[1]) == 1 then
	return 'busy'
end
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', ARGV[1])
if redis.call('ZCARD', KEYS[2]) >= tonumber(ARGV[3]) then
	return 'intake_busy'
end
local set = redis.pcall('SET', KEYS[1], ARGV[6], 'PX', ARGV[2], 'NX')
if failed(set) then
	return set
end
local added = redis.pcall('ZADD', KEYS[2], tonumber(ARGV[1]) + tonumber(ARGV[2]), ARGV[6])
if failed(added) then
	redis.pcall('DEL', KEYS[1])
	return added
end
return ''
`)

// releaseSlotScript gives a slot back and, for a failed upload, counts it.
// Only the slot's own token is removed: a slot that expired and was taken
// again by a newer upload is not freed by the old one's late release.
//
// KEYS as reserveSlotScript. ARGV[1] the token, ARGV[2] "1" for a failed
// upload, ARGV[3] now (ms), ARGV[4] the failure window (ms).
var releaseSlotScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	redis.call('DEL', KEYS[1])
end
redis.call('ZREM', KEYS[2], ARGV[1])
if ARGV[2] == '1' then
	redis.call('ZADD', KEYS[3], ARGV[3], ARGV[1])
	redis.call('PEXPIRE', KEYS[3], ARGV[4])
	redis.call('ZREMRANGEBYSCORE', KEYS[3], '-inf', tonumber(ARGV[3]) - tonumber(ARGV[4]))
end
return 1
`)

// UploadSlot is one admitted upload in flight.
type UploadSlot struct {
	keys  []string
	token string
}

func uploadSlotKeys(userID int64) []string {
	id := strconv.FormatInt(userID, 10)
	return []string{keyPrefixUploadUser + id, keyUploadGlobal, keyPrefixUploadAbuses + id}
}

// ReserveUploadSlot admits one upload of userID, with at most globalLimit in
// flight at once. A refusal returns its verdict and no slot. Without a store,
// or on a store error, nothing is admitted: the caller answers 503.
func ReserveUploadSlot(userID int64, globalLimit int) (*UploadSlot, string, error) {
	if rateLimitRedis == nil {
		return nil, "", ErrRateLimitUnavailable
	}
	now := uploadSlotNow().UnixMilli()
	token := strconv.FormatInt(now, 10) + "-" + rand.Text()
	keys := uploadSlotKeys(userID)
	res, err := reserveSlotScript.Run(rateLimitRedis, keys, now, uploadSlotTTL.Milliseconds(), globalLimit,
		now-uploadAbuseWindow.Milliseconds(), uploadAbuseLimit, token).Result()
	if err != nil {
		return nil, "", err
	}
	verdict, ok := res.(string)
	if !ok {
		return nil, "", fmt.Errorf("upload slots: unexpected reply %v", res)
	}
	if verdict != "" {
		return nil, verdict, nil
	}
	return &UploadSlot{keys: keys, token: token}, "", nil
}

// Release gives the slot back; failed counts the upload against the user's
// budget of failed or aborted uploads.
func (s *UploadSlot) Release(failed bool) error {
	if rateLimitRedis == nil {
		return ErrRateLimitUnavailable
	}
	flag := "0"
	if failed {
		flag = "1"
	}
	return releaseSlotScript.Run(rateLimitRedis, s.keys, s.token, flag, uploadSlotNow().UnixMilli(),
		uploadAbuseWindow.Milliseconds()).Err()
}

// uploadSlotNow is the slot limiter's clock.
var uploadSlotNow = time.Now

// SetUploadSlotClock replaces the slot limiter's clock and returns a function
// that restores it. For tests.
func SetUploadSlotClock(now func() time.Time) (restore func()) {
	previous := uploadSlotNow
	uploadSlotNow = now
	return func() { uploadSlotNow = previous }
}
