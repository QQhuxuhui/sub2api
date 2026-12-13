package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
)

// 请求体缓冲观测的查询聚合：把按分钟、按实例存放的快照合并成页面用的序列。

var (
	// ErrBodyBufferInvalidRange 表示查询区间为空、倒置或超过上限。
	ErrBodyBufferInvalidRange = errors.New("invalid time range")
	// ErrBodyBufferInvalidFamily 表示 family 参数不是已知取值。
	ErrBodyBufferInvalidFamily = errors.New("invalid family")
)

const (
	bodyBufferMaxQueryRange = 7 * 24 * time.Hour
	// bodyBufferPresenceLookback 是判定「应到进程」的回看时长：此前这么久内出现
	// 过、之后没有写出 final 快照的进程，在当前分钟应当有快照。
	bodyBufferPresenceLookback = 10 * time.Minute
	// bodyBufferQueryChunk 是查询时每次从库里读取的时间跨度。
	bodyBufferQueryChunk = 6 * time.Hour
	// BodyBufferFamilyAll 表示不按入口族筛选。
	BodyBufferFamilyAll = "all"
)

// BodyBufferRetryRoutes 是参与重试统计的入站路由模板（去掉 /v1 等前缀后）。
var BodyBufferRetryRoutes = []string{
	"/responses", "/responses/*subpath", "/chat/completions", "/messages", "/images/generations", "/images/edits",
}

// BodyBufferMetricsQuery 是 metrics 接口的查询条件。
type BodyBufferMetricsQuery struct {
	Start   time.Time
	End     time.Time
	GroupID *int64
	// Family 为空时取 http_body；BodyBufferFamilyAll 表示全部入口族。
	Family string
}

// BodyBufferSizeCells 是按大小档排列的计数格。
type BodyBufferSizeCells struct {
	Unknown bodyobs.Cell `json:"unknown"`
	LE1M    bodyobs.Cell `json:"le_1m"`
	LE5M    bodyobs.Cell `json:"le_5m"`
	GT5M    bodyobs.Cell `json:"gt_5m"`
}

func (c *BodyBufferSizeCells) cell(size bodyobs.SizeBucket) *bodyobs.Cell {
	switch size {
	case bodyobs.SizeLE1M:
		return &c.LE1M
	case bodyobs.SizeLE5M:
		return &c.LE5M
	case bodyobs.SizeGT5M:
		return &c.GT5M
	default:
		return &c.Unknown
	}
}

func (c *BodyBufferSizeCells) add(o BodyBufferSizeCells) {
	c.Unknown.Add(o.Unknown)
	c.LE1M.Add(o.LE1M)
	c.LE5M.Add(o.LE5M)
	c.GT5M.Add(o.GT5M)
}

// BodyBufferRetry 是重试统计。SuccessRate = Succeeded / Requests，分母为 0 时为 nil。
type BodyBufferRetry struct {
	bodyobs.RetryCell
	SuccessRate *float64 `json:"success_rate"`
}

// BodyBufferWait 是等待统计；P50Ms、P90Ms 由直方图估算，没有样本时为 nil。
type BodyBufferWait struct {
	bodyobs.WaitStats
	P50Ms *float64 `json:"p50_ms"`
	P90Ms *float64 `json:"p90_ms"`
}

// BodyBufferGauge 是一层内存在一个展示桶（或整个区间）内的均值、峰值与样本数。
// 没有样本时 Avg、Peak 为 nil。
type BodyBufferGauge struct {
	Avg     *float64 `json:"avg"`
	Peak    *float64 `json:"peak"`
	Samples int      `json:"samples"`
}

// BodyBufferMem 是三层内存。
type BodyBufferMem struct {
	BudgetUsed  BodyBufferGauge `json:"budget_used"`
	BudgetLimit BodyBufferGauge `json:"budget_limit"`
	HeapObjects BodyBufferGauge `json:"heap_objects"`
	Container   BodyBufferGauge `json:"container"`
}

