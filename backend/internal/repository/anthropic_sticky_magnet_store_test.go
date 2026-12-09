package repository

import (
	"context"
	"strings"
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

	r, err := store.CommitReturn(ctx, 18, "s", 1161, 1158, time.Hour, 10*time.Minute, service.StickyMagnetHealthCheck{Model: "m", WindowStart: time.Now().Add(-15 * time.Minute), ModelFailThreshold: 3, SessionWindowSize: 6, SessionFailMin: 3})
	require.NoError(t, err)
	require.Equal(t, service.StickyMagnetCommitConflict, r)

	r, err = store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute, service.StickyMagnetHealthCheck{Model: "m", WindowStart: time.Now().Add(-15 * time.Minute), ModelFailThreshold: 3, SessionWindowSize: 6, SessionFailMin: 3})
	require.NoError(t, err)
	require.Equal(t, service.StickyMagnetCommitOK, r)
	require.Equal(t, 10*time.Minute, mr.TTL(stickyMagnetCooldownKey(18, "s")))
	in, _ := store.InReturnCooldown(ctx, 18, "s")
	require.True(t, in)

	r, _ = store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute, service.StickyMagnetHealthCheck{Model: "m", WindowStart: time.Now().Add(-15 * time.Minute), ModelFailThreshold: 3, SessionWindowSize: 6, SessionFailMin: 3})
	require.Equal(t, service.StickyMagnetCommitAlready, r, "已是目标先于冷却判断")

	r, _ = store.CommitReturn(ctx, 18, "s", 1158, 1156, time.Hour, 10*time.Minute, service.StickyMagnetHealthCheck{Model: "m", WindowStart: time.Now().Add(-15 * time.Minute), ModelFailThreshold: 3, SessionWindowSize: 6, SessionFailMin: 3})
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

func stickyMagnetTestCheck(model string) service.StickyMagnetHealthCheck {
	return service.StickyMagnetHealthCheck{Model: model, WindowStart: time.Now().Add(-15 * time.Minute), ModelFailThreshold: 3, SessionWindowSize: service.StickyMagnetSessionWindowSize, SessionFailMin: 3}
}

func stickyMagnetTestEvent(acc int64, model, session string, at time.Time) service.StickyMagnetHealthEvent {
	return service.StickyMagnetHealthEvent{AccountID: acc, Model: model, GroupID: 18, SessionHash: session, At: at, TTL: 15 * time.Minute, WindowSize: service.StickyMagnetSessionWindowSize}
}

