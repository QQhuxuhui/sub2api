package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyspill"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
)

// 本文件把请求体落盘接进 OpenAI 原生 Responses 转发路径，只做一件事：预算水位
// 开启时，把大请求的「原文」（各次尝试共用的那份正文）写到磁盘；发给上游的改写
// 副本一旦与原文不再共用内存、且写盘成功，就把原文从内存放掉；换号前再读回。
//
// 改写副本、尝试内的各种重发都不受影响——它们用的本来就不是原文。
//
// 一个请求对应一个 OpenAIBodySpill。处理器在外层循环里依次调用：
//
//	Restore   每次尝试之前：把原文交还处理器（已释放则先读回）
//	Park      调用 Forward 之前：处理器交出它对原文的引用
//	(Forward 内) bodySpillArm：发送前确认可以释放并申请落盘
//	EndAttempt Forward 返回之后
//	Close     请求结束
//
// 不是落盘候选的请求得到 nil，所有方法在 nil 上都是空操作。

// OpenAIBodySpillInput 是创建请求级状态所需的输入。
type OpenAIBodySpillInput struct {
	// Context 是带着请求体预算预留的请求 ctx。
	Context context.Context
	GroupID int64
	UserID  int64
	// Body、SessionBody、ForwardBody 是处理器的三份正文；IngressBody 是入口预读
	// 体持有的切片（不是预读体时为 nil）。
	Body        []byte
	SessionBody []byte
	ForwardBody []byte
	IngressBody []byte
}

// spillBudgetLease 是原文所占预算的独立预留，由请求与写协程共同持有，最后一方
// 放手才归还。
type spillBudgetLease struct {
	mu      sync.Mutex
	refs    int
	release func()
}

func (l *spillBudgetLease) retain() {
	l.mu.Lock()
	l.refs++
	l.mu.Unlock()
}

// releaser 返回一个只生效一次的释放函数，对应一份引用。
func (l *spillBudgetLease) releaser() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			l.refs--
			done := l.refs == 0
			l.mu.Unlock()
			if done {
				l.release()
			}
		})
	}
}

// OpenAIBodySpill 是一个落盘候选请求的状态。
type OpenAIBodySpill struct {
	control *RequestBodySpillControl
	budget  *httputil.BodyMemoryBudget
	rootCtx context.Context
	groupID int64
	userID  int64
	size    int64 // 原文长度
	held    int64 // 原文底层分配的大小
	charged int64 // 入口为这份正文计入根预留的字节数

	mu         sync.Mutex
	mem        []byte
	memRelease func()
	lease      *spillBudgetLease
	handle     bodySpillHandle
	writeDead  bool
	live       bool
	closed     bool
	succeeded  bool
	fault      bodyspill.Fault

	// 尝试级状态。
	gen                 uint64
	armed               bool
	armCalled           bool
	admitTried          bool
	attemptReason       string
	releasedThisAttempt bool
	attemptOpen         bool

	// 释放前预先算好的派生数据。
	parked       bool
	usageHash    string
	cyberBlock   *CyberSessionBlock
	sessionHint  []byte
	hintComputed bool
}

type bodySpillAttempt struct {
	spill *OpenAIBodySpill
	gen   uint64
}

type bodySpillAttemptKey struct{}

func sameByteSlice(a, b []byte) bool {
	return len(a) == len(b) && unsafe.SliceData(a) == unsafe.SliceData(b)
}

// bytesShareArray 报告两段切片的底层分配（按容量）是否有重叠。
func bytesShareArray(a, b []byte) bool {
	if cap(a) == 0 || cap(b) == 0 {
		return false
	}
	a0 := uintptr(unsafe.Pointer(unsafe.SliceData(a)))
	b0 := uintptr(unsafe.Pointer(unsafe.SliceData(b)))
	return a0 < b0+uintptr(cap(b)) && b0 < a0+uintptr(cap(a))
}

