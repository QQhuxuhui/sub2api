package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// Redis side of the Anthropic sticky magnet. The binding key repeats the
// format of buildSessionKey in gateway_cache.go (sticky_session:{gid}:{hash});
// TestStickyMagnetStoreKeyMatchesGatewayCache keeps the two in step.

const (
	stickyMagnetCooldownPrefix = "sticky_magnet_cd:"
	stickyMagnetObservePrefix  = "sticky_magnet_obs:"
)

type anthropicStickyMagnetStore struct {
	rdb *redis.Client
}

// NewAnthropicStickyMagnetStore builds the store.
func NewAnthropicStickyMagnetStore(rdb *redis.Client) service.AnthropicStickyMagnetStore {
	if rdb == nil {
		return nil
	}
	return &anthropicStickyMagnetStore{rdb: rdb}
}

func stickyMagnetBindingKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", stickySessionPrefix, groupID, sessionHash)
}

func stickyMagnetCooldownKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", stickyMagnetCooldownPrefix, groupID, sessionHash)
}

func stickyMagnetObserveKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", stickyMagnetObservePrefix, groupID, sessionHash)
}

func ttlMillis(ttl time.Duration) int64 {
	ms := ttl.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	return ms
}

// KEYS[1] binding; ARGV[1] expected ("" = absent), ARGV[2] new, ARGV[3] ttl ms.
var stickyMagnetCompareAndSetScript = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if ARGV[1] == '' then
  if cur then return 0 end
else
  if cur ~= ARGV[1] then return 0 end
end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
return 1
`)

// KEYS[1] binding; ARGV[1] expected, ARGV[2] ttl ms.
var stickyMagnetCompareAndExpireScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1
`)

// KEYS[1] binding; ARGV[1] expected.
var stickyMagnetCompareAndDeleteScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
redis.call('DEL', KEYS[1])
return 1
`)

// KEYS[1] binding, KEYS[2] cooldown; ARGV[1] expected old, ARGV[2] new,
// ARGV[3] binding ttl ms, ARGV[4] cooldown ms.
// Returns 0 ok, 1 already, 2 cooldown, 3 conflict.
var stickyMagnetCommitReturnScript = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if cur == ARGV[2] then return 1 end
if redis.call('EXISTS', KEYS[2]) == 1 then return 2 end
if cur ~= ARGV[1] then return 3 end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
redis.call('SET', KEYS[2], '1', 'PX', ARGV[4])
return 0
`)

func (s *anthropicStickyMagnetStore) CompareAndSetSticky(ctx context.Context, groupID int64, sessionHash string, old, newID int64, ttl time.Duration) (bool, error) {
	expected := ""
	if old > 0 {
		expected = fmt.Sprintf("%d", old)
	}
	n, err := stickyMagnetCompareAndSetScript.Run(ctx, s.rdb, []string{stickyMagnetBindingKey(groupID, sessionHash)}, expected, newID, ttlMillis(ttl)).Int()
	return n == 1, err
}

func (s *anthropicStickyMagnetStore) CompareAndExpireSticky(ctx context.Context, groupID int64, sessionHash string, value int64, ttl time.Duration) (bool, error) {
	n, err := stickyMagnetCompareAndExpireScript.Run(ctx, s.rdb, []string{stickyMagnetBindingKey(groupID, sessionHash)}, fmt.Sprintf("%d", value), ttlMillis(ttl)).Int()
	return n == 1, err
}

func (s *anthropicStickyMagnetStore) CompareAndDeleteSticky(ctx context.Context, groupID int64, sessionHash string, value int64) (bool, error) {
	n, err := stickyMagnetCompareAndDeleteScript.Run(ctx, s.rdb, []string{stickyMagnetBindingKey(groupID, sessionHash)}, fmt.Sprintf("%d", value)).Int()
	return n == 1, err
}

func (s *anthropicStickyMagnetStore) InReturnCooldown(ctx context.Context, groupID int64, sessionHash string) (bool, error) {
	n, err := s.rdb.Exists(ctx, stickyMagnetCooldownKey(groupID, sessionHash)).Result()
	return n > 0, err
}

func (s *anthropicStickyMagnetStore) MarkReturnObserved(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) (bool, error) {
	return s.rdb.SetNX(ctx, stickyMagnetObserveKey(groupID, sessionHash), "1", ttl).Result()
}

func (s *anthropicStickyMagnetStore) CommitReturn(ctx context.Context, groupID int64, sessionHash string, expectedOld, newID int64, stickyTTL, cooldown time.Duration) (service.StickyMagnetCommitResult, error) {
	keys := []string{stickyMagnetBindingKey(groupID, sessionHash), stickyMagnetCooldownKey(groupID, sessionHash)}
	n, err := stickyMagnetCommitReturnScript.Run(ctx, s.rdb, keys, fmt.Sprintf("%d", expectedOld), fmt.Sprintf("%d", newID), ttlMillis(stickyTTL), ttlMillis(cooldown)).Int()
	if err != nil {
		return service.StickyMagnetCommitConflict, err
	}
	switch n {
	case 0:
		return service.StickyMagnetCommitOK, nil
	case 1:
		return service.StickyMagnetCommitAlready, nil
	case 2:
		return service.StickyMagnetCommitCooldown, nil
	default:
		return service.StickyMagnetCommitConflict, nil
	}
}