func TestStickyMagnetStoreHealthStreakAndWindow(t *testing.T) {
	mr, store, _ := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	now := time.Now()

	for i := 0; i < 3; i++ {
		require.NoError(t, store.RecordHealthFailure(ctx, stickyMagnetTestEvent(1158, "opus", "", now)))
	}
	c, err := store.ReadHealth(ctx, 18, "", "opus", []int64{1158, 1161}, now.Add(-15*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 3, c[1158].ModelFailures)
	require.Zero(t, c[1161].ModelFailures)
	require.Equal(t, 15*time.Minute, mr.TTL(stickyMagnetModelFailKey(1158, "opus")))
	require.False(t, mr.Exists(stickyMagnetSessionResultsKey(18, "", 1158)), "无会话时不写会话结果")

	require.NoError(t, store.RecordHealthSuccess(ctx, stickyMagnetTestEvent(1158, "opus", "", now)))
	c, _ = store.ReadHealth(ctx, 18, "", "opus", []int64{1158}, now.Add(-15*time.Minute))
	require.Zero(t, c[1158].ModelFailures, "成功清零连续失败")

	// 会话结果：只留最近 6 条，窗口外的不计。
	old := now.Add(-20 * time.Minute)
	require.NoError(t, store.RecordHealthFailure(ctx, stickyMagnetTestEvent(1158, "opus", "s", old)))
	for _, r := range "ssfffff" {
		if r == 'f' {
			require.NoError(t, store.RecordHealthFailure(ctx, stickyMagnetTestEvent(1158, "opus", "s", now)))
		} else {
			require.NoError(t, store.RecordHealthSuccess(ctx, stickyMagnetTestEvent(1158, "opus", "s", now)))
		}
	}
	list, _ := mr.List(stickyMagnetSessionResultsKey(18, "s", 1158))
	require.Len(t, list, 6)
	c, _ = store.ReadHealth(ctx, 18, "s", "", []int64{1158}, now.Add(-15*time.Minute))
	require.Equal(t, 5, c[1158].SessionFailures)
	require.Equal(t, 1, c[1158].SessionSuccesses)

	ok, err := store.MarkLogOnce(ctx, "k", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _ = store.MarkLogOnce(ctx, "k", time.Minute)
	require.False(t, ok)
}

func TestStickyMagnetStoreCommitReturnRechecksHealth(t *testing.T) {
	_, store, _ := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	now := time.Now()
	_, _ = store.CompareAndSetSticky(ctx, 18, "s", 0, 1166, time.Hour)

	// 过滤时只有 2 次，提交前变 3 次：提交内复核拦住。
	for i := 0; i < 3; i++ {
		require.NoError(t, store.RecordHealthFailure(ctx, stickyMagnetTestEvent(1158, "opus", "", now)))
	}
	r, err := store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute, stickyMagnetTestCheck("opus"))
	require.NoError(t, err)
	require.Equal(t, service.StickyMagnetCommitUnhealthy, r)
	in, _ := store.InReturnCooldown(ctx, 18, "s")
	require.False(t, in, "不健康不启动冷却")

	// already 分支同样复核。
	_, _ = store.CompareAndSetSticky(ctx, 18, "s", 1166, 1158, time.Hour)
	r, _ = store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute, stickyMagnetTestCheck("opus"))
	require.Equal(t, service.StickyMagnetCommitUnhealthy, r)

	// 会话在目标上失败占多数同样拦住。
	_, _ = store.CompareAndSetSticky(ctx, 18, "t", 0, 1166, time.Hour)
	for i := 0; i < 3; i++ {
		require.NoError(t, store.RecordHealthFailure(ctx, stickyMagnetTestEvent(1156, "haiku", "t", now)))
	}
	require.NoError(t, store.RecordHealthSuccess(ctx, stickyMagnetTestEvent(1156, "haiku", "", now)))
	r, _ = store.CommitReturn(ctx, 18, "t", 1166, 1156, time.Hour, 10*time.Minute, stickyMagnetTestCheck("opus"))
	require.Equal(t, service.StickyMagnetCommitUnhealthy, r)

	// 健康目标照常提交。
	r, _ = store.CommitReturn(ctx, 18, "t", 1166, 1161, time.Hour, 10*time.Minute, stickyMagnetTestCheck("opus"))
	require.Equal(t, service.StickyMagnetCommitOK, r)
}

func stickyMagnetAccountTestEvent(acc int64, model, session string, at time.Time) service.StickyMagnetHealthEvent {
	e := stickyMagnetTestEvent(acc, model, session, at)
	e.AccountWindowSize = service.StickyMagnetAccountWindowSize
	return e
}

func stickyMagnetRecordSeq(t *testing.T, store service.AnthropicStickyMagnetStore, acc int64, model, session, seq string, at time.Time) {
	t.Helper()
	for _, r := range seq {
		if r == 'f' {
			require.NoError(t, store.RecordHealthFailure(context.Background(), stickyMagnetAccountTestEvent(acc, model, session, at)))
		} else {
			require.NoError(t, store.RecordHealthSuccess(context.Background(), stickyMagnetAccountTestEvent(acc, model, session, at)))
		}
	}
}

