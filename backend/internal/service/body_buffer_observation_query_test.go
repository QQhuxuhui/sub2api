//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/stretchr/testify/require"
)

func bbInt64(v int64) *int64 { return &v }

type bbProc struct {
	id      string
	host    string
	pid     int
	started time.Time
	cgroup  string
}

var (
	bbProcA = bbProc{id: "uuid-a", host: "gw1", pid: 10, started: bodyBufferT0.Add(-time.Hour), cgroup: "/docker/a"}
	bbProcB = bbProc{id: "uuid-b", host: "gw2", pid: 20, started: bodyBufferT0.Add(-time.Hour), cgroup: "/docker/b"}
)

// bbSnap 生成带进程身份与内存样本的快照。sampledOffset 是相对该分钟结束的偏移。
func bbSnap(p bbProc, minute time.Time, budgetUsed, heap, container int64) bodyobs.Snapshot {
	sampledAt := minute.Add(time.Minute + time.Second)
	return bodyobs.Snapshot{
		Host: p.host, PID: p.pid, ProcStartedAt: p.started, Cgroup: p.cgroup,
		SampledAt: &sampledAt,
		Mem: &bodyobs.MemSample{
			BudgetUsed: budgetUsed, BudgetLimit: 1000,
			HeapObjects: bbInt64(heap), Container: bbInt64(container),
		},
	}
}

func bbMetrics(t *testing.T, repo *bodyBufferFakeRepo, now time.Time, q BodyBufferMetricsQuery) *BodyBufferMetrics {
	t.Helper()
	svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, now)
	out, err := svc.Metrics(context.Background(), q)
	require.NoError(t, err)
	return out
}

func TestBodyBufferMetricsRangeAndGranularity(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	now := bodyBufferT0.Add(3*time.Hour + 20*time.Second)
	svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, now)
	ctx := context.Background()

	// 起止不在整分钟：向下取整；结束截到最近已结束的分钟。
	out, err := svc.Metrics(ctx, BodyBufferMetricsQuery{
		Start: bodyBufferT0.Add(30 * time.Second),
		End:   now.Add(time.Hour),
	})
	require.NoError(t, err)
	require.Equal(t, bodyBufferT0, out.EffectiveStart)
	require.Equal(t, bodyBufferT0.Add(3*time.Hour), out.EffectiveEnd)
	require.Equal(t, 300, out.BucketSeconds)
	require.Len(t, out.Points, 36)
	require.Equal(t, 180, out.Summary.MinutesExpected)
	require.Zero(t, out.Summary.MinutesPresent)
	require.Equal(t, 36, out.Summary.IncompletePoints)
	require.Equal(t, "http_body", out.Family)
	for _, p := range out.Points {
		require.Nil(t, p.Data, "没有任何快照的展示桶为 null")
		require.Equal(t, 5, p.MinutesExpected)
		require.True(t, p.Incomplete)
	}

	short, err := svc.Metrics(ctx, BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(2 * time.Hour)})
	require.NoError(t, err)
	require.Equal(t, 60, short.BucketSeconds)
	require.Len(t, short.Points, 120)

	long, err := svc.Metrics(ctx, BodyBufferMetricsQuery{Start: now.Add(-7 * 24 * time.Hour), End: now})
	require.NoError(t, err)
	require.Equal(t, 3600, long.BucketSeconds)
	require.Equal(t, 7*24*60, long.Summary.MinutesExpected)

	for _, bad := range []BodyBufferMetricsQuery{
		{Start: bodyBufferT0, End: bodyBufferT0},
		{Start: bodyBufferT0.Add(time.Hour), End: bodyBufferT0},
		{Start: now.Add(-8 * 24 * time.Hour), End: now},
		{Start: now.Add(time.Hour), End: now.Add(2 * time.Hour)}, // 截断后为空
	} {
		_, err := svc.Metrics(ctx, bad)
		require.ErrorIs(t, err, ErrBodyBufferInvalidRange)
	}
	_, err = svc.Metrics(ctx, BodyBufferMetricsQuery{Start: bodyBufferT0, End: now, Family: "nope"})
	require.ErrorIs(t, err, ErrBodyBufferInvalidFamily)
}

