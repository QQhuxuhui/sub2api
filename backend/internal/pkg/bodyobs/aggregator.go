package bodyobs

import (
	"encoding/json"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// 明细条目上限。超出后不再新增 key（已有 key 继续累加）并置截断标志；
// 精确总计与重试全局总计不受影响。
const (
	maxGroupEntries      = 4096
	maxEntranceEntries   = 2048
	maxRetryGroupEntries = 1024
)

// WaitHistogramBoundsMs 是等待时延直方图各桶的上界（毫秒），最后一桶为 +Inf。
var WaitHistogramBoundsMs = [...]int64{1000, 2000, 5000, 10000, 20000, 30000, 60000, 120000, 300000}

// WaitHistogramBuckets 是直方图的桶数。
const WaitHistogramBuckets = len(WaitHistogramBoundsMs) + 1

// Cell 是一个计数格。
type Cell struct {
	Requests      int64 `json:"n"`
	Bytes         int64 `json:"b"`
	RejectIngress int64 `json:"ri,omitempty"`
	RejectHandoff int64 `json:"rh,omitempty"`
	RejectPatch   int64 `json:"rp,omitempty"`
	// RejectReadback：原文落盘后换号读回等不到预算而结束的请求。
	RejectReadback int64 `json:"rr,omitempty"`
}

// Rejected 返回各种原因的预算拒绝合计。
func (c Cell) Rejected() int64 {
	return c.RejectIngress + c.RejectHandoff + c.RejectPatch + c.RejectReadback
}

// Add 把另一个计数格累加进来。
func (c *Cell) Add(o Cell) {
	c.Requests += o.Requests
	c.Bytes += o.Bytes
	c.RejectIngress += o.RejectIngress
	c.RejectHandoff += o.RejectHandoff
	c.RejectPatch += o.RejectPatch
	c.RejectReadback += o.RejectReadback
}

func (c *Cell) note(rc requestCommit) {
	c.Requests++
	c.Bytes += rc.bytes
	switch rc.reason {
	case RejectIngress:
		c.RejectIngress++
	case RejectHandoff:
		c.RejectHandoff++
	case RejectPatch:
		c.RejectPatch++
	case RejectReadback:
		c.RejectReadback++
	}
}

// RetryCell 是发生过再次尝试的请求的计数。
type RetryCell struct {
	Requests  int64 `json:"n"`
	Succeeded int64 `json:"ok"`
	Failed    int64 `json:"fail"`
	Canceled  int64 `json:"cancel"`
}

// Add 把另一个重试计数累加进来。
func (c *RetryCell) Add(o RetryCell) {
	c.Requests += o.Requests
	c.Succeeded += o.Succeeded
	c.Failed += o.Failed
	c.Canceled += o.Canceled
}

func (c *RetryCell) note(outcome RetryOutcome) {
	c.Requests++
	switch outcome {
	case RetrySucceeded:
		c.Succeeded++
	case RetryCanceled:
		c.Canceled++
	default:
		c.Failed++
	}
}

// WaitStats 是一个分钟的上游等待统计。
type WaitStats struct {
	Histogram        [WaitHistogramBuckets]int64 `json:"hist"`
	Paired           int64                       `json:"paired"`
	SumMs            int64                       `json:"sum_ms"`
	ByteMs           float64                     `json:"byte_ms"`
	WaitingMs        int64                       `json:"waiting_ms"`
	CallsWithoutSend int64                       `json:"calls_without_send"`
	SendsUnpaired    int64                       `json:"sends_unpaired"`
}

// Add 把另一份等待统计累加进来。
func (w *WaitStats) Add(o WaitStats) {
	for i := range w.Histogram {
		w.Histogram[i] += o.Histogram[i]
	}
	w.Paired += o.Paired
	w.SumMs += o.SumMs
	w.ByteMs += o.ByteMs
	w.WaitingMs += o.WaitingMs
	w.CallsWithoutSend += o.CallsWithoutSend
	w.SendsUnpaired += o.SendsUnpaired
}

func waitHistogramIndex(ms int64) int {
	for i, bound := range WaitHistogramBoundsMs {
		if ms <= bound {
			return i
		}
	}
	return WaitHistogramBuckets - 1
}

// TotalEntry 是精确总计里的一项。
type TotalEntry struct {
	Family string `json:"f"`
	Size   string `json:"s"`
	Cell
}

// GroupEntry 是分组明细里的一项。
type GroupEntry struct {
	Group  int64  `json:"g"`
	Family string `json:"f"`
	Size   string `json:"s"`
	Cell
}

// EntranceEntry 是入口明细里的一项。
type EntranceEntry struct {
	Group    int64  `json:"g"`
	Entrance string `json:"e"`
	Size     string `json:"s"`
	Cell
}

// RetryGroupEntry 是重试分组明细里的一项。
type RetryGroupEntry struct {
	Group int64 `json:"g"`
	RetryCell
}

// MemSample 是封桶时读取的三层内存。Container 为 nil 表示缺测。
type MemSample struct {
	BudgetUsed  int64  `json:"budget_used"`
	BudgetLimit int64  `json:"budget_limit"`
	HeapObjects *int64 `json:"heap_objects"`
	Container   *int64 `json:"container"`
}

// Snapshot 是一个进程在一个自然分钟内的观测快照，也是分钟日志与入库的内容。
type Snapshot struct {
	V      int       `json:"v"`
	Minute time.Time `json:"minute"`

	// 进程身份与采样信息由持有聚合器的服务填写。
	Host          string     `json:"host,omitempty"`
	PID           int        `json:"pid,omitempty"`
	ProcStartedAt time.Time  `json:"proc_started_at,omitempty"`
	Cgroup        string     `json:"cgroup,omitempty"`
	Final         bool       `json:"final,omitempty"`
	SampledAt     *time.Time `json:"sampled_at,omitempty"`
	Mem           *MemSample `json:"mem,omitempty"`

	Enabled        bool    `json:"enabled"`
	EnabledSeconds float64 `json:"enabled_seconds"`
	Partial        bool    `json:"partial,omitempty"`

	Totals      []TotalEntry      `json:"totals"`
	Groups      []GroupEntry      `json:"groups"`
	Entrances   []EntranceEntry   `json:"entrances"`
	RetryTotal  RetryCell         `json:"retry_total"`
	RetryGroups []RetryGroupEntry `json:"retry_groups"`
	Wait        WaitStats         `json:"wait"`

	GroupsTruncated      bool `json:"groups_truncated,omitempty"`
	EntrancesTruncated   bool `json:"entrances_truncated,omitempty"`
	RetryGroupsTruncated bool `json:"retry_groups_truncated,omitempty"`

	QueueDroppedMinutes int64 `json:"queue_dropped_minutes,omitempty"`
	WriteFailures       int64 `json:"write_failures,omitempty"`

	// Spill 是落盘存储组件这一分钟的指标，由持有聚合器的服务原样填入；本包不
	// 解释它的内容。没有落盘组件或该分钟缺测时为空，不出现在 JSON 里。
	Spill json.RawMessage `json:"spill,omitempty"`
}

// SnapshotVersion 是快照结构的版本号。
const SnapshotVersion = 1

type groupKey struct {
	group  int64
	family Family
	size   SizeBucket
}

type entranceKey struct {
	group    int64
	entrance string
	size     SizeBucket
}

type bucket struct {
	totals               [familyCount][sizeCount]Cell
	groups               map[groupKey]*Cell
	entrances            map[entranceKey]*Cell
	retryTotal           RetryCell
	retryGroups          map[int64]*RetryCell
	wait                 WaitStats
	enabledNanos         int64
	waitingNanos         int64
	groupsTruncated      bool
	entrancesTruncated   bool
	retryGroupsTruncated bool
}

func newBucket() *bucket {
	return &bucket{
		groups:      make(map[groupKey]*Cell),
		entrances:   make(map[entranceKey]*Cell),
		retryGroups: make(map[int64]*RetryCell),
	}
}

type requestCommit struct {
	group    int64
	entrance string
	family   Family
	size     SizeBucket
	bytes    int64
	reason   RejectReason
	retried  bool
	outcome  RetryOutcome
}

type waitKind uint8

const (
	waitPaired waitKind = iota
	waitUnpaired
	waitWithoutSend
)

type waitLeave struct {
	entered bool
	kind    waitKind
	ms      int64
	bytes   int64
}

// Aggregator 是进程级的分钟聚合器。所有写入按持锁时的当前时间归入 UTC 自然
// 分钟，因此事件不会落进已经过去的分钟。
type Aggregator struct {
	clock func() time.Time

	// state 的最低位是启用标志，其余位是开关代次；供热路径无锁读取。
	state atomic.Uint64

	mu      sync.Mutex
	enabled bool
	gen     uint64
	buckets map[int64]*bucket
	// nextSeal 是下一个待封存的分钟（Unix 分钟数）；早于它的分钟都已封存。
	nextSeal int64
	// accountedAt 是启用时长与等待积分已经累计到的时刻。
	accountedAt time.Time
	waiting     int64
}

// NewAggregator 建立聚合器。clock 为 nil 时用 time.Now；初始为启用或关闭由
// enabled 决定。
func NewAggregator(clock func() time.Time, enabled bool) *Aggregator {
	if clock == nil {
		clock = time.Now
	}
	// 去掉单调时钟读数：分钟边界由墙上时间构造，若与带单调读数的时刻混算，
	// 两种时钟的微小差异会让一个完整分钟的启用时长略小于 60 秒而被误判为 partial。
	wall := func() time.Time { return clock().Round(0) }
	now := wall()
	a := &Aggregator{
		clock:       wall,
		enabled:     enabled,
		gen:         1,
		buckets:     make(map[int64]*bucket),
		nextSeal:    minuteOf(now),
		accountedAt: now,
	}
	a.publishStateLocked()
	return a
}

func minuteOf(t time.Time) int64 { return t.Unix() / 60 }

func minuteStart(minute int64) time.Time { return time.Unix(minute*60, 0).UTC() }

func (a *Aggregator) now() time.Time { return a.clock() }

func (a *Aggregator) publishStateLocked() {
	v := a.gen << 1
	if a.enabled {
		v |= 1
	}
	a.state.Store(v)
}

// State 返回当前是否启用与开关代次，无锁。
func (a *Aggregator) State() (enabled bool, gen uint64) {
	v := a.state.Load()
	return v&1 == 1, v >> 1
}

// SetEnabled 设置启用状态。只有值真正变化时才递增代次；关闭时把在等待的调用
// 数清零（它们之后的写入会因代次不符被丢弃）。
func (a *Aggregator) SetEnabled(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.enabled == enabled {
		return
	}
	a.accountLocked(a.clock())
	a.enabled = enabled
	a.gen++
	if !enabled {
		a.waiting = 0
	}
	a.publishStateLocked()
}

// Reset 丢弃尚未封存的数据，从当前时刻重新开始计时，并设为给定的启用状态。
// 服务在启动时读到持久化的开关之后调用，避免「构造到读完开关」这段时间按默认
// 的启用状态计入首分钟。
func (a *Aggregator) Reset(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock()
	a.buckets = make(map[int64]*bucket)
	a.nextSeal = minuteOf(now)
	a.accountedAt = now
	a.waiting = 0
	if a.enabled != enabled {
		a.enabled = enabled
		a.gen++
	}
	a.publishStateLocked()
}

func (a *Aggregator) bucketLocked(minute int64) *bucket {
	b := a.buckets[minute]
	if b == nil {
		b = newBucket()
		a.buckets[minute] = b
	}
	return b
}

// accountLocked 把 [accountedAt, now) 这段时间按自然分钟拆分，累加启用时长与
// 「在等待的调用数 × 时间」。
func (a *Aggregator) accountLocked(now time.Time) {
	from := a.accountedAt
	if !now.After(from) {
		return
	}
	a.accountedAt = now
	if !a.enabled {
		return
	}
	for from.Before(now) {
		minute := minuteOf(from)
		end := minuteStart(minute + 1)
		if end.After(now) {
			end = now
		}
		span := end.Sub(from)
		b := a.bucketLocked(minute)
		b.enabledNanos += int64(span)
		if a.waiting > 0 {
			b.waitingNanos += a.waiting * int64(span)
		}
		from = end
	}
}

// acceptLocked 核对写入方的代次，并把时间累计推进到当前时刻。
func (a *Aggregator) acceptLocked(gen uint64) (*bucket, bool) {
	if !a.enabled || gen != a.gen {
		return nil, false
	}
	now := a.clock()
	a.accountLocked(now)
	return a.bucketLocked(minuteOf(now)), true
}

func (a *Aggregator) commit(gen uint64, rc requestCommit) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, ok := a.acceptLocked(gen)
	if !ok {
		return
	}
	family, size := rc.family, rc.size
	if family >= familyCount {
		family = FamilyOther
	}
	if size >= sizeCount {
		size = SizeUnknown
	}
	b.totals[family][size].note(rc)

	gk := groupKey{group: rc.group, family: family, size: size}
	if cell := b.groups[gk]; cell != nil {
		cell.note(rc)
	} else if len(b.groups) < maxGroupEntries {
		cell = &Cell{}
		cell.note(rc)
		b.groups[gk] = cell
	} else {
		b.groupsTruncated = true
	}

	ek := entranceKey{group: rc.group, entrance: rc.entrance, size: size}
	if cell := b.entrances[ek]; cell != nil {
		cell.note(rc)
	} else if len(b.entrances) < maxEntranceEntries {
		cell = &Cell{}
		cell.note(rc)
		b.entrances[ek] = cell
	} else {
		b.entrancesTruncated = true
	}

	if rc.retried {
		b.retryTotal.note(rc.outcome)
		if cell := b.retryGroups[rc.group]; cell != nil {
			cell.note(rc.outcome)
		} else if len(b.retryGroups) < maxRetryGroupEntries {
			cell = &RetryCell{}
			cell.note(rc.outcome)
			b.retryGroups[rc.group] = cell
		} else {
			b.retryGroupsTruncated = true
		}
	}
}