// BodyBufferPointData 是一个展示桶的数值；桶内没有任何快照时整个为 nil。
type BodyBufferPointData struct {
	Sizes BodyBufferSizeCells `json:"sizes"`
	Retry BodyBufferRetry     `json:"retry"`
	Wait  BodyBufferWait      `json:"wait"`
	Mem   BodyBufferMem       `json:"mem"`
}

// BodyBufferPoint 是一个展示桶。
type BodyBufferPoint struct {
	BucketStart     time.Time            `json:"bucket_start"`
	MinutesExpected int                  `json:"minutes_expected"`
	MinutesPresent  int                  `json:"minutes_present"`
	Incomplete      bool                 `json:"incomplete"`
	Data            *BodyBufferPointData `json:"data"`
}

// BodyBufferSummary 是整个有效区间的摘要。
type BodyBufferSummary struct {
	MinutesExpected  int `json:"minutes_expected"`
	MinutesPresent   int `json:"minutes_present"`
	IncompletePoints int `json:"incomplete_points"`

	Sizes BodyBufferSizeCells `json:"sizes"`
	// LargeRejectRate 是 >5MiB 请求的预算拒绝数 / 请求数，分母为 0 时为 nil。
	LargeRejectRate *float64 `json:"large_reject_rate"`
	// UnknownSizeRejected 是大小未知的预算拒绝数，单列。
	UnknownSizeRejected int64 `json:"unknown_size_rejected"`

	Retry BodyBufferRetry `json:"retry"`
	Wait  BodyBufferWait  `json:"wait"`
	Mem   BodyBufferMem   `json:"mem"`
}

// BodyBufferCoverage 说明各项统计的覆盖范围。
type BodyBufferCoverage struct {
	RetryRoutes     []string `json:"retry_routes"`
	RetryNotCovered []string `json:"retry_not_covered"`
	WaitScope       string   `json:"wait_scope"`
	MemoryIsGlobal  bool     `json:"memory_is_global"`
	WaitIsGlobal    bool     `json:"wait_is_global"`
}

// BodyBufferMetrics 是 metrics 接口的返回。
type BodyBufferMetrics struct {
	EffectiveStart time.Time          `json:"effective_start"`
	EffectiveEnd   time.Time          `json:"effective_end"`
	BucketSeconds  int                `json:"bucket_seconds"`
	Family         string             `json:"family"`
	Points         []BodyBufferPoint  `json:"points"`
	Summary        BodyBufferSummary  `json:"summary"`
	Coverage       BodyBufferCoverage `json:"coverage"`
}

func bodyBufferBucketSeconds(span time.Duration) int {
	switch {
	case span <= 2*time.Hour:
		return 60
	case span <= 24*time.Hour:
		return 300
	default:
		return 3600
	}
}

