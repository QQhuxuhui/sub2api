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

func newStickyMagnetStoreForTest(t *testing.T) (*miniredis.Miniredis, service.AnthropicStickyMagnetStore, service.GatewayCache) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return mr, NewAnthropicStickyMagnetStore(rdb), NewGatewayCache(rdb)
}

func TestStickyMagnetStoreKeyMatchesGatewayCache(t *testing.T) {
	require.Equal(t, buildSessionKey(18, "abc"), stickyMagnetBindingKey(18, "abc"))
	_, store, cache := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	ok, err := store.CompareAndSetSticky(ctx, 18, "abc", 0, 1158, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)
	got, err := cache.GetSessionAccountID(ctx, 18, "abc")
	require.NoError(t, err)
	require.Equal(t, int64(1158), got, "磁性存储写入的绑定必须能被网关缓存读到")
}

func TestStickyMagnetStoreCompareOps(t *testing.T) {
	mr, store, cache := newStickyMagnetStoreForTest(t)
	ctx := context.Background()

	ok, err := store.CompareAndSetSticky(ctx, 18, "s", 0, 3, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _ = store.CompareAndSetSticky(ctx, 18, "s", 0, 2, time.Hour)
	require.False(t, ok, "期望不存在但已存在")
	ok, _ = store.CompareAndSetSticky(ctx, 18, "s", 9, 2, time.Hour)
	require.False(t, ok, "期望值不符")
	ok, _ = store.CompareAndSetSticky(ctx, 18, "s", 3, 2, time.Hour)
	require.True(t, ok)

	mr.SetTTL(buildSessionKey(18, "s"), time.Minute)
	ok, _ = store.CompareAndExpireSticky(ctx, 18, "s", 3, time.Hour)
	require.False(t, ok)
	require.Equal(t, time.Minute, mr.TTL(buildSessionKey(18, "s")), "期望值不符时不续期")
	ok, _ = store.CompareAndExpireSticky(ctx, 18, "s", 2, time.Hour)
	require.True(t, ok)
	require.Equal(t, time.Hour, mr.TTL(buildSessionKey(18, "s")))

	ok, _ = store.CompareAndDeleteSticky(ctx, 18, "s", 3)
	require.False(t, ok)
	ok, _ = store.CompareAndDeleteSticky(ctx, 18, "s", 2)
	require.True(t, ok)
	_, err = cache.GetSessionAccountID(ctx, 18, "s")
	require.ErrorIs(t, err, service.ErrStickySessionNotFound)
}

func TestStickyMagnetStoreCommitReturn(t *testing.T) {
	mr, store, _ := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	_, _ = store.CompareAndSetSticky(ctx, 18, "s", 0, 1166, time.Hour)

	r, err := store.CommitReturn(ctx, 18, "s", 1161, 1158, time.Hour, 10*time.Minute)
	require.NoError(t, err)
	require.Equal(t, service.StickyMagnetCommitConflict, r)

	r, err = store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute)
	require.NoError(t, err)
	require.Equal(t, service.StickyMagnetCommitOK, r)
	require.Equal(t, 10*time.Minute, mr.TTL(stickyMagnetCooldownKey(18, "s")))
	in, _ := store.InReturnCooldown(ctx, 18, "s")
	require.True(t, in)

	r, _ = store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute)
	require.Equal(t, service.StickyMagnetCommitAlready, r, "已是目标先于冷却判断")

	r, _ = store.CommitReturn(ctx, 18, "s", 1158, 1156, time.Hour, 10*time.Minute)
	require.Equal(t, service.StickyMagnetCommitCooldown, r)
}

func TestStickyMagnetStoreMarkObserved(t *testing.T) {
	_, store, _ := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	ok, err := store.MarkReturnObserved(ctx, 18, "s", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _ = store.MarkReturnObserved(ctx, 18, "s", time.Minute)
	require.False(t, ok)
	in, _ := store.InReturnCooldown(ctx, 18, "s")
	require.False(t, in, "观察键不影响 apply 冷却")
}
