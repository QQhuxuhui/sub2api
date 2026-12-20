//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGeminiInteractionBindingCacheSetGet(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	cache := NewGeminiInteractionBindingCache(rdb)
	ctx := context.Background()

	_, err := cache.Get(ctx, "int_missing")
	require.ErrorIs(t, err, service.ErrGeminiInteractionBindingNotFound)

	b := service.GeminiInteractionBinding{AccountID: 1201, UserID: 7, GroupID: 54}
	require.NoError(t, cache.Set(ctx, "int_a", b, time.Hour))
	got, err := cache.Get(ctx, "int_a")
	require.NoError(t, err)
	require.Equal(t, b, *got)
	require.Equal(t, time.Hour, mr.TTL("gemini_interaction:int_a"))

	// 同用户同账号：幂等写入并刷新 TTL（分组可变）。
	mr.FastForward(30 * time.Minute)
	b2 := service.GeminiInteractionBinding{AccountID: 1201, UserID: 7, GroupID: 60}
	require.NoError(t, cache.Set(ctx, "int_a", b2, time.Hour))
	require.Equal(t, time.Hour, mr.TTL("gemini_interaction:int_a"))

	// 不同用户或不同账号：冲突，保留原绑定。
	require.ErrorIs(t, cache.Set(ctx, "int_a", service.GeminiInteractionBinding{AccountID: 1216, UserID: 7}, time.Hour), service.ErrGeminiInteractionBindingConflict)
	require.ErrorIs(t, cache.Set(ctx, "int_a", service.GeminiInteractionBinding{AccountID: 1201, UserID: 8}, time.Hour), service.ErrGeminiInteractionBindingConflict)
	got, err = cache.Get(ctx, "int_a")
	require.NoError(t, err)
	require.Equal(t, b2, *got)
}

func TestGeminiInteractionBindingCacheDefaultTTLAndExpiry(t *testing.T) {
	mr := miniredis.RunT(t)
	cache := NewGeminiInteractionBindingCache(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	ctx := context.Background()
	require.NoError(t, cache.Set(ctx, "int_b", service.GeminiInteractionBinding{AccountID: 1, UserID: 2}, 0))
	require.Equal(t, service.GeminiInteractionBindingTTL, mr.TTL("gemini_interaction:int_b"))
	mr.FastForward(service.GeminiInteractionBindingTTL + time.Second)
	_, err := cache.Get(ctx, "int_b")
	require.ErrorIs(t, err, service.ErrGeminiInteractionBindingNotFound)
}