func TestBodyBufferMetricsFamilyGroupAndRates(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	m0 := bodyBufferT0
	snap := bbSnap(bbProcA, m0, 400, 2000, 3000)
	snap.Totals = []bodyobs.TotalEntry{
		{Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 10, Bytes: 100, RejectIngress: 1, RejectHandoff: 1, RejectPatch: 2}},
		{Family: "http_body", Size: "unknown", Cell: bodyobs.Cell{Requests: 3, RejectIngress: 3}},
		{Family: "google", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 50, Bytes: 500, RejectIngress: 50}},
	}
	snap.Groups = []bodyobs.GroupEntry{
		{Group: 4, Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 8, Bytes: 80, RejectPatch: 2}},
		{Group: 4, Family: "google", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 5, RejectIngress: 5}},
		{Group: 9, Family: "google", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 45, RejectIngress: 45}},
	}
	// 100 个成功、100 个取消：成功率 50%，取消不从分母里扣掉。
	snap.RetryTotal = bodyobs.RetryCell{Requests: 200, Succeeded: 100, Canceled: 100}
	snap.RetryGroups = []bodyobs.RetryGroupEntry{{Group: 4, RetryCell: bodyobs.RetryCell{Requests: 4, Succeeded: 1, Failed: 3}}}
	snap.Wait.Histogram[0] = 5 // ≤1s
	snap.Wait.Histogram[3] = 5 // 5~10s
	snap.Wait.Paired, snap.Wait.SumMs, snap.Wait.WaitingMs = 10, 40000, 41000
	snap.Wait.CallsWithoutSend, snap.Wait.SendsUnpaired = 2, 1
	repo.put(t, m0, bbProcA.id, snap)

	now := m0.Add(time.Minute + time.Second)
	q := BodyBufferMetricsQuery{Start: m0, End: m0.Add(time.Minute)}

	all := bbMetrics(t, repo, now, q)
	require.Len(t, all.Points, 1)
	data := all.Points[0].Data
	require.NotNil(t, data)
	require.False(t, all.Points[0].Incomplete)
	require.Equal(t, 1, all.Points[0].MinutesPresent)
	require.Equal(t, int64(10), data.Sizes.GT5M.Requests, "默认只统计 http_body，不混入 Gemini")
	require.Equal(t, int64(4), data.Sizes.GT5M.Rejected())
	require.InDelta(t, 0.4, *all.Summary.LargeRejectRate, 1e-9)
	require.Equal(t, int64(3), all.Summary.UnknownSizeRejected)
	require.InDelta(t, 0.5, *data.Retry.SuccessRate, 1e-9)
	require.Equal(t, int64(100), data.Retry.Canceled)
	require.InDelta(t, 1000, *data.Wait.P50Ms, 1e-6)
	require.InDelta(t, 9000, *data.Wait.P90Ms, 1e-6)
	require.Equal(t, int64(41000), all.Summary.Wait.WaitingMs)
	require.Equal(t, int64(2), all.Summary.Wait.CallsWithoutSend)
	require.InDelta(t, 400, *data.Mem.BudgetUsed.Peak, 1e-9)
	require.InDelta(t, 2000, *data.Mem.HeapObjects.Avg, 1e-9)
	require.InDelta(t, 3000, *data.Mem.Container.Peak, 1e-9)
	require.Equal(t, 1, data.Mem.Container.Samples)
	require.Equal(t, BodyBufferRetryRoutes, all.Coverage.RetryRoutes)
	require.Contains(t, all.Coverage.RetryNotCovered, "websocket")

	q.Family = "google"
	google := bbMetrics(t, repo, now, q)
	require.Equal(t, int64(50), google.Points[0].Data.Sizes.GT5M.Requests)
	// 摘要固定用 http_body 口径，不随图表的 family 筛选变化。
	require.Equal(t, int64(10), google.Summary.Sizes.GT5M.Requests)
	require.InDelta(t, 0.4, *google.Summary.LargeRejectRate, 1e-9)
	require.Equal(t, int64(3), google.Summary.UnknownSizeRejected)
	require.InDelta(t, 0.5, *google.Points[0].Data.Retry.SuccessRate, 1e-9, "重试序列不受 family 影响")

	q.Family = BodyBufferFamilyAll
	everything := bbMetrics(t, repo, now, q)
	require.Equal(t, int64(60), everything.Points[0].Data.Sizes.GT5M.Requests)
	require.Equal(t, int64(10), everything.Summary.Sizes.GT5M.Requests)
	require.InDelta(t, 0.4, *everything.Summary.LargeRejectRate, 1e-9)

	// 分组筛选只作用于请求、拒绝、重试；等待与内存是全局的。
	q.Family = ""
	q.GroupID = bbInt64(4)
	group := bbMetrics(t, repo, now, q)
	gd := group.Points[0].Data
	require.Equal(t, int64(8), gd.Sizes.GT5M.Requests)
	require.Equal(t, int64(2), gd.Sizes.GT5M.RejectPatch)
	require.InDelta(t, 0.25, *gd.Retry.SuccessRate, 1e-9)
	require.Equal(t, int64(10), gd.Wait.Paired)
	require.InDelta(t, 400, *gd.Mem.BudgetUsed.Peak, 1e-9)
	require.False(t, group.Points[0].Incomplete)
	require.Equal(t, int64(8), group.Summary.Sizes.GT5M.Requests, "摘要仍受分组筛选")
	require.InDelta(t, 0.25, *group.Summary.LargeRejectRate, 1e-9)

	q.GroupID = bbInt64(777)
	none := bbMetrics(t, repo, now, q)
	require.NotNil(t, none.Points[0].Data)
	require.Zero(t, none.Points[0].Data.Sizes.GT5M.Requests)
	require.Nil(t, none.Points[0].Data.Retry.SuccessRate, "分母为 0 时为 null")
	require.Nil(t, none.Summary.LargeRejectRate)
}

