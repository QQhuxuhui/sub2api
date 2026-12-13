package bodyspill

import (
	"sort"
	"time"
)

// histogramBounds 是直方图各桶的上界（毫秒）；最后一桶为其余。
var histogramBounds = [...]int64{10, 50, 100, 200, 500, 1000, 5000}

// Histogram 是固定桶的耗时分布。
type Histogram struct {
	Buckets [len(histogramBounds) + 1]int64 `json:"buckets"`
	Count   int64                           `json:"count"`
	SumMS   int64                           `json:"sum_ms"`
}

func (h *Histogram) observe(d time.Duration) {
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	idx := len(histogramBounds)
	for i, bound := range histogramBounds {
		if ms <= bound {
			idx = i
			break
		}
	}
	h.Buckets[idx]++
	h.Count++
	h.SumMS += ms
}

// GroupOutcome 是一个分组在一分钟内结束的落盘请求的终态计数。
type GroupOutcome struct {
	Group          int64            `json:"group"`
	Succeeded      int64            `json:"succeeded,omitempty"`
	UpstreamFailed int64            `json:"upstream_failed,omitempty"`
	Canceled       int64            `json:"canceled,omitempty"`
	LocalFault     int64            `json:"local_fault,omitempty"`
	Faults         map[string]int64 `json:"faults,omitempty"`
	Reads          int64            `json:"reads,omitempty"`
}

// MinuteStats 是一个自然分钟的区间计数，Instant 为真时另带取数时刻的瞬时量。
type MinuteStats struct {
	V int `json:"v"`

	// 瞬时量：仅 Instant 为真时有意义。
	Instant      bool     `json:"instant,omitempty"`
	SlowState    string   `json:"slow_state,omitempty"`
	Blocked      []string `json:"blocked,omitempty"`
	Writing      int      `json:"writing"`
	Live         int      `json:"live"`
	Cleaning     int      `json:"cleaning"`
	Files        int      `json:"files"`
	LiveBytes    int64    `json:"live_bytes"`
	DiskBytes    int64    `json:"disk_bytes"`
	DiskFree     *int64   `json:"disk_free,omitempty"`
	WrittenTotal int64    `json:"written_total"`

	// 区间计数：按事件发生的自然分钟归属。
	Admitted          int64            `json:"admitted"`
	Rejects           map[string]int64 `json:"rejects,omitempty"`
	WriteOK           int64            `json:"write_ok"`
	WriteFailed       int64            `json:"write_failed"`
	WriteAbandoned    int64            `json:"write_abandoned"`
	WriteCanceled     int64            `json:"write_canceled"`
	WrittenBytes      int64            `json:"written_bytes"`
	SlowTrips         int64            `json:"slow_trips"`
	TrialOK           int64            `json:"trial_ok"`
	TrialFailed       int64            `json:"trial_failed"`
	WriteMS           Histogram        `json:"write_ms"`
	SyncMS            Histogram        `json:"sync_ms"`
	SyncFailed        int64            `json:"sync_failed"`
	Reads             int64            `json:"reads"`
	ReadMS            Histogram        `json:"read_ms"`
	ReadFailed        map[string]int64 `json:"read_failed,omitempty"`
	Outcomes          []GroupOutcome   `json:"outcomes,omitempty"`
	OutcomesTruncated bool             `json:"outcomes_truncated,omitempty"`
}

const (
	// MinuteStatsVersion 是 MinuteStats 结构的版本号。
	MinuteStatsVersion = 1

	minuteRetention  = 15
	maxOutcomeGroups = 256
)

// minuteBucket 是 Store 内部一个自然分钟的累计。
type minuteBucket struct {
	stats    MinuteStats
	outcomes map[int64]*GroupOutcome
}

func newMinuteBucket() *minuteBucket {
	return &minuteBucket{outcomes: make(map[int64]*GroupOutcome)}
}

func (b *minuteBucket) reject(reason Reject) {
	if b.stats.Rejects == nil {
		b.stats.Rejects = make(map[string]int64)
	}
	b.stats.Rejects[string(reason)]++
}

