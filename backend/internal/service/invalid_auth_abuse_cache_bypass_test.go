//go:build unit

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func bypassTestAPIKey() *APIKey {
	return &APIKey{ID: 7, UserID: 3, Status: StatusActive, User: &User{ID: 3, Status: StatusActive, Role: RoleUser, Balance: 1}}
}

func newBypassTestService(t *testing.T, repo *authRepoStub, cache *authCacheStub) *APIKeyService {
	t.Helper()
	cfg := &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{
		L1Size: 1000, L1TTLSeconds: 60, L2TTLSeconds: 300, NegativeTTLSeconds: 30,
		InvalidAbuse: config.InvalidAuthAbuseConfig{Enabled: true, Threshold: 10, WindowSeconds: 60, BlockSeconds: 60, Capacity: 64},
	}}
	if cache == nil {
		cache = &authCacheStub{}
	}
	if repo == nil {
		repo = &authRepoStub{}
	}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, cache, cfg)
	require.NotNil(t, svc.authCacheL1)
	require.NotNil(t, svc.authNegativeCacheL1)
	return svc
}

func TestIsKnownValidAPIKeyLocal_L1ValidSnapshot(t *testing.T) {
	repo := &authRepoStub{getByKeyForAuth: func(context.Context, string) (*APIKey, error) { return bypassTestAPIKey(), nil }}
	svc := newBypassTestService(t, repo, nil)
	_, err := svc.GetByKey(context.Background(), "k-valid")
	require.NoError(t, err)
	svc.authCacheL1.Wait()
	require.True(t, svc.IsKnownValidAPIKeyLocal("k-valid"))
}

func TestIsKnownValidAPIKeyLocal_DoesNotReadRedisOrRepo(t *testing.T) {
	redisReads := 0
	cache := &authCacheStub{getAuthCache: func(context.Context, string) (*APIKeyAuthCacheEntry, error) {
		redisReads++
		return &APIKeyAuthCacheEntry{Snapshot: &APIKeyAuthSnapshot{Version: apiKeyAuthSnapshotVersion}}, nil
	}}
	// repo 无 getByKeyForAuth：任何查库都会 panic。
	svc := newBypassTestService(t, &authRepoStub{}, cache)
	require.False(t, svc.IsKnownValidAPIKeyLocal("k-only-in-redis"))
	require.Zero(t, redisReads)
}

func TestIsKnownValidAPIKeyLocal_NegativeCacheWinsOverFingerprint(t *testing.T) {
	svc := newBypassTestService(t, nil, nil)
	svc.RememberValidAPIKey("k-deleted")
	svc.setAuthCacheL1(svc.authCacheKey("k-deleted"), &APIKeyAuthCacheEntry{NotFound: true})
	svc.authNegativeCacheL1.Wait()
	require.False(t, svc.IsKnownValidAPIKeyLocal("k-deleted"))
}

func TestIsKnownValidAPIKeyLocal_Fingerprint(t *testing.T) {
	svc := newBypassTestService(t, nil, nil)
	require.False(t, svc.IsKnownValidAPIKeyLocal("k-fp"))
	svc.RememberValidAPIKey("k-fp")
	require.True(t, svc.IsKnownValidAPIKeyLocal("k-fp"))
	svc.ForgetValidAPIKey("k-fp")
	require.False(t, svc.IsKnownValidAPIKeyLocal("k-fp"))
}

func TestIsKnownValidAPIKeyLocal_StaleSnapshotFallsBackToFingerprint(t *testing.T) {
	svc := newBypassTestService(t, nil, nil)
	cacheKey := svc.authCacheKey("k-stale")
	svc.setAuthCacheL1(cacheKey, &APIKeyAuthCacheEntry{Snapshot: &APIKeyAuthSnapshot{Version: apiKeyAuthSnapshotVersion - 1}})
	svc.authCacheL1.Wait()
	require.False(t, svc.IsKnownValidAPIKeyLocal("k-stale"))
	svc.RememberValidAPIKey("k-stale")
	require.True(t, svc.IsKnownValidAPIKeyLocal("k-stale"))
}

func TestIsKnownValidAPIKeyLocal_RejectsMalformedKeys(t *testing.T) {
	svc := newBypassTestService(t, nil, nil)
	long := strings.Repeat("a", MaxAPIKeyCredentialBytes+1)
	bad := string([]byte{0xff, 0xfe})
	for _, k := range []string{"", long, bad} {
		svc.RememberValidAPIKey(k)
		require.False(t, svc.IsKnownValidAPIKeyLocal(k))
	}
	var nilSvc *APIKeyService
	require.False(t, nilSvc.IsKnownValidAPIKeyLocal("x"))
	nilSvc.RememberValidAPIKey("x")
	nilSvc.ForgetValidAPIKey("x")
	nilSvc.RecordInvalidAuthCacheBypass()
	nilSvc.UndoInvalidAuthCacheBypass()
}

func TestRecentValidAPIKeys_TTLAndCapacity(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	r := newRecentValidAPIKeys(10*time.Second, 2, time.Minute)
	r.now = func() time.Time { return now }

	r.remember("a")
	r.remember("b")
	r.remember("c") // 满且距上次清理（零值）已超过间隔，清理后仍满 → 不写入
	require.False(t, r.contains("c"))
	require.True(t, r.contains("a"))

	// 已有指纹满载时仍能续期
	now = now.Add(8 * time.Second)
	r.remember("a")
	now = now.Add(5 * time.Second) // b 过期（13s），a 续期后未过期
	require.True(t, r.contains("a"))

	// 清理限频：上次清理在 t0，距今 13s < 1min，新增不触发清理（b 已在 contains 时被删除则可写）
	r2 := newRecentValidAPIKeys(10*time.Second, 2, time.Minute)
	t0 := now
	r2.now = func() time.Time { return now }
	r2.remember("x")
	r2.remember("y")
	r2.lastCleanup = t0
	now = now.Add(20 * time.Second) // x、y 都过期
	r2.remember("z")
	require.Len(t, r2.entries, 2, "距上次清理不足间隔，不应全表清理")
	require.False(t, r2.contains("z"))
	now = t0.Add(2 * time.Minute)
	r2.remember("z")
	require.True(t, r2.contains("z"))
	require.Len(t, r2.entries, 1)
}

func TestRecentValidAPIKeys_ExpiredEntryRemovedOnRead(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	r := newRecentValidAPIKeys(time.Second, 10, time.Minute)
	r.now = func() time.Time { return now }
	r.remember("a")
	now = now.Add(2 * time.Second)
	require.False(t, r.contains("a"))
	require.Empty(t, r.entries)
}

func TestInvalidAuthCacheBypassCounters(t *testing.T) {
	svc := newBypassTestService(t, nil, nil)
	svc.UndoInvalidAuthCacheBypass() // 不下溢
	require.Zero(t, svc.InvalidAuthAbuseHealth().CacheBypassed)
	svc.RecordInvalidAuthCacheBypass()
	svc.RecordInvalidAuthCacheBypass()
	svc.UndoInvalidAuthCacheBypass()
	h := svc.InvalidAuthAbuseHealth()
	require.Equal(t, uint64(1), h.CacheBypassed)
	require.Zero(t, h.Rejected, "放行计数不改动 rejected")
}
