package service

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// 用户仪表盘小时汇总的后台维护。
//
// 与仪表盘聚合、分组日汇总相互独立：各自的定时任务、leader 锁与超时，
// 汇总失败只会让读取多查原表，不影响正确性。
const (
	userUsageRollupInterval          = time.Minute
	userUsageRollupScheduledTimeout  = 90 * time.Second
	userUsageRollupStartupTimeout    = 30 * time.Minute
	userUsageRollupLeaderLockKey     = "dashboard:aggregation:user-rollup:leader"
	userUsageRollupLeaderLockTTL     = 3 * time.Minute
	userUsageRollupStartupLockKey    = "dashboard:aggregation:user-rollup-backfill:leader"
	userUsageRollupStartupLockTTL    = userUsageRollupStartupTimeout + time.Minute
	userUsageRollupMaxRecomputeRange = 400 * 24 * time.Hour
)

// ErrUserUsageRollupUnavailable 表示当前仓储不支持用户小时汇总。
var ErrUserUsageRollupUnavailable = errors.New("用户用量小时汇总不可用")

// UserUsageRollupStatus 是用户小时汇总的状态快照。
type UserUsageRollupStatus struct {
	PublishedUntil time.Time  `json:"published_until"`
	RetainedFrom   time.Time  `json:"retained_from"`
	ExpiredBefore  time.Time  `json:"expired_before"`
	BuildingUntil  *time.Time `json:"building_until,omitempty"`
	DirtyHours     int64      `json:"dirty_hours"`
	Target         time.Time  `json:"target"`
	CaughtUp       bool       `json:"caught_up"`
	ReadEnabled    bool       `json:"read_enabled"`

	AdminReadEnabled bool                               `json:"admin_read_enabled"`
	AdminReads       map[string]UsageRollupReadCounters `json:"admin_reads"`
}

// UsageRollupReadCounters 是某类管理员统计自进程启动以来的读取来源计数。
type UsageRollupReadCounters struct {
	Rollup             int64  `json:"rollup"`   // 全部来自汇总
	Mixed              int64  `json:"mixed"`    // 汇总加原表补段
	Raw                int64  `json:"raw"`      // 区间内没有可用汇总，全部读原表
	Fallback           int64  `json:"fallback"` // 回退到原查询
	LastFallbackReason string `json:"last_fallback_reason,omitempty"`
}

// UserUsageRollupRepository 是用户小时汇总的可选持久化能力。
type UserUsageRollupRepository interface {
	SyncUserUsageRollups(ctx context.Context, now time.Time) error
	MarkUserUsageRollupsDirty(ctx context.Context, start, end time.Time) (int64, error)
	GetUserUsageRollupStatus(ctx context.Context, now time.Time) (*UserUsageRollupStatus, error)
}

func (s *DashboardAggregationService) userUsageRollupRepo() (UserUsageRollupRepository, bool) {
	if s == nil || s.repo == nil {
		return nil, false
	}
	repo, ok := s.repo.(UserUsageRollupRepository)
	return repo, ok
}

// startUserUsageRollupJobs 在 Start 中挂接：启动回填协程与每分钟的定时维护。
func (s *DashboardAggregationService) startUserUsageRollupJobs() {
	if _, ok := s.userUsageRollupRepo(); !ok || s.timingWheel == nil {
		return
	}
	go s.runUserUsageRollupSync(userUsageRollupStartupLockKey, userUsageRollupStartupLockTTL, userUsageRollupStartupTimeout)
	s.timingWheel.ScheduleRecurring("dashboard:user-rollup", userUsageRollupInterval, func() {
		s.runUserUsageRollupSync(userUsageRollupLeaderLockKey, userUsageRollupLeaderLockTTL, userUsageRollupScheduledTimeout)
	})
}

func (s *DashboardAggregationService) runUserUsageRollupSync(lockKey string, lockTTL, timeout time.Duration) {
	repo, ok := s.userUsageRollupRepo()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	release, acquired := tryAcquireSingletonLeaderLock(ctx, s.lockCache, s.db, lockKey, s.instanceID, lockTTL)
	if !acquired {
		return
	}
	defer release()
	if err := repo.SyncUserUsageRollups(ctx, time.Now().UTC()); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		logger.LegacyPrintf("service.dashboard_aggregation", "[UserUsageRollup] 维护失败: %v", err)
	}
}

// TriggerUserUsageRollupRecompute 把 [start, end) 内已发布的小时记脏，由后台作业重算。
func (s *DashboardAggregationService) TriggerUserUsageRollupRecompute(ctx context.Context, start, end time.Time) (int64, error) {
	repo, ok := s.userUsageRollupRepo()
	if !ok {
		return 0, ErrUserUsageRollupUnavailable
	}
	if !end.After(start) {
		return 0, errors.New("重算时间范围无效")
	}
	if end.Sub(start) > userUsageRollupMaxRecomputeRange {
		return 0, ErrDashboardBackfillTooLarge
	}
	return repo.MarkUserUsageRollupsDirty(ctx, start, end)
}

// GetUserUsageRollupStatus 返回用户小时汇总状态。
func (s *DashboardAggregationService) GetUserUsageRollupStatus(ctx context.Context) (*UserUsageRollupStatus, error) {
	repo, ok := s.userUsageRollupRepo()
	if !ok {
		return nil, ErrUserUsageRollupUnavailable
	}
	return repo.GetUserUsageRollupStatus(ctx, time.Now().UTC())
}
