package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// 请求体缓冲观测（docs/prd/body-disk-spill.md 的 S1）。只采集与展示，不参与任何
// 请求的放行、拒绝、调度或重试。

// SettingKeyRequestBodyBufferObservationEnabled 是采集开关的设置键；键缺失时默认开启。
const SettingKeyRequestBodyBufferObservationEnabled = "request_body_buffer_observation_enabled"

const (
	bodyBufferSealInterval      = time.Second
	bodyBufferRefreshInterval   = 60 * time.Second
	bodyBufferPreloadTimeout    = 2 * time.Second
	bodyBufferWriteQueueSize    = 2
	bodyBufferWriteTimeout      = 3 * time.Second
	bodyBufferWriteRetryBackoff = 500 * time.Millisecond
	bodyBufferStopFlushTimeout  = 3 * time.Second
	bodyBufferRetention         = 30 * 24 * time.Hour
	bodyBufferCleanupInterval   = 24 * time.Hour
	bodyBufferCleanupFirstDelay = 5 * time.Minute
	bodyBufferCleanupBatch      = 5000
	bodyBufferCleanupTimeout    = 60 * time.Second
	bodyBufferMinuteLogName     = "request_body_buffer_minute"
)

// BodyBufferMinuteRow 是表 request_body_buffer_minutes 的一行。
type BodyBufferMinuteRow struct {
	BucketStart time.Time
	Instances   map[string]json.RawMessage
}

// BodyBufferRepository 是请求体缓冲观测的持久化接口。
type BodyBufferRepository interface {
	UpsertInstanceSnapshot(ctx context.Context, bucketStart time.Time, instanceID string, snapshot []byte) error
	// ScanMinutes 按时间升序逐行回调 [start, end) 内的分钟行，不把整段结果留在内存里。
	// 返回的快照不含入口明细；includeGroups 为 false 时也不含分组明细。fn 返回错误即中止。
	ScanMinutes(ctx context.Context, start, end time.Time, includeGroups bool, fn func(BodyBufferMinuteRow) error) error
	DeleteMinutesBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error)
}

// BodyBufferObservationService 持有进程级的分钟聚合器，负责开关、封存、日志、
// 入库、清理与查询。nil 接收者上的方法都是安全的空操作。
type BodyBufferObservationService struct {
	repo     BodyBufferRepository
	settings SettingRepository
	agg      *bodyobs.Aggregator
	clock    func() time.Time

	instanceID    string
	host          string
	pid           int
	procStartedAt time.Time

	budgetUsage func() (used, limit int64)

	// spillStats 取落盘组件某一分钟的指标，见 SetSpillStats。
	spillStats atomic.Pointer[BodyBufferSpillStatsFunc]

	// switchMu 串行化开关的「写库 → 应用本地状态」；switchVersion 在每次 PUT
	// 应用后递增，用来作废读取期间被 PUT 抢先的刷新结果。
	switchMu      sync.Mutex
	switchVersion uint64

	queue         chan bodyobs.Snapshot
	queueDropped  atomic.Int64
	writeFailures atomic.Int64

	startOnce sync.Once
	stopOnce  sync.Once
	started   atomic.Bool
	stopCh    chan struct{}
	wg        sync.WaitGroup
	// lifeCtx 在 Stop 时取消，后台任务的数据库操作都从它派生，退出不必等它们超时。
	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	// interrupted 存放退出时正在写、被取消的快照，留给 Stop 的最终刷盘。
	interruptedMu sync.Mutex
	interrupted   []bodyobs.Snapshot
}

// NewBodyBufferObservationService 建立观测服务。采集默认开启，Start 时再按设置
// 表里的值校正。
func NewBodyBufferObservationService(repo BodyBufferRepository, settingRepo SettingRepository) *BodyBufferObservationService {
	return newBodyBufferObservationService(repo, settingRepo, time.Now)
}

