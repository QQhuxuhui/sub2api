package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyspill"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// 本文件是请求体落盘的进程级控制：运营开关与灰度分组、熔断、落盘接入自身的
// 指标。水位由预算对象自己维护（httputil.BodyMemoryBudget.WatermarkOn），存储与
// 慢写保护在 bodyspill 里。

// SettingKeyRequestBodySpill 是运营设置的键，值为 JSON：{"enabled":false,"group_ids":[]}。
const SettingKeyRequestBodySpill = "request_body_spill_settings"

const (
	bodySpillSettingsRefresh  = 60 * time.Second
	bodySpillSettingsPreload  = 3 * time.Second
	bodySpillBreakerWindow    = 60 // 自然分钟
	bodySpillBreakerMinReads  = 200
	bodySpillMetricsRetention = 15 // 自然分钟，与 bodyspill 的保留窗口一致
)

// ---- 存储组件的窄接口 ----

// bodySpillLease 是一次读回得到的明文与它占用的预算。
type bodySpillLease interface {
	Bytes() []byte
	Release()
}

// bodySpillHandle 是一次落盘的句柄。
type bodySpillHandle interface {
	Done() <-chan struct{}
	Ready() bool
	Err() error
	Read(ctx context.Context, acquire bodyspill.AcquireFunc) (bodySpillLease, error)
	Close(result bodyspill.Result)
}

// bodySpillStore 是落盘接入用到的存储组件能力。
type bodySpillStore interface {
	Spill(req bodyspill.SpillRequest) (bodySpillHandle, bodyspill.Reject)
	SetBlocked(reason bodyspill.BlockReason, blocked bool)
	State() bodyspill.State
	TakeMinute(minute time.Time, instant bool) (bodyspill.MinuteStats, bool)
}

type realBodySpillStore struct{ store *bodyspill.Store }

type realBodySpillHandle struct{ handle *bodyspill.Handle }

func (s realBodySpillStore) Spill(req bodyspill.SpillRequest) (bodySpillHandle, bodyspill.Reject) {
	handle, reject := s.store.Spill(req)
	if handle == nil {
		return nil, reject
	}
	return realBodySpillHandle{handle}, reject
}

func (s realBodySpillStore) SetBlocked(reason bodyspill.BlockReason, blocked bool) {
	s.store.SetBlocked(reason, blocked)
}

func (s realBodySpillStore) State() bodyspill.State { return s.store.State() }

func (s realBodySpillStore) TakeMinute(minute time.Time, instant bool) (bodyspill.MinuteStats, bool) {
	return s.store.TakeMinute(minute, instant)
}

func (h realBodySpillHandle) Done() <-chan struct{}         { return h.handle.Done() }
func (h realBodySpillHandle) Ready() bool                   { return h.handle.Ready() }
func (h realBodySpillHandle) Err() error                    { return h.handle.Err() }
func (h realBodySpillHandle) Close(result bodyspill.Result) { h.handle.Close(result) }

func (h realBodySpillHandle) Read(ctx context.Context, acquire bodyspill.AcquireFunc) (bodySpillLease, error) {
	lease, err := h.handle.Read(ctx, acquire)
	if err != nil {
		return nil, err
	}
	return lease, nil
}

// ---- 指标 ----

// BodySpillReasonCount 是「未落盘」某个原因的请求数与字节数。
type BodySpillReasonCount struct {
	Requests int64 `json:"n"`
	Bytes    int64 `json:"bytes"`
}