// Begin 判断请求是否成为落盘候选。不是候选时返回 nil。组件未开启或运营关闭时
// 不做任何判断与计数。
func (c *RequestBodySpillControl) Begin(in OpenAIBodySpillInput) *OpenAIBodySpill {
	if !c.active() {
		return nil
	}
	size := int64(len(in.ForwardBody))
	switch {
	case !c.groupAllowed(in.GroupID):
		c.noteSkipped(bodySpillSkipGroup, size)
		return nil
	case size <= c.minBodyBytes:
		c.noteSkipped(bodySpillSkipSmall, size)
		return nil
	case !sameByteSlice(in.Body, in.ForwardBody) || !sameByteSlice(in.SessionBody, in.ForwardBody):
		c.noteSkipped(bodySpillSkipDiverged, size)
		return nil
	case !sameByteSlice(in.IngressBody, in.ForwardBody):
		c.noteSkipped(bodySpillSkipNotIngress, size)
		return nil
	}
	budget := httputil.RequestBodyMemoryBudgetFrom(in.Context)
	if budget == nil || !httputil.RequestBodyMemoryBudgeted(in.Context) {
		c.noteSkipped(bodySpillSkipNoBudget, size)
		return nil
	}
	// 根预留里的字节数必须对得上这份正文的入口计费：单块读取按容量计费（长度已知
	// 时容量为长度加一），多块读取按长度计费。对不上说明正文被重新回填过，或者
	// 根预留里还有别的额度，无法证明哪些额度属于这份正文。
	charged := httputil.RequestBodyMemoryReserved(in.Context)
	if charged != size && charged != size+1 && charged != int64(cap(in.ForwardBody)) {
		c.noteSkipped(bodySpillSkipNotIngress, size)
		return nil
	}
	return &OpenAIBodySpill{
		control: c,
		budget:  budget,
		rootCtx: in.Context,
		groupID: in.GroupID,
		userID:  in.UserID,
		size:    size,
		held:    int64(cap(in.ForwardBody)),
		charged: charged,
		mem:     in.ForwardBody,
	}
}

// Active 报告请求是否是落盘候选。
func (s *OpenAIBodySpill) Active() bool { return s != nil }

// syncWriteLocked 把写盘结果同步进请求状态：失败则本请求不再落盘；成功则文件
// 从此存活，读回预留随之生效。幂等；调用方持有 s.mu。
func (s *OpenAIBodySpill) syncWriteLocked() {
	if s.handle == nil || s.writeDead || s.live {
		return
	}
	select {
	case <-s.handle.Done():
	default:
		return
	}
	if s.handle.Err() != nil {
		s.writeDead = true
		return
	}
	if s.closed {
		return
	}
	s.live = true
	s.budget.AdjustReadBackHolders(1)
	httputil.SetRequestBodyMemoryPriority(s.rootCtx, true)
}

// tryRelease 在「本次尝试可释放」且「写盘成功」同时成立时把原文从内存放掉。
func (s *OpenAIBodySpill) tryRelease() {
	s.mu.Lock()
	s.syncWriteLocked()
	if s.closed || !s.armed || s.mem == nil || s.handle == nil || !s.live || !s.handle.Ready() {
		s.mu.Unlock()
		return
	}
	release := s.memRelease
	s.mem, s.memRelease = nil, nil
	s.releasedThisAttempt = true
	s.mu.Unlock()

	if release != nil {
		release()
	}
	s.control.noteReleased(s.size)
}

// watchWrite 等写盘结果，然后同步状态并尝试释放。它不持有原文。
func (s *OpenAIBodySpill) watchWrite(handle bodySpillHandle) {
	<-handle.Done()
	s.mu.Lock()
	s.syncWriteLocked()
	s.mu.Unlock()
	s.tryRelease()
}

// setReasonLocked 记下本次尝试未释放的原因；只有第一个原因生效。
func (s *OpenAIBodySpill) setReasonLocked(reason string) {
	if s.attemptReason == "" {
		s.attemptReason = reason
	}
}

// BodySpillRestoreResult 是 Restore 的结果。
type BodySpillRestoreResult struct {
	// Body 是原文；处理器把它赋回自己的三份正文。
	Body []byte
	// Fault 非空表示本地读回故障，请求应按本地故障结束。
	Fault bodyspill.Fault
	// Canceled 表示读回期间请求自身已取消。
	Canceled bool
}

