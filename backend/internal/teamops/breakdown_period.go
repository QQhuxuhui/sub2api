package teamops

import (
	"errors"
	"strings"
	"time"
)

// 周期明细的统计粒度。值同时是 SQL date_trunc 的第一个参数，所以只能取这三个常量，
// 不能把请求里的原始字符串传进 SQL。
const (
	GranularityDay   = "day"
	GranularityWeek  = "week"
	GranularityMonth = "month"
)

// ErrInvalidGranularity 表示 granularity 不是 day / week / month。
var ErrInvalidGranularity = errors.New("invalid granularity")

// normalizeGranularity 把请求参数归一成三个常量之一；空值取 day。
func normalizeGranularity(g string) (string, error) {
	switch strings.TrimSpace(g) {
	case "", GranularityDay:
		return GranularityDay, nil
	case GranularityWeek:
		return GranularityWeek, nil
	case GranularityMonth:
		return GranularityMonth, nil
	}
	return "", ErrInvalidGranularity
}

// BreakdownPeriod 是明细表的一列。
//
// Key 是自然周期的起始日（天=当日，周=该周周一，月=当月 1 日），与 SQL 里
// to_char(date_trunc(粒度, ...), 'YYYY-MM-DD') 的分桶键逐字相同；
// StartDate / EndDate 是该自然周期与选区相交后的首尾日（含），前端表头只用这两个日期。
type BreakdownPeriod struct {
	Key       string `json:"key"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
}

// breakdownPeriods 按粒度列出与 cur 相交的全部自然周期，按日期升序。
//
// 日历运算在 civilDay（UTC 零点）上做，理由同 period.go：UTC 没有夏令时缺口。
// 起止日直接取 cur.StartDate / cur.EndDate 两个自然日字符串，不从时刻回算。
func breakdownPeriods(cur Period, granularity string) ([]BreakdownPeriod, error) {
	first, err := parseCivilDay(cur.StartDate)
	if err != nil {
		return nil, err
	}
	last, err := parseCivilDay(cur.EndDate)
	if err != nil {
		return nil, err
	}

	out := []BreakdownPeriod{}
	for start := periodStart(first, granularity); !start.After(last); start = nextPeriodStart(start, granularity) {
		end := nextPeriodStart(start, granularity).AddDate(0, 0, -1)
		lo, hi := start, end
		if lo.Before(first) {
			lo = first
		}
		if hi.After(last) {
			hi = last
		}
		out = append(out, BreakdownPeriod{
			Key:       start.Format(dateLayout),
			StartDate: lo.Format(dateLayout),
			EndDate:   hi.Format(dateLayout),
		})
	}
	return out, nil
}

// periodStart 返回 day 所在自然周期的首日。周以周一为首，与 PostgreSQL date_trunc('week') 一致。
func periodStart(day time.Time, granularity string) time.Time {
	switch granularity {
	case GranularityWeek:
		back := (int(day.Weekday()) + 6) % 7 // 周一=0 … 周日=6
		return day.AddDate(0, 0, -back)
	case GranularityMonth:
		return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return day
}

// nextPeriodStart 返回 start（某自然周期首日）之后下一个自然周期的首日。
func nextPeriodStart(start time.Time, granularity string) time.Time {
	switch granularity {
	case GranularityWeek:
		return start.AddDate(0, 0, 7)
	case GranularityMonth:
		return start.AddDate(0, 1, 0) // start 恒为 1 日，AddDate 不会溢出到下下月
	}
	return start.AddDate(0, 0, 1)
}