// Metrics 返回 [start, end) 的观测序列。起止向下取整到 UTC 分钟，结束再截到最近
// 一个已结束的分钟。
func (s *BodyBufferObservationService) Metrics(ctx context.Context, q BodyBufferMetricsQuery) (*BodyBufferMetrics, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("request body buffer observation is not available")
	}
	familyName := q.Family
	if familyName == "" {
		familyName = bodyobs.FamilyHTTPBody.String()
	}
	if familyName != BodyBufferFamilyAll {
		if _, ok := bodyobs.ParseFamily(familyName); !ok {
			return nil, ErrBodyBufferInvalidFamily
		}
	}

	start := q.Start.UTC().Truncate(time.Minute)
	end := q.End.UTC().Truncate(time.Minute)
	if sealedEnd := s.clock().UTC().Truncate(time.Minute); end.After(sealedEnd) {
		end = sealedEnd
	}
	if !end.After(start) || end.Sub(start) > bodyBufferMaxQueryRange {
		return nil, ErrBodyBufferInvalidRange
	}

	// 分段读取并逐分钟合并：只保留合并后的每分钟结果，原始 JSON 随每段释放，
	// 七天、高基数的查询不会把整段明细同时留在内存里。
	merger := newBodyBufferMerger(start, end, q.GroupID, familyName)
	for chunkStart := start.Add(-bodyBufferPresenceLookback); chunkStart.Before(end); chunkStart = chunkStart.Add(bodyBufferQueryChunk) {
		chunkEnd := chunkStart.Add(bodyBufferQueryChunk)
		if chunkEnd.After(end) {
			chunkEnd = end
		}
		rows, err := s.repo.ListMinutes(ctx, chunkStart, chunkEnd)
		if err != nil {
			return nil, err
		}
		if err := merger.addChunk(rows, chunkStart, chunkEnd); err != nil {
			return nil, err
		}
	}
	minutes := merger.out

	bucketSeconds := bodyBufferBucketSeconds(end.Sub(start))
	out := &BodyBufferMetrics{
		EffectiveStart: start,
		EffectiveEnd:   end,
		BucketSeconds:  bucketSeconds,
		Family:         familyName,
		Points:         []BodyBufferPoint{},
		Coverage: BodyBufferCoverage{
			RetryRoutes:     BodyBufferRetryRoutes,
			RetryNotCovered: []string{"websocket", "anthropic_native_messages", "gemini_native", "grok_video"},
			WaitScope:       "native_http",
			MemoryIsGlobal:  true,
			WaitIsGlobal:    true,
		},
	}

	step := time.Duration(bucketSeconds) * time.Second
	total := newBodyBufferAccumulator()
	for bucketStart := start.Truncate(step); bucketStart.Before(end); bucketStart = bucketStart.Add(step) {
		acc := newBodyBufferAccumulator()
		for m := bucketStart; m.Before(bucketStart.Add(step)); m = m.Add(time.Minute) {
			if m.Before(start) || !m.Before(end) {
				continue
			}
			acc.addMinute(minutes[m])
			total.addMinute(minutes[m])
		}
		point := BodyBufferPoint{
			BucketStart:     bucketStart,
			MinutesExpected: acc.expected,
			MinutesPresent:  acc.present,
			Incomplete:      acc.incomplete || acc.present < acc.expected,
			Data:            acc.pointData(),
		}
		if point.Incomplete {
			out.Summary.IncompletePoints++
		}
		out.Points = append(out.Points, point)
	}

	out.Summary.MinutesExpected = total.expected
	out.Summary.MinutesPresent = total.present
	if data := total.pointData(); data != nil {
		// 摘要固定用 http_body 口径（仍受分组筛选），不随图表的 family 筛选变化。
		out.Summary.Sizes = total.summarySizes
		out.Summary.Retry = data.Retry
		out.Summary.Wait = data.Wait
		out.Summary.Mem = data.Mem
		out.Summary.UnknownSizeRejected = total.summarySizes.Unknown.Rejected()
		if large := total.summarySizes.GT5M; large.Requests > 0 {
			rate := float64(large.Rejected()) / float64(large.Requests)
			out.Summary.LargeRejectRate = &rate
		}
	}
	return out, nil
}

// bodyBufferMinute 是一个自然分钟合并各实例后的结果。
type bodyBufferMinute struct {
	hasSnapshot bool
	// complete 为 false 表示缺少应到进程的快照。
	complete   bool
	incomplete bool // 含 partial 快照，或用到的明细被截断

	sizes BodyBufferSizeCells
	// summarySizes 固定是 http_body 口径（仍受分组筛选），供摘要使用。
	summarySizes BodyBufferSizeCells
	retry        bodyobs.RetryCell
	wait         bodyobs.WaitStats

	budgetUsed, budgetLimit, heap, container *float64
}

// bodyBufferQuerySnapshot 是查询用的快照视图：不含入口明细（查询从不使用），分组
// 明细保持原始 JSON，只有带分组的查询才解码。
type bodyBufferQuerySnapshot struct {
	Host          string             `json:"host"`
	PID           int                `json:"pid"`
	ProcStartedAt time.Time          `json:"proc_started_at"`
	Cgroup        string             `json:"cgroup"`
	Final         bool               `json:"final"`
	SampledAt     *time.Time         `json:"sampled_at"`
	Mem           *bodyobs.MemSample `json:"mem"`
	Partial       bool               `json:"partial"`

	Totals      []bodyobs.TotalEntry `json:"totals"`
	Groups      json.RawMessage      `json:"groups"`
	RetryTotal  bodyobs.RetryCell    `json:"retry_total"`
	RetryGroups json.RawMessage      `json:"retry_groups"`
	Wait        bodyobs.WaitStats    `json:"wait"`

	GroupsTruncated      bool `json:"groups_truncated"`
	RetryGroupsTruncated bool `json:"retry_groups_truncated"`
}

