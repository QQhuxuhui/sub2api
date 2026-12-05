//go:build unit

package teamops

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func mustPeriod(t *testing.T, start, end, tz string) Period {
	t.Helper()
	p, err := ParsePeriod(start, end, tz, fixedNow)
	require.NoError(t, err)
	return p
}

func mustBreakdownPeriods(t *testing.T, cur Period, gran string) []BreakdownPeriod {
	t.Helper()
	ps, err := breakdownPeriods(cur, gran)
	require.NoError(t, err)
	return ps
}

func TestNormalizeGranularity(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "day", " ": "day", "day": "day", "week": "week", " month ": "month"} {
		got, err := normalizeGranularity(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, bad := range []string{"Day", "year", "hour", "day;drop"} {
		_, err := normalizeGranularity(bad)
		require.ErrorIs(t, err, ErrInvalidGranularity, bad)
	}
}

func TestBreakdownPeriods_Day(t *testing.T) {
	t.Parallel()
	ps := mustBreakdownPeriods(t, mustPeriod(t, "2026-11-05", "2026-11-07", "UTC"), GranularityDay)
	require.Equal(t, []BreakdownPeriod{
		{Key: "2026-11-05", StartDate: "2026-11-05", EndDate: "2026-11-05"},
		{Key: "2026-11-06", StartDate: "2026-11-06", EndDate: "2026-11-06"},
		{Key: "2026-11-07", StartDate: "2026-11-07", EndDate: "2026-11-07"},
	}, ps)
}

// 周一为周首；首尾两周按选区截断，key 仍是自然周的周一（与 date_trunc('week') 一致）。
func TestBreakdownPeriods_WeekStartsOnMondayAndTruncates(t *testing.T) {
	t.Parallel()
	ps := mustBreakdownPeriods(t, mustPeriod(t, "2026-11-05", "2026-11-15", "UTC"), GranularityWeek)
	require.Equal(t, []BreakdownPeriod{
		{Key: "2026-11-02", StartDate: "2026-11-05", EndDate: "2026-11-08"},
		{Key: "2026-11-09", StartDate: "2026-11-09", EndDate: "2026-11-15"},
	}, ps)

	// 选区起点恰为周日：该周只剩一天。
	ps = mustBreakdownPeriods(t, mustPeriod(t, "2026-11-08", "2026-11-09", "UTC"), GranularityWeek)
	require.Equal(t, []BreakdownPeriod{
		{Key: "2026-11-02", StartDate: "2026-11-08", EndDate: "2026-11-08"},
		{Key: "2026-11-09", StartDate: "2026-11-09", EndDate: "2026-11-09"},
	}, ps)
}

func TestBreakdownPeriods_WeekAcrossYear(t *testing.T) {
	t.Parallel()
	ps := mustBreakdownPeriods(t, mustPeriod(t, "2026-12-30", "2027-01-05", "UTC"), GranularityWeek)
	require.Equal(t, []BreakdownPeriod{
		{Key: "2026-12-28", StartDate: "2026-12-30", EndDate: "2027-01-03"},
		{Key: "2027-01-04", StartDate: "2027-01-04", EndDate: "2027-01-05"},
	}, ps)
}

// 92 天上限下按月最多 5 列：首列只含 01-31，末列为 05-01~05-02。
func TestBreakdownPeriods_MonthFiveColumnsAtLimit(t *testing.T) {
	t.Parallel()
	ps := mustBreakdownPeriods(t, mustPeriod(t, "2026-01-31", "2026-05-02", "UTC"), GranularityMonth)
	require.Equal(t, []BreakdownPeriod{
		{Key: "2026-01-01", StartDate: "2026-01-31", EndDate: "2026-01-31"},
		{Key: "2026-02-01", StartDate: "2026-02-01", EndDate: "2026-02-28"},
		{Key: "2026-03-01", StartDate: "2026-03-01", EndDate: "2026-03-31"},
		{Key: "2026-04-01", StartDate: "2026-04-01", EndDate: "2026-04-30"},
		{Key: "2026-05-01", StartDate: "2026-05-01", EndDate: "2026-05-02"},
	}, ps)
	require.Len(t, mustBreakdownPeriods(t, mustPeriod(t, "2026-01-31", "2026-05-02", "UTC"), GranularityDay), 92)
	require.Len(t, mustBreakdownPeriods(t, mustPeriod(t, "2026-01-31", "2026-05-02", "UTC"), GranularityWeek), 14)
}

func TestBreakdownPeriods_RangeLimitThroughParsePeriod(t *testing.T) {
	t.Parallel()
	_, err := ParsePeriod("2026-01-31", "2026-05-02", "UTC", fixedNow)
	require.NoError(t, err)
	_, err = ParsePeriod("2026-01-31", "2026-05-03", "UTC", fixedNow)
	require.ErrorIs(t, err, ErrRangeTooLong)
}

func TestBreakdownPeriods_LeapDay(t *testing.T) {
	t.Parallel()
	cur := mustPeriod(t, "2028-02-27", "2028-03-01", "UTC")
	days := mustBreakdownPeriods(t, cur, GranularityDay)
	require.Len(t, days, 4)
	require.Equal(t, "2028-02-29", days[2].Key)
	require.Equal(t, []BreakdownPeriod{
		{Key: "2028-02-01", StartDate: "2028-02-27", EndDate: "2028-02-29"},
		{Key: "2028-03-01", StartDate: "2028-03-01", EndDate: "2028-03-01"},
	}, mustBreakdownPeriods(t, cur, GranularityMonth))
}

// 午夜不存在的时区：周期日期只看自然日，不会因 dayStart 落在 01:00 而错位。
func TestBreakdownPeriods_DSTGapTimezone(t *testing.T) {
	t.Parallel()
	if _, err := time.LoadLocation("America/Santiago"); err != nil {
		t.Skip("tzdata unavailable")
	}
	cur := mustPeriod(t, "2026-09-05", "2026-09-07", "America/Santiago")
	ps := mustBreakdownPeriods(t, cur, GranularityDay)
	require.Equal(t, []string{"2026-09-05", "2026-09-06", "2026-09-07"},
		[]string{ps[0].Key, ps[1].Key, ps[2].Key})
	require.Equal(t, "2026-09-06", ps[1].StartDate)
	require.Equal(t, "2026-09-06", ps[1].EndDate)
}
