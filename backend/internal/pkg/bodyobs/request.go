// Package bodyobs 采集请求体缓冲的观测数据：每个请求的入口正文长度、是否因
// 预算被拒、外层转发尝试与最终结果，以及原生路径等待上游响应头的时长。
//
// 它只记录，不参与任何放行、拒绝、调度或重试判定。请求的 context 里没有观测
// 对象时（观测关闭、非网关请求），本包的所有 Note* 函数都是空操作。
package bodyobs

import (
	"context"
	"errors"
	"sync"
)

// Family 是入口族，只由方法与路由模板决定。
type Family uint8

const (
	FamilyHTTPBody Family = iota // 可能带正文的 HTTP 入口，G1 的入站范围
	FamilyGoogle                 // Gemini / Antigravity 原生入口
	FamilyWS                     // WebSocket 握手
	FamilyOther                  // 其余（非握手的 GET 等）
	familyCount
)

var familyNames = [familyCount]string{"http_body", "google", "ws", "other"}

func (f Family) String() string {
	if f < familyCount {
		return familyNames[f]
	}
	return "other"
}

// ParseFamily 把名称还原为 Family。
func ParseFamily(name string) (Family, bool) {
	for i, n := range familyNames {
		if n == name {
			return Family(i), true
		}
	}
	return FamilyOther, false
}

// SizeBucket 是入口正文长度的大小档。
type SizeBucket uint8

const (
	SizeUnknown SizeBucket = iota
	SizeLE1M
	SizeLE5M
	SizeGT5M
	sizeCount
)

var sizeNames = [sizeCount]string{"unknown", "le_1m", "le_5m", "gt_5m"}

func (s SizeBucket) String() string {
	if s < sizeCount {
		return sizeNames[s]
	}
	return "unknown"
}

// ParseSizeBucket 把名称还原为 SizeBucket。
func ParseSizeBucket(name string) (SizeBucket, bool) {
	for i, n := range sizeNames {
		if n == name {
			return SizeBucket(i), true
		}
	}
	return SizeUnknown, false
}

const (
	sizeBoundary1M = 1 << 20
	sizeBoundary5M = 5 << 20
)

func sizeBucketOf(n int64, known bool) SizeBucket {
	switch {
	case !known:
		return SizeUnknown
	case n <= sizeBoundary1M:
		return SizeLE1M
	case n <= sizeBoundary5M:
		return SizeLE5M
	default:
		return SizeGT5M
	}
}

// RejectReason 是请求因预算而终止的阶段。
type RejectReason uint8

const (
	RejectNone     RejectReason = iota
	RejectIngress               // 入口读取处理中（读取、拼接、解压、规范化）
	RejectHandoff               // 读完正文后移交异步任务
	RejectPatch                 // 转发改写
	RejectReadback              // 落盘后读回等不到预算
)

// RetryOutcome 是发生过再次尝试的请求的终态。
type RetryOutcome uint8

const (
	RetryFailed RetryOutcome = iota
	RetrySucceeded
	RetryCanceled
)

// Request 是一个入站请求的观测对象。trace 回调与 handler 可能并发写它。
type Request struct {
	agg *Aggregator
	gen uint64

	mu        sync.Mutex
	encoded   bool
	decoding  bool
	bodyLen   int64
	bodyKnown bool
	reason    RejectReason
	attempts  int
	succeeded bool
	canceled  bool
	waits     []*UpstreamWait
}

type requestKey struct{}

// NewRequest 为一个入站请求建立观测对象；gen 是建立时的开关代次。
func NewRequest(agg *Aggregator, gen uint64) *Request {
	return &Request{agg: agg, gen: gen}
}

// WithRequest 把观测对象放进 ctx。
func WithRequest(ctx context.Context, r *Request) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, requestKey{}, r)
}

// FromContext 取出 ctx 里的观测对象；没有时返回 nil。
func FromContext(ctx context.Context) *Request {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(requestKey{}).(*Request)
	return r
}

func (r *Request) setBodyLenLocked(n int64) {
	if r.bodyKnown || n < 0 {
		return
	}
	r.bodyLen = n
	r.bodyKnown = true
}

