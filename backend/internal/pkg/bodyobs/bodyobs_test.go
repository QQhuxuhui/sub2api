//go:build unit

package bodyobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

var baseTime = time.Date(2026, 12, 13, 11, 59, 30, 0, time.UTC)

func newTestAggregator(t *testing.T) (*Aggregator, *fakeClock) {
	t.Helper()
	clock := newFakeClock(baseTime)
	return NewAggregator(clock.Now, true), clock
}

func settle(agg *Aggregator, bodyLen int, s Settlement, prepare func(ctx context.Context)) {
	enabled, gen := agg.State()
	if !enabled {
		return
	}
	req := NewRequest(agg, gen)
	ctx := WithRequest(context.Background(), req)
	if bodyLen >= 0 {
		NoteIngressBody(ctx, bodyLen)
	}
	if prepare != nil {
		prepare(ctx)
	}
	req.Settle(s)
}

func totalCell(t *testing.T, snap Snapshot, family Family, size SizeBucket) Cell {
	t.Helper()
	for _, e := range snap.Totals {
		if e.Family == family.String() && e.Size == size.String() {
			return e.Cell
		}
	}
	return Cell{}
}

func TestBodyBufferNoOpWithoutRequest(t *testing.T) {
	ctx := context.Background()
	NoteBodyEncoded(ctx, true)
	NoteDecodeStart(ctx)
	NoteBodyStreamComplete(ctx, 10, 0)
	NoteIngressBody(ctx, 10)
	NoteBudgetReject(ctx, RejectIngress)
	NoteAttempt(ctx)
	NoteOutcome(ctx, false)
	req := httptest.NewRequest(http.MethodPost, "http://example.com", nil)
	orig := req
	require.Nil(t, BeginUpstreamWait(&req))
	require.Same(t, orig, req)
	var w *UpstreamWait
	w.Done(nil)
	var r *Request
	r.Settle(Settlement{})
}

func TestBodyBufferIngressLength(t *testing.T) {
	const sixMiB = 6 << 20
	cases := []struct {
		name  string
		steps func(ctx context.Context)
		size  SizeBucket
		bytes int64
	}{
		{"未压缩读到 EOF 后拼接预留失败仍已知", func(ctx context.Context) {
			NoteBodyEncoded(ctx, false)
			NoteBodyStreamComplete(ctx, sixMiB, 64<<20)
		}, SizeGT5M, sixMiB},
		{"压缩正文只读完原始报文为未知", func(ctx context.Context) {
			NoteBodyEncoded(ctx, true)
			NoteBodyStreamComplete(ctx, 1000, 64<<20)
		}, SizeUnknown, 0},
		{"完整解码后拼接被拒为已知", func(ctx context.Context) {
			NoteBodyEncoded(ctx, true)
			NoteBodyStreamComplete(ctx, 1000, 64<<20)
			NoteDecodeStart(ctx)
			NoteBodyStreamComplete(ctx, sixMiB, 64<<20)
		}, SizeGT5M, sixMiB},
		{"解压超限为未知", func(ctx context.Context) {
			NoteBodyEncoded(ctx, true)
			NoteBodyStreamComplete(ctx, 1000, 64<<20)
			NoteDecodeStart(ctx)
			NoteBodyStreamComplete(ctx, (64<<20)+1, 64<<20)
		}, SizeUnknown, 0},
		{"中途读断为未知", func(ctx context.Context) {
			NoteBodyEncoded(ctx, false)
		}, SizeUnknown, 0},
		{"预读后再读与模型改写后再读不覆盖", func(ctx context.Context) {
			NoteBodyEncoded(ctx, false)
			NoteBodyStreamComplete(ctx, (5<<20)-10, 64<<20)
			NoteIngressBody(ctx, (5<<20)+10)
			NoteBodyEncoded(ctx, true)
			NoteBodyStreamComplete(ctx, 3, 64<<20)
		}, SizeLE5M, (5 << 20) - 10},
		{"边界 1MiB 归小档", func(ctx context.Context) { NoteIngressBody(ctx, 1<<20) }, SizeLE1M, 1 << 20},
		{"边界 5MiB 归中档", func(ctx context.Context) { NoteIngressBody(ctx, 5<<20) }, SizeLE5M, 5 << 20},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agg, clock := newTestAggregator(t)
			settle(agg, -1, Settlement{GroupID: 4, Entrance: "POST /v1/responses"}, tc.steps)
			clock.Advance(time.Minute)
			snaps := agg.Seal(false)
			require.Len(t, snaps, 1)
			cell := totalCell(t, snaps[0], FamilyHTTPBody, tc.size)
			require.Equal(t, int64(1), cell.Requests)
			require.Equal(t, tc.bytes, cell.Bytes)
		})
	}
}