func TestBodyBufferMetricsTruncationAndPartialMarkIncomplete(t *testing.T) {
	now := bodyBufferT0.Add(time.Minute + time.Second)
	q := BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(time.Minute)}

	t.Run("分组明细被截断只影响带分组的查询", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		snap := bbSnap(bbProcA, bodyBufferT0, 1, 1, 1)
		snap.GroupsTruncated = true
		repo.put(t, bodyBufferT0, bbProcA.id, snap)
		require.False(t, bbMetrics(t, repo, now, q).Points[0].Incomplete)
		withGroup := q
		withGroup.GroupID = bbInt64(4)
		require.True(t, bbMetrics(t, repo, now, withGroup).Points[0].Incomplete)
	})

	t.Run("partial 快照", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		snap := bbSnap(bbProcA, bodyBufferT0, 1, 1, 1)
		snap.Partial = true
		snap.EnabledSeconds = 20
		repo.put(t, bodyBufferT0, bbProcA.id, snap)
		out := bbMetrics(t, repo, now, q)
		require.True(t, out.Points[0].Incomplete)
		require.Equal(t, 1, out.Summary.IncompletePoints)
	})
}

func TestBodyBufferMetricsMemoryMerge(t *testing.T) {
	now := bodyBufferT0.Add(time.Minute + 5*time.Second)
	q := BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(time.Minute)}

	t.Run("同机先停后启不重复计", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		old := bbSnap(bbProcA, bodyBufferT0, 400, 2000, 3000)
		old.Final = true
		early := bodyBufferT0.Add(20 * time.Second)
		old.SampledAt = &early
		old.Totals = []bodyobs.TotalEntry{{Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 3}}}
		restarted := bbProc{id: "uuid-a2", host: bbProcA.host, pid: 11, started: bodyBufferT0.Add(25 * time.Second), cgroup: bbProcA.cgroup}
		fresh := bbSnap(restarted, bodyBufferT0, 100, 500, 3500)
		fresh.Totals = []bodyobs.TotalEntry{{Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 2}}}
		repo.put(t, bodyBufferT0, bbProcA.id, old)
		repo.put(t, bodyBufferT0, restarted.id, fresh)

		data := bbMetrics(t, repo, now, q).Points[0].Data
		require.Equal(t, int64(5), data.Sizes.LE1M.Requests, "请求计数两份相加")
		require.InDelta(t, 100, *data.Mem.BudgetUsed.Peak, 1e-9)
		require.InDelta(t, 500, *data.Mem.HeapObjects.Peak, 1e-9)
		require.InDelta(t, 3500, *data.Mem.Container.Peak, 1e-9, "同一 cgroup 只取较晚的一份")
	})

	t.Run("同机双进程并存且共享 cgroup", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		second := bbProc{id: "uuid-a2", host: bbProcA.host, pid: 11, started: bbProcA.started, cgroup: bbProcA.cgroup}
		repo.put(t, bodyBufferT0, bbProcA.id, bbSnap(bbProcA, bodyBufferT0, 400, 2000, 3000))
		repo.put(t, bodyBufferT0, second.id, bbSnap(second, bodyBufferT0, 100, 500, 3000))
		data := bbMetrics(t, repo, now, q).Points[0].Data
		require.InDelta(t, 500, *data.Mem.BudgetUsed.Peak, 1e-9, "进程级指标相加")
		require.InDelta(t, 2500, *data.Mem.HeapObjects.Peak, 1e-9)
		require.InDelta(t, 3000, *data.Mem.Container.Peak, 1e-9, "共享的 cgroup 只算一次")
	})

	t.Run("不同机器各自的 cgroup 相加", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		repo.put(t, bodyBufferT0, bbProcA.id, bbSnap(bbProcA, bodyBufferT0, 400, 2000, 3000))
		repo.put(t, bodyBufferT0, bbProcB.id, bbSnap(bbProcB, bodyBufferT0, 100, 500, 1000))
		data := bbMetrics(t, repo, now, q).Points[0].Data
		require.InDelta(t, 500, *data.Mem.BudgetUsed.Peak, 1e-9)
		require.InDelta(t, 4000, *data.Mem.Container.Peak, 1e-9)
	})

	t.Run("cgroup 读不到为缺测，其余两层照常", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		snap := bbSnap(bbProcA, bodyBufferT0, 400, 2000, 0)
		snap.Mem.Container = nil
		snap.Cgroup = ""
		repo.put(t, bodyBufferT0, bbProcA.id, snap)
		data := bbMetrics(t, repo, now, q).Points[0].Data
		require.Nil(t, data.Mem.Container.Peak)
		require.Zero(t, data.Mem.Container.Samples)
		require.InDelta(t, 400, *data.Mem.BudgetUsed.Peak, 1e-9)
	})

	t.Run("一台正常、一台封桶延迟：那一分钟的内存整体缺测", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		a := bbSnap(bbProcA, bodyBufferT0, 400, 2000, 1<<30)
		a.Totals = []bodyobs.TotalEntry{{Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 2}}}
		// B 的封桶被延迟：这一分钟只有计数，没有内存样本。
		delayed := bodyobs.Snapshot{Host: bbProcB.host, PID: bbProcB.pid, ProcStartedAt: bbProcB.started, Cgroup: bbProcB.cgroup}
		delayed.Totals = []bodyobs.TotalEntry{{Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 3}}}
		repo.put(t, bodyBufferT0, bbProcA.id, a)
		repo.put(t, bodyBufferT0, bbProcB.id, delayed)

		point := bbMetrics(t, repo, now, q).Points[0]
		require.Equal(t, int64(5), point.Data.Sizes.LE1M.Requests, "计数照常相加")
		require.Nil(t, point.Data.Mem.BudgetUsed.Peak, "只有部分进程的用量不得当成总量")
		require.Nil(t, point.Data.Mem.HeapObjects.Peak)
		require.Nil(t, point.Data.Mem.Container.Peak)
		require.Zero(t, point.Data.Mem.Container.Samples)
		require.True(t, point.Incomplete, "内存缺测的点不得算完整")
		require.Equal(t, 1, point.MinutesPresent, "实例覆盖仍然齐全")
	})

	t.Run("60 分钟里缺一个内存样本：窗口不能当作合格基线", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		for i := 0; i < 60; i++ {
			at := bodyBufferT0.Add(time.Duration(i) * time.Minute)
			snap := bbSnap(bbProcA, at, 100, 100, 100)
			if i == 30 {
				snap.Mem, snap.SampledAt = nil, nil
			}
			repo.put(t, at, bbProcA.id, snap)
		}
		end := bodyBufferT0.Add(time.Hour)
		out := bbMetrics(t, repo, end.Add(time.Second), BodyBufferMetricsQuery{Start: bodyBufferT0, End: end})
		require.Equal(t, 60, out.Summary.MinutesPresent)
		require.Equal(t, 1, out.Summary.IncompletePoints)
		require.True(t, out.Points[30].Incomplete)
		require.Equal(t, 59, out.Summary.Mem.BudgetUsed.Samples)
	})

	t.Run("没有内存样本的分钟不参与内存统计", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		snap := bodyobs.Snapshot{Host: bbProcA.host, PID: bbProcA.pid, ProcStartedAt: bbProcA.started}
		repo.put(t, bodyBufferT0, bbProcA.id, snap)
		out := bbMetrics(t, repo, now, q)
		require.Equal(t, 1, out.Points[0].MinutesPresent)
		require.True(t, out.Points[0].Incomplete)
		require.Nil(t, out.Points[0].Data.Mem.BudgetUsed.Avg)
	})
}