func newBodyBufferObservationService(repo BodyBufferRepository, settingRepo SettingRepository, clock func() time.Time) *BodyBufferObservationService {
	host, _ := os.Hostname()
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	return &BodyBufferObservationService{
		lifeCtx:       lifeCtx,
		lifeCancel:    lifeCancel,
		repo:          repo,
		settings:      settingRepo,
		agg:           bodyobs.NewAggregator(clock, true),
		clock:         clock,
		instanceID:    uuid.NewString(),
		host:          host,
		pid:           os.Getpid(),
		procStartedAt: clock().UTC(),
		queue:         make(chan bodyobs.Snapshot, bodyBufferWriteQueueSize),
		stopCh:        make(chan struct{}),
	}
}

// Aggregator 返回进程级聚合器；服务为 nil 时返回 nil。
func (s *BodyBufferObservationService) Aggregator() *bodyobs.Aggregator {
	if s == nil {
		return nil
	}
	return s.agg
}

// Enabled 返回本实例当前是否采集与开关代次，无锁，供请求热路径使用。
func (s *BodyBufferObservationService) Enabled() (bool, uint64) {
	if s == nil || s.agg == nil {
		return false, 0
	}
	return s.agg.State()
}

// Start 预读开关并启动后台任务，只生效一次。budgetUsage 返回请求体预算的当前
// 占用与上限，可以为 nil。
func (s *BodyBufferObservationService) Start(budgetUsage func() (used, limit int64)) {
	if s == nil {
		return
	}
	s.startOnce.Do(func() {
		s.budgetUsage = budgetUsage
		// 先读到持久化的开关，再从这一刻起按它计时：开关关着重启时，构造到读完
		// 开关的这一小段不会被当成开启而写出首分钟的数据。读不到则保持默认开启。
		ctx, cancel := context.WithTimeout(s.lifeCtx, bodyBufferPreloadTimeout)
		enabled, ok := s.readSwitch(ctx)
		cancel()
		if !ok {
			enabled = true
		}
		s.switchMu.Lock()
		s.agg.Reset(enabled)
		s.switchMu.Unlock()

		s.started.Store(true)
		s.wg.Add(4)
		go s.runSealLoop()
		go s.runRefreshLoop()
		go s.runWriteLoop()
		go s.runCleanupLoop()
	})
}

// BodyBufferSpillStatsFunc 返回落盘组件在 minute 所在自然分钟的指标（JSON），
// instant 为真时附带取数时刻的瞬时量。返回 nil 表示该分钟缺测。
type BodyBufferSpillStatsFunc func(minute time.Time, instant bool) json.RawMessage

// SetSpillStats 接上落盘组件的指标。可以在 Start 之前或之后、与封桶并发地调用；
// 传 nil 表示断开。
func (s *BodyBufferObservationService) SetSpillStats(fn BodyBufferSpillStatsFunc) {
	if s == nil {
		return
	}
	if fn == nil {
		s.spillStats.Store(nil)
		return
	}
	s.spillStats.Store(&fn)
}

// Stop 停止后台任务，并在限定时间内尽力写出当前分钟。
func (s *BodyBufferObservationService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		if !s.started.Load() {
			return
		}
		// 整个退出过程共用一个期限：取消后台任务的数据库操作，等它们收尾，再用
		// 剩下的时间写出当前分钟。后台任务没能按时退出就放弃刷盘，不拖住进程。
		ctx, cancel := context.WithTimeout(context.Background(), bodyBufferStopFlushTimeout)
		defer cancel()
		close(s.stopCh)
		s.lifeCancel()
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			logger.L().Warn("request_body_buffer_stop_timeout")
			return
		}

		s.interruptedMu.Lock()
		pending := s.interrupted
		s.interrupted = nil
		s.interruptedMu.Unlock()
		pending = append(pending, s.drainQueue()...)
		pending = append(pending, s.seal(true, true)...)
		for _, snap := range pending {
			if !snap.Enabled {
				continue
			}
			if err := s.writeSnapshot(ctx, snap); err != nil {
				logger.L().Warn("request_body_buffer_flush_failed", zap.Time("minute", snap.Minute), zap.Error(err))
				return
			}
		}
	})
}