// BodySpillIntegrationStats 是落盘接入一个自然分钟的指标，写在分钟数据 spill 字段
// 的 integration 子对象里。
type BodySpillIntegrationStats struct {
	V int `json:"v"`

	// 瞬时量：仅随带瞬时量的那一分钟输出。
	WatermarkOn     *bool `json:"watermark_on,omitempty"`
	BreakerTripped  *bool `json:"breaker_tripped,omitempty"`
	OperatorEnabled *bool `json:"operator_enabled,omitempty"`

	Skipped        map[string]*BodySpillReasonCount `json:"skipped,omitempty"`
	NotReleased    map[string]int64                 `json:"not_released,omitempty"`
	Released       int64                            `json:"released"`
	ReleasedBytes  int64                            `json:"released_bytes"`
	Readbacks      int64                            `json:"readbacks"`
	ReadbackWaitMS bodyspill.Histogram              `json:"readback_wait_ms"`
	LocalFaults    map[string]int64                 `json:"local_faults,omitempty"`
	BreakerTrips   int64                            `json:"breaker_trips"`
	BreakerResets  int64                            `json:"breaker_resets"`
}

// bodySpillIntegrationVersion 是 integration 子对象的版本号。
const bodySpillIntegrationVersion = 1

// 未落盘（请求级）的原因。
const (
	bodySpillSkipGroup      = "group"
	bodySpillSkipSmall      = "small"
	bodySpillSkipDiverged   = "diverged"
	bodySpillSkipNotIngress = "not_ingress"
	bodySpillSkipNoBudget   = "no_budget"
)

// 候选请求的一次尝试未释放原文的原因。
const (
	bodySpillKeepWatermark    = "watermark"
	bodySpillKeepGroup        = "group"
	bodySpillKeepRejected     = "rejected"
	bodySpillKeepWriteFailed  = "write_failed"
	bodySpillKeepNoBudget     = "no_budget"
	bodySpillKeepAliased      = "aliased"
	bodySpillKeepNonNative    = "non_native"
	bodySpillKeepWritePending = "write_pending"
)

type bodySpillBreakerBucket struct {
	minute int64
	ended  int64
	faults int64
	reads  int64
}

// BodySpillSettings 是运营设置。
type BodySpillSettings struct {
	Enabled  bool    `json:"enabled"`
	GroupIDs []int64 `json:"group_ids"`
}

