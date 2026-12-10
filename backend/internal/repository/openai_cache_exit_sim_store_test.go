package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newExitStoreForTest(t *testing.T) (*openAICacheExitSimStore, *miniredis.Miniredis) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return &openAICacheExitSimStore{rdb: client}, server
}

func TestOpenAICacheExitSimStore_CommitAndRead(t *testing.T) {
	ctx := context.Background()
	store, server := newExitStoreForTest(t)

	snap, err := store.Read(ctx, "s1", "r1")
	require.NoError(t, err)
	require.False(t, snap.HasSession)
	require.False(t, snap.HasResp)

	require.NoError(t, store.Commit(ctx, "s1", "r1", 2000, 12345))
	snap, err = store.Read(ctx, "s1", "r1")
	require.NoError(t, err)
	require.True(t, snap.HasSession)
	require.Equal(t, int64(2000), snap.SessionTS)
	require.True(t, snap.HasResp)
	require.Equal(t, int64(2000), snap.RespTS)
	require.Equal(t, 12345, snap.RespInOut)
	require.Equal(t, openAICacheExitSimTTL, server.TTL("openai:cachesim:exit:t:s1"))
	require.Equal(t, openAICacheExitSimTTL, server.TTL("openai:cachesim:exit:r:r1"))

	// An older completion never moves the session time back.
	server.FastForward(time.Hour)
	require.NoError(t, store.Commit(ctx, "s1", "r2", 1000, 1))
	snap, err = store.Read(ctx, "s1", "")
	require.NoError(t, err)
	require.Equal(t, int64(2000), snap.SessionTS)
	require.Equal(t, openAICacheExitSimTTL, server.TTL("openai:cachesim:exit:t:s1"), "TTL refreshed")

	require.NoError(t, store.Commit(ctx, "s1", "", 3000, 0))
	snap, err = store.Read(ctx, "s1", "")
	require.NoError(t, err)
	require.Equal(t, int64(3000), snap.SessionTS)

	// Response only (no session key).
	require.NoError(t, store.Commit(ctx, "", "r3", 4000, 7))
	snap, err = store.Read(ctx, "", "r3")
	require.NoError(t, err)
	require.True(t, snap.HasResp)
	require.Equal(t, 7, snap.RespInOut)
	require.False(t, snap.HasSession)

	// Garbage values are ignored.
	require.NoError(t, server.Set("openai:cachesim:exit:r:bad", "x,y"))
	snap, err = store.Read(ctx, "", "bad")
	require.NoError(t, err)
	require.False(t, snap.HasResp)
}

func TestOpenAICacheExitSimStore_RedisDown(t *testing.T) {
	store, server := newExitStoreForTest(t)
	server.Close()
	_, err := store.Read(context.Background(), "s1", "")
	require.Error(t, err)
	require.Error(t, store.Commit(context.Background(), "s1", "", 1, 1))
}
