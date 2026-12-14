package httputil

import (
	"bytes"
	"context"
)

// 本文件是请求体落盘在预算上需要的全部补充：读回预留区、水位、把一份正文的
// 额度从请求的根预留转出去、为读回单独申请额度。未启用落盘时（预留区没有持有
// 者、没有 priority 预留）预算的行为与原来完全相同。

// bodyMemorySpillState 由 BodyMemoryBudget.mu 保护。
type bodyMemorySpillState struct {
	// reservePercent 是读回预留区占上限的百分比；holders 是存活的落盘请求数，
	// 大于 0 时预留区才生效。
	reservePercent int64
	holders        int64
	// markHigh / markLow 是水位的字节阈值，0 表示未设置；markOn 是带迟滞的
	// 水位状态。
	markHigh int64
	markLow  int64
	markOn   bool
}

// availableLocked 返回一次申请可用的剩余额度。预留区生效时，非 priority 的申请
// 不能占用最后 reservePercent。调用方持有 b.mu。
func (b *BodyMemoryBudget) availableLocked(priority bool) int64 {
	limit := b.limit
	if !priority && b.spill.holders > 0 {
		limit -= b.limit * b.spill.reservePercent / 100
	}
	return limit - b.used
}

// updateWatermarkLocked 在 used 变化后调用：占用升到高水位即开启，降到低水位才
// 关闭，其间保持。调用方持有 b.mu。
func (b *BodyMemoryBudget) updateWatermarkLocked() {
	if b.spill.markHigh <= 0 {
		return
	}
	switch {
	case b.used >= b.spill.markHigh:
		b.spill.markOn = true
	case b.used <= b.spill.markLow:
		b.spill.markOn = false
	}
}

// SetReadBackReserve 设置读回预留区占上限的百分比（0–100 之外的取值按边界处理）。
func (b *BodyMemoryBudget) SetReadBackReserve(percent int64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spill.reservePercent = min(max(percent, 0), 100)
}

// AdjustReadBackHolders 在存活的落盘请求数变化时调用；不会降到 0 以下。
func (b *BodyMemoryBudget) AdjustReadBackHolders(delta int64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spill.holders = max(b.spill.holders+delta, 0)
}

// ReadBackHolders 返回存活的落盘请求数。
func (b *BodyMemoryBudget) ReadBackHolders() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spill.holders
}

// SetWatermarks 设置水位的高低百分比。预算未启用或取值不成立时不生效，水位
// 恒为关闭。
func (b *BodyMemoryBudget) SetWatermarks(highPercent, lowPercent int64) {
	if b == nil || b.limit <= 0 || highPercent <= 0 || highPercent > 100 || lowPercent < 0 || lowPercent >= highPercent {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spill.markHigh = max(b.limit*highPercent/100, 1)
	b.spill.markLow = b.limit * lowPercent / 100
	b.updateWatermarkLocked()
}

// WatermarkOn 报告水位是否处于开启状态。
func (b *BodyMemoryBudget) WatermarkOn() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spill.markOn
}

// RequestBodyMemoryBudgetFrom 返回 ctx 里的预留所属的预算；没有预留时为 nil。
func RequestBodyMemoryBudgetFrom(ctx context.Context) *BodyMemoryBudget {
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return nil
	}
	return r.budget
}

// RequestBodyMemoryReserved 返回 ctx 里的预留当前持有的字节数；没有预留或预留
// 已关闭时为 0。
func RequestBodyMemoryReserved(ctx context.Context) int64 {
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0
	}
	return r.bytes
}

// SetRequestBodyMemoryPriority 标记或取消 ctx 里的预留的 priority：priority 预留
// 以及此后由它派生的嵌套作用域可以使用读回预留区。
func SetRequestBodyMemoryPriority(ctx context.Context, on bool) {
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return
	}
	r.mu.Lock()
	r.priority = on
	r.mu.Unlock()
}

// TransferRequestBodyMemory 把 ctx 里的预留中恰好 n 字节转到一个新的独立预留，
// 由调用方通过 release 归还（幂等）。预留已关闭或不足 n 字节时不改变任何状态并
// 返回 false。它不补申请差额：转出去的必须是这个预留已经持有的额度。
func TransferRequestBodyMemory(ctx context.Context, n int64) (release func(), ok bool) {
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil || n <= 0 {
		return nil, false
	}
	r.mu.Lock()
	if r.closed || r.bytes < n {
		r.mu.Unlock()
		return nil, false
	}
	r.bytes -= n
	r.mu.Unlock()
	moved := &bodyMemoryReservation{budget: r.budget, bytes: n}
	return moved.release, true
}

// TryReserveReadBack 在完整上限内为读回申请一个独立预留，由调用方通过 release
// 归还（幂等）。放不下时返回 false，且不计入预算的拒绝计数——是否算拒绝由读回
// 的调用方在等待期限用尽时决定。
func (b *BodyMemoryBudget) TryReserveReadBack(n int64) (release func(), ok bool) {
	if b == nil || b.limit <= 0 || n <= 0 {
		return func() {}, true
	}
	b.mu.Lock()
	if n > b.limit-b.used {
		b.mu.Unlock()
		return nil, false
	}
	b.used += n
	b.noteReserved(false, n)
	b.mu.Unlock()
	reserved := &bodyMemoryReservation{budget: b, bytes: n, priority: true}
	return reserved.release, true
}

// Release 让预读体放开它持有的正文：之后 Bytes 返回 nil，Read 返回 EOF。重复
// 调用无效果。用于请求体已交给别处保管、这里不应再让它存活的场景。
func (p *PrereadBody) Release() {
	if p == nil {
		return
	}
	p.body = nil
	p.reader = bytes.NewReader(nil)
}