// RequestBodySpillControl 是落盘的进程级控制器。组件未开启时它仍然存在，只是
// 任何请求都不会成为落盘候选。
type RequestBodySpillControl struct {
	store            bodySpillStore // nil：组件未开启或打开失败
	componentEnabled bool
	settingRepo      SettingRepository
	now              func() time.Time

	minBodyBytes int64
	// readTimeoutNanos 是换号前读回原文的总期限，见 SetReadTimeout。
	readTimeoutNanos atomic.Int64
	highPercent      int64
	lowPercent       int64
	reservePercent   int64

	budgetMu sync.Mutex
	budget   *httputil.BodyMemoryBudget

	// settingsMu：读锁覆盖「最后一次分组检查 + 新文件准入」，写锁用于应用新设置，
	// 所以设置更新返回之后，被移出灰度的分组不会再拿到新的落盘句柄。
	settingsMu      sync.RWMutex
	settings        BodySpillSettings
	groups          map[int64]struct{}
	settingsVersion uint64
	// applyMu 串行化「写库 → 应用」与刷新，顺序与落库顺序一致。
	applyMu sync.Mutex

	mu        sync.Mutex
	breaker   [bodySpillBreakerWindow]bodySpillBreakerBucket
	tripped   bool
	trippedAt time.Time
	buckets   map[int64]*BodySpillIntegrationStats
	oldest    int64

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func newRequestBodySpillControl(cfg *config.Config, store bodySpillStore, settingRepo SettingRepository, now func() time.Time) *RequestBodySpillControl {
	c := &RequestBodySpillControl{
		store:          store,
		settingRepo:    settingRepo,
		now:            now,
		minBodyBytes:   1 << 20,
		highPercent:    60,
		lowPercent:     40,
		reservePercent: 5,
		groups:         map[int64]struct{}{},
		buckets:        map[int64]*BodySpillIntegrationStats{},
		stop:           make(chan struct{}),
	}
	c.readTimeoutNanos.Store(int64(5 * time.Second))
	c.settings.GroupIDs = []int64{}
	c.oldest = now().Unix() / 60
	if cfg != nil {
		s := cfg.Gateway.RequestBodySpill
		c.componentEnabled = s.Enabled
		if s.MinBodyBytes > 0 {
			c.minBodyBytes = s.MinBodyBytes
		}
		if s.ReadTimeoutSeconds > 0 {
			c.readTimeoutNanos.Store(int64(time.Duration(s.ReadTimeoutSeconds) * time.Second))
		}
		if s.HighWatermarkPercent > 0 {
			c.highPercent = int64(s.HighWatermarkPercent)
			c.lowPercent = int64(s.LowWatermarkPercent)
		}
		if s.ReadReservePercent > 0 {
			c.reservePercent = int64(s.ReadReservePercent)
		}
	}
	// 运营开关默认关闭：在读到设置之前存储组件不接收新的落盘。
	if store != nil {
		store.SetBlocked(bodyspill.BlockOperator, true)
	}
	return c
}

// readTimeout 返回读回的总期限。
func (c *RequestBodySpillControl) readTimeout() time.Duration {
	return time.Duration(c.readTimeoutNanos.Load())
}

// SetReadTimeout 调整读回的总期限；非正数忽略。启动时取自配置，这里供测试与排障
// 时临时调整，不持久化。
func (c *RequestBodySpillControl) SetReadTimeout(d time.Duration) {
	if c != nil && d > 0 {
		c.readTimeoutNanos.Store(int64(d))
	}
}

// AttachBudget 把请求体预算交给控制器：设置预留区比例与水位阈值。
func (c *RequestBodySpillControl) AttachBudget(budget *httputil.BodyMemoryBudget) {
	if c == nil || budget == nil {
		return
	}
	c.budgetMu.Lock()
	c.budget = budget
	c.budgetMu.Unlock()
	budget.SetReadBackReserve(c.reservePercent)
	budget.SetWatermarks(c.highPercent, c.lowPercent)
}

func (c *RequestBodySpillControl) attachedBudget() *httputil.BodyMemoryBudget {
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	return c.budget
}

// Start 预加载运营设置并启动定时刷新。
func (c *RequestBodySpillControl) Start() {
	if c == nil || c.settingRepo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), bodySpillSettingsPreload)
	c.refreshSettings(ctx)
	cancel()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ticker := time.NewTicker(bodySpillSettingsRefresh)
		defer ticker.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), bodySpillSettingsPreload)
				c.refreshSettings(ctx)
				cancel()
			}
		}
	}()
}

// Stop 停止定时刷新。
func (c *RequestBodySpillControl) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() { close(c.stop) })
	c.wg.Wait()
}

// ---- 运营设置 ----

func normalizeBodySpillGroupIDs(ids []int64) ([]int64, error) {
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, errors.New("group_ids must be positive integers")
		}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return slices.Compact(out), nil
}

func parseBodySpillSettings(value string) BodySpillSettings {
	settings := BodySpillSettings{}
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return BodySpillSettings{GroupIDs: []int64{}}
	}
	ids, err := normalizeBodySpillGroupIDs(settings.GroupIDs)
	if err != nil {
		return BodySpillSettings{GroupIDs: []int64{}}
	}
	settings.GroupIDs = ids
	return settings
}

// applySettingsLocked 应用设置。调用方持有 applyMu。
func (c *RequestBodySpillControl) applySettingsLocked(settings BodySpillSettings) {
	groups := make(map[int64]struct{}, len(settings.GroupIDs))
	for _, id := range settings.GroupIDs {
		groups[id] = struct{}{}
	}
	c.settingsMu.Lock()
	c.settings = BodySpillSettings{Enabled: settings.Enabled, GroupIDs: slices.Clone(settings.GroupIDs)}
	if c.settings.GroupIDs == nil {
		c.settings.GroupIDs = []int64{}
	}
	c.groups = groups
	c.settingsVersion++
	if c.store != nil {
		c.store.SetBlocked(bodyspill.BlockOperator, !settings.Enabled)
	}
	c.settingsMu.Unlock()
}

