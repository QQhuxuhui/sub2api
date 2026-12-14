package httputil

import (
	"context"
	"io"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func budgetCtx(t *testing.T, budget *BodyMemoryBudget) (context.Context, func()) {
	t.Helper()
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	require.True(t, RequestBodyMemoryBudgeted(ctx))
	return ctx, release
}

func used(b *BodyMemoryBudget) int64 {
	n, _ := b.Usage()
	return n
}

// 预留区只在有持有者时生效：普通申请不能占用最后 5%，读回与 priority 预留可以。
func TestBodyBudgetReadBackReserve(t *testing.T) {
	budget := NewBodyMemoryBudget(1000)
	budget.SetReadBackReserve(5)
	ctx, release := budgetCtx(t, budget)
	defer release()

	require.NoError(t, ReserveRequestBodyMemory(ctx, 1000), "no holders: the whole limit is usable")
	ReleaseRequestBodyMemory(ctx, 1000)

	budget.AdjustReadBackHolders(1)
	require.NoError(t, ReserveRequestBodyMemory(ctx, 950))
	require.ErrorIs(t, ReserveRequestBodyMemory(ctx, 1), ErrRequestBodyMemoryBudget, "ordinary reservations stop at 95%")

	releaseRead, ok := budget.TryReserveReadBack(50)
	require.True(t, ok, "read back may use the reserve")
	_, ok = budget.TryReserveReadBack(1)
	require.False(t, ok)
	before := budget.Snapshot()
	require.EqualValues(t, 1, before.IngressRejected, "a failed read back reservation is not counted as a reject")
	releaseRead()
	releaseRead()
	require.EqualValues(t, 950, used(budget))

	// priority 预留与它派生的嵌套作用域同样可以用预留区。
	SetRequestBodyMemoryPriority(ctx, true)
	require.NoError(t, ReserveRequestBodyMemory(ctx, 20))
	scope, releaseScope := WithRequestBodyMemoryScope(ctx)
	require.NoError(t, ReserveRequestBodyMemory(scope, 30))
	require.ErrorIs(t, ReserveRequestBodyMemory(scope, 1), ErrRequestBodyMemoryBudget, "never beyond the full limit, and never waiting")
	releaseScope()
	require.EqualValues(t, 970, used(budget))

	SetRequestBodyMemoryPriority(ctx, false)
	plain, releasePlain := WithRequestBodyMemoryScope(ctx)
	require.ErrorIs(t, ReserveRequestBodyMemory(plain, 1), ErrRequestBodyMemoryBudget)
	releasePlain()

	budget.AdjustReadBackHolders(-1)
	budget.AdjustReadBackHolders(-1)
	require.Zero(t, budget.ReadBackHolders(), "holders never go negative")
	require.NoError(t, ReserveRequestBodyMemory(ctx, 30), "the reserve is lifted with the last holder")
}

func TestBodyBudgetReadBackReserveConcurrent(t *testing.T) {
	budget := NewBodyMemoryBudget(10_000)
	budget.SetReadBackReserve(10)
	budget.AdjustReadBackHolders(1)
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
			defer release()
			for range 200 {
				if ReserveRequestBodyMemory(ctx, 100) == nil {
					if n := used(budget); n > 10_000 {
						t.Errorf("used %d exceeds the limit", n)
					}
					ReleaseRequestBodyMemory(ctx, 100)
				}
				if rel, ok := budget.TryReserveReadBack(100); ok {
					rel()
				}
			}
		}()
	}
	wg.Wait()
	require.Zero(t, used(budget))
}

