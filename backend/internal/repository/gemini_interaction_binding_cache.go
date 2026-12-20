package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const geminiInteractionBindingKeyPrefix = "gemini_interaction:"

// setGeminiInteractionBindingScript 原子条件写入：不存在则写；已存在且 user_id、account_id 相同则覆盖并刷新 TTL；
// 否则返回 0 保留原绑定。ARGV[1]=JSON，ARGV[2]=TTL 毫秒，ARGV[3]=user_id，ARGV[4]=account_id。
var setGeminiInteractionBindingScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if not current then
  redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
  return 1
end
local ok, decoded = pcall(cjson.decode, current)
if ok and type(decoded) == 'table' and tostring(decoded['user_id']) == ARGV[3] and tostring(decoded['account_id']) == ARGV[4] then
  redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
  return 1
end
return 0
`)

type geminiInteractionBindingCache struct {
	rdb *redis.Client
}

// NewGeminiInteractionBindingCache 创建 Interactions 会话→账号绑定存储。
func NewGeminiInteractionBindingCache(rdb *redis.Client) service.GeminiInteractionBindingCache {
	return &geminiInteractionBindingCache{rdb: rdb}
}

func geminiInteractionBindingKey(id string) string {
	return geminiInteractionBindingKeyPrefix + id
}

func (c *geminiInteractionBindingCache) Get(ctx context.Context, interactionID string) (*service.GeminiInteractionBinding, error) {
	raw, err := c.rdb.Get(ctx, geminiInteractionBindingKey(interactionID)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, service.ErrGeminiInteractionBindingNotFound
		}
		return nil, err
	}
	var binding service.GeminiInteractionBinding
	if err := json.Unmarshal(raw, &binding); err != nil {
		return nil, err
	}
	return &binding, nil
}

func (c *geminiInteractionBindingCache) Set(ctx context.Context, interactionID string, binding service.GeminiInteractionBinding, ttl time.Duration) error {
	raw, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	if ttl <= 0 {
		ttl = service.GeminiInteractionBindingTTL
	}
	res, err := setGeminiInteractionBindingScript.Run(ctx, c.rdb, []string{geminiInteractionBindingKey(interactionID)},
		string(raw), ttl.Milliseconds(), binding.UserID, binding.AccountID).Int()
	if err != nil {
		return err
	}
	if res != 1 {
		return service.ErrGeminiInteractionBindingConflict
	}
	return nil
}
