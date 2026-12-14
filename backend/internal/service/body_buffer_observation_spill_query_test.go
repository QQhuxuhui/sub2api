//go:build unit

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBodyBufferMetricsSpill(t *testing.T) {
	now := bodyBufferT0.Add(3*time.Minute + 5*time.Second)
	q := BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(3 * time.Minute)}

	repo := newBodyBufferFakeRepo()
	// 第 0 分钟：两个实例都带瞬时量，计数与盘上字节按实例相加。
	a0 := bbSnap(bbProcA, bodyBufferT0, 400, 2000, 3000)
	a0.Spill = json.RawMessage(`{"v":1,"instant":true,"live_bytes":300,"integration":{"released":4,"released_bytes":4000,"readbacks":2,"local_faults":{"read_timeout":1,"read_io":2}}}`)
	b0 := bbSnap(bbProcB, bodyBufferT0, 100, 500, 1000)
	b0.Spill = json.RawMessage(`{"v":1,"instant":true,"live_bytes":200,"integration":{"released":1,"released_bytes":1000,"readbacks":0}}`)
	repo.put(t, bodyBufferT0, bbProcA.id, a0)
	repo.put(t, bodyBufferT0, bbProcB.id, b0)
	// 第 1 分钟：补封的分钟不带瞬时量，计数照算，盘上字节缺测而不是记成 0。
	m1 := bodyBufferT0.Add(time.Minute)
	a1 := bbSnap(bbProcA, m1, 400, 2000, 3000)
	a1.Spill = json.RawMessage(`{"v":1,"live_bytes":0,"integration":{"released":2,"released_bytes":500,"readbacks":1}}`)
	repo.put(t, m1, bbProcA.id, a1)
	repo.put(t, m1, bbProcB.id, bbSnap(bbProcB, m1, 100, 500, 1000))
	// 第 2 分钟：没有任何实例带落盘数据。
	m2 := bodyBufferT0.Add(2 * time.Minute)
	repo.put(t, m2, bbProcA.id, bbSnap(bbProcA, m2, 400, 2000, 3000))
	repo.put(t, m2, bbProcB.id, bbSnap(bbProcB, m2, 100, 500, 1000))

	out := bbMetrics(t, repo, now, q)
	require.Len(t, out.Points, 3)

	p0 := out.Points[0].Data.Spill
	require.NotNil(t, p0)
	require.Equal(t, int64(5), p0.Released)
	require.Equal(t, int64(5000), p0.ReleasedBytes)
	require.Equal(t, int64(2), p0.Readbacks)
	require.Equal(t, int64(3), p0.Faults)
	require.InDelta(t, 500, *p0.LiveBytes.Avg, 1e-9)

	p1 := out.Points[1].Data.Spill
	require.NotNil(t, p1)
	require.Equal(t, int64(2), p1.Released)
	require.Nil(t, p1.LiveBytes.Avg, "没有瞬时量的分钟不给盘上字节")

	require.Nil(t, out.Points[2].Data.Spill, "没有落盘数据的桶为 nil")

	sum := out.Summary.Spill
	require.NotNil(t, sum)
	require.Equal(t, int64(7), sum.Released)
	require.Equal(t, int64(5500), sum.ReleasedBytes)
	require.Equal(t, int64(3), sum.Readbacks)
	require.Equal(t, int64(3), sum.Faults)
	require.InDelta(t, 500, *sum.LiveBytes.Peak, 1e-9)
	require.Equal(t, 1, sum.LiveBytes.Samples)

	// 落盘是全局量：带分组筛选时照样返回。
	grouped := bbMetrics(t, repo, now, BodyBufferMetricsQuery{Start: q.Start, End: q.End, GroupID: bbInt64(4)})
	require.Equal(t, int64(7), grouped.Summary.Spill.Released)
}

func TestBodyBufferMetricsWithoutSpill(t *testing.T) {
	now := bodyBufferT0.Add(time.Minute + 5*time.Second)
	repo := newBodyBufferFakeRepo()
	repo.put(t, bodyBufferT0, bbProcA.id, bbSnap(bbProcA, bodyBufferT0, 400, 2000, 3000))
	out := bbMetrics(t, repo, now, BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(time.Minute)})
	require.Nil(t, out.Points[0].Data.Spill)
	require.Nil(t, out.Summary.Spill)
	raw, err := json.Marshal(out.Summary)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"spill":null`)
}