func TestBodyBufferMetricsInstanceCoverage(t *testing.T) {
	minute := func(i int) time.Time { return bodyBufferT0.Add(time.Duration(i) * time.Minute) }
	t.Run("某进程连续两分钟丢写，两分钟都不完整", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		for i := 0; i < 5; i++ {
			a := bbSnap(bbProcA, minute(i), 100, 100, 100)
			a.Totals = []bodyobs.TotalEntry{{Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 1}}}
			repo.put(t, minute(i), bbProcA.id, a)
			if i == 2 || i == 3 {
				continue // B 丢写
			}
			repo.put(t, minute(i), bbProcB.id, bbSnap(bbProcB, minute(i), 50, 50, 50))
		}
		out := bbMetrics(t, repo, minute(5).Add(time.Second), BodyBufferMetricsQuery{Start: minute(0), End: minute(5)})
		require.Len(t, out.Points, 5)
		incomplete := []bool{false, false, true, true, false}
		for i, p := range out.Points {
			require.Equal(t, incomplete[i], p.Incomplete, "minute %d", i)
			require.NotNil(t, p.Data)
			require.Equal(t, int64(1), p.Data.Sizes.LE1M.Requests, "已有的计数仍然返回")
		}
		require.Equal(t, 0, out.Points[2].MinutesPresent)
		require.Nil(t, out.Points[2].Data.Mem.BudgetUsed.Avg, "不完整的分钟不参与内存统计")
		require.InDelta(t, 150, *out.Points[4].Data.Mem.BudgetUsed.Peak, 1e-9)
		require.Equal(t, 3, out.Summary.MinutesPresent)
		require.Equal(t, 2, out.Summary.IncompletePoints)
	})

	t.Run("查询窗口恰从丢写处开始，靠窗口前的状态识别", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		repo.put(t, minute(-1), bbProcA.id, bbSnap(bbProcA, minute(-1), 100, 100, 100))
		repo.put(t, minute(-1), bbProcB.id, bbSnap(bbProcB, minute(-1), 50, 50, 50))
		repo.put(t, minute(0), bbProcA.id, bbSnap(bbProcA, minute(0), 100, 100, 100))
		out := bbMetrics(t, repo, minute(1).Add(time.Second), BodyBufferMetricsQuery{Start: minute(0), End: minute(1)})
		require.True(t, out.Points[0].Incomplete)
		require.Zero(t, out.Points[0].MinutesPresent)
	})

	t.Run("写出 final 快照的进程不再算应到", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		last := bbSnap(bbProcB, minute(0), 50, 50, 50)
		last.Final = true
		repo.put(t, minute(0), bbProcA.id, bbSnap(bbProcA, minute(0), 100, 100, 100))
		repo.put(t, minute(0), bbProcB.id, last)
		repo.put(t, minute(1), bbProcA.id, bbSnap(bbProcA, minute(1), 100, 100, 100))
		out := bbMetrics(t, repo, minute(2).Add(time.Second), BodyBufferMetricsQuery{Start: minute(0), End: minute(2)})
		require.False(t, out.Points[1].Incomplete)
		require.Equal(t, 2, out.Summary.MinutesPresent)
	})

	t.Run("缺席超过回看时长视为已退出", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		repo.put(t, minute(0), bbProcB.id, bbSnap(bbProcB, minute(0), 50, 50, 50))
		for i := 0; i <= 12; i++ {
			repo.put(t, minute(i), bbProcA.id, bbSnap(bbProcA, minute(i), 100, 100, 100))
		}
		out := bbMetrics(t, repo, minute(13).Add(time.Second), BodyBufferMetricsQuery{Start: minute(0), End: minute(13)})
		require.False(t, out.Points[0].Incomplete)
		require.True(t, out.Points[1].Incomplete)
		require.True(t, out.Points[10].Incomplete)
		require.False(t, out.Points[11].Incomplete, "超过 10 分钟没有出现，不再等它")
		require.False(t, out.Points[12].Incomplete)
	})

	t.Run("五分钟展示桶内缺一分钟", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		for i := 0; i < 180; i++ {
			if i == 2 {
				continue
			}
			repo.put(t, minute(i), bbProcA.id, bbSnap(bbProcA, minute(i), int64(100+i), 100, 100))
		}
		out := bbMetrics(t, repo, minute(180).Add(time.Second), BodyBufferMetricsQuery{Start: minute(0), End: minute(180)})
		require.Equal(t, 300, out.BucketSeconds)
		first := out.Points[0]
		require.True(t, first.Incomplete)
		require.Equal(t, 5, first.MinutesExpected)
		require.Equal(t, 4, first.MinutesPresent)
		require.InDelta(t, 104, *first.Data.Mem.BudgetUsed.Peak, 1e-9)
		require.InDelta(t, (100+101+103+104)/4.0, *first.Data.Mem.BudgetUsed.Avg, 1e-9)
		require.Equal(t, 4, first.Data.Mem.BudgetUsed.Samples)
		require.False(t, out.Points[1].Incomplete)
		require.Equal(t, 1, out.Summary.IncompletePoints)
		require.Equal(t, 179, out.Summary.MinutesPresent)
	})
}