type bodyBufferProcKey struct {
	host      string
	pid       int
	startedAt int64
}

func bodyBufferProcKeyOf(snap bodyBufferQuerySnapshot) bodyBufferProcKey {
	return bodyBufferProcKey{host: snap.Host, pid: snap.PID, startedAt: snap.ProcStartedAt.UnixNano()}
}

// bodyBufferMerger 按时间顺序逐分钟合并快照。跨段保留的状态只有「应到进程」表
// 与已经合并好的每分钟结果。
type bodyBufferMerger struct {
	start, end time.Time
	groupID    *int64
	family     string
	// lastSeen 记录每个进程最近一次出现的分钟；写出 final 快照的进程被移除。
	lastSeen map[bodyBufferProcKey]time.Time
	out      map[time.Time]*bodyBufferMinute
}

func newBodyBufferMerger(start, end time.Time, groupID *int64, family string) *bodyBufferMerger {
	return &bodyBufferMerger{
		start:    start,
		end:      end,
		groupID:  groupID,
		family:   family,
		lastSeen: make(map[bodyBufferProcKey]time.Time),
		out:      make(map[time.Time]*bodyBufferMinute),
	}
}

// addChunk 合并 [chunkStart, chunkEnd) 这一段。各段必须按时间顺序、首尾相接地
// 传入，第一段从 start-回看时长 开始。
func (m *bodyBufferMerger) addChunk(rows []BodyBufferMinuteRow, chunkStart, chunkEnd time.Time) error {
	byMinute := make(map[time.Time]map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		byMinute[row.BucketStart.UTC().Truncate(time.Minute)] = row.Instances
	}
	for at := chunkStart; at.Before(chunkEnd); at = at.Add(time.Minute) {
		instances := byMinute[at]
		delete(byMinute, at) // 尽早释放这一分钟的原始 JSON
		ids := make([]string, 0, len(instances))
		for id := range instances {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		snaps := make([]bodyBufferQuerySnapshot, 0, len(ids))
		for _, id := range ids {
			var snap bodyBufferQuerySnapshot
			if err := json.Unmarshal(instances[id], &snap); err != nil {
				return err
			}
			if at.Before(m.start) || m.groupID == nil {
				// 回看段只用来判定应到进程；不带分组的查询不需要分组明细。
				snap.Groups, snap.RetryGroups = nil, nil
			}
			snaps = append(snaps, snap)
		}

		present := make(map[bodyBufferProcKey]bool, len(snaps))
		for _, snap := range snaps {
			present[bodyBufferProcKeyOf(snap)] = true
		}
		complete := len(snaps) > 0
		for key, seen := range m.lastSeen {
			if at.Sub(seen) > bodyBufferPresenceLookback {
				// 连续缺席超过回看时长且没有 final 快照：视为已异常退出。
				delete(m.lastSeen, key)
				continue
			}
			if !present[key] {
				complete = false
			}
		}
		for _, snap := range snaps {
			key := bodyBufferProcKeyOf(snap)
			if snap.Final {
				delete(m.lastSeen, key)
			} else {
				m.lastSeen[key] = at
			}
		}
		if at.Before(m.start) {
			continue
		}
		minute := &bodyBufferMinute{hasSnapshot: len(snaps) > 0, complete: complete}
		if len(snaps) > 0 {
			if err := m.mergeSnapshots(minute, snaps); err != nil {
				return err
			}
		}
		m.out[at] = minute
	}
	return nil
}

func (m *bodyBufferMerger) mergeSnapshots(minute *bodyBufferMinute, snaps []bodyBufferQuerySnapshot) error {
	httpBody := bodyobs.FamilyHTTPBody.String()
	addCell := func(family, sizeName string, cell bodyobs.Cell) {
		size, _ := bodyobs.ParseSizeBucket(sizeName)
		if m.family == BodyBufferFamilyAll || family == m.family {
			minute.sizes.cell(size).Add(cell)
		}
		if family == httpBody {
			minute.summarySizes.cell(size).Add(cell)
		}
	}
	for _, snap := range snaps {
		if snap.Partial {
			minute.incomplete = true
		}
		if m.groupID == nil {
			for _, e := range snap.Totals {
				addCell(e.Family, e.Size, e.Cell)
			}
			minute.retry.Add(snap.RetryTotal)
		} else {
			if snap.GroupsTruncated || snap.RetryGroupsTruncated {
				minute.incomplete = true
			}
			var groups []bodyobs.GroupEntry
			if len(snap.Groups) > 0 {
				if err := json.Unmarshal(snap.Groups, &groups); err != nil {
					return err
				}
			}
			for _, e := range groups {
				if e.Group == *m.groupID {
					addCell(e.Family, e.Size, e.Cell)
				}
			}
			var retryGroups []bodyobs.RetryGroupEntry
			if len(snap.RetryGroups) > 0 {
				if err := json.Unmarshal(snap.RetryGroups, &retryGroups); err != nil {
					return err
				}
			}
			for _, e := range retryGroups {
				if e.Group == *m.groupID {
					minute.retry.Add(e.RetryCell)
				}
			}
		}
		minute.wait.Add(snap.Wait)
	}
	mergeBodyBufferMemory(minute, snaps)
	return nil
}

// mergeBodyBufferMemory 合并一个分钟内各快照的内存样本。
//
// 先排除被取代的快照：final 快照（进程退出时写出）若同机另有采样更晚的快照则
// 不计，避免同机先停后启重复计。其余每个进程都必须带内存样本，否则这一分钟的
// 三层内存整体缺测——只用部分进程的用量会低估总量（例如某进程封桶被延迟，那
// 一分钟只有计数没有内存样本）。
//
// 进程级指标（预算、Go 堆）按进程相加。容器内存按 host+cgroup 去重，同一 cgroup
// 只取采样最晚的一份；cgroup 为空时按进程区分；任一 cgroup 读不到则该层缺测。
func mergeBodyBufferMemory(minute *bodyBufferMinute, snaps []bodyBufferQuerySnapshot) {
	latestByHost := make(map[string]time.Time)
	for _, snap := range snaps {
		if snap.Mem == nil || snap.SampledAt == nil {
			continue
		}
		if snap.SampledAt.After(latestByHost[snap.Host]) {
			latestByHost[snap.Host] = *snap.SampledAt
		}
	}

	type cgroupKey struct {
		host   string
		cgroup string
		proc   bodyBufferProcKey
	}
	type cgroupSample struct {
		at        time.Time
		container *int64
	}
	var used, limit, heap float64
	heapOK := true
	counted := 0
	latest := make(map[cgroupKey]cgroupSample)
	for _, snap := range snaps {
		if snap.Mem == nil || snap.SampledAt == nil {
			// 有进程没有内存样本：这一分钟的内存不完整，整体缺测。
			return
		}
		if snap.Final && latestByHost[snap.Host].After(*snap.SampledAt) {
			continue
		}
		counted++
		used += float64(snap.Mem.BudgetUsed)
		limit += float64(snap.Mem.BudgetLimit)
		if snap.Mem.HeapObjects == nil {
			heapOK = false
		} else {
			heap += float64(*snap.Mem.HeapObjects)
		}
		key := cgroupKey{host: snap.Host, cgroup: snap.Cgroup}
		if snap.Cgroup == "" {
			key.proc = bodyBufferProcKeyOf(snap)
		}
		if cur, ok := latest[key]; !ok || snap.SampledAt.After(cur.at) {
			latest[key] = cgroupSample{at: *snap.SampledAt, container: snap.Mem.Container}
		}
	}
	if counted == 0 {
		return
	}
	minute.budgetUsed, minute.budgetLimit = &used, &limit
	if heapOK {
		minute.heap = &heap
	}
	var container float64
	for _, sm := range latest {
		if sm.container == nil {
			return
		}
		container += float64(*sm.container)
	}
	minute.container = &container
}

type bodyBufferGaugeAcc struct {
	sum  float64
	peak float64
	n    int
}

func (g *bodyBufferGaugeAcc) add(v *float64) {
	if v == nil {
		return
	}
	if g.n == 0 || *v > g.peak {
		g.peak = *v
	}
	g.sum += *v
	g.n++
}

func (g *bodyBufferGaugeAcc) gauge() BodyBufferGauge {
	if g.n == 0 {
		return BodyBufferGauge{}
	}
	avg, peak := g.sum/float64(g.n), g.peak
	return BodyBufferGauge{Avg: &avg, Peak: &peak, Samples: g.n}
}

type bodyBufferAccumulator struct {
	expected   int
	present    int
	incomplete bool
	hasData    bool

	sizes        BodyBufferSizeCells
	summarySizes BodyBufferSizeCells
	retry        bodyobs.RetryCell
	wait         bodyobs.WaitStats

	budgetUsed, budgetLimit, heap, container bodyBufferGaugeAcc
}

func newBodyBufferAccumulator() *bodyBufferAccumulator { return &bodyBufferAccumulator{} }

func (a *bodyBufferAccumulator) addMinute(m *bodyBufferMinute) {
	a.expected++
	if m == nil || !m.hasSnapshot {
		return
	}
	a.hasData = true
	if m.incomplete {
		a.incomplete = true
	}
	// 计数是真实发生的，缺少应到进程时仍然累加，由 incomplete 标明不完整。
	a.sizes.add(m.sizes)
	a.summarySizes.add(m.summarySizes)
	a.retry.Add(m.retry)
	a.wait.Add(m.wait)
	if !m.complete {
		a.incomplete = true
		return
	}
	a.present++
	if m.budgetUsed == nil || m.heap == nil || m.container == nil {
		// 进程都到齐了但内存样本不全：计数完整，三层内存的样本数会少于分钟数。
		// 标为不完整，避免这样的窗口被当成合格的基线。
		a.incomplete = true
	}
	a.budgetUsed.add(m.budgetUsed)
	a.budgetLimit.add(m.budgetLimit)
	a.heap.add(m.heap)
	a.container.add(m.container)
}

func (a *bodyBufferAccumulator) pointData() *BodyBufferPointData {
	if !a.hasData {
		return nil
	}
	data := &BodyBufferPointData{
		Sizes: a.sizes,
		Retry: BodyBufferRetry{RetryCell: a.retry},
		Wait:  BodyBufferWait{WaitStats: a.wait},
		Mem: BodyBufferMem{
			BudgetUsed:  a.budgetUsed.gauge(),
			BudgetLimit: a.budgetLimit.gauge(),
			HeapObjects: a.heap.gauge(),
			Container:   a.container.gauge(),
		},
	}
	if a.retry.Requests > 0 {
		rate := float64(a.retry.Succeeded) / float64(a.retry.Requests)
		data.Retry.SuccessRate = &rate
	}
	data.Wait.P50Ms = bodyBufferWaitQuantile(a.wait, 0.5)
	data.Wait.P90Ms = bodyBufferWaitQuantile(a.wait, 0.9)
	return data
}

// bodyBufferWaitQuantile 由直方图估算分位数：在命中的桶内线性插值；落在 +Inf
// 桶时返回该桶的下界。没有样本时返回 nil。
func bodyBufferWaitQuantile(w bodyobs.WaitStats, q float64) *float64 {
	var total int64
	for _, n := range w.Histogram {
		total += n
	}
	if total == 0 {
		return nil
	}
	target := q * float64(total)
	var cumulative float64
	lower := 0.0
	for i, n := range w.Histogram {
		if i >= len(bodyobs.WaitHistogramBoundsMs) {
			v := lower
			return &v
		}
		upper := float64(bodyobs.WaitHistogramBoundsMs[i])
		if n > 0 && cumulative+float64(n) >= target {
			v := lower + (upper-lower)*(target-cumulative)/float64(n)
			return &v
		}
		cumulative += float64(n)
		lower = upper
	}
	v := lower
	return &v
}