func (a *Aggregator) waitEnter(gen uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.acceptLocked(gen); !ok {
		return
	}
	a.waiting++
}

func (a *Aggregator) waitLeave(gen uint64, leave waitLeave) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, ok := a.acceptLocked(gen)
	if !ok {
		return
	}
	if leave.entered && a.waiting > 0 {
		a.waiting--
	}
	switch leave.kind {
	case waitPaired:
		b.wait.Histogram[waitHistogramIndex(leave.ms)]++
		b.wait.Paired++
		b.wait.SumMs += leave.ms
		b.wait.ByteMs += float64(leave.bytes) * float64(leave.ms)
	case waitUnpaired:
		b.wait.SendsUnpaired++
	case waitWithoutSend:
		b.wait.CallsWithoutSend++
	}
}

// Seal 封存所有早于当前分钟的分钟并按时间顺序返回快照；没有事件的分钟也各
// 返回一份。includeCurrent 为 true 时连当前这一分钟也封存（进程退出时用）。
func (a *Aggregator) Seal(includeCurrent bool) []Snapshot {
	a.mu.Lock()
	now := a.clock()
	a.accountLocked(now)
	limit := minuteOf(now)
	if includeCurrent {
		limit++
	}
	if limit <= a.nextSeal {
		a.mu.Unlock()
		return nil
	}
	type sealed struct {
		minute int64
		b      *bucket
	}
	out := make([]sealed, 0, limit-a.nextSeal)
	for minute := a.nextSeal; minute < limit; minute++ {
		b := a.buckets[minute]
		delete(a.buckets, minute)
		out = append(out, sealed{minute: minute, b: b})
	}
	a.nextSeal = limit
	a.mu.Unlock()

	snapshots := make([]Snapshot, 0, len(out))
	for _, s := range out {
		snapshots = append(snapshots, buildSnapshot(s.minute, s.b))
	}
	return snapshots
}