// 查询逐行读取：只发一次扫描，回看段从 start-10 分钟开始；只有带分组的查询才要
// 分组明细；入口明细从不读取。
func TestBodyBufferMetricsScansOnceWithProjection(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	start := bodyBufferT0
	end := start.Add(25 * time.Hour)
	marks := []time.Time{start, start.Add(6 * time.Hour), start.Add(6*time.Hour + time.Minute), end.Add(-time.Minute)}
	for _, at := range marks {
		snap := bbSnap(bbProcA, at, 100, 100, 100)
		snap.Totals = []bodyobs.TotalEntry{{Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 1, RejectPatch: 1}}}
		snap.Groups = []bodyobs.GroupEntry{{Group: 4, Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 1, RejectPatch: 1}}}
		snap.Entrances = []bodyobs.EntranceEntry{{Group: 4, Entrance: "POST /v1/responses", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 1}}}
		repo.put(t, at, bbProcA.id, snap)
	}
	// 只在回看段出现过的进程：窗口第一分钟算不完整。
	repo.put(t, start.Add(-time.Minute), bbProcB.id, bbSnap(bbProcB, start.Add(-time.Minute), 50, 50, 50))

	svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, end.Add(time.Second))
	out, err := svc.Metrics(context.Background(), BodyBufferMetricsQuery{Start: start, End: end})
	require.NoError(t, err)
	require.Equal(t, []bodyBufferScanCall{{start: start.Add(-bodyBufferPresenceLookback), end: end, includeGroups: false}}, repo.scanCalls)
	require.Equal(t, int64(len(marks)), out.Summary.Sizes.GT5M.Requests)
	require.Equal(t, 3600, out.BucketSeconds)
	require.Equal(t, len(marks)-1, out.Summary.MinutesPresent, "应到进程的状态跨行保留")
	require.Equal(t, 25*60, out.Summary.MinutesExpected)

	grouped, err := svc.Metrics(context.Background(), BodyBufferMetricsQuery{Start: start, End: end, GroupID: bbInt64(4)})
	require.NoError(t, err)
	require.True(t, repo.scanCalls[1].includeGroups)
	require.Equal(t, int64(len(marks)), grouped.Summary.Sizes.GT5M.Requests)
}