func (s *BodyBufferObservationService) drainQueue() []bodyobs.Snapshot {
	var out []bodyobs.Snapshot
	for {
		select {
		case snap := <-s.queue:
			out = append(out, snap)
		default:
			return out
		}
	}
}

// ---- 开关 ----

func parseBodyBufferEnabled(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "false", "0", "off", "disabled":
		return false
	}
	return true
}

// refreshSwitch 从设置表读取开关并应用到本实例。读取失败保留当前值；读取期间
// 若有 SetEnabled 应用过，这次结果作废。
func (s *BodyBufferObservationService) refreshSwitch(ctx context.Context) {
	if s == nil || s.settings == nil {
		return
	}
	s.switchMu.Lock()
	version := s.switchVersion
	s.switchMu.Unlock()

	enabled, ok := s.readSwitch(ctx)
	if !ok {
		return
	}

	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	if s.switchVersion != version {
		return
	}
	s.agg.SetEnabled(enabled)
}

// readSwitch 读取持久化的开关。键缺失即默认开启；读取失败时 ok 为 false。
func (s *BodyBufferObservationService) readSwitch(ctx context.Context) (enabled, ok bool) {
	if s.settings == nil {
		return true, false
	}
	value, err := s.settings.GetValue(ctx, SettingKeyRequestBodyBufferObservationEnabled)
	switch {
	case err == nil:
		return parseBodyBufferEnabled(value), true
	case errors.Is(err, ErrSettingNotFound):
		return true, true
	default:
		return true, false
	}
}

// SetEnabled 持久化开关并立即应用到本实例。写库与本地应用在同一把锁内完成，
// 并发调用的落库顺序与本地应用顺序一致。
func (s *BodyBufferObservationService) SetEnabled(ctx context.Context, enabled bool) error {
	if s == nil || s.settings == nil {
		return errors.New("request body buffer observation is not available")
	}
	value := "false"
	if enabled {
		value = "true"
	}
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	if err := s.settings.Set(ctx, SettingKeyRequestBodyBufferObservationEnabled, value); err != nil {
		return err
	}
	s.agg.SetEnabled(enabled)
	s.switchVersion++
	return nil
}

func (s *BodyBufferObservationService) runRefreshLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(bodyBufferRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(s.lifeCtx, bodyBufferPreloadTimeout)
			s.refreshSwitch(ctx)
			cancel()
		}
	}
}

// ---- 封存、日志、入库 ----

func (s *BodyBufferObservationService) runSealLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(bodyBufferSealInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			for _, snap := range s.seal(false, false) {
				s.enqueue(snap)
			}
		}
	}
}