// Restore 在每次尝试之前调用：撤销上一尝试的释放资格，把原文交还处理器；原文已
// 释放时先从磁盘读回。ok 为假时请求不能继续（见结果里的 Fault / Canceled）。
func (s *OpenAIBodySpill) Restore(reqCtx context.Context) (result BodySpillRestoreResult, ok bool) {
	if s == nil {
		return BodySpillRestoreResult{}, true
	}
	s.mu.Lock()
	s.gen++
	s.armed = false
	if s.mem != nil {
		body := s.mem
		s.mu.Unlock()
		return BodySpillRestoreResult{Body: body}, true
	}
	handle := s.handle
	s.mu.Unlock()
	if handle == nil {
		// 不可能：没有文件就不会释放原文。按本地故障处理而不是继续用空正文。
		return s.failRestore(bodyspill.FaultReadIO), false
	}

	const (
		stageIdle int32 = iota
		stageBudget
		stageRead
	)
	var stage atomic.Int32
	var waitStart, waitEnd atomic.Int64
	acquire := func(ctx context.Context, n int64) (func(), error) {
		waitStart.Store(time.Now().UnixNano())
		stage.Store(stageBudget)
		backoff := 5 * time.Millisecond
		for {
			if release, ok := s.budget.TryReserveReadBack(n); ok {
				waitEnd.Store(time.Now().UnixNano())
				stage.Store(stageRead)
				return release, nil
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			backoff = min(backoff*2, 50*time.Millisecond)
		}
	}

	readCtx, cancel := context.WithTimeout(reqCtx, s.control.readTimeout())
	lease, err := handle.Read(readCtx, acquire)
	cancel()
	// 从这里起，迟到的 acquire 只负责归还它拿到的预算，不再影响任何请求级判断：
	// 阶段与等待时间都在此刻取定。
	reached := stage.Load()
	if start := waitStart.Load(); start != 0 {
		end := waitEnd.Load()
		if end == 0 {
			end = time.Now().UnixNano()
		}
		s.control.noteReadbackWait(time.Duration(end - start))
	}
	s.control.noteRead()

	if err == nil {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			lease.Release()
			return BodySpillRestoreResult{Canceled: true}, false
		}
		s.mem, s.memRelease = lease.Bytes(), lease.Release
		body := s.mem
		s.mu.Unlock()
		return BodySpillRestoreResult{Body: body}, true
	}
	if reqCtx.Err() != nil {
		return BodySpillRestoreResult{Canceled: true}, false
	}
	fault := bodyspill.FaultReadIO
	switch {
	case errors.Is(err, bodyspill.ErrReadTimeout), errors.Is(err, bodyspill.ErrAcquire):
		fault = bodyspill.FaultReadTimeout
		if reached == stageBudget {
			fault = bodyspill.FaultReadBudget
		}
	case errors.Is(err, bodyspill.ErrIntegrity):
		fault = bodyspill.FaultReadIntegrity
	}
	return s.failRestore(fault), false
}

func (s *OpenAIBodySpill) failRestore(fault bodyspill.Fault) BodySpillRestoreResult {
	s.mu.Lock()
	if s.fault == "" {
		s.fault = fault
	}
	s.mu.Unlock()
	s.control.noteLocalFault(fault)
	if fault == bodyspill.FaultReadBudget {
		bodyobs.NoteBudgetReject(s.rootCtx, bodyobs.RejectReadback)
	}
	return BodySpillRestoreResult{Fault: fault}
}

// Park 在调用 Forward 之前调用：记下释放前要预先算好的派生数据，并返回带着尝试
// 对象的 ctx。调用之后处理器必须放开它自己对原文的全部引用。
//
// usageHash 与 cyberBlock 只在第一次调用时求值。
func (s *OpenAIBodySpill) Park(ctx context.Context, usageHash func() string, cyberBlock func() CyberSessionBlock) context.Context {
	if s == nil {
		return ctx
	}
	s.mu.Lock()
	first := !s.parked
	s.parked = true
	s.mu.Unlock()
	if first {
		hash := usageHash()
		block := cyberBlock()
		s.mu.Lock()
		s.usageHash, s.cyberBlock = hash, &block
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.gen++
	s.armed, s.armCalled, s.admitTried, s.releasedThisAttempt = false, false, false, false
	s.attemptReason = ""
	s.attemptOpen = true
	gen := s.gen
	s.mu.Unlock()
	return context.WithValue(ctx, bodySpillAttemptKey{}, &bodySpillAttempt{spill: s, gen: gen})
}

// EndAttempt 在 Forward 返回之后调用：撤销释放资格，并为这次尝试结算一个未释放
// 的原因（已释放则不记）。
func (s *OpenAIBodySpill) EndAttempt() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.attemptOpen {
		s.mu.Unlock()
		return
	}
	s.attemptOpen = false
	s.syncWriteLocked()
	s.gen++
	s.armed = false
	reason := ""
	if !s.releasedThisAttempt {
		switch {
		case s.attemptReason != "":
			reason = s.attemptReason
		case s.writeDead:
			reason = bodySpillKeepWriteFailed
		case !s.armCalled:
			reason = bodySpillKeepNonNative
		default:
			reason = bodySpillKeepWritePending
		}
	}
	s.mu.Unlock()
	if reason != "" {
		s.control.noteNotReleased(reason)
	}
}