// 水位由预算自己在占用变化时维护，带迟滞，不依赖谁来查询。
func TestBodyBudgetWatermark(t *testing.T) {
	budget := NewBodyMemoryBudget(1000)
	budget.SetWatermarks(60, 40)
	ctx, release := budgetCtx(t, budget)
	require.False(t, budget.WatermarkOn())

	// 只用普通入口申请越过高水位，不建任何改写预留。
	require.NoError(t, ReserveRequestBodyMemory(ctx, 599))
	require.False(t, budget.WatermarkOn())
	require.NoError(t, ReserveRequestBodyMemory(ctx, 1))
	require.True(t, budget.WatermarkOn(), "on at 60%")

	// 两次查询之间升到 65% 又回落到 52%：仍为开启。
	require.NoError(t, ReserveRequestBodyMemory(ctx, 50))
	ReleaseRequestBodyMemory(ctx, 130)
	require.EqualValues(t, 520, used(budget))
	require.True(t, budget.WatermarkOn())
	ReleaseRequestBodyMemory(ctx, 119)
	require.True(t, budget.WatermarkOn(), "still on just above 40%")
	ReleaseRequestBodyMemory(ctx, 1)
	require.False(t, budget.WatermarkOn(), "off at 40%")

	// 降到 35% 又回到 50%：仍为关闭。
	ReleaseRequestBodyMemory(ctx, 50)
	require.NoError(t, ReserveRequestBodyMemory(ctx, 150))
	require.EqualValues(t, 500, used(budget))
	require.False(t, budget.WatermarkOn())

	// 读回申请、嵌套作用域、请求结束的整体释放都会更新水位。
	rel, ok := budget.TryReserveReadBack(100)
	require.True(t, ok)
	require.True(t, budget.WatermarkOn())
	rel()
	scope, releaseScope := WithRequestBodyMemoryScope(ctx)
	require.NoError(t, ReserveRequestBodyMemory(scope, 100))
	require.True(t, budget.WatermarkOn())
	releaseScope()
	release()
	require.Zero(t, used(budget))
	require.False(t, budget.WatermarkOn())
}

func TestBodyBudgetWatermarkDisabled(t *testing.T) {
	var none *BodyMemoryBudget
	none.SetWatermarks(60, 40)
	require.False(t, none.WatermarkOn())

	off := NewBodyMemoryBudget(0)
	off.SetWatermarks(60, 40)
	require.False(t, off.WatermarkOn())

	unset := NewBodyMemoryBudget(100)
	ctx, release := budgetCtx(t, unset)
	defer release()
	require.NoError(t, ReserveRequestBodyMemory(ctx, 100))
	require.False(t, unset.WatermarkOn(), "without thresholds the watermark never turns on")

	bad := NewBodyMemoryBudget(100)
	bad.SetWatermarks(40, 60)
	ctx2, release2 := budgetCtx(t, bad)
	defer release2()
	require.NoError(t, ReserveRequestBodyMemory(ctx2, 100))
	require.False(t, bad.WatermarkOn())
}

// 额度转移：恰好转出 n；不足或已关闭时不改变任何状态；总占用不重复不遗漏。
func TestTransferRequestBodyMemory(t *testing.T) {
	budget := NewBodyMemoryBudget(1000)
	ctx, release := budgetCtx(t, budget)
	require.Same(t, budget, RequestBodyMemoryBudgetFrom(ctx))
	require.Nil(t, RequestBodyMemoryBudgetFrom(context.Background()))
	require.NoError(t, ReserveRequestBodyMemory(ctx, 300))
	require.EqualValues(t, 300, RequestBodyMemoryReserved(ctx))

	_, ok := TransferRequestBodyMemory(ctx, 301)
	require.False(t, ok, "more than the reservation holds")
	_, ok = TransferRequestBodyMemory(ctx, 0)
	require.False(t, ok)
	_, ok = TransferRequestBodyMemory(context.Background(), 10)
	require.False(t, ok)
	require.EqualValues(t, 300, RequestBodyMemoryReserved(ctx))

	releaseMoved, ok := TransferRequestBodyMemory(ctx, 250)
	require.True(t, ok)
	require.EqualValues(t, 50, RequestBodyMemoryReserved(ctx))
	require.EqualValues(t, 300, used(budget), "moving does not change the total")

	// 处理器返回只归还剩下的部分；转出去的由它自己的 release 归还一次。
	release()
	require.EqualValues(t, 250, used(budget))
	require.Zero(t, RequestBodyMemoryReserved(ctx))
	_, ok = TransferRequestBodyMemory(ctx, 1)
	require.False(t, ok, "a closed reservation has nothing to move")
	releaseMoved()
	releaseMoved()
	require.Zero(t, used(budget))
}

func TestPrereadBodyRelease(t *testing.T) {
	body := NewPrereadBody([]byte("hello"))
	buf := make([]byte, 2)
	n, err := body.Read(buf)
	require.NoError(t, err)
	require.Equal(t, 2, n)

	body.Release()
	body.Release()
	require.Nil(t, body.Bytes())
	n, err = body.Read(buf)
	require.Zero(t, n)
	require.ErrorIs(t, err, io.EOF)

	var none *PrereadBody
	none.Release()
}