func (b *minuteBucket) readFailed(kind string) {
	if b.stats.ReadFailed == nil {
		b.stats.ReadFailed = make(map[string]int64)
	}
	b.stats.ReadFailed[kind]++
}

// group 返回分组的计数格；超过上限的分组并入 0。
func (b *minuteBucket) group(id int64) *GroupOutcome {
	if g, ok := b.outcomes[id]; ok {
		return g
	}
	if len(b.outcomes) >= maxOutcomeGroups {
		b.stats.OutcomesTruncated = true
		id = 0
		if g, ok := b.outcomes[id]; ok {
			return g
		}
	}
	g := &GroupOutcome{Group: id}
	b.outcomes[id] = g
	return g
}

func (b *minuteBucket) outcome(group int64, result Result) {
	g := b.group(group)
	switch result.Outcome {
	case OutcomeSucceeded:
		g.Succeeded++
	case OutcomeUpstreamFailed:
		g.UpstreamFailed++
	case OutcomeCanceled:
		g.Canceled++
	default:
		g.LocalFault++
		if g.Faults == nil {
			g.Faults = make(map[string]int64)
		}
		g.Faults[string(normalizeFault(result.Fault))]++
	}
}

func (b *minuteBucket) snapshot() MinuteStats {
	out := b.stats
	out.Outcomes = make([]GroupOutcome, 0, len(b.outcomes))
	for _, g := range b.outcomes {
		out.Outcomes = append(out.Outcomes, *g)
	}
	sort.Slice(out.Outcomes, func(i, j int) bool { return out.Outcomes[i].Group < out.Outcomes[j].Group })
	if len(out.Outcomes) == 0 {
		out.Outcomes = nil
	}
	return out
}

func minuteOf(t time.Time) int64 { return t.Unix() / 60 }

// trimLocked 按当前时间推进保留窗口：只保留最近 minuteRetention 个自然分钟（含
// 当前分钟），更早的桶丢弃并记为缺测。窗口按时间算而不是按桶数算，所以空闲再
// 久，过期的计数也不会被当成有效数据。
func (s *Store) trimLocked(current int64) {
	floor := current - minuteRetention + 1
	if floor <= s.oldestMinute {
		return
	}
	s.oldestMinute = floor
	for m := range s.buckets {
		if m < floor {
			delete(s.buckets, m)
		}
	}
}

// bucketLocked 返回 now 所在分钟的桶。
func (s *Store) bucketLocked() *minuteBucket {
	minute := minuteOf(s.clk.Now())
	s.trimLocked(minute)
	if b, ok := s.buckets[minute]; ok {
		return b
	}
	b := newMinuteBucket()
	s.buckets[minute] = b
	return b
}

// TakeMinute 取走 minute 所在自然分钟的区间计数。ok 为假表示该分钟缺测：它早于
// Store 打开的分钟，或已被挤出保留窗口。instant 为真时附取数时刻的瞬时量。
func (s *Store) TakeMinute(minute time.Time, instant bool) (stats MinuteStats, ok bool) {
	m := minuteOf(minute)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trimLocked(minuteOf(s.clk.Now()))
	if m < s.oldestMinute {
		return MinuteStats{}, false
	}
	if b, found := s.buckets[m]; found {
		stats = b.snapshot()
		delete(s.buckets, m)
	}
	stats.V = MinuteStatsVersion
	if instant {
		stats.Instant = true
		stats.SlowState = s.slow
		stats.Blocked = s.blockedLocked()
		stats.Writing = s.writers
		stats.Live = s.live
		stats.Cleaning = s.cleaning
		stats.Files = s.files
		stats.LiveBytes = s.liveBytes
		stats.DiskBytes = s.diskBytes
		if s.diskKnownLocked() {
			free := s.diskFree
			stats.DiskFree = &free
		}
		stats.WrittenTotal = s.writtenTotal
	}
	return stats, true
}