// refreshSettings 从设置表读取并应用。读取失败保留当前值；读取期间若有
// UpdateSettings 应用过，这次结果作废。
func (c *RequestBodySpillControl) refreshSettings(ctx context.Context) {
	c.settingsMu.RLock()
	version := c.settingsVersion
	c.settingsMu.RUnlock()

	value, err := c.settingRepo.GetValue(ctx, SettingKeyRequestBodySpill)
	settings := BodySpillSettings{GroupIDs: []int64{}}
	switch {
	case err == nil:
		settings = parseBodySpillSettings(value)
	case errors.Is(err, ErrSettingNotFound):
	default:
		return
	}

	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.settingsMu.RLock()
	stale := c.settingsVersion != version
	c.settingsMu.RUnlock()
	if stale {
		return
	}
	c.applySettingsLocked(settings)
}

// Settings 返回当前的运营设置。
func (c *RequestBodySpillControl) Settings() BodySpillSettings {
	if c == nil {
		return BodySpillSettings{GroupIDs: []int64{}}
	}
	c.settingsMu.RLock()
	defer c.settingsMu.RUnlock()
	return BodySpillSettings{Enabled: c.settings.Enabled, GroupIDs: slices.Clone(c.settings.GroupIDs)}
}

// UpdateSettings 持久化运营设置并立即应用到本实例。写库失败时不改内存状态。
func (c *RequestBodySpillControl) UpdateSettings(ctx context.Context, settings BodySpillSettings) error {
	if c == nil || c.settingRepo == nil {
		return errors.New("request body spill settings are not available")
	}
	ids, err := normalizeBodySpillGroupIDs(settings.GroupIDs)
	if err != nil {
		return err
	}
	settings.GroupIDs = ids
	raw, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	if err := c.settingRepo.Set(ctx, SettingKeyRequestBodySpill, string(raw)); err != nil {
		return err
	}
	c.applySettingsLocked(settings)
	return nil
}

// active 报告是否有请求可能成为落盘候选：组件可用且运营已开启。
func (c *RequestBodySpillControl) active() bool {
	if c == nil || c.store == nil {
		return false
	}
	c.settingsMu.RLock()
	defer c.settingsMu.RUnlock()
	return c.settings.Enabled
}

func (c *RequestBodySpillControl) groupAllowed(groupID int64) bool {
	c.settingsMu.RLock()
	defer c.settingsMu.RUnlock()
	_, ok := c.groups[groupID]
	return c.settings.Enabled && ok
}

// admit 在读锁内复查运营开关与分组，再向存储组件申请新文件。allowed 为假表示
// 开关已关或分组已不在灰度。
func (c *RequestBodySpillControl) admit(groupID int64, req bodyspill.SpillRequest) (handle bodySpillHandle, reject bodyspill.Reject, allowed bool) {
	c.settingsMu.RLock()
	defer c.settingsMu.RUnlock()
	if _, ok := c.groups[groupID]; !c.settings.Enabled || !ok {
		return nil, bodyspill.RejectNone, false
	}
	handle, reject = c.store.Spill(req)
	return handle, reject, true
}

// ---- 熔断 ----

// rollBreakerLocked 取当前分钟的桶；桶里若是 60 分钟以前的数据则先清零。
func (c *RequestBodySpillControl) rollBreakerLocked() *bodySpillBreakerBucket {
	minute := c.now().Unix() / 60
	b := &c.breaker[minute%bodySpillBreakerWindow]
	if b.minute != minute {
		*b = bodySpillBreakerBucket{minute: minute}
	}
	return b
}