func TestStickyMagnetStoreAccountWindow(t *testing.T) {
	mr, store, _ := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	now := time.Now()

	// 无会话、两个模型：都写进账号窗口，不写会话结果。
	stickyMagnetRecordSeq(t, store, 1209, "haiku", "", "fffff", now)
	stickyMagnetRecordSeq(t, store, 1209, "opus", "", "ffffs", now)
	require.Equal(t, 15*time.Minute, mr.TTL(stickyMagnetAccountResultsKey(1209)))
	require.False(t, mr.Exists(stickyMagnetSessionResultsKey(18, "", 1209)))
	c, err := store.ReadHealth(ctx, 18, "s", "opus", []int64{1209, 1161}, now.Add(-15*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 9, c[1209].AccountFailures)
	require.Equal(t, 1, c[1209].AccountSuccesses)
	require.Zero(t, c[1209].ModelFailures, "opus 连败被成功清零")
	require.Zero(t, c[1161].AccountFailures+c[1161].AccountSuccesses)

	// 有会话时三键都写。
	stickyMagnetRecordSeq(t, store, 1209, "opus", "s", "f", now)
	c, _ = store.ReadHealth(ctx, 18, "s", "", []int64{1209}, now.Add(-15*time.Minute))
	require.Equal(t, 10, c[1209].AccountFailures)
	require.Equal(t, 1, c[1209].SessionFailures)

	// 只留最近 64 条；窗口外的不计。
	stickyMagnetRecordSeq(t, store, 1158, "opus", "", strings.Repeat("f", 70), now.Add(-20*time.Minute))
	stickyMagnetRecordSeq(t, store, 1158, "opus", "", "sss", now)
	list, _ := mr.List(stickyMagnetAccountResultsKey(1158))
	require.Len(t, list, service.StickyMagnetAccountWindowSize)
	c, _ = store.ReadHealth(ctx, 18, "", "", []int64{1158}, now.Add(-15*time.Minute))
	require.Zero(t, c[1158].AccountFailures)
	require.Equal(t, 3, c[1158].AccountSuccesses)

	// AccountWindowSize 为 0 的事件不写账号窗口（兼容旧调用）。
	require.NoError(t, store.RecordHealthFailure(ctx, stickyMagnetTestEvent(1156, "opus", "", now)))
	require.False(t, mr.Exists(stickyMagnetAccountResultsKey(1156)))
}

func TestStickyMagnetStoreCommitReturnRechecksAccountWindow(t *testing.T) {
	_, store, _ := newStickyMagnetStoreForTest(t)
	ctx := context.Background()
	now := time.Now()
	check := stickyMagnetTestCheck("opus")
	check.AccountWindowSize = service.StickyMagnetAccountWindowSize
	check.AccountMinSamples = 10

	// 9 败 3 成 = 75%（连败已清零）：复核不健康，绑定与冷却都不动。
	_, _ = store.CompareAndSetSticky(ctx, 18, "s", 0, 1166, time.Hour)
	stickyMagnetRecordSeq(t, store, 1158, "opus", "", "fffsfffsfffs", now)
	r, err := store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute, check)
	require.NoError(t, err)
	require.Equal(t, service.StickyMagnetCommitUnhealthy, r)
	in, _ := store.InReturnCooldown(ctx, 18, "s")
	require.False(t, in)

	// 旧构造（账号字段零值）不做账号复核。
	r, _ = store.CommitReturn(ctx, 18, "s", 1166, 1158, time.Hour, 10*time.Minute, stickyMagnetTestCheck("opus"))
	require.Equal(t, service.StickyMagnetCommitOK, r)

	// 再成功一次 9/13 < 75%：可回流。
	_, _ = store.CompareAndSetSticky(ctx, 18, "t", 0, 1166, time.Hour)
	stickyMagnetRecordSeq(t, store, 1158, "opus", "", "s", now)
	r, _ = store.CommitReturn(ctx, 18, "t", 1166, 1158, time.Hour, 10*time.Minute, check)
	require.Equal(t, service.StickyMagnetCommitOK, r)

	// 样本 9 全败不触发。
	_, _ = store.CompareAndSetSticky(ctx, 18, "u", 0, 1166, time.Hour)
	stickyMagnetRecordSeq(t, store, 1159, "opus2", "", strings.Repeat("f", 9), now)
	stickyMagnetRecordSeq(t, store, 1159, "opus3", "", "", now)
	r, _ = store.CommitReturn(ctx, 18, "u", 1166, 1159, time.Hour, 10*time.Minute, check)
	require.Equal(t, service.StickyMagnetCommitOK, r)
}