// seal 封存已结束的分钟，补上进程身份与内存样本并输出分钟日志。只有最后被封
// 的那一分钟带内存样本：更早的分钟已经过去，采不到当时的值。
func (s *BodyBufferObservationService) seal(includeCurrent, final bool) []bodyobs.Snapshot {
	snaps := s.agg.Seal(includeCurrent)
	if len(snaps) == 0 {
		return nil
	}
	cgroupUsed, cgroupPath, cgroupOK := bodyobs.CgroupMemory()
	last := len(snaps) - 1
	for i := range snaps {
		snap := &snaps[i]
		// 落盘指标按自然分钟取走：每个封出的分钟各取一次，只有整分钟都在采集
		// 的快照才带上它，其余分钟的计数随之丢弃，不并入之后的分钟。
		if fn := s.spillStats.Load(); fn != nil {
			spill := (*fn)(snap.Minute, i == last)
			if snap.Enabled && !snap.Partial {
				snap.Spill = spill
			}
		}
		if !snap.Enabled {
			logger.L().Info(bodyBufferMinuteLogName, zap.Time("minute", snap.Minute), zap.Bool("enabled", false))
			continue
		}
		snap.Host = s.host
		snap.PID = s.pid
		snap.ProcStartedAt = s.procStartedAt
		snap.Cgroup = cgroupPath
		snap.Final = final && i == last
		if i == last {
			sampledAt := s.clock().UTC()
			snap.SampledAt = &sampledAt
			mem := &bodyobs.MemSample{}
			if s.budgetUsage != nil {
				mem.BudgetUsed, mem.BudgetLimit = s.budgetUsage()
			}
			if heap, ok := bodyobs.HeapObjectsBytes(); ok {
				mem.HeapObjects = &heap
			}
			if cgroupOK {
				used := cgroupUsed
				mem.Container = &used
			}
			snap.Mem = mem
			snap.QueueDroppedMinutes = s.queueDropped.Swap(0)
			snap.WriteFailures = s.writeFailures.Swap(0)
		}
		logger.L().Info(bodyBufferMinuteLogName, zap.Any("snapshot", snap))
	}
	return snaps
}

func (s *BodyBufferObservationService) enqueue(snap bodyobs.Snapshot) {
	if !snap.Enabled {
		return
	}
	select {
	case s.queue <- snap:
	default:
		s.queueDropped.Add(1)
	}
}

func (s *BodyBufferObservationService) runWriteLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stopCh:
			return
		case snap := <-s.queue:
			s.writeWithRetry(snap)
		}
	}
}

func (s *BodyBufferObservationService) writeWithRetry(snap bodyobs.Snapshot) {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-s.stopCh:
			case <-time.After(bodyBufferWriteRetryBackoff):
			}
		}
		if s.lifeCtx.Err() != nil {
			// 正在退出：这份快照留给 Stop 的最终刷盘，不算失败。
			s.interruptedMu.Lock()
			s.interrupted = append(s.interrupted, snap)
			s.interruptedMu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(s.lifeCtx, bodyBufferWriteTimeout)
		err = s.writeSnapshot(ctx, snap)
		cancel()
		if err == nil {
			return
		}
	}
	if s.lifeCtx.Err() != nil {
		s.interruptedMu.Lock()
		s.interrupted = append(s.interrupted, snap)
		s.interruptedMu.Unlock()
		return
	}
	s.writeFailures.Add(1)
	logger.L().Warn("request_body_buffer_write_failed", zap.Time("minute", snap.Minute), zap.String("instance", s.instanceID), zap.Error(err))
}

func (s *BodyBufferObservationService) writeSnapshot(ctx context.Context, snap bodyobs.Snapshot) error {
	if s.repo == nil {
		return nil
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return s.repo.UpsertInstanceSnapshot(ctx, snap.Minute, s.instanceID, raw)
}

// ---- 清理 ----

func (s *BodyBufferObservationService) runCleanupLoop() {
	defer s.wg.Done()
	timer := time.NewTimer(bodyBufferCleanupFirstDelay)
	defer timer.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-timer.C:
			s.cleanupOnce()
			timer.Reset(bodyBufferCleanupInterval)
		}
	}
}

// cleanupOnce 分批删除保留期以前的行；采集关闭时照常运行。
func (s *BodyBufferObservationService) cleanupOnce() {
	if s.repo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.lifeCtx, bodyBufferCleanupTimeout)
	defer cancel()
	cutoff := s.clock().Add(-bodyBufferRetention)
	for {
		deleted, err := s.repo.DeleteMinutesBefore(ctx, cutoff, bodyBufferCleanupBatch)
		if err != nil {
			if s.lifeCtx.Err() == nil {
				logger.L().Warn("request_body_buffer_cleanup_failed", zap.Error(err))
			}
			return
		}
		if deleted < bodyBufferCleanupBatch {
			return
		}
	}
}
