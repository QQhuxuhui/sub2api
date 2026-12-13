// Package bodyspill 是请求体落盘存储组件：把一段正文加密写入没有目录项的临时
// 文件，之后可以整段读回。它只管存储与资源生命周期——容量闸门、慢写保护、回收、
// 自身指标——不知道请求、预算或转发逻辑，也不依赖它们。
package bodyspill

import (
	"context"
	"errors"
	"time"
)

// Config 是组件的全部参数；Open 校验它们。
type Config struct {
	Dir          string        // 专用目录
	MaxBytes     int64         // 全局磁盘占用上限
	MaxUserBytes int64         // 单用户上限；生效值取它与 MaxBytes/2 的较小者
	MinFreeBytes int64         // 挂载点剩余低于此值停止新落盘
	MaxBodyBytes int64         // 单个正文实际持有内存的上限
	WriteTimeout time.Duration // 放弃落盘的决定期限
	SlowWrite    time.Duration // 单次文件调用的慢写阈值
	SlowRecovery time.Duration // 暂停后多久允许试写
	MaxWriters   int
	MaxFiles     int
	MaxReaders   int
}

func (c Config) validate() error {
	switch {
	case c.Dir == "":
		return errors.New("bodyspill: dir is required")
	case c.MaxBytes <= 0, c.MaxUserBytes <= 0, c.MinFreeBytes <= 0, c.MaxBodyBytes <= 0:
		return errors.New("bodyspill: byte limits must be positive")
	case c.WriteTimeout <= 0, c.SlowWrite <= 0, c.SlowRecovery <= 0:
		return errors.New("bodyspill: durations must be positive")
	case c.SlowWrite >= c.WriteTimeout:
		return errors.New("bodyspill: slow write threshold must be below the write timeout")
	case c.MaxWriters <= 0, c.MaxFiles <= 0, c.MaxReaders <= 0:
		return errors.New("bodyspill: slot limits must be positive")
	case c.MaxWriters > c.MaxFiles:
		return errors.New("bodyspill: max writers must not exceed max files")
	}
	return nil
}

// Reject 是准入被拒的原因；空串表示准入。
type Reject string

const (
	RejectNone        Reject = ""
	RejectClosed      Reject = "closed"
	RejectBlocked     Reject = "blocked"
	RejectSlowPaused  Reject = "slow_paused"
	RejectTrialBusy   Reject = "trial_busy"
	RejectTooLarge    Reject = "too_large"
	RejectEmpty       Reject = "empty"
	RejectWriters     Reject = "writers"
	RejectFiles       Reject = "files"
	RejectQuotaGlobal Reject = "quota_global"
	RejectQuotaUser   Reject = "quota_user"
	RejectDiskFree    Reject = "disk_free"
	RejectDiskUnknown Reject = "disk_unknown"
)

// BlockReason 是外部阻断新落盘的原因。
type BlockReason string

const (
	BlockOperator BlockReason = "operator"
	BlockBreaker  BlockReason = "breaker"
)

// Outcome 是一个落盘请求结束时的终态，由调用方判定。
type Outcome string

const (
	OutcomeSucceeded      Outcome = "succeeded"
	OutcomeUpstreamFailed Outcome = "upstream_failed"
	OutcomeCanceled       Outcome = "canceled"
	OutcomeLocalFault     Outcome = "local_fault"
)

// Fault 是本地故障的原因，仅在终态为 OutcomeLocalFault 时有意义。
type Fault string

const (
	FaultReadTimeout     Fault = "read_timeout"
	FaultReadIntegrity   Fault = "read_integrity"
	FaultReadIO          Fault = "read_io"
	FaultReadBudget      Fault = "read_budget"
	FaultRebuildMismatch Fault = "rebuild_mismatch"
	FaultDeadline        Fault = "deadline"
	FaultOther           Fault = "other"
)

func normalizeFault(f Fault) Fault {
	switch f {
	case FaultReadTimeout, FaultReadIntegrity, FaultReadIO, FaultReadBudget, FaultRebuildMismatch, FaultDeadline:
		return f
	}
	return FaultOther
}

// Result 是 Handle.Close 提交的请求终态。
type Result struct {
	Outcome Outcome
	Fault   Fault
}

var (
	ErrWriteFailed    = errors.New("bodyspill: write failed")
	ErrWriteAbandoned = errors.New("bodyspill: write abandoned after the deadline")
	ErrNotReady       = errors.New("bodyspill: body is not on disk yet")
	ErrClosed         = errors.New("bodyspill: handle closed")
	ErrReadTimeout    = errors.New("bodyspill: read back timed out")
	ErrIntegrity      = errors.New("bodyspill: stored body failed its integrity check")
	ErrReadFailed     = errors.New("bodyspill: read back I/O error")
	ErrAcquire        = errors.New("bodyspill: read back budget unavailable")

	errAborted = errors.New("bodyspill: write aborted")
)

// SpillRequest 是一次落盘申请。
//
// 调用契约：HeldBytes 如实反映 Plain 所在底层分配的大小；Hold 闭包只持有这份
// 正文对应的预算引用，不连带保留其它正文或请求上下文。
type SpillRequest struct {
	UserID  int64
	GroupID int64
	// Plain 由写协程只读借用；调用方在 Hold 被调用前不得修改它。
	Plain []byte
	// HeldBytes 是调用方为这份正文实际持有的内存字节数；小于 cap(Plain) 时按
	// cap(Plain) 计。
	HeldBytes int64
	// Hold 可为 nil。写协程不再引用 Plain 后恰好调用一次；准入被拒时不调用。
	Hold func()
}

// AcquireFunc 为读回申请 n 字节预算，返回归还函数。ctx 结束时必须及时返回。
type AcquireFunc func(ctx context.Context, n int64) (release func(), err error)

// State 是 Store 的只读瞬时状态。
type State struct {
	Closed    bool
	SlowState string
	Blocked   []string
	Writing   int
	Live      int
	Cleaning  int
	Files     int
	LiveBytes int64
	DiskBytes int64
}

const (
	slowNormal     = "normal"
	slowPaused     = "paused"
	slowTrialReady = "trial_ready"
	slowTrial      = "trial"
)
