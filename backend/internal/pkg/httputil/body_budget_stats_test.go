package httputil

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBodyBudgetStatsTrackPatchAndIngressSeparately(t *testing.T) {
	budget := NewBodyMemoryBudget(100)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	require.True(t, RequestBodyMemoryBudgeted(ctx))
	require.NoError(t, ReserveRequestBodyMemory(ctx, 40)) // 入口

	patchCtx, releasePatch := WithRequestBodyMemoryScope(ctx)
	require.True(t, RequestBodyMemoryBudgeted(patchCtx))
	require.NoError(t, ReserveRequestBodyMemory(patchCtx, 30)) // 改写副本

	// 异步图片任务的 detach 预留不算改写副本。
	detached, releaseDetached, err := DetachRequestBodyMemory(ctx, 50)
	require.NoError(t, err)
	require.True(t, RequestBodyMemoryBudgeted(detached))

	require.ErrorIs(t, ReserveRequestBodyMemory(ctx, 21), ErrRequestBodyMemoryBudget)
	require.ErrorIs(t, ReserveRequestBodyMemory(patchCtx, 21), ErrRequestBodyMemoryBudget)
	require.ErrorIs(t, ReserveRequestBodyMemory(patchCtx, 21), ErrRequestBodyMemoryBudget)

	got := budget.Snapshot()
	require.Equal(t, BodyMemoryBudgetSnapshot{
		Limit: 100, Used: 80, Peak: 80, PatchUsed: 30, PatchPeak: 30, IngressRejected: 1, PatchRejected: 2,
	}, got)

	ReleaseRequestBodyMemory(patchCtx, 10)
	require.Equal(t, int64(20), budget.Snapshot().PatchUsed)
	releasePatch()
	require.False(t, RequestBodyMemoryBudgeted(patchCtx))
	got = budget.Snapshot()
	require.Zero(t, got.PatchUsed, "returning the patch must not be masked by the detached reservation")
	require.Equal(t, int64(50), got.Used)

	releaseDetached()
	release()
	require.False(t, RequestBodyMemoryBudgeted(ctx))
	require.Zero(t, budget.Snapshot().Used)
}

func TestBodyBudgetStatsWindowCarriesHeldUsage(t *testing.T) {
	budget := NewBodyMemoryBudget(100)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	patchCtx, releasePatch := WithRequestBodyMemoryScope(ctx)
	defer releasePatch()
	require.NoError(t, ReserveRequestBodyMemory(ctx, 60))
	require.NoError(t, ReserveRequestBodyMemory(patchCtx, 30))
	ReleaseRequestBodyMemory(ctx, 20)
	ReleaseRequestBodyMemory(patchCtx, 10)

	first := budget.Snapshot()
	require.Equal(t, int64(90), first.Peak)
	require.Equal(t, int64(30), first.PatchPeak)

	// 第二个窗口没有任何新预留，峰值仍等于一直占着的量。
	second := budget.Snapshot()
	require.Equal(t, int64(60), second.Used)
	require.Equal(t, int64(60), second.Peak)
	require.Equal(t, int64(20), second.PatchPeak)
	require.Zero(t, second.IngressRejected)
	require.Zero(t, second.PatchRejected)
}

func TestBodyBudgetStatsDisabledBudget(t *testing.T) {
	var nilBudget *BodyMemoryBudget
	require.Zero(t, nilBudget.Limit())
	require.Equal(t, BodyMemoryBudgetSnapshot{}, nilBudget.Snapshot())

	ctx, release := WithRequestBodyMemoryBudget(context.Background(), NewBodyMemoryBudget(0))
	defer release()
	require.False(t, RequestBodyMemoryBudgeted(ctx))
	patchCtx, releasePatch := WithRequestBodyMemoryScope(ctx)
	defer releasePatch()
	require.False(t, RequestBodyMemoryBudgeted(patchCtx))
	require.False(t, RequestBodyMemoryBudgeted(context.Background()))
}