func (c *RequestBodySpillControl) breakerTotalsLocked() (ended, faults, reads int64) {
	floor := c.now().Unix()/60 - bodySpillBreakerWindow + 1
	for i := range c.breaker {
		b := &c.breaker[i]
		if b.minute < floor {
			continue
		}
		ended += b.ended
		faults += b.faults
		reads += b.reads
	}
	return ended, faults, reads
}

// evaluateBreakerLocked 按当前窗口判断是否熔断。窗口每次都按当前时间重新截取，
// 所以仅因旧样本过期而超标时也会触发。
func (c *RequestBodySpillControl) evaluateBreakerLocked() {
	if c.tripped {
		return
	}
	ended, faults, reads := c.breakerTotalsLocked()
	if reads < bodySpillBreakerMinReads || faults*1000 <= ended {
		return
	}
	c.tripped = true
	c.trippedAt = c.now()
	c.bucketLocked().BreakerTrips++
	if c.store != nil {
		c.store.SetBlocked(bodyspill.BlockBreaker, true)
	}
	logger.L().Error("request_body_spill.breaker_tripped",
		zap.Int64("ended", ended), zap.Int64("local_faults", faults), zap.Int64("reads", reads),
		zap.Int("min_reads", bodySpillBreakerMinReads), zap.String("threshold", "local_faults/ended > 0.1%"),
		zap.Time("tripped_at", c.trippedAt))
}

// checkBreaker 在新文件准入之前与状态查询时调用。
func (c *RequestBodySpillControl) checkBreaker() {
	c.mu.Lock()
	c.evaluateBreakerLocked()
	c.mu.Unlock()
}

func (c *RequestBodySpillControl) noteRead() {
	c.mu.Lock()
	c.rollBreakerLocked().reads++
	c.bucketLocked().Readbacks++
	c.evaluateBreakerLocked()
	c.mu.Unlock()
}

// noteEnded 记一个写盘成功过的落盘请求结束；localFault 表示它以本地故障结束。
func (c *RequestBodySpillControl) noteEnded(localFault bool) {
	c.mu.Lock()
	b := c.rollBreakerLocked()
	b.ended++
	if localFault {
		b.faults++
	}
	c.evaluateBreakerLocked()
	c.mu.Unlock()
}

// ResetBreaker 解除熔断并清空窗口。不改变运营开关。
func (c *RequestBodySpillControl) ResetBreaker() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.breaker = [bodySpillBreakerWindow]bodySpillBreakerBucket{}
	wasTripped := c.tripped
	c.tripped = false
	c.trippedAt = time.Time{}
	if wasTripped {
		c.bucketLocked().BreakerResets++
	}
	// 解除存储组件的阻断与清状态在同一把锁内完成（触发熔断时也是在这把锁内阻断）：
	// 否则恢复途中再次触发的熔断会被这里的解除覆盖掉。
	if c.store != nil {
		c.store.SetBlocked(bodyspill.BlockBreaker, false)
	}
	c.mu.Unlock()
}

// ---- 指标 ----

func (c *RequestBodySpillControl) trimLocked(current int64) {
	floor := current - bodySpillMetricsRetention + 1
	if floor <= c.oldest {
		return
	}
	c.oldest = floor
	for m := range c.buckets {
		if m < floor {
			delete(c.buckets, m)
		}
	}
}

func (c *RequestBodySpillControl) bucketLocked() *BodySpillIntegrationStats {
	minute := c.now().Unix() / 60
	c.trimLocked(minute)
	if b, ok := c.buckets[minute]; ok {
		return b
	}
	b := &BodySpillIntegrationStats{}
	c.buckets[minute] = b
	return b
}

func (c *RequestBodySpillControl) noteSkipped(reason string, bytes int64) {
	c.mu.Lock()
	b := c.bucketLocked()
	if b.Skipped == nil {
		b.Skipped = map[string]*BodySpillReasonCount{}
	}
	cell := b.Skipped[reason]
	if cell == nil {
		cell = &BodySpillReasonCount{}
		b.Skipped[reason] = cell
	}
	cell.Requests++
	cell.Bytes += bytes
	c.mu.Unlock()
}

