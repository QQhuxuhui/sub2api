package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestSchedulerMetadataAccountKeepsClaudeCodeOnly(t *testing.T) {
	metadata := buildSchedulerMetadataAccount(service.Account{
		Platform: service.PlatformAnthropic,
		Extra:    map[string]any{service.AccountExtraClaudeCodeOnly: true},
	})
	require.True(t, metadata.IsClaudeCodeOnly())
	require.True(t, shouldEnqueueSchedulerOutboxForExtraUpdates(map[string]any{service.AccountExtraClaudeCodeOnly: true}))
}

func TestGatewayCacheCompareAndDeleteSessionAccountID(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := NewGatewayCache(rdb)
	deleter, ok := cache.(service.StickySessionCompareDeleter)
	require.True(t, ok)

	ctx := context.Background()
	require.NoError(t, cache.SetSessionAccountID(ctx, 18, "s", 2, time.Minute))
	deleted, err := deleter.CompareAndDeleteSessionAccountID(ctx, 18, "s", 1)
	require.NoError(t, err)
	require.False(t, deleted)
	got, err := cache.GetSessionAccountID(ctx, 18, "s")
	require.NoError(t, err)
	require.Equal(t, int64(2), got)

	deleted, err = deleter.CompareAndDeleteSessionAccountID(ctx, 18, "s", 2)
	require.NoError(t, err)
	require.True(t, deleted)
	_, err = cache.GetSessionAccountID(ctx, 18, "s")
	require.ErrorIs(t, err, service.ErrStickySessionNotFound)
}