func buildSnapshot(minute int64, b *bucket) Snapshot {
	snap := Snapshot{
		V:           SnapshotVersion,
		Minute:      minuteStart(minute),
		Totals:      []TotalEntry{},
		Groups:      []GroupEntry{},
		Entrances:   []EntranceEntry{},
		RetryGroups: []RetryGroupEntry{},
	}
	if b == nil {
		return snap
	}
	snap.EnabledSeconds = float64(b.enabledNanos) / float64(time.Second)
	snap.Enabled = b.enabledNanos > 0
	snap.Partial = snap.Enabled && b.enabledNanos < int64(time.Minute)
	for f := Family(0); f < familyCount; f++ {
		for s := SizeBucket(0); s < sizeCount; s++ {
			cell := b.totals[f][s]
			if cell == (Cell{}) {
				continue
			}
			snap.Totals = append(snap.Totals, TotalEntry{Family: f.String(), Size: s.String(), Cell: cell})
		}
	}
	for k, cell := range b.groups {
		snap.Groups = append(snap.Groups, GroupEntry{Group: k.group, Family: k.family.String(), Size: k.size.String(), Cell: *cell})
	}
	sort.Slice(snap.Groups, func(i, j int) bool {
		x, y := snap.Groups[i], snap.Groups[j]
		if x.Group != y.Group {
			return x.Group < y.Group
		}
		if x.Family != y.Family {
			return x.Family < y.Family
		}
		return x.Size < y.Size
	})
	for k, cell := range b.entrances {
		snap.Entrances = append(snap.Entrances, EntranceEntry{Group: k.group, Entrance: k.entrance, Size: k.size.String(), Cell: *cell})
	}
	sort.Slice(snap.Entrances, func(i, j int) bool {
		x, y := snap.Entrances[i], snap.Entrances[j]
		if x.Group != y.Group {
			return x.Group < y.Group
		}
		if x.Entrance != y.Entrance {
			return x.Entrance < y.Entrance
		}
		return x.Size < y.Size
	})
	snap.RetryTotal = b.retryTotal
	for group, cell := range b.retryGroups {
		snap.RetryGroups = append(snap.RetryGroups, RetryGroupEntry{Group: group, RetryCell: *cell})
	}
	sort.Slice(snap.RetryGroups, func(i, j int) bool { return snap.RetryGroups[i].Group < snap.RetryGroups[j].Group })
	snap.Wait = b.wait
	snap.Wait.WaitingMs = b.waitingNanos / int64(time.Millisecond)
	snap.GroupsTruncated = b.groupsTruncated
	snap.EntrancesTruncated = b.entrancesTruncated
	snap.RetryGroupsTruncated = b.retryGroupsTruncated
	return snap
}