func TestBodyBufferRejectReasonFirstWins(t *testing.T) {
	agg, clock := newTestAggregator(t)
	settle(agg, 6<<20, Settlement{GroupID: 4, Entrance: "POST /v1/images/generations/async"}, func(ctx context.Context) {
		NoteBudgetReject(ctx, RejectHandoff)
		NoteBudgetReject(ctx, RejectIngress)
	})
	settle(agg, -1, Settlement{GroupID: 4, Entrance: "POST /v1/responses"}, func(ctx context.Context) {
		NoteBudgetReject(ctx, RejectIngress)
	})
	settle(agg, 6<<20, Settlement{GroupID: 4, Entrance: "POST /v1/responses"}, func(ctx context.Context) {
		NoteBudgetReject(ctx, RejectPatch)
	})
	clock.Advance(time.Minute)
	snap := agg.Seal(false)[0]
	large := totalCell(t, snap, FamilyHTTPBody, SizeGT5M)
	require.Equal(t, Cell{Requests: 2, Bytes: 12 << 20, RejectHandoff: 1, RejectPatch: 1}, large)
	unknown := totalCell(t, snap, FamilyHTTPBody, SizeUnknown)
	require.Equal(t, Cell{Requests: 1, RejectIngress: 1}, unknown)
	require.Equal(t, int64(2), large.Rejected())
}

func TestBodyBufferRetryOutcome(t *testing.T) {
	agg, clock := newTestAggregator(t)
	covered := Settlement{GroupID: 4, Entrance: "POST /v1/responses", RetryCovered: true}
	twice := func(ctx context.Context) { NoteAttempt(ctx); NoteAttempt(ctx) }

	// 只尝试一次：不进入重试统计。
	settle(agg, 10, covered, func(ctx context.Context) { NoteAttempt(ctx); NoteOutcome(ctx, false) })
	// 再次尝试后成功。
	settle(agg, 10, covered, func(ctx context.Context) { twice(ctx); NoteOutcome(ctx, false) })
	// 再次尝试后没有走到成功出口。
	settle(agg, 10, covered, twice)
	// 走到成功出口但转发结果标记了客户端断连：记取消，不记成功。
	settle(agg, 10, covered, func(ctx context.Context) { twice(ctx); NoteOutcome(ctx, true) })
	// 没有成功且结算时 context 已取消。
	canceled := covered
	canceled.ContextCanceled = true
	settle(agg, 10, canceled, twice)
	// 走到成功出口但结算时入口 context 已取消（例如断连后上游无新数据、排水超时
	// 后正常返回，既无断连标记也没有再写下游）：记取消，不记成功。
	settle(agg, 10, canceled, func(ctx context.Context) { twice(ctx); NoteOutcome(ctx, false) })
	// 走到成功出口，但向客户端写响应失败过（流式转发断连后照常收尾并返回成功）：记取消。
	settle(agg, 10, covered, func(ctx context.Context) {
		twice(ctx)
		FromContext(ctx).NoteClientWriteFailed()
		NoteOutcome(ctx, false)
	})
	// 不在覆盖范围的入口（如 Grok 视频）即使重试也不计。
	settle(agg, 10, Settlement{GroupID: 4, Entrance: "POST /v1/videos"}, func(ctx context.Context) { twice(ctx); NoteOutcome(ctx, false) })

	clock.Advance(time.Minute)
	snap := agg.Seal(false)[0]
	require.Equal(t, RetryCell{Requests: 6, Succeeded: 1, Failed: 1, Canceled: 4}, snap.RetryTotal)
	require.Equal(t, []RetryGroupEntry{{Group: 4, RetryCell: RetryCell{Requests: 6, Succeeded: 1, Failed: 1, Canceled: 4}}}, snap.RetryGroups)
}