// 状态指示用的「最近情况」：只看有效区间的最后 10 分钟，口径固定为 http_body。
func TestBodyBufferMetricsRecent(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	minute := func(i int) time.Time { return bodyBufferT0.Add(time.Duration(i) * time.Minute) }
	for i := 0; i < 30; i++ {
		snap := bbSnap(bbProcA, minute(i), int64(100+i), 100, 100)
		cell := bodyobs.Cell{Requests: 10}
		if i == 5 || i == 25 {
			cell.RejectIngress = 2 // 第 5 分钟在窗口外，第 25 分钟在最近 10 分钟内
		}
		snap.Totals = []bodyobs.TotalEntry{
			{Family: "http_body", Size: "le_1m", Cell: cell},
			{Family: "google", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 99, RejectIngress: 99}},
		}
		if i == 29 {
			snap.Mem, snap.SampledAt = nil, nil // 最后一分钟没有内存样本，取前一分钟的
		}
		repo.put(t, minute(i), bbProcA.id, snap)
	}
	out := bbMetrics(t, repo, minute(30).Add(time.Second), BodyBufferMetricsQuery{Start: minute(0), End: minute(30), Family: "google"})
	require.Equal(t, 10, out.Recent.Minutes)
	require.Equal(t, int64(100), out.Recent.Requests, "不混入 Gemini，也不随 family 筛选变化")
	require.Equal(t, int64(2), out.Recent.Rejected)
	require.InDelta(t, 128, *out.Recent.BudgetUsed, 1e-9)
	require.InDelta(t, 1000, *out.Recent.BudgetLimit, 1e-9)

	// 区间比 10 分钟短时只看区间内的分钟；没有数据时为零且内存缺测。
	short := bbMetrics(t, repo, minute(40).Add(time.Second), BodyBufferMetricsQuery{Start: minute(35), End: minute(38)})
	require.Equal(t, 3, short.Recent.Minutes)
	require.Zero(t, short.Recent.Requests)
	require.Nil(t, short.Recent.BudgetUsed)
}