// UsageHash 返回用量哈希：已预先算好就用它，否则由 compute 现算。
func (s *OpenAIBodySpill) UsageHash(compute func() string) string {
	if s != nil {
		s.mu.Lock()
		parked, hash := s.parked, s.usageHash
		s.mu.Unlock()
		if parked {
			return hash
		}
	}
	return compute()
}

// CyberBlock 返回预先算好的 cyber 会话封禁数据。
func (s *OpenAIBodySpill) CyberBlock() (CyberSessionBlock, bool) {
	if s == nil {
		return CyberSessionBlock{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cyberBlock == nil {
		return CyberSessionBlock{}, false
	}
	return *s.cyberBlock, true
}

// MarkSucceeded 在处理器的成功出口调用。
func (s *OpenAIBodySpill) MarkSucceeded() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.succeeded = true
	s.mu.Unlock()
}

// Close 在请求结束时调用一次：确定终态、关闭落盘句柄、归还原文所占的预算。
func (s *OpenAIBodySpill) Close(reqCtx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.syncWriteLocked()
	s.closed = true
	result := bodyspill.Result{Outcome: bodyspill.OutcomeUpstreamFailed}
	switch {
	case s.fault != "":
		result = bodyspill.Result{Outcome: bodyspill.OutcomeLocalFault, Fault: s.fault}
	case reqCtx != nil && reqCtx.Err() != nil:
		result.Outcome = bodyspill.OutcomeCanceled
	case s.succeeded:
		result.Outcome = bodyspill.OutcomeSucceeded
	}
	handle, live, release := s.handle, s.live, s.memRelease
	s.mem, s.memRelease = nil, nil
	s.mu.Unlock()

	if handle != nil {
		handle.Close(result)
		// 熔断的分母只计写盘成功过的请求，以存储组件最终确定的结果为准。
		if handle.Err() == nil {
			s.control.noteEnded(result.Outcome == bodyspill.OutcomeLocalFault)
		}
	}
	if live {
		s.budget.AdjustReadBackHolders(-1)
	}
	if release != nil {
		release()
	}
}

// sessionHintLocked 从原文提取 OpenCode 会话提示（prompt_cache_key 与
// metadata.user_id），只在原文还在内存时计算一次。调用方持有 s.mu。
func (s *OpenAIBodySpill) sessionHintLocked() []byte {
	if s.hintComputed || s.mem == nil {
		return s.sessionHint
	}
	s.hintComputed = true
	hint := []byte(`{}`)
	found := false
	if v := gjson.GetBytes(s.mem, "prompt_cache_key"); v.Type == gjson.String && v.Str != "" {
		if out, err := sjson.SetBytes(hint, "prompt_cache_key", v.String()); err == nil {
			hint, found = out, true
		}
	}
	if v := gjson.GetBytes(s.mem, "metadata.user_id"); v.Type == gjson.String && v.Str != "" {
		if out, err := sjson.SetBytes(hint, "metadata.user_id", v.String()); err == nil {
			hint, found = out, true
		}
	}
	if found {
		s.sessionHint = hint
	}
	return s.sessionHint
}

// bodySpillArm 由 Forward 在原生 HTTP 分支每次构造完上游请求、发送之前调用。
// sent 是将要发给上游的正文，lineage 与 view 是尝试内还可能读到的正文；三者都
// 与原文不再共用内存时，这次尝试才可以释放原文。originalBody、canonicalBody、
// memo 是 Forward 里发送之后不再使用、但仍指向原文的局部变量，在这里置空。
func bodySpillArm(ctx context.Context, c *gin.Context, sent, lineage, view []byte, originalBody, canonicalBody *[]byte, memo **openAISessionSeedMemo) {
	attempt, _ := ctx.Value(bodySpillAttemptKey{}).(*bodySpillAttempt)
	if attempt == nil {
		return
	}
	s := attempt.spill
	s.mu.Lock()
	if s.closed || s.gen != attempt.gen {
		s.mu.Unlock()
		return
	}
	s.armCalled = true
	s.syncWriteLocked()
	if s.mem != nil && (bytesShareArray(sent, s.mem) || bytesShareArray(lineage, s.mem) || bytesShareArray(view, s.mem)) {
		s.armed = false
		s.setReasonLocked(bodySpillKeepAliased)
		s.mu.Unlock()
		return
	}
	hint := s.sessionHintLocked()
	needAdmit := s.mem != nil && s.handle == nil && !s.writeDead && !s.admitTried
	if needAdmit {
		s.admitTried = true
	}
	if s.writeDead {
		s.setReasonLocked(bodySpillKeepWriteFailed)
	}
	s.mu.Unlock()

	// Forward 发送之后不再读这些变量；它们仍指向原文，必须放开。
	if originalBody != nil {
		*originalBody = nil
	}
	if canonicalBody != nil {
		*canonicalBody = nil
	}
	if memo != nil {
		*memo = nil
	}
	if c != nil {
		// 尝试内重建上游请求时仍要从这个键取会话提示：换成只含提示字段的小 JSON。
		c.Set(openCodeInboundBodyContextKey, hint)
	}

	if needAdmit {
		s.admit()
	}

	s.mu.Lock()
	if !s.closed && s.gen == attempt.gen && s.handle != nil && !s.writeDead {
		s.armed = true
	}
	s.mu.Unlock()
	s.tryRelease()
}

// admit 为请求申请新的落盘文件。每个外层尝试至多调用一次。
func (s *OpenAIBodySpill) admit() {
	c := s.control
	if !s.budget.WatermarkOn() {
		s.mu.Lock()
		s.setReasonLocked(bodySpillKeepWatermark)
		s.mu.Unlock()
		return
	}
	c.checkBreaker()

	s.mu.Lock()
	if s.closed || s.mem == nil || s.handle != nil {
		s.mu.Unlock()
		return
	}
	if s.lease == nil {
		// 把这份正文的额度从根预留转到独立预留；每个请求只做一次。
		release, ok := httputil.TransferRequestBodyMemory(s.rootCtx, s.charged)
		if !ok {
			s.setReasonLocked(bodySpillKeepNoBudget)
			s.mu.Unlock()
			return
		}
		s.lease = &spillBudgetLease{refs: 1, release: release}
		s.memRelease = s.lease.releaser()
	}
	lease, plain := s.lease, s.mem
	s.mu.Unlock()

	// 每次申请都给写协程一份新的预算引用：被拒立即归还，准入则由写协程归还。
	lease.retain()
	writerRelease := lease.releaser()
	handle, reject, allowed := c.admit(s.groupID, bodyspill.SpillRequest{
		UserID:    s.userID,
		GroupID:   s.groupID,
		Plain:     plain,
		HeldBytes: s.held,
		Hold:      writerRelease,
	})
	if handle == nil {
		writerRelease()
		reason := bodySpillKeepRejected
		if !allowed {
			reason = bodySpillKeepGroup
		}
		_ = reject
		s.mu.Lock()
		s.setReasonLocked(reason)
		s.mu.Unlock()
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		handle.Close(bodyspill.Result{Outcome: bodyspill.OutcomeCanceled})
		return
	}
	s.handle = handle
	s.mu.Unlock()
	go s.watchWrite(handle)
}

// SetRequestBodySpill 把落盘控制器交给网关服务。
func (s *OpenAIGatewayService) SetRequestBodySpill(control *RequestBodySpillControl) {
	if s != nil {
		s.requestBodySpill.Store(control)
	}
}

// RequestBodySpill 返回落盘控制器；未接线时为 nil（nil 控制器的方法都是空操作）。
func (s *OpenAIGatewayService) RequestBodySpill() *RequestBodySpillControl {
	if s == nil {
		return nil
	}
	return s.requestBodySpill.Load()
}