func TestBodyBufferMinuteAttributionAndIdleMinutes(t *testing.T) {
	agg, clock := newTestAggregator(t)
	s := Settlement{GroupID: 1, Entrance: "POST /v1/responses"}
	settle(agg, 10, s, nil) // 11:59

	// 整点之后先提交、后封桶：请求归 12:00，不会落进 11:59。
	clock.Set(time.Date(2026, 12, 13, 12, 0, 0, 100e6, time.UTC))
	settle(agg, 10, s, nil)
	settle(agg, 10, s, nil)

	// 封桶延迟到 12:03：中间没有事件的分钟也各返回一份。
	clock.Set(time.Date(2026, 12, 13, 12, 3, 0, 700e6, time.UTC))
	snaps := agg.Seal(false)
	require.Len(t, snaps, 4)
	wantMinutes := []string{"11:59", "12:00", "12:01", "12:02"}
	wantRequests := []int64{1, 2, 0, 0}
	for i, snap := range snaps {
		require.Equal(t, wantMinutes[i], snap.Minute.Format("15:04"))
		require.Equal(t, wantRequests[i], totalCell(t, snap, FamilyHTTPBody, SizeLE1M).Requests)
		require.True(t, snap.Enabled)
		require.Equal(t, SnapshotVersion, snap.V)
	}
	require.True(t, snaps[0].Partial, "进程在分钟中途启动")
	require.InDelta(t, 30, snaps[0].EnabledSeconds, 0.001)
	require.False(t, snaps[1].Partial)
	require.InDelta(t, 60, snaps[2].EnabledSeconds, 0.001)

	require.Empty(t, agg.Seal(false), "同一分钟内不重复封存")
	final := agg.Seal(true)
	require.Len(t, final, 1)
	require.Equal(t, "12:03", final[0].Minute.Format("15:04"))
}

func TestBodyBufferDetailCapsKeepExactTotals(t *testing.T) {
	agg, clock := newTestAggregator(t)
	for g := 1; g <= maxGroupEntries; g++ {
		settle(agg, 10, Settlement{GroupID: int64(g), Entrance: "POST /v1/responses"}, nil)
	}
	// 超出三个上限的新 key 恰好贡献唯一一次 >5MiB 拒绝和唯一一次重试成功。
	settle(agg, 6<<20, Settlement{GroupID: 999999, Entrance: "POST /v1/embeddings", RetryCovered: true}, func(ctx context.Context) {
		NoteBudgetReject(ctx, RejectPatch)
		NoteAttempt(ctx)
		NoteAttempt(ctx)
		NoteOutcome(ctx, false)
	})
	clock.Advance(time.Minute)
	snap := agg.Seal(false)[0]

	require.True(t, snap.GroupsTruncated)
	require.True(t, snap.EntrancesTruncated)
	require.False(t, snap.RetryGroupsTruncated)
	require.Len(t, snap.Groups, maxGroupEntries)
	require.Len(t, snap.Entrances, maxEntranceEntries)
	require.Equal(t, Cell{Requests: 1, Bytes: 6 << 20, RejectPatch: 1}, totalCell(t, snap, FamilyHTTPBody, SizeGT5M))
	require.Equal(t, int64(maxGroupEntries), totalCell(t, snap, FamilyHTTPBody, SizeLE1M).Requests)
	require.Equal(t, RetryCell{Requests: 1, Succeeded: 1}, snap.RetryTotal)
}

func TestBodyBufferRetryGroupCap(t *testing.T) {
	agg, clock := newTestAggregator(t)
	retried := func(ctx context.Context) { NoteAttempt(ctx); NoteAttempt(ctx) }
	for g := 1; g <= maxRetryGroupEntries; g++ {
		settle(agg, 10, Settlement{GroupID: int64(g), Entrance: "POST /v1/responses", RetryCovered: true}, retried)
	}
	settle(agg, 10, Settlement{GroupID: 999999, Entrance: "POST /v1/responses", RetryCovered: true}, func(ctx context.Context) {
		retried(ctx)
		NoteOutcome(ctx, false)
	})
	clock.Advance(time.Minute)
	snap := agg.Seal(false)[0]
	require.True(t, snap.RetryGroupsTruncated)
	require.Len(t, snap.RetryGroups, maxRetryGroupEntries)
	require.Equal(t, RetryCell{Requests: maxRetryGroupEntries + 1, Succeeded: 1, Failed: maxRetryGroupEntries}, snap.RetryTotal)
}

