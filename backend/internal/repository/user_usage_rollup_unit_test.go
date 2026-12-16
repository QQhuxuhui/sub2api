//go:build unit

package repository

import (
	"database/sql/driver"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestUserRollupSplit(t *testing.T) {
	retained := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	published := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	dirty := []time.Time{
		time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC), // < retained：快照里不会出现，split 也须过滤
		time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC),
	}
	s := &userRollupSnapshot{published: published, retained: retained, dirty: dirty}

	all := s.split(nil, nil, false)
	require.True(t, all.hasRollup)
	require.Equal(t, retained, all.a)
	require.Equal(t, published, all.b)
	require.Len(t, all.dirty, 2)

	qs := time.Date(2026, 12, 3, 4, 30, 0, 0, time.UTC)
	qe := time.Date(2026, 12, 9, 23, 15, 0, 0, time.UTC)
	mid := s.split(&qs, &qe, false)
	require.True(t, mid.hasRollup)
	require.Equal(t, time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC), mid.a)
	require.Equal(t, time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC), mid.b)
	require.Empty(t, mid.dirty, "边缘小时由原表覆盖，不在汇总区间内")

	// 区间整体在水位之后：没有汇总段。
	late := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	tail := s.split(&late, nil, false)
	require.False(t, tail.hasRollup)

	// 起点早于 retained：汇总从 retained 开始，左段原表覆盖 [qs, retained)。
	early := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	left := s.split(&early, nil, false)
	require.True(t, left.hasRollup)
	require.Equal(t, retained, left.a)

	forced := s.split(&qs, &qe, true)
	require.False(t, forced.hasRollup)
}

func TestUserRollupSourceUsesEmptyArrayWithoutDirty(t *testing.T) {
	s := &userRollupSnapshot{
		published: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		retained:  time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	q := &userRollupSQL{}
	src := q.source(userRollupOwner{userID: 7}, s.split(nil, nil, false))
	require.Contains(t, src, "<> ALL(")
	require.NotContains(t, src, "unnest(", "没有脏小时时不应生成脏小时分支")
	found := false
	for _, arg := range q.args {
		if v, ok := arg.(driver.Valuer); ok {
			val, err := v.Value()
			require.NoError(t, err)
			require.Equal(t, "{}", val, "空脏小时须编码为空数组而非 NULL")
			found = true
		}
	}
	require.True(t, found)
}

func TestUserRollupListEligible(t *testing.T) {
	start := time.Now()
	base := UsageLogFilters{UserID: 1, ModelFilterSource: usagestats.ModelSourceRequested, StartTime: &start}
	require.True(t, userRollupListEligible(base), "parseUserUsageFilters 的默认形状必须可用")
	exact := base
	exact.ExactTotal = true
	require.True(t, userRollupListEligible(exact))

	withModel := base
	withModel.Model = "gpt"
	require.False(t, userRollupListEligible(withModel))
	withGroup := base
	withGroup.GroupID = 3
	require.False(t, userRollupListEligible(withGroup))
	withReq := base
	withReq.RequestID = "r"
	require.False(t, userRollupListEligible(withReq))
	stream := true
	withStream := base
	withStream.Stream = &stream
	require.False(t, userRollupListEligible(withStream))
	require.False(t, userRollupListEligible(UsageLogFilters{}))
	require.True(t, userRollupListEligible(UsageLogFilters{APIKeyID: 9}))
}

func TestUserUsageRollupHourHelpers(t *testing.T) {
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	require.Equal(t, at, userUsageRollupCeilHour(at))
	require.Equal(t, at.Add(time.Hour), userUsageRollupCeilHour(at.Add(time.Nanosecond)))
	require.Equal(t, at, userUsageRollupHour(at.Add(59*time.Minute)))
	// 目标留 5 分钟缓冲。
	require.Equal(t, at.Add(-time.Hour), userUsageRollupTarget(at.Add(4*time.Minute)))
	require.Equal(t, at, userUsageRollupTarget(at.Add(5*time.Minute)))
}

func TestUserUsageRollupCounters(t *testing.T) {
	var c atomic.Int32
	c.Store(24)
	shrinkUserUsageRollupCounter(&c)
	require.Equal(t, int32(12), c.Load())
	c.Store(1)
	shrinkUserUsageRollupCounter(&c)
	require.Equal(t, int32(1), c.Load())
	growUserUsageRollupCounter(&c, 24)
	require.Equal(t, int32(2), c.Load())
	c.Store(16)
	growUserUsageRollupCounter(&c, 24)
	require.Equal(t, int32(24), c.Load())
}