// NoteBodyEncoded 记录入口正文是否带内容编码，在读取正文之前调用。入口长度
// 一旦确定，后续读取（预读后的再读）不再改变状态。
func NoteBodyEncoded(ctx context.Context, encoded bool) {
	r := FromContext(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	if !r.bodyKnown {
		r.encoded = encoded
		r.decoding = false
	}
	r.mu.Unlock()
}

// NoteDecodeStart 表示接下来读取的是解码输出。
func NoteDecodeStart(ctx context.Context) {
	r := FromContext(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	r.decoding = true
	r.mu.Unlock()
}

// NoteBodyStreamComplete 在一段正文流读到 EOF、总长已确定时调用。未带内容编码
// 时这就是入口长度；带内容编码时只有解码输出的 EOF 长度才是入口长度，且超过
// decodedLimit 的解码输出（解压超限，随后会被拒绝）不采用。
func NoteBodyStreamComplete(ctx context.Context, total int, decodedLimit int) {
	r := FromContext(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	switch {
	case !r.encoded:
		r.setBodyLenLocked(int64(total))
	case r.decoding && (decodedLimit <= 0 || total <= decodedLimit):
		r.setBodyLenLocked(int64(total))
	}
	r.mu.Unlock()
}

// NoteIngressBody 直接给出入口正文长度；只在此前没有确定过长度时生效。
func NoteIngressBody(ctx context.Context, n int) {
	r := FromContext(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	r.setBodyLenLocked(int64(n))
	r.mu.Unlock()
}

// NoteBudgetReject 记录请求因预算而终止的阶段；只记第一次。
func NoteBudgetReject(ctx context.Context, reason RejectReason) {
	r := FromContext(ctx)
	if r == nil || reason == RejectNone {
		return
	}
	r.mu.Lock()
	if r.reason == RejectNone {
		r.reason = reason
	}
	r.mu.Unlock()
}

// NoteAttempt 在每一次实际的外层转发调用之前调用。
func NoteAttempt(ctx context.Context) {
	r := FromContext(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	r.attempts++
	r.mu.Unlock()
}

// NoteOutcome 在 handler 的成功出口调用。clientGone 为转发结果已识别的客户端
// 断连：此时不记成功，记取消。
func NoteOutcome(ctx context.Context, clientGone bool) {
	r := FromContext(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	if clientGone {
		r.canceled = true
	} else {
		r.succeeded = true
	}
	r.mu.Unlock()
}

// NoteClientWriteFailed 记录向客户端写响应失败（客户端已断开或写超时）。流式
// 转发在下游写失败后仍会把上游读完、照常计费并正常返回，handler 因此会走到
// 成功出口；有了这个标记，这类请求记为取消而不是成功。
func (r *Request) NoteClientWriteFailed() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.canceled = true
	r.mu.Unlock()
}

var errRequestSettled = errors.New("bodyobs: request settled before the upstream call returned")

// Settlement 是请求结束时由入口层给出的归类信息。
type Settlement struct {
	GroupID      int64
	Entrance     string
	Family       Family
	RetryCovered bool
	// ZeroBody 表示这类入口没有 HTTP 正文（WebSocket 握手），长度记 0 且已知。
	ZeroBody bool
	// ContextCanceled 是结算时请求 context 是否已取消。
	ContextCanceled bool
}

// Settle 把请求提交给聚合器。每个请求只应调用一次。
func (r *Request) Settle(s Settlement) {
	if r == nil || r.agg == nil {
		return
	}
	r.mu.Lock()
	bodyLen, bodyKnown := r.bodyLen, r.bodyKnown
	reason := r.reason
	attempts := r.attempts
	succeeded, canceled := r.succeeded, r.canceled
	waits := r.waits
	r.waits = nil
	r.mu.Unlock()

	// 正常情况下每次上游调用返回时都已终结。这里兜住调用没有正常返回的情形
	// （例如上游调用 panic 后被上层恢复），否则进程级的「在等待调用数」会一直
	// 多算下去。已终结的句柄再次调用是空操作。
	for _, w := range waits {
		w.Done(errRequestSettled)
	}

	if s.ZeroBody && !bodyKnown {
		bodyLen, bodyKnown = 0, true
	}
	c := requestCommit{
		group:    s.GroupID,
		entrance: s.Entrance,
		family:   s.Family,
		size:     sizeBucketOf(bodyLen, bodyKnown),
		reason:   reason,
	}
	if bodyKnown {
		c.bytes = bodyLen
	}
	if s.RetryCovered && attempts >= 2 {
		c.retried = true
		switch {
		case canceled || s.ContextCanceled:
			// 客户端没有收到完整响应：转发结果标记了断连、写响应失败过，或请求结束
			// 时入口 context 已取消。断连后转发往往仍把上游读完、照常计费并正常
			// 返回（有的路径既不带断连标记也没有再写下游），handler 会走到成功
			// 出口，所以取消优先于成功出口。代价是「收完响应立刻断开」的极少数
			// 请求会被少算为成功，方向是保守的。
			c.outcome = RetryCanceled
		case succeeded:
			c.outcome = RetrySucceeded
		default:
			c.outcome = RetryFailed
		}
	}
	r.agg.commit(r.gen, c)
}