func TestBodyBufferEntranceDetailKeepsBytes(t *testing.T) {
	agg, clock := newTestAggregator(t)
	settle(agg, 2<<20, Settlement{GroupID: 4, Entrance: "POST /v1/responses"}, nil)
	settle(agg, 3<<20, Settlement{GroupID: 4, Entrance: "POST /v1/chat/completions"}, nil)
	clock.Advance(time.Minute)
	snap := agg.Seal(false)[0]

	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	var restored Snapshot
	require.NoError(t, json.Unmarshal(raw, &restored))
	require.Equal(t, []EntranceEntry{
		{Group: 4, Entrance: "POST /v1/chat/completions", Size: "le_5m", Cell: Cell{Requests: 1, Bytes: 3 << 20}},
		{Group: 4, Entrance: "POST /v1/responses", Size: "le_5m", Cell: Cell{Requests: 1, Bytes: 2 << 20}},
	}, restored.Entrances)
	require.Equal(t, []GroupEntry{{Group: 4, Family: "http_body", Size: "le_5m", Cell: Cell{Requests: 2, Bytes: 5 << 20}}}, restored.Groups)
}

func TestBodyBufferSwitchGenerations(t *testing.T) {
	agg, clock := newTestAggregator(t)
	enabled, gen := agg.State()
	require.True(t, enabled)

	// 重复设置相同的值不递增代次，在途请求照常计入。
	inflight := NewRequest(agg, gen)
	agg.SetEnabled(true)
	_, sameGen := agg.State()
	require.Equal(t, gen, sameGen)
	inflight.Settle(Settlement{GroupID: 1, Entrance: "POST /v1/responses"})

	// 关闭后旧请求的结算与等待回调被丢弃。
	old := NewRequest(agg, gen)
	agg.waitEnter(gen)
	clock.Advance(10 * time.Second) // 11:59:40
	agg.SetEnabled(false)
	off, offGen := agg.State()
	require.False(t, off)
	require.Greater(t, offGen, gen)
	old.Settle(Settlement{GroupID: 1, Entrance: "POST /v1/responses"})
	agg.waitLeave(gen, waitLeave{entered: true, kind: waitPaired, ms: 5000})

	// 重新开启后旧请求仍然被丢弃，不污染新一代。
	clock.Advance(10 * time.Second) // 11:59:50
	agg.SetEnabled(true)
	_, newGen := agg.State()
	require.Greater(t, newGen, offGen)
	old.Settle(Settlement{GroupID: 1, Entrance: "POST /v1/responses"})
	agg.waitLeave(gen, waitLeave{entered: true, kind: waitPaired, ms: 5000})

	clock.Set(time.Date(2026, 12, 13, 12, 0, 30, 0, time.UTC))
	snap := agg.Seal(false)[0]
	require.Equal(t, int64(1), totalCell(t, snap, FamilyHTTPBody, SizeUnknown).Requests)
	require.Zero(t, snap.Wait.Paired)
	require.True(t, snap.Partial)
	// 11:59:30~40 与 11:59:50~12:00:00 共 20 秒启用；等待只在前 10 秒被积分。
	require.InDelta(t, 20, snap.EnabledSeconds, 0.001)
	require.Equal(t, int64(10000), snap.Wait.WaitingMs)
}

func TestBodyBufferDisabledMinute(t *testing.T) {
	agg, clock := newTestAggregator(t)
	agg.SetEnabled(false)
	clock.Set(time.Date(2026, 12, 13, 12, 2, 5, 0, time.UTC))
	snaps := agg.Seal(false)
	require.Len(t, snaps, 3)
	require.False(t, snaps[0].Enabled, "关闭之前没有经过任何启用时间")
	require.False(t, snaps[1].Enabled)
	require.False(t, snaps[2].Enabled)
	require.Zero(t, snaps[1].EnabledSeconds)
}