func (c *RequestBodySpillControl) noteNotReleased(reason string) {
	c.mu.Lock()
	b := c.bucketLocked()
	if b.NotReleased == nil {
		b.NotReleased = map[string]int64{}
	}
	b.NotReleased[reason]++
	c.mu.Unlock()
}

func (c *RequestBodySpillControl) noteReleased(bytes int64) {
	c.mu.Lock()
	b := c.bucketLocked()
	b.Released++
	b.ReleasedBytes += bytes
	c.mu.Unlock()
}

func (c *RequestBodySpillControl) noteReadbackWait(wait time.Duration) {
	c.mu.Lock()
	observeBodySpillHistogram(&c.bucketLocked().ReadbackWaitMS, wait)
	c.mu.Unlock()
}

func (c *RequestBodySpillControl) noteLocalFault(fault bodyspill.Fault) {
	c.mu.Lock()
	b := c.bucketLocked()
	if b.LocalFaults == nil {
		b.LocalFaults = map[string]int64{}
	}
	b.LocalFaults[string(fault)]++
	c.mu.Unlock()
}

// bodySpillHistogramBounds 与 bodyspill.Histogram 的桶上界一致（毫秒）。
var bodySpillHistogramBounds = [...]int64{10, 50, 100, 200, 500, 1000, 5000}

func observeBodySpillHistogram(h *bodyspill.Histogram, d time.Duration) {
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	idx := len(bodySpillHistogramBounds)
	for i, bound := range bodySpillHistogramBounds {
		if ms <= bound {
			idx = i
			break
		}
	}
	h.Buckets[idx]++
	h.Count++
	h.SumMS += ms
}

// takeIntegration 取走 minute 所在自然分钟的接入指标；ok 为假表示缺测。
func (c *RequestBodySpillControl) takeIntegration(minute time.Time, instant bool) (stats BodySpillIntegrationStats, ok bool) {
	m := minute.Unix() / 60
	c.mu.Lock()
	c.trimLocked(c.now().Unix() / 60)
	if m < c.oldest {
		c.mu.Unlock()
		return BodySpillIntegrationStats{}, false
	}
	if b, found := c.buckets[m]; found {
		stats = *b
		delete(c.buckets, m)
	}
	tripped := c.tripped
	c.mu.Unlock()

	stats.V = bodySpillIntegrationVersion
	if instant {
		watermark := c.attachedBudget().WatermarkOn()
		enabled := c.Settings().Enabled
		stats.WatermarkOn, stats.BreakerTripped, stats.OperatorEnabled = &watermark, &tripped, &enabled
	}
	return stats, true
}

// bodySpillMinuteJSON 是分钟数据里 spill 字段的完整内容：存储组件的指标平铺在
// 顶层，接入指标在 integration 子对象里。
type bodySpillMinuteJSON struct {
	bodyspill.MinuteStats
	Integration *BodySpillIntegrationStats `json:"integration,omitempty"`
}

// spillStats 返回接进缓冲区观测的取数函数。任一部分缺测则整段缺测。
func (c *RequestBodySpillControl) spillStats() BodyBufferSpillStatsFunc {
	return func(minute time.Time, instant bool) json.RawMessage {
		if c.store == nil {
			return nil
		}
		stats, ok := c.store.TakeMinute(minute, instant)
		integration, okIntegration := c.takeIntegration(minute, instant)
		if !ok || !okIntegration {
			return nil
		}
		raw, err := json.Marshal(bodySpillMinuteJSON{MinuteStats: stats, Integration: &integration})
		if err != nil {
			return nil
		}
		return raw
	}
}

// ---- 状态查询 ----