func TestBodyBufferGroupsBreakdown(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	minute := func(i int) time.Time { return bodyBufferT0.Add(time.Duration(i) * time.Minute) }
	for i := 0; i < 3; i++ {
		snap := bbSnap(bbProcA, minute(i), 1, 1, 1)
		snap.Groups = []bodyobs.GroupEntry{
			{Group: 4, Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 10, RejectIngress: 2, RejectPatch: 1}},
			{Group: 4, Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 100}},
			{Group: 9, Family: "google", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 50, RejectIngress: 50}},
			{Group: 3, Family: "http_body", Size: "le_5m", Cell: bodyobs.Cell{Requests: 20, RejectHandoff: 1}},
			{Group: 7, Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 500}},
		}
		snap.GroupsTruncated = i == 1
		repo.put(t, minute(i), bbProcA.id, snap)
	}
	svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, minute(3).Add(time.Second))
	out, err := svc.Groups(context.Background(), minute(0).Add(20*time.Second), minute(10))
	require.NoError(t, err)
	require.Equal(t, minute(0), out.EffectiveStart)
	require.Equal(t, minute(3), out.EffectiveEnd)
	require.True(t, out.Truncated)
	require.Equal(t, []BodyBufferGroupRow{
		{GroupID: 4, Requests: 330, Rejected: 9, LargeRequests: 30, LargeRejected: 9},
		{GroupID: 3, Requests: 60, Rejected: 3},
		{GroupID: 7, Requests: 1500},
	}, out.Groups, "只算 http_body，按被拒数从多到少")
	require.True(t, repo.scanCalls[len(repo.scanCalls)-1].includeGroups)

	_, err = svc.Groups(context.Background(), minute(5), minute(1))
	require.ErrorIs(t, err, ErrBodyBufferInvalidRange)

	// 行数上限。
	big := newBodyBufferFakeRepo()
	snap := bbSnap(bbProcA, minute(0), 1, 1, 1)
	for g := 1; g <= bodyBufferGroupsLimit+5; g++ {
		snap.Groups = append(snap.Groups, bodyobs.GroupEntry{Group: int64(g), Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: int64(g)}})
	}
	big.put(t, minute(0), bbProcA.id, snap)
	bigSvc, _ := newBodyBufferTestService(big, &bodyBufferFakeSettings{}, minute(1).Add(time.Second))
	top, err := bigSvc.Groups(context.Background(), minute(0), minute(1))
	require.NoError(t, err)
	require.Len(t, top.Groups, bodyBufferGroupsLimit)
	require.Equal(t, int64(bodyBufferGroupsLimit+5), top.Groups[0].GroupID)
}

func TestBodyBufferWaitQuantile(t *testing.T) {
	require.Nil(t, bodyBufferWaitQuantile(bodyobs.WaitStats{}, 0.5))

	var inf bodyobs.WaitStats
	inf.Histogram[bodyobs.WaitHistogramBuckets-1] = 4
	require.InDelta(t, 300000, *bodyBufferWaitQuantile(inf, 0.9), 1e-9, "落在 +Inf 桶返回下界")

	var one bodyobs.WaitStats
	one.Histogram[1] = 10 // 1~2s
	require.InDelta(t, 1500, *bodyBufferWaitQuantile(one, 0.5), 1e-9)
	require.InDelta(t, 1900, *bodyBufferWaitQuantile(one, 0.9), 1e-9)
}