func TestBodyBufferWaitingIntegralSplitsAcrossMinutes(t *testing.T) {
	agg, clock := newTestAggregator(t)
	_, gen := agg.State()
	// 11:59:30 发完，12:04:00 才拿到响应头。
	agg.waitEnter(gen)
	clock.Set(time.Date(2026, 12, 13, 12, 1, 0, 0, time.UTC))
	mid := agg.Seal(false) // 等待尚未结束，已经过去的时间也要计入
	require.Len(t, mid, 2)
	require.Equal(t, int64(30000), mid[0].Wait.WaitingMs)
	require.Equal(t, int64(60000), mid[1].Wait.WaitingMs)

	clock.Set(time.Date(2026, 12, 13, 12, 4, 0, 0, time.UTC))
	agg.waitLeave(gen, waitLeave{entered: true, kind: waitPaired, ms: 270000, bytes: 1000})
	clock.Set(time.Date(2026, 12, 13, 12, 5, 0, 0, time.UTC))
	rest := agg.Seal(false)
	require.Len(t, rest, 4) // 12:01 12:02 12:03 12:04
	var inWindow int64
	for _, snap := range rest[:3] {
		require.Equal(t, int64(60000), snap.Wait.WaitingMs)
		require.Zero(t, snap.Wait.Paired)
		inWindow += snap.Wait.WaitingMs
	}
	// 12:00~13:00 的窗口只计入 4 分钟（12:00~12:04），不含 11:59 的 30 秒。
	require.Equal(t, int64(4*60000), inWindow+mid[1].Wait.WaitingMs)
	last := rest[3]
	require.Zero(t, last.Wait.WaitingMs)
	require.Equal(t, int64(1), last.Wait.Paired)
	require.Equal(t, int64(270000), last.Wait.SumMs)
	require.Equal(t, int64(1), last.Wait.Histogram[waitHistogramIndex(270000)])
	require.InDelta(t, 270000*1000.0, last.Wait.ByteMs, 0.5)
	require.Zero(t, last.Wait.SendsUnpaired)
	require.Zero(t, last.Wait.CallsWithoutSend)
}

// 分钟边界由墙上时间构造；聚合器内部的时刻必须不带单调时钟读数，否则两种时钟
// 的微小差异会让完整分钟的启用时长略小于 60 秒而被误判为 partial。
func TestBodyBufferClockStripsMonotonicReading(t *testing.T) {
	agg := NewAggregator(nil, true)
	require.True(t, agg.accountedAt == agg.accountedAt.Round(0), "accountedAt 不得带单调时钟读数")
	now := agg.now()
	require.True(t, now == now.Round(0), "聚合器取到的当前时间不得带单调时钟读数")

	// 用带单调读数的真实时刻做时钟，跨过若干分钟后每个完整分钟都恰好 60 秒。
	base := time.Now()
	var offset time.Duration
	clocked := NewAggregator(func() time.Time { return base.Add(offset) }, true)
	offset = 3*time.Minute + 10*time.Second
	snaps := clocked.Seal(false)
	require.GreaterOrEqual(t, len(snaps), 3)
	for _, snap := range snaps[1:] {
		require.False(t, snap.Partial, snap.Minute.String())
		require.Equal(t, float64(60), snap.EnabledSeconds)
	}
}

func TestBodyBufferWaitHistogramIndex(t *testing.T) {
	require.Equal(t, 0, waitHistogramIndex(0))
	require.Equal(t, 0, waitHistogramIndex(1000))
	require.Equal(t, 1, waitHistogramIndex(1001))
	require.Equal(t, WaitHistogramBuckets-2, waitHistogramIndex(300000))
	require.Equal(t, WaitHistogramBuckets-1, waitHistogramIndex(300001))
}

