package services

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/go-redis/redis"
)

// The budget of cached upload previews: at most 128 MiB cached for one
// owner's uploads and 1 GiB for all, each entry counted until its TTL. It
// lives in the preview's Redis beside the entries, and is read and charged
// by one Lua script, so two builds cannot both see room for one. Any error
// reading it refuses the build: the budget fails closed.

// previewBudget admits the bytes a build is about to cache.
type previewBudget interface {
	reserve(ctx context.Context, owner int64, entry string, bytes int64, ttl time.Duration) error
}

const (
	uploadPreviewOwnerBudget  = 128 << 20
	uploadPreviewGlobalBudget = 1 << 30
	uploadBudgetKeyPrefix     = "preview-upload-budget:"
)

// UploadPreviewBudget is the Redis-held budget of upload previews.
type UploadPreviewBudget struct {
	client   *redis.Client
	perOwner int64
	global   int64
	now      func() time.Time
}

// NewUploadPreviewBudget keeps the budget in client, the preview's Redis.
func NewUploadPreviewBudget(client *redis.Client) *UploadPreviewBudget {
	return &UploadPreviewBudget{client: client, perOwner: uploadPreviewOwnerBudget, global: uploadPreviewGlobalBudget,
		now: time.Now}
}

// reserveScript charges one entry to an owner and to all uploads, or
// refuses. KEYS: the owner's expiry set and sizes, then everyone's. ARGV:
// now and the entry's expiry (ms), the entry, its bytes, the owner's and the
// global limit, the bookkeeping's TTL (ms). Expired entries are dropped
// first; an entry charged again replaces its own share. Returns 1, or 0 over
// the owner's budget, or -1 over the global one.
var reserveScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local function purge(z, h)
  local gone = redis.call('ZRANGEBYSCORE', z, '-inf', now)
  for _, m in ipairs(gone) do redis.call('HDEL', h, m) end
  redis.call('ZREMRANGEBYSCORE', z, '-inf', now)
end
local function used(h, entry)
  local total = 0
  local vals = redis.call('HGETALL', h)
  for i = 1, #vals, 2 do
    if vals[i] ~= entry then total = total + tonumber(vals[i + 1]) end
  end
  return total
end
purge(KEYS[1], KEYS[2])
purge(KEYS[3], KEYS[4])
local bytes = tonumber(ARGV[4])
if used(KEYS[2], ARGV[3]) + bytes > tonumber(ARGV[5]) then return 0 end
if used(KEYS[4], ARGV[3]) + bytes > tonumber(ARGV[6]) then return -1 end
redis.call('ZADD', KEYS[1], ARGV[2], ARGV[3])
redis.call('HSET', KEYS[2], ARGV[3], ARGV[4])
redis.call('ZADD', KEYS[3], ARGV[2], ARGV[3])
redis.call('HSET', KEYS[4], ARGV[3], ARGV[4])
for i = 1, 4 do redis.call('PEXPIRE', KEYS[i], ARGV[7]) end
return 1
`)

func (b *UploadPreviewBudget) reserve(ctx context.Context, owner int64, entry string, bytes int64,
	ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := b.now()
	ownerKey := uploadBudgetKeyPrefix + "owner:" + strconv.FormatInt(owner, 10)
	globalKey := uploadBudgetKeyPrefix + "all"
	res, err := reserveScript.Run(b.client,
		[]string{ownerKey + ":expiry", ownerKey + ":bytes", globalKey + ":expiry", globalKey + ":bytes"},
		now.UnixMilli(), now.Add(ttl).UnixMilli(), entry, bytes, b.perOwner, b.global, ttl.Milliseconds()).Int64()
	if err != nil {
		return fmt.Errorf("%w: reading the budget: %v", ErrPreviewBusy, err)
	}
	switch res {
	case 1:
		return nil
	case 0:
		return fmt.Errorf("%w: owner %d", ErrPreviewBusy, owner)
	}
	return fmt.Errorf("%w: all uploads", ErrPreviewBusy)
}
