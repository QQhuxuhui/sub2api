//go:build unit

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserRollupSourceAllUsers(t *testing.T) {
	published := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	dirty := []time.Time{time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)}
	s := &userRollupSnapshot{published: published, retained: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), dirty: dirty}
	src := (&userRollupSQL{}).source(userRollupOwner{allUsers: true}, s.split(nil, nil, false))
	require.NotContains(t, src, "WHERE  AND")
	require.NotContains(t, src, "ON  AND")
	require.NotContains(t, src, "user_id =")
	require.Contains(t, src, "ON TRUE AND ul.created_at >= d.h")
}

func TestUserRollupWatermarkValid(t *testing.T) {
	now := time.Date(2026, 12, 10, 5, 30, 0, 0, time.UTC)
	require.True(t, userRollupWatermarkValid(now.Add(-time.Hour), now.Add(-48*time.Hour), now))
	require.False(t, userRollupWatermarkValid(now.Add(time.Hour), now.Add(-48*time.Hour), now), "未来水位")
	require.False(t, userRollupWatermarkValid(now, now, now), "没有已发布区间")
}

func TestAdminRollupReadStats(t *testing.T) {
	stats := &adminRollupReadStats{counters: map[string]service.UsageRollupReadCounters{}}
	a := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	b := a.Add(24 * time.Hour)
	later := b.Add(time.Minute)
	stats.hit("models", userRollupRange{qs: &a, qe: &b, hasRollup: true, a: a, b: b})
	stats.hit("models", userRollupRange{qs: &a, qe: &later, hasRollup: true, a: a, b: b})
	stats.hit("models", userRollupRange{qs: &a, qe: &b, hasRollup: true, a: a, b: b, dirty: []time.Time{a}})
	stats.hit("models", userRollupRange{qs: &a, qe: &b})
	stats.fallback("models", userRollupReasonDisabled)
	got := stats.snapshot()
	require.Len(t, got, 4)
	require.Equal(t, service.UsageRollupReadCounters{Rollup: 1, Mixed: 2, Raw: 1, Fallback: 1, LastFallbackReason: "disabled"}, got["models"])
	require.Zero(t, got["users_ranking"])
}