func TestBodyBufferConcurrentCommits(t *testing.T) {
	agg := NewAggregator(nil, true)
	const workers, perWorker = 16, 200
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				enabled, gen := agg.State()
				if !enabled {
					continue
				}
				req := NewRequest(agg, gen)
				ctx := WithRequest(context.Background(), req)
				var inner sync.WaitGroup
				inner.Add(2)
				go func() { defer inner.Done(); NoteIngressBody(ctx, 100); NoteAttempt(ctx) }()
				go func() { defer inner.Done(); NoteBudgetReject(ctx, RejectPatch); NoteAttempt(ctx) }()
				inner.Wait()
				agg.waitEnter(gen)
				agg.waitLeave(gen, waitLeave{entered: true, kind: waitPaired, ms: 1})
				req.Settle(Settlement{GroupID: int64(w % 4), Entrance: "POST /v1/responses", RetryCovered: true})
			}
		}(w)
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				agg.Seal(false)
			}
		}
	}()
	wg.Wait()
	close(done)

	var requests, paired, retried int64
	for _, snap := range agg.Seal(true) {
		requests += totalCell(t, snap, FamilyHTTPBody, SizeLE1M).Requests
		paired += snap.Wait.Paired
		retried += snap.RetryTotal.Requests
	}
	// 并发封存线程可能已经取走了更早的分钟；这里只断言没有多计。
	require.LessOrEqual(t, requests, int64(workers*perWorker))
	require.LessOrEqual(t, paired, int64(workers*perWorker))
	require.LessOrEqual(t, retried, int64(workers*perWorker))
}

func TestBodyBufferCgroupMemory(t *testing.T) {
	write := func(t *testing.T, path, content string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	t.Run("v2 按自身路径", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(root, "proc_cgroup")
		write(t, proc, "0::/docker/abc\n")
		write(t, filepath.Join(root, "sys", "docker", "abc", "memory.current"), "12345\n")
		used, path, ok := readCgroupMemory(proc, filepath.Join(root, "sys"))
		require.True(t, ok)
		require.Equal(t, int64(12345), used)
		require.Equal(t, "/docker/abc", path)
	})
	t.Run("v2 容器命名空间落在挂载根", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(root, "proc_cgroup")
		write(t, proc, "0::/\n")
		write(t, filepath.Join(root, "sys", "memory.current"), "777")
		used, path, ok := readCgroupMemory(proc, filepath.Join(root, "sys"))
		require.True(t, ok)
		require.Equal(t, int64(777), used)
		require.Equal(t, "/", path)
	})
	t.Run("v1", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(root, "proc_cgroup")
		write(t, proc, "12:cpu,cpuacct:/x\n5:memory:/kubepods/pod1\n")
		write(t, filepath.Join(root, "sys", "memory", "kubepods", "pod1", "memory.usage_in_bytes"), "4096\n")
		used, path, ok := readCgroupMemory(proc, filepath.Join(root, "sys"))
		require.True(t, ok)
		require.Equal(t, int64(4096), used)
		require.Equal(t, "/kubepods/pod1", path)
	})
	t.Run("读不到为缺测且不回退", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(root, "proc_cgroup")
		write(t, proc, "0::/docker/abc\n")
		_, path, ok := readCgroupMemory(proc, filepath.Join(root, "sys"))
		require.False(t, ok)
		require.Equal(t, "/docker/abc", path)
		_, _, ok = readCgroupMemory(filepath.Join(root, "missing"), filepath.Join(root, "sys"))
		require.False(t, ok)
	})
	t.Run("内容非法为缺测", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(root, "proc_cgroup")
		write(t, proc, "0::/\n")
		write(t, filepath.Join(root, "sys", "memory.current"), "max\n")
		_, _, ok := readCgroupMemory(proc, filepath.Join(root, "sys"))
		require.False(t, ok)
	})
}

func TestBodyBufferHeapObjects(t *testing.T) {
	heap, ok := HeapObjectsBytes()
	require.True(t, ok)
	require.Positive(t, heap)
}

// Spill 为空时快照 JSON 里没有这个字段；非空时原样输出。
func TestBodyBufferSnapshotSpillField(t *testing.T) {
	snap := Snapshot{V: SnapshotVersion}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "spill") {
		t.Fatalf("empty spill must be omitted: %s", raw)
	}
	snap.Spill = json.RawMessage(`{"v":1,"admitted":3}`)
	raw, err = json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"spill":{"v":1,"admitted":3}`) {
		t.Fatalf("spill must be embedded verbatim: %s", raw)
	}
	var back Snapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Spill) != `{"v":1,"admitted":3}` {
		t.Fatalf("round trip lost spill: %s", back.Spill)
	}
}