// BodySpillBreakerStatus 是熔断窗口的当前状态。
type BodySpillBreakerStatus struct {
	Tripped   bool       `json:"tripped"`
	TrippedAt *time.Time `json:"tripped_at"`
	Ended     int64      `json:"ended"`
	Faults    int64      `json:"faults"`
	Reads     int64      `json:"reads"`
}

// BodySpillState 是落盘的实时状态。
type BodySpillState struct {
	ComponentEnabled bool                   `json:"component_enabled"`
	Available        bool                   `json:"available"`
	Accepting        bool                   `json:"accepting"`
	BlockedReasons   []string               `json:"blocked_reasons"`
	WatermarkOn      bool                   `json:"watermark_on"`
	BudgetUsed       int64                  `json:"budget_used"`
	BudgetLimit      int64                  `json:"budget_limit"`
	SlowState        string                 `json:"slow_state"`
	Breaker          BodySpillBreakerStatus `json:"breaker"`
	Writing          int                    `json:"writing"`
	Live             int                    `json:"live"`
	Cleaning         int                    `json:"cleaning"`
	Files            int                    `json:"files"`
	LiveBytes        int64                  `json:"live_bytes"`
	DiskBytes        int64                  `json:"disk_bytes"`
}

// BodySpillConfigView 是只读的阈值。
type BodySpillConfigView struct {
	HighPercent   int64 `json:"high_pct"`
	LowPercent    int64 `json:"low_pct"`
	MinBodyBytes  int64 `json:"min_body_bytes"`
	ReadTimeoutMS int64 `json:"read_timeout_ms"`
	ReservePct    int64 `json:"reserve_pct"`
}

// BodySpillStatus 是管理接口返回的完整内容。
type BodySpillStatus struct {
	Enabled  bool                `json:"enabled"`
	GroupIDs []int64             `json:"group_ids"`
	Config   BodySpillConfigView `json:"config"`
	State    BodySpillState      `json:"state"`
}

// Status 返回运营设置、只读阈值与实时状态。
func (c *RequestBodySpillControl) Status() BodySpillStatus {
	if c == nil {
		return BodySpillStatus{GroupIDs: []int64{}, State: BodySpillState{BlockedReasons: []string{}}}
	}
	settings := c.Settings()
	status := BodySpillStatus{
		Enabled:  settings.Enabled,
		GroupIDs: settings.GroupIDs,
		Config: BodySpillConfigView{
			HighPercent:   c.highPercent,
			LowPercent:    c.lowPercent,
			MinBodyBytes:  c.minBodyBytes,
			ReadTimeoutMS: c.readTimeout().Milliseconds(),
			ReservePct:    c.reservePercent,
		},
	}
	state := BodySpillState{
		ComponentEnabled: c.componentEnabled,
		Available:        c.store != nil,
		BlockedReasons:   []string{},
	}
	budget := c.attachedBudget()
	state.BudgetUsed, state.BudgetLimit = budget.Usage()
	state.WatermarkOn = budget.WatermarkOn()

	c.mu.Lock()
	c.evaluateBreakerLocked()
	ended, faults, reads := c.breakerTotalsLocked()
	state.Breaker = BodySpillBreakerStatus{Tripped: c.tripped, Ended: ended, Faults: faults, Reads: reads}
	if c.tripped {
		at := c.trippedAt
		state.Breaker.TrippedAt = &at
	}
	c.mu.Unlock()

	if c.store != nil {
		s := c.store.State()
		if s.Blocked != nil {
			state.BlockedReasons = s.Blocked
		}
		state.SlowState = s.SlowState
		state.Writing, state.Live, state.Cleaning, state.Files = s.Writing, s.Live, s.Cleaning, s.Files
		state.LiveBytes, state.DiskBytes = s.LiveBytes, s.DiskBytes
		state.Accepting = settings.Enabled && !s.Closed && len(s.Blocked) == 0
	}
	status.State = state
	return status
}
