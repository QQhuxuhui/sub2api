package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// openAIFilePassthroughStore 是文件透传归属记录的 Redis 实现（gptniubi 二开）。
// 键按（下游 API Key，本站文件号）隔离，TTL 由调用方给出，不续期。
type openAIFilePassthroughStore struct {
	rdb *redis.Client
}

// NewOpenAIFilePassthroughStore 构造 Redis 归属存储；rdb 为空时退化为进程内实现。
func NewOpenAIFilePassthroughStore(rdb *redis.Client) service.OpenAIFilePassthroughStore {
	if rdb == nil {
		return service.NewMemoryOpenAIFilePassthroughStore()
	}
	return &openAIFilePassthroughStore{rdb: rdb}
}

func (s *openAIFilePassthroughStore) Put(ctx context.Context, apiKeyID int64, fileID string, rec service.OpenAIFilePassthroughRecord, ttl time.Duration) error {
	if ttl <= 0 {
		return service.ErrOpenAIFilePassthroughExpired
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.rdb.Set(ctx, service.OpenAIFilePassthroughStoreKey(apiKeyID, fileID), raw, ttl).Err()
}

func (s *openAIFilePassthroughStore) Get(ctx context.Context, apiKeyID int64, fileID string) (*service.OpenAIFilePassthroughRecord, error) {
	raw, err := s.rdb.Get(ctx, service.OpenAIFilePassthroughStoreKey(apiKeyID, fileID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec service.OpenAIFilePassthroughRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *openAIFilePassthroughStore) Delete(ctx context.Context, apiKeyID int64, fileID string) error {
	return s.rdb.Del(ctx, service.OpenAIFilePassthroughStoreKey(apiKeyID, fileID)).Err()
}
