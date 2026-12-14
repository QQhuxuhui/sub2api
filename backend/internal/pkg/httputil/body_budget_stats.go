package httputil

import "context"

// bodyMemoryBudgetStats 是预算的观测数据，全部在 BodyMemoryBudget.mu 下读写。
// 它只记录，不参与任何放行/拒绝判定。
type bodyMemoryBudgetStats struct {
	peak            int64 // 窗口内 used 的最大值
	patchUsed       int64 // 当前由改写副本（WithRequestBodyMemoryScope）占用的字节
	patchPeak       int64 // 窗口内 patchUsed 的最大值
	ingressRejected int64 // 窗口内入口读取阶段被拒的预留次数
	patchRejected   int64 // 窗口内改写阶段被拒的预留次数
}

// BodyMemoryBudgetSnapshot 是一个统计窗口的预算快照。
type BodyMemoryBudgetSnapshot struct {
	Limit           int64
	Used            int64
	Peak            int64
	PatchUsed       int64
	PatchPeak       int64
	IngressRejected int64
	PatchRejected   int64
}

// Snapshot 返回当前窗口的统计并开启下一个窗口。下一个窗口的峰值从当前占用起算，
// 这样跨窗口保持占用、期间没有新预留的长请求不会被漏记。
func (b *BodyMemoryBudget) Snapshot() BodyMemoryBudgetSnapshot {
	if b == nil {
		return BodyMemoryBudgetSnapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	snapshot := BodyMemoryBudgetSnapshot{
		Limit:           b.limit,
		Used:            b.used,
		Peak:            max(b.stats.peak, b.used),
		PatchUsed:       b.stats.patchUsed,
		PatchPeak:       max(b.stats.patchPeak, b.stats.patchUsed),
		IngressRejected: b.stats.ingressRejected,
		PatchRejected:   b.stats.patchRejected,
	}
	b.stats.peak = b.used
	b.stats.patchPeak = b.stats.patchUsed
	b.stats.ingressRejected = 0
	b.stats.patchRejected = 0
	return snapshot
}

// Usage 返回当前占用与上限。只读，不影响 Snapshot 的统计窗口。
func (b *BodyMemoryBudget) Usage() (used, limit int64) {
	if b == nil {
		return 0, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used, b.limit
}

// Limit 返回预算上限；未启用时为 0 或负数。
func (b *BodyMemoryBudget) Limit() int64 {
	if b == nil {
		return 0
	}
	return b.limit
}

// noteReserved 在预留成功、used 已更新后调用；调用方持有 b.mu。
func (b *BodyMemoryBudget) noteReserved(patch bool, n int64) {
	b.updateWatermarkLocked()
	if b.used > b.stats.peak {
		b.stats.peak = b.used
	}
	if !patch {
		return
	}
	b.stats.patchUsed += n
	if b.stats.patchUsed > b.stats.patchPeak {
		b.stats.patchPeak = b.stats.patchUsed
	}
}

// noteReleased 在归还 n 字节后调用；调用方持有 b.mu。
func (b *BodyMemoryBudget) noteReleased(patch bool, n int64) {
	b.updateWatermarkLocked()
	if patch {
		b.stats.patchUsed -= n
	}
}

// noteRejected 在预留被拒时调用；调用方持有 b.mu。
func (b *BodyMemoryBudget) noteRejected(patch bool) {
	if patch {
		b.stats.patchRejected++
		return
	}
	b.stats.ingressRejected++
}

// RequestBodyMemoryBudgeted 报告 ctx 是否带有仍然有效的预算预留，即经它做的
// ReserveRequestBodyMemory 是否真的入账。
func RequestBodyMemoryBudgeted(ctx context.Context) bool {
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed
}
