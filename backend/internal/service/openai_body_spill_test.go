//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyspill"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
)

// ---- 可控的假存储 ----

type fakeSpillStore struct {
	mu      sync.Mutex
	rejects []bodyspill.Reject // 依次消耗；用完后准入
	manual  bool               // 为真时写盘不自动完成
	handles []*fakeSpillHandle
	blocked map[bodyspill.BlockReason]bool
	// beforeSpill 在准入判断之前调用（已在控制器的读锁内）。
	beforeSpill func()
	// onSetBlocked 在阻断位变化之前调用，可阻塞。
	onSetBlocked func(reason bodyspill.BlockReason, blocked bool)
}

func newFakeSpillStore() *fakeSpillStore {
	return &fakeSpillStore{blocked: map[bodyspill.BlockReason]bool{}}
}

func (s *fakeSpillStore) Spill(req bodyspill.SpillRequest) (bodySpillHandle, bodyspill.Reject) {
	s.mu.Lock()
	hook := s.beforeSpill
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.blocked) > 0 {
		return nil, bodyspill.RejectBlocked
	}
	if len(s.rejects) > 0 {
		reject := s.rejects[0]
		s.rejects = s.rejects[1:]
		return nil, reject
	}
	h := &fakeSpillHandle{done: make(chan struct{}), data: bytes.Clone(req.Plain), hold: req.Hold, held: req.HeldBytes}
	s.handles = append(s.handles, h)
	if !s.manual {
		h.complete(nil)
	}
	return h, bodyspill.RejectNone
}

func (s *fakeSpillStore) SetBlocked(reason bodyspill.BlockReason, blocked bool) {
	s.mu.Lock()
	hook := s.onSetBlocked
	s.mu.Unlock()
	if hook != nil {
		hook(reason, blocked)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if blocked {
		s.blocked[reason] = true
	} else {
		delete(s.blocked, reason)
	}
}

func (s *fakeSpillStore) isBlocked(reason bodyspill.BlockReason) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked[reason]
}

func (s *fakeSpillStore) State() bodyspill.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := bodyspill.State{SlowState: "normal", Files: len(s.handles)}
	for reason := range s.blocked {
		state.Blocked = append(state.Blocked, string(reason))
	}
	return state
}

func (s *fakeSpillStore) TakeMinute(time.Time, bool) (bodyspill.MinuteStats, bool) {
	return bodyspill.MinuteStats{V: bodyspill.MinuteStatsVersion}, true
}

func (s *fakeSpillStore) handle(i int) *fakeSpillHandle {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.handles) {
		return nil
	}
	return s.handles[i]
}

func (s *fakeSpillStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.handles)
}

type fakeSpillHandle struct {
	mu      sync.Mutex
	done    chan struct{}
	decided bool
	err     error
	closed  bool
	result  *bodyspill.Result
	data    []byte
	held    int64
	hold    func()
	holds   int
	reads   int
	// readErr 让读回返回指定错误；readHook 在读回开始时调用（可阻塞）。
	readErr  error
	readHook func(ctx context.Context)
	// skipAcquire 为真时读回不申请预算就失败（模拟还在等读名额时到期）。
	skipAcquire bool
}

// complete 决定写盘结果：关闭 Done，再由「写协程」放开它的预算引用。
func (h *fakeSpillHandle) complete(err error) {
	h.mu.Lock()
	if h.decided {
		h.mu.Unlock()
		return
	}
	h.decided, h.err = true, err
	close(h.done)
	hold := h.hold
	h.holds++
	h.mu.Unlock()
	if hold != nil {
		hold()
	}
}

// decide 只决定结果、关闭 Done，不放开预算引用（写协程还卡着）。
func (h *fakeSpillHandle) decide(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.decided {
		return
	}
	h.decided, h.err = true, err
	close(h.done)
}

// returnWriter 模拟写协程返回：放开它的预算引用。
func (h *fakeSpillHandle) returnWriter() {
	h.mu.Lock()
	hold := h.hold
	h.holds++
	h.mu.Unlock()
	if hold != nil {
		hold()
	}
}

func (h *fakeSpillHandle) Done() <-chan struct{} { return h.done }

func (h *fakeSpillHandle) Ready() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.decided && h.err == nil && !h.closed
}

func (h *fakeSpillHandle) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

func (h *fakeSpillHandle) Read(ctx context.Context, acquire bodyspill.AcquireFunc) (bodySpillLease, error) {
	h.mu.Lock()
	h.reads++
	hook, readErr, skip, data := h.readHook, h.readErr, h.skipAcquire, bytes.Clone(h.data)
	h.mu.Unlock()
	if skip {
		return nil, readErr
	}
	release, err := acquire(ctx, int64(len(data)))
	if err != nil {
		return nil, errors.Join(bodyspill.ErrAcquire, err)
	}
	if hook != nil {
		hook(ctx)
	}
	if ctx.Err() != nil {
		release()
		return nil, bodyspill.ErrReadTimeout
	}
	if readErr != nil {
		release()
		return nil, readErr
	}
	return &fakeSpillLease{data: data, release: release}, nil
}

func (h *fakeSpillHandle) Close(result bodyspill.Result) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	h.result = &result
	pending := !h.decided
	if pending {
		h.decided, h.err = true, bodyspill.ErrClosed
		close(h.done)
	}
	h.mu.Unlock()
}

func (h *fakeSpillHandle) closedWith() *bodyspill.Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.result
}

type fakeSpillLease struct {
	once    sync.Once
	data    []byte
	release func()
}

func (l *fakeSpillLease) Bytes() []byte { return l.data }
func (l *fakeSpillLease) Release()      { l.once.Do(l.release) }

type bodySpillFakeSettings struct {
	SettingRepository
	mu     sync.Mutex
	values map[string]string
	getErr error
	setErr error
	onGet  func()
}

func (s *bodySpillFakeSettings) GetValue(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	value, ok := s.values[key]
	err, hook := s.getErr, s.onGet
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrSettingNotFound
	}
	return value, nil
}

func (s *bodySpillFakeSettings) Set(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

// ---- 装置 ----

type spillFixture struct {
	t        *testing.T
	store    *fakeSpillStore
	settings *bodySpillFakeSettings
	control  *RequestBodySpillControl
	budget   *httputil.BodyMemoryBudget
	clock    *bodyBufferClock
}

const spillTestGroup = int64(4)

func newSpillFixture(t *testing.T, mutate ...func(*config.RequestBodySpillConfig)) *spillFixture {
	t.Helper()
	cfg := &config.Config{}
	cfg.Gateway.RequestBodySpill = config.RequestBodySpillConfig{
		Enabled: true, HighWatermarkPercent: 1, LowWatermarkPercent: 0,
		MinBodyBytes: 100, ReadTimeoutSeconds: 1, ReadReservePercent: 10,
	}
	for _, m := range mutate {
		m(&cfg.Gateway.RequestBodySpill)
	}
	fx := &spillFixture{
		t:        t,
		store:    newFakeSpillStore(),
		settings: &bodySpillFakeSettings{},
		budget:   httputil.NewBodyMemoryBudget(100_000),
		clock:    &bodyBufferClock{t: bodyBufferT0.Add(5 * time.Second)},
	}
	fx.control = newRequestBodySpillControl(cfg, fx.store, fx.settings, fx.clock.Now)
	fx.control.AttachBudget(fx.budget)
	require.NoError(t, fx.control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{spillTestGroup}}))
	return fx
}

type spillRequest struct {
	fx      *spillFixture
	ctx     context.Context
	finish  func()
	body    []byte
	spill   *OpenAIBodySpill
	attempt context.Context
}

// request 建一个带预算的请求：入口按「长度已知的单块读取」计费（容量为长度加一）。
func (fx *spillFixture) request(size int) *spillRequest {
	fx.t.Helper()
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), fx.budget)
	body := make([]byte, size, size+1)
	copy(body, `{"prompt_cache_key":"cache-1","metadata":{"user_id":"user-9"},"input":"`)
	require.NoError(fx.t, httputil.ReserveRequestBodyMemory(ctx, int64(cap(body))))
	r := &spillRequest{fx: fx, ctx: ctx, finish: release, body: body}
	r.spill = fx.control.Begin(OpenAIBodySpillInput{
		Context: ctx, GroupID: spillTestGroup, UserID: 7,
		Body: body, SessionBody: body, ForwardBody: body, IngressBody: body,
	})
	return r
}

// park 模拟处理器在调用 Forward 之前交出引用。
func (r *spillRequest) park() {
	r.attempt = r.spill.Park(r.ctx, func() string { return "hash" }, func() CyberSessionBlock { return CyberSessionBlock{APIKeyID: 1} })
}

// arm 模拟 Forward 在发送之前调用挂点；sent 是与原文无关的改写副本。
func (r *spillRequest) arm() {
	bodySpillArm(r.attempt, nil, []byte("patched copy"), nil, nil, nil, nil, nil)
}

func (r *spillRequest) inMemory() bool {
	r.spill.mu.Lock()
	defer r.spill.mu.Unlock()
	return r.spill.mem != nil
}

func (r *spillRequest) end() {
	r.spill.Close(r.ctx)
	r.finish()
}

func (fx *spillFixture) used() int64 {
	used, _ := fx.budget.Usage()
	return used
}

func (fx *spillFixture) integration() BodySpillIntegrationStats {
	fx.t.Helper()
	stats, ok := fx.control.takeIntegration(fx.clock.Now(), true)
	require.True(fx.t, ok)
	return stats
}

func spillEventually(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition never held: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// ---- 请求级准入 ----

func TestBodySpillBeginAdmission(t *testing.T) {
	fx := newSpillFixture(t)
	body := make([]byte, 1000, 1001)
	other := make([]byte, 1000)
	budgeted := func(charge int64) (context.Context, func()) {
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), fx.budget)
		if charge > 0 {
			require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, charge))
		}
		return ctx, release
	}
	base := func(ctx context.Context) OpenAIBodySpillInput {
		return OpenAIBodySpillInput{Context: ctx, GroupID: spillTestGroup, UserID: 1, Body: body, SessionBody: body, ForwardBody: body, IngressBody: body}
	}

	ctx, release := budgeted(1001)
	defer release()
	require.NotNil(t, fx.control.Begin(base(ctx)))

	for reason, mutate := range map[string]func(in *OpenAIBodySpillInput){
		bodySpillSkipGroup: func(in *OpenAIBodySpillInput) { in.GroupID = 9 },
		bodySpillSkipSmall: func(in *OpenAIBodySpillInput) {
			small := body[:100]
			in.Body, in.SessionBody, in.ForwardBody, in.IngressBody = small, small, small, small
		},
		bodySpillSkipDiverged: func(in *OpenAIBodySpillInput) { in.SessionBody = other },
	} {
		in := base(ctx)
		mutate(&in)
		require.Nil(t, fx.control.Begin(in), reason)
		require.EqualValues(t, 1, fx.integration().Skipped[reason].Requests, reason)
	}
	diverged := base(ctx)
	diverged.Body = other
	require.Nil(t, fx.control.Begin(diverged))
	require.NotNil(t, fx.integration().Skipped[bodySpillSkipDiverged])

	// 不是入口预读体；合成路由改写后回填（预读体相同，但根预留对不上）。
	notIngress := base(ctx)
	notIngress.IngressBody = nil
	require.Nil(t, fx.control.Begin(notIngress))
	rewrittenCtx, releaseRewritten := budgeted(1200)
	require.Nil(t, fx.control.Begin(base(rewrittenCtx)), "the root reservation does not match this body's ingress charge")
	releaseRewritten()
	stats := fx.integration()
	require.EqualValues(t, 2, stats.Skipped[bodySpillSkipNotIngress].Requests)
	require.EqualValues(t, 2000, stats.Skipped[bodySpillSkipNotIngress].Bytes)

	// 多块读取按长度计费、长度未知的单块按容量计费，也都认。
	exactCtx, releaseExact := budgeted(1000)
	require.NotNil(t, fx.control.Begin(base(exactCtx)))
	releaseExact()

	require.Nil(t, fx.control.Begin(base(context.Background())))
	require.EqualValues(t, 1, fx.integration().Skipped[bodySpillSkipNoBudget].Requests)

	// 运营关闭或组件未开启：不判断、不计数。
	require.NoError(t, fx.control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: false, GroupIDs: []int64{spillTestGroup}}))
	require.Nil(t, fx.control.Begin(base(ctx)))
	require.Empty(t, fx.integration().Skipped)
	var none *RequestBodySpillControl
	require.Nil(t, none.Begin(base(ctx)))
	off := newRequestBodySpillControl(nil, nil, nil, time.Now)
	require.Nil(t, off.Begin(base(ctx)))
}

// nil（非候选）请求的所有方法都是空操作，行为与没有落盘时一致。
func TestBodySpillInertRequest(t *testing.T) {
	var s *OpenAIBodySpill
	require.False(t, s.Active())
	result, ok := s.Restore(context.Background())
	require.True(t, ok)
	require.Nil(t, result.Body)
	ctx := context.Background()
	require.Equal(t, ctx, s.Park(ctx, func() string { panic("not evaluated") }, func() CyberSessionBlock { panic("not evaluated") }))
	s.EndAttempt()
	s.MarkSucceeded()
	s.Close(ctx)
	require.Equal(t, "computed", s.UsageHash(func() string { return "computed" }))
	_, has := s.CyberBlock()
	require.False(t, has)
	bodySpillArm(ctx, nil, []byte("x"), nil, nil, nil, nil, nil)
}

// ---- 释放 ----

// 两种时序都释放一次：写盘先完成再 Arm；Arm 之后写盘才完成。
func TestBodySpillReleaseOrderings(t *testing.T) {
	for _, manual := range []bool{false, true} {
		fx := newSpillFixture(t)
		fx.store.manual = manual
		r := fx.request(1000)
		require.NotNil(t, r.spill)
		require.EqualValues(t, 1001, fx.used())

		r.park()
		r.arm()
		h := fx.store.handle(0)
		require.NotNil(t, h)
		require.EqualValues(t, 1001, h.held, "the store is told the real size of the allocation")
		if manual {
			require.True(t, r.inMemory(), "nothing is released before the write succeeds")
			require.EqualValues(t, 1001, fx.used())
			h.complete(nil)
		}
		spillEventually(t, func() bool { return !r.inMemory() }, "original is released")
		spillEventually(t, func() bool { return fx.used() == 0 }, "its budget is returned")
		require.EqualValues(t, 1, fx.budget.ReadBackHolders())
		r.spill.EndAttempt()

		stats := fx.integration()
		require.EqualValues(t, 1, stats.Released)
		require.EqualValues(t, 1000, stats.ReleasedBytes)
		require.Empty(t, stats.NotReleased)

		// 派生数据在释放前已算好。
		require.Equal(t, "hash", r.spill.UsageHash(func() string { panic("must not recompute") }))
		block, has := r.spill.CyberBlock()
		require.True(t, has)
		require.EqualValues(t, 1, block.APIKeyID)

		r.spill.MarkSucceeded()
		r.end()
		require.Zero(t, fx.used())
		require.Zero(t, fx.budget.ReadBackHolders())
		require.Equal(t, bodyspill.OutcomeSucceeded, h.closedWith().Outcome)
	}
}

// Done 已关闭而等待协程还没运行：Arm 自己同步写盘结果后照样释放，预留已生效。
func TestBodySpillArmSyncsWriteResultItself(t *testing.T) {
	fx := newSpillFixture(t)
	fx.store.manual = true
	r := fx.request(1000)
	r.park()
	r.arm()
	h := fx.store.handle(0)
	// 只决定结果，不放开写协程的预算引用；再手动同步并释放，不依赖等待协程。
	h.decide(nil)
	r.spill.tryRelease()
	require.False(t, r.inMemory())
	require.EqualValues(t, 1, fx.budget.ReadBackHolders(), "the reserve is in force as soon as the file is live")
	require.EqualValues(t, 1001, fx.used(), "the writer still holds the budget until its call returns")
	h.returnWriter()
	require.Zero(t, fx.used())
	r.end()
}

// 不释放的各种原因，每次尝试只记一个。
func TestBodySpillNotReleasedReasons(t *testing.T) {
	notReleased := func(fx *spillFixture) map[string]int64 { return fx.integration().NotReleased }

	t.Run("watermark off", func(t *testing.T) {
		fx := newSpillFixture(t, func(c *config.RequestBodySpillConfig) { c.HighWatermarkPercent, c.LowWatermarkPercent = 90, 80 })
		r := fx.request(1000)
		r.park()
		r.arm()
		// 同一次尝试内的重发：即使此刻水位开了也不再新建文件。
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), fx.budget)
		require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, 95_000))
		require.True(t, fx.budget.WatermarkOn())
		r.arm()
		r.spill.EndAttempt()
		require.Zero(t, fx.store.count())
		require.Equal(t, map[string]int64{bodySpillKeepWatermark: 1}, notReleased(fx))

		// 下一次外层尝试重新判断。
		_, ok := r.spill.Restore(r.ctx)
		require.True(t, ok)
		r.park()
		r.arm()
		spillEventually(t, func() bool { return !r.inMemory() }, "released on the next attempt")
		r.spill.EndAttempt()
		release()
		r.end()
		require.Zero(t, fx.used())
	})

	t.Run("group removed after the request began", func(t *testing.T) {
		fx := newSpillFixture(t)
		r := fx.request(1000)
		require.NoError(t, fx.control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{99}}))
		r.park()
		r.arm()
		r.spill.EndAttempt()
		require.Zero(t, fx.store.count())
		require.Equal(t, map[string]int64{bodySpillKeepGroup: 1}, notReleased(fx))
		r.end()
		require.Zero(t, fx.used())
	})

	t.Run("store rejects, then admits on the next attempt", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.store.rejects = []bodyspill.Reject{bodyspill.RejectWriters}
		fx.store.manual = true
		r := fx.request(1000)
		r.park()
		r.arm()
		r.arm()
		r.spill.EndAttempt()
		require.Zero(t, fx.store.count())
		require.Equal(t, map[string]int64{bodySpillKeepRejected: 1}, notReleased(fx))
		require.EqualValues(t, 1001, fx.used(), "the rejected attempt returns only the writer's reference")

		// 第二次准入成功、写盘挂起，请求随即结束：写协程返回之前预算仍被占着。
		_, ok := r.spill.Restore(r.ctx)
		require.True(t, ok)
		r.park()
		r.arm()
		h := fx.store.handle(0)
		require.NotNil(t, h)
		r.spill.EndAttempt()
		require.Equal(t, map[string]int64{bodySpillKeepWritePending: 1}, notReleased(fx))
		r.end()
		require.EqualValues(t, 1001, fx.used(), "the writer has not returned yet")
		require.ErrorIs(t, h.Err(), bodyspill.ErrClosed)
		h.returnWriter()
		require.Zero(t, fx.used())
	})

	t.Run("write fails", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.store.manual = true
		r := fx.request(1000)
		r.park()
		r.arm()
		// 写盘失败已经确定，但等待协程可能还没运行：结算时自己同步。
		fx.store.handle(0).decide(bodyspill.ErrWriteFailed)
		r.spill.EndAttempt()
		require.Equal(t, map[string]int64{bodySpillKeepWriteFailed: 1}, notReleased(fx))
		fx.store.handle(0).returnWriter()

		// 之后不再落盘。
		_, ok := r.spill.Restore(r.ctx)
		require.True(t, ok)
		r.park()
		r.arm()
		r.spill.EndAttempt()
		require.Equal(t, 1, fx.store.count())
		require.Equal(t, map[string]int64{bodySpillKeepWriteFailed: 1}, notReleased(fx))
		require.True(t, r.inMemory())
		r.end()
		require.Zero(t, fx.used())
		require.Zero(t, fx.budget.ReadBackHolders())
	})

	t.Run("body still shares memory with the original", func(t *testing.T) {
		for name, arm := range map[string]func(r *spillRequest){
			"sent":    func(r *spillRequest) { bodySpillArm(r.attempt, nil, r.body[10:20], nil, nil, nil, nil, nil) },
			"lineage": func(r *spillRequest) { bodySpillArm(r.attempt, nil, []byte("x"), r.body, nil, nil, nil, nil) },
			"view":    func(r *spillRequest) { bodySpillArm(r.attempt, nil, []byte("x"), nil, r.body[:1], nil, nil, nil) },
		} {
			fx := newSpillFixture(t)
			r := fx.request(1000)
			r.park()
			arm(r)
			r.spill.EndAttempt()
			require.Zero(t, fx.store.count(), name)
			require.Equal(t, map[string]int64{bodySpillKeepAliased: 1}, notReleased(fx), name)
			require.True(t, r.inMemory(), name)
			r.end()
		}
	})

	t.Run("attempt never reached the native send", func(t *testing.T) {
		fx := newSpillFixture(t)
		r := fx.request(1000)
		r.park()
		r.spill.EndAttempt()
		r.spill.EndAttempt()
		require.Equal(t, map[string]int64{bodySpillKeepNonNative: 1}, notReleased(fx))
		r.end()
	})

	t.Run("no budget to transfer", func(t *testing.T) {
		fx := newSpillFixture(t)
		r := fx.request(1000)
		httputil.ReleaseRequestBodyMemory(r.ctx, 500)
		r.park()
		r.arm()
		r.spill.EndAttempt()
		require.Zero(t, fx.store.count())
		require.Equal(t, map[string]int64{bodySpillKeepNoBudget: 1}, notReleased(fx))
		r.end()
		require.Zero(t, fx.used())
	})
}

// 迟到的写盘完成：尝试已结束就不释放；下一次尝试 Arm 之后才释放。
func TestBodySpillLateWriteCompletion(t *testing.T) {
	fx := newSpillFixture(t)
	fx.store.manual = true
	r := fx.request(1000)
	r.park()
	r.arm()
	r.spill.EndAttempt()
	h := fx.store.handle(0)
	h.complete(nil)
	spillEventually(t, func() bool { return fx.budget.ReadBackHolders() == 1 }, "the file is live, so the reserve applies")
	require.True(t, r.inMemory(), "no attempt is armed")

	result, ok := r.spill.Restore(r.ctx)
	require.True(t, ok)
	require.True(t, sameByteSlice(result.Body, r.body), "the very same buffer comes back while it is in memory")
	r.park()
	require.True(t, r.inMemory())
	r.arm()
	spillEventually(t, func() bool { return !r.inMemory() }, "released once armed")
	r.spill.EndAttempt()
	r.end()
	require.Zero(t, fx.used())
}

// ---- 读回 ----

func releasedRequest(t *testing.T, fx *spillFixture) (*spillRequest, *fakeSpillHandle) {
	t.Helper()
	r := fx.request(1000)
	r.park()
	r.arm()
	spillEventually(t, func() bool { return !r.inMemory() }, "original is released")
	r.spill.EndAttempt()
	return r, fx.store.handle(0)
}

func TestBodySpillReadBack(t *testing.T) {
	fx := newSpillFixture(t)
	r, h := releasedRequest(t, fx)
	require.Zero(t, fx.used())

	result, ok := r.spill.Restore(r.ctx)
	require.True(t, ok)
	require.Equal(t, r.body, result.Body, "byte-identical to the original")
	require.False(t, sameByteSlice(result.Body, r.body))
	require.EqualValues(t, 1000, fx.used(), "the read back holds its own reservation")
	require.EqualValues(t, 1, h.reads)

	// 原文在内存时再次 Restore 不读盘。
	_, ok = r.spill.Restore(r.ctx)
	require.True(t, ok)
	require.EqualValues(t, 1, h.reads)

	// 再次进入原生尝试可以再次释放（文件仍在，不看水位）。
	r.park()
	r.arm()
	spillEventually(t, func() bool { return !r.inMemory() }, "released again")
	require.Zero(t, fx.used())
	r.spill.EndAttempt()
	require.Equal(t, 1, fx.store.count(), "one file per request")

	stats := fx.integration()
	require.EqualValues(t, 2, stats.Released)
	require.EqualValues(t, 1, stats.Readbacks)
	require.EqualValues(t, 1, stats.ReadbackWaitMS.Count)
	r.end()
	require.Zero(t, fx.used())
}

// 普通区已满、预留区足够：读回成功；之后改写副本的申请也能用预留区，但从不等待。
func TestBodySpillReadBackUsesReserve(t *testing.T) {
	fx := newSpillFixture(t)
	r, _ := releasedRequest(t, fx)

	other, releaseOther := httputil.WithRequestBodyMemoryBudget(context.Background(), fx.budget)
	defer releaseOther()
	require.NoError(t, httputil.ReserveRequestBodyMemory(other, 90_000))
	require.ErrorIs(t, httputil.ReserveRequestBodyMemory(other, 1), httputil.ErrRequestBodyMemoryBudget, "ordinary requests stop at 90%")

	_, ok := r.spill.Restore(r.ctx)
	require.True(t, ok, "the read back fits into the reserve")

	scope, releaseScope := httputil.WithRequestBodyMemoryScope(r.ctx)
	require.NoError(t, httputil.ReserveRequestBodyMemory(scope, 1200), "the patched copy of a spilled request may use the reserve too")
	started := time.Now()
	require.ErrorIs(t, httputil.ReserveRequestBodyMemory(scope, 50_000), httputil.ErrRequestBodyMemoryBudget)
	require.Less(t, time.Since(started), 500*time.Millisecond, "a patch reservation never waits")
	releaseScope()
	r.end()
	require.EqualValues(t, 90_000, fx.used())
}

func TestBodySpillReadBackFaults(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(fx *spillFixture, h *fakeSpillHandle) (cleanup func())
		fault bodyspill.Fault
	}{
		"integrity": {func(_ *spillFixture, h *fakeSpillHandle) func() { h.readErr = bodyspill.ErrIntegrity; return func() {} }, bodyspill.FaultReadIntegrity},
		"io": {func(_ *spillFixture, h *fakeSpillHandle) func() {
			h.readErr = bodyspill.ErrReadFailed
			return func() {}
		}, bodyspill.FaultReadIO},
		"read timeout while reading": {func(_ *spillFixture, h *fakeSpillHandle) func() {
			h.readHook = func(ctx context.Context) { <-ctx.Done() }
			return func() {}
		}, bodyspill.FaultReadTimeout},
		"timeout before the budget was requested": {func(_ *spillFixture, h *fakeSpillHandle) func() {
			h.skipAcquire, h.readErr = true, bodyspill.ErrReadTimeout
			return func() {}
		}, bodyspill.FaultReadTimeout},
		"budget never frees up": {func(fx *spillFixture, _ *fakeSpillHandle) func() {
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), fx.budget)
			httputil.SetRequestBodyMemoryPriority(ctx, true)
			require.NoError(fx.t, httputil.ReserveRequestBodyMemory(ctx, 99_500))
			return release
		}, bodyspill.FaultReadBudget},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newSpillFixture(t)
			r, h := releasedRequest(t, fx)
			cleanup := tc.setup(fx, h)
			obs := bodyobs.NewAggregator(time.Now, true)
			_, gen := obs.State()
			req := bodyobs.NewRequest(obs, gen)
			r.spill.rootCtx = bodyobs.WithRequest(r.spill.rootCtx, req)

			result, ok := r.spill.Restore(r.ctx)
			require.False(t, ok)
			require.Equal(t, tc.fault, result.Fault)
			require.False(t, result.Canceled)
			cleanup()

			stats := fx.integration()
			require.Equal(t, map[string]int64{string(tc.fault): 1}, stats.LocalFaults)
			require.EqualValues(t, 1, stats.Readbacks, "a failed read back is still a read back")

			r.end()
			require.Equal(t, bodyspill.Result{Outcome: bodyspill.OutcomeLocalFault, Fault: tc.fault}, *h.closedWith())
			require.Zero(t, fx.used())
			status := fx.control.Status()
			require.EqualValues(t, 1, status.State.Breaker.Faults)
			require.EqualValues(t, 1, status.State.Breaker.Ended)
			require.EqualValues(t, 1, status.State.Breaker.Reads)
		})
	}
}

// 调用方先因期限返回、预算申请之后才退出：归类为等预算超时，迟到的预算被归还。
func TestBodySpillReadBackBudgetTimeoutRace(t *testing.T) {
	fx := newSpillFixture(t)
	r, _ := releasedRequest(t, fx)
	blocker, releaseBlocker := httputil.WithRequestBodyMemoryBudget(context.Background(), fx.budget)
	httputil.SetRequestBodyMemoryPriority(blocker, true)
	require.NoError(t, httputil.ReserveRequestBodyMemory(blocker, 99_500))

	result, ok := r.spill.Restore(r.ctx)
	require.False(t, ok)
	require.Equal(t, bodyspill.FaultReadBudget, result.Fault)
	releaseBlocker()
	r.end()
	spillEventually(t, func() bool { return fx.used() == 0 }, "nothing is left reserved")
}

// 读回期间客户端取消：不算本地故障。
func TestBodySpillReadBackCanceledByClient(t *testing.T) {
	fx := newSpillFixture(t)
	r, h := releasedRequest(t, fx)
	reqCtx, cancel := context.WithCancel(r.ctx)
	h.readHook = func(ctx context.Context) { cancel(); <-ctx.Done() }

	result, ok := r.spill.Restore(reqCtx)
	require.False(t, ok)
	require.True(t, result.Canceled)
	require.Empty(t, result.Fault)
	require.Empty(t, fx.integration().LocalFaults)
	r.spill.Close(reqCtx)
	r.finish()
	require.Equal(t, bodyspill.OutcomeCanceled, h.closedWith().Outcome)
	require.Zero(t, fx.control.Status().State.Breaker.Faults)
}

// ---- 结束与终态 ----

func TestBodySpillCloseOutcomes(t *testing.T) {
	t.Run("never spilled", func(t *testing.T) {
		fx := newSpillFixture(t)
		r := fx.request(1000)
		r.end()
		r.spill.Close(r.ctx)
		require.Zero(t, fx.used())
		require.Zero(t, fx.control.Status().State.Breaker.Ended)
	})

	t.Run("default is upstream_failed, never empty", func(t *testing.T) {
		fx := newSpillFixture(t)
		r, h := releasedRequest(t, fx)
		r.end()
		require.Equal(t, bodyspill.OutcomeUpstreamFailed, h.closedWith().Outcome)
		require.EqualValues(t, 1, fx.control.Status().State.Breaker.Ended)
		require.Zero(t, fx.budget.ReadBackHolders())
	})

	t.Run("canceled wins over succeeded", func(t *testing.T) {
		fx := newSpillFixture(t)
		r, h := releasedRequest(t, fx)
		r.spill.MarkSucceeded()
		ctx, cancel := context.WithCancel(r.ctx)
		cancel()
		r.spill.Close(ctx)
		r.finish()
		require.Equal(t, bodyspill.OutcomeCanceled, h.closedWith().Outcome)
	})

	t.Run("closed while the write is pending", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.store.manual = true
		r := fx.request(1000)
		r.park()
		r.arm()
		h := fx.store.handle(0)
		r.end()
		require.ErrorIs(t, h.Err(), bodyspill.ErrClosed)
		require.Zero(t, fx.control.Status().State.Breaker.Ended, "a body that never reached disk is not in the denominator")
		require.Zero(t, fx.budget.ReadBackHolders())
		h.returnWriter()
		require.Zero(t, fx.used())
		// 迟到的 Arm 与等待协程都不再有效果。
		r.arm()
		require.Zero(t, fx.budget.ReadBackHolders())
	})

	t.Run("in memory after a read back", func(t *testing.T) {
		fx := newSpillFixture(t)
		r, _ := releasedRequest(t, fx)
		_, ok := r.spill.Restore(r.ctx)
		require.True(t, ok)
		require.EqualValues(t, 1000, fx.used())
		r.end()
		require.Zero(t, fx.used())
		require.Zero(t, fx.budget.ReadBackHolders())
	})
}

// ---- 熔断 ----

func (fx *spillFixture) breakerEvents(reads, ended, faults int) {
	for range reads {
		fx.control.noteRead()
	}
	// 故障排在最后：窗口内每一步的比例都不高于最终比例，断言的是最终状态。
	for i := range ended {
		fx.control.noteEnded(i >= ended-faults)
	}
}

func TestBodySpillBreaker(t *testing.T) {
	t.Run("below the read threshold", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.breakerEvents(199, 199, 199)
		require.False(t, fx.control.Status().State.Breaker.Tripped)
		require.False(t, fx.store.isBlocked(bodyspill.BlockBreaker))
	})

	t.Run("one fault in two hundred", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.breakerEvents(200, 200, 1)
		status := fx.control.Status()
		require.True(t, status.State.Breaker.Tripped)
		require.NotNil(t, status.State.Breaker.TrippedAt)
		require.True(t, fx.store.isBlocked(bodyspill.BlockBreaker))
		require.Contains(t, status.State.BlockedReasons, "breaker")
		require.False(t, status.State.Accepting)
		require.EqualValues(t, 1, fx.integration().BreakerTrips)

		// 恢复：清窗口，不动运营开关。
		fx.control.ResetBreaker()
		status = fx.control.Status()
		require.False(t, status.State.Breaker.Tripped)
		require.Zero(t, status.State.Breaker.Reads)
		require.False(t, fx.store.isBlocked(bodyspill.BlockBreaker))
		require.True(t, status.Enabled)
		require.True(t, status.State.Accepting)
		require.EqualValues(t, 1, fx.integration().BreakerResets)
	})

	t.Run("every read back fails", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.breakerEvents(200, 200, 200)
		require.True(t, fx.control.Status().State.Breaker.Tripped)
	})

	t.Run("exactly at the ratio does not trip", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.breakerEvents(200, 1000, 1)
		require.False(t, fx.control.Status().State.Breaker.Tripped)
	})

	t.Run("trips when old successes age out, without any new event", func(t *testing.T) {
		fx := newSpillFixture(t)
		// 第 0 分钟：800 个没有读回的成功请求；第 30 分钟：200 次读回、200 个结束、1 个故障。
		fx.breakerEvents(0, 800, 0)
		fx.clock.Set(bodyBufferT0.Add(30 * time.Minute))
		fx.breakerEvents(200, 200, 1)
		require.False(t, fx.control.Status().State.Breaker.Tripped, "1 in 1000 is not above 0.1%")

		// 第 61 分钟：最早那 800 个过期，窗口里是 1/200。下一次准入之前就熔断。
		fx.clock.Set(bodyBufferT0.Add(61 * time.Minute))
		r := fx.request(1000)
		r.park()
		r.arm()
		r.spill.EndAttempt()
		require.Zero(t, fx.store.count(), "the breaker blocks the admission that would have followed")
		require.True(t, fx.control.Status().State.Breaker.Tripped)
		r.end()
	})

	t.Run("events older than the window are not counted", func(t *testing.T) {
		fx := newSpillFixture(t)
		fx.breakerEvents(199, 199, 199)
		fx.clock.Set(bodyBufferT0.Add(61 * time.Minute))
		fx.breakerEvents(1, 1, 1)
		status := fx.control.Status()
		require.False(t, status.State.Breaker.Tripped)
		require.EqualValues(t, 1, status.State.Breaker.Reads)
	})
}

// ---- 运营设置 ----

func TestBodySpillSettings(t *testing.T) {
	store := newFakeSpillStore()
	settings := &bodySpillFakeSettings{}
	control := newRequestBodySpillControl(&config.Config{}, store, settings, time.Now)
	require.True(t, store.isBlocked(bodyspill.BlockOperator), "off until settings say otherwise")
	require.Equal(t, BodySpillSettings{Enabled: false, GroupIDs: []int64{}}, control.Settings())

	// 设置表里没有这个键：默认关闭、空组。
	control.refreshSettings(context.Background())
	require.False(t, control.active())

	require.NoError(t, control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{9, 4, 4, 1}}))
	require.Equal(t, BodySpillSettings{Enabled: true, GroupIDs: []int64{1, 4, 9}}, control.Settings())
	require.False(t, store.isBlocked(bodyspill.BlockOperator))
	require.JSONEq(t, `{"enabled":true,"group_ids":[1,4,9]}`, settings.values[SettingKeyRequestBodySpill])
	require.True(t, control.groupAllowed(4))
	require.False(t, control.groupAllowed(5))

	require.Error(t, control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{0}}))
	require.Error(t, control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{-3}}))

	// 写库失败不改内存。
	settings.setErr = errors.New("db down")
	require.Error(t, control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: false}))
	require.True(t, control.Settings().Enabled)
	settings.setErr = nil

	// 开启但空组：谁都不放行。
	require.NoError(t, control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true}))
	require.Equal(t, []int64{}, control.Settings().GroupIDs)
	require.False(t, control.groupAllowed(4))

	// 读取失败保留当前值；无法解析按默认。
	settings.getErr = errors.New("db down")
	control.refreshSettings(context.Background())
	require.True(t, control.Settings().Enabled)
	settings.getErr = nil
	settings.values[SettingKeyRequestBodySpill] = `not json`
	control.refreshSettings(context.Background())
	require.Equal(t, BodySpillSettings{Enabled: false, GroupIDs: []int64{}}, control.Settings())
	require.True(t, store.isBlocked(bodyspill.BlockOperator))

	// 刷新读取期间被 PUT 抢先：这次刷新作废。
	settings.values[SettingKeyRequestBodySpill] = `{"enabled":false,"group_ids":[]}`
	settings.onGet = func() {
		settings.onGet = nil
		require.NoError(t, control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{4}}))
	}
	control.refreshSettings(context.Background())
	require.Equal(t, BodySpillSettings{Enabled: true, GroupIDs: []int64{4}}, control.Settings())

	var none *RequestBodySpillControl
	require.Error(t, none.UpdateSettings(context.Background(), BodySpillSettings{}))
	require.Equal(t, BodySpillSettings{GroupIDs: []int64{}}, none.Settings())
	none.ResetBreaker()
	none.Stop()
	require.Equal(t, []int64{}, none.Status().GroupIDs)
}

// PUT 移出分组并返回之后，并发进行中的准入不会再新建文件。
func TestBodySpillSettingsUpdateSerializesWithAdmission(t *testing.T) {
	fx := newSpillFixture(t)
	r := fx.request(1000)
	entered, proceed := make(chan struct{}), make(chan struct{})
	fx.store.beforeSpill = func() { close(entered); <-proceed }

	armed := make(chan struct{})
	go func() {
		r.park()
		r.arm()
		close(armed)
	}()
	<-entered

	// 准入已经过了分组检查、正握着读锁：PUT 必须等它结束才能返回。
	updated := make(chan struct{})
	go func() {
		require.NoError(t, fx.control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{99}}))
		close(updated)
	}()
	select {
	case <-updated:
		t.Fatal("the update returned while an admission that passed the group check was still in flight")
	case <-time.After(50 * time.Millisecond):
	}
	fx.store.beforeSpill = nil
	close(proceed)
	<-armed
	<-updated
	require.Equal(t, 1, fx.store.count())

	// PUT 返回之后：这个分组的新请求不再成为候选，在途候选也不再新建文件。
	late := fx.request(1000)
	require.Nil(t, late.spill)
	late.finish()
	r.spill.EndAttempt()
	r.end()
}

// ---- 指标与接线 ----

func TestBodySpillIntegrationMetrics(t *testing.T) {
	fx := newSpillFixture(t)
	minute0 := fx.clock.Now()
	r, _ := releasedRequest(t, fx)
	fx.clock.Set(minute0.Add(time.Minute))
	_, ok := r.spill.Restore(r.ctx)
	require.True(t, ok)
	r.end()

	first, ok := fx.control.takeIntegration(minute0, false)
	require.True(t, ok)
	require.EqualValues(t, 1, first.Released)
	require.Zero(t, first.Readbacks)
	require.Nil(t, first.WatermarkOn, "no instant values unless asked")
	second, ok := fx.control.takeIntegration(minute0.Add(time.Minute), true)
	require.True(t, ok)
	require.Zero(t, second.Released)
	require.EqualValues(t, 1, second.Readbacks)
	require.NotNil(t, second.WatermarkOn)
	require.NotNil(t, second.BreakerTripped)
	require.True(t, *second.OperatorEnabled)
	require.Equal(t, bodySpillIntegrationVersion, second.V)

	again, ok := fx.control.takeIntegration(minute0, false)
	require.True(t, ok)
	require.Zero(t, again.Released, "taking a minute empties it")

	// 保留窗口按时间推进：过期的分钟是缺测。
	fx.clock.Set(minute0.Add(40 * time.Minute))
	_, ok = fx.control.takeIntegration(minute0.Add(time.Minute), false)
	require.False(t, ok)

	// 接进分钟数据：存储指标平铺、接入指标在 integration 里。
	raw := fx.control.spillStats()(fx.clock.Now(), true)
	var decoded map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Contains(t, decoded, "admitted")
	require.Contains(t, decoded, "integration")
	var integration BodySpillIntegrationStats
	require.NoError(t, json.Unmarshal(decoded["integration"], &integration))
	require.Equal(t, bodySpillIntegrationVersion, integration.V)
	require.Nil(t, fx.control.spillStats()(minute0, false), "missing when either part is missing")
}

func TestBodySpillStatus(t *testing.T) {
	fx := newSpillFixture(t)
	status := fx.control.Status()
	require.True(t, status.Enabled)
	require.Equal(t, []int64{spillTestGroup}, status.GroupIDs)
	require.Equal(t, BodySpillConfigView{HighPercent: 1, LowPercent: 0, MinBodyBytes: 100, ReadTimeoutMS: 1000, ReservePct: 10}, status.Config)
	require.True(t, status.State.ComponentEnabled)
	require.True(t, status.State.Available)
	require.True(t, status.State.Accepting)
	require.Empty(t, status.State.BlockedReasons)
	require.EqualValues(t, 100_000, status.State.BudgetLimit)
	require.Equal(t, "normal", status.State.SlowState)

	require.NoError(t, fx.control.UpdateSettings(context.Background(), BodySpillSettings{Enabled: false, GroupIDs: []int64{spillTestGroup}}))
	status = fx.control.Status()
	require.False(t, status.State.Accepting)
	require.Equal(t, []string{"operator"}, status.State.BlockedReasons)

	// 组件未开启：仍可查状态、可保存设置。
	settings := &bodySpillFakeSettings{}
	off := newRequestBodySpillControl(&config.Config{}, nil, settings, time.Now)
	status = off.Status()
	require.False(t, status.State.ComponentEnabled)
	require.False(t, status.State.Available)
	require.False(t, status.State.Accepting)
	require.NoError(t, off.UpdateSettings(context.Background(), BodySpillSettings{Enabled: true, GroupIDs: []int64{4}}))
	require.True(t, off.Status().Enabled)
	require.False(t, off.active(), "nothing spills without the component")
}

// Arm 把 gin 里保留的入站正文换成只含会话提示的小 JSON，OpenCode 会话号不变。
func TestBodySpillArmKeepsOpenCodeSessionHint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fx := newSpillFixture(t)
	r := fx.request(1000)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rememberOpenCodeInboundBody(c, r.body)
	before := resolveOpenCodeSessionID(c, http.Header{}, false, openCodeInboundBodies(c)...)
	require.NotEmpty(t, before)

	r.park()
	original, canonical := r.body, r.body
	bodySpillArm(r.attempt, c, []byte("patched"), nil, nil, &original, &canonical, nil)
	require.Nil(t, original)
	require.Nil(t, canonical)
	kept := openCodeInboundBodies(c)
	require.Len(t, kept, 1)
	require.False(t, bytesShareArray(kept[0], r.body), "the context no longer points into the original")
	require.JSONEq(t, `{"prompt_cache_key":"cache-1","metadata":{"user_id":"user-9"}}`, string(kept[0]))
	require.Equal(t, before, resolveOpenCodeSessionID(c, http.Header{}, false, openCodeInboundBodies(c)...))
	r.spill.EndAttempt()
	r.end()
}

func TestBytesShareArray(t *testing.T) {
	a := make([]byte, 10, 20)
	require.True(t, bytesShareArray(a, a[2:4]))
	require.True(t, bytesShareArray(a[:0], a[15:15:20]), "capacity ranges overlap even when the lengths do not")
	require.False(t, bytesShareArray(a, make([]byte, 10)))
	require.False(t, bytesShareArray(nil, a))
	require.True(t, sameByteSlice(a, a[:10]))
	require.False(t, sameByteSlice(a, a[:9]))
	require.False(t, sameByteSlice(a, bytes.Clone(a)))
}

// 内容审核的两个入队函数都不把请求体原文带进队列：工作协程只用已提取的内容。
func TestContentModerationQueueDoesNotRetainRequestBody(t *testing.T) {
	body := make([]byte, 4096)
	input := ContentModerationCheckInput{Body: body, GroupID: nil, Model: "m", Endpoint: "/v1/responses"}

	s := &ContentModerationService{asyncQueue: make(chan contentModerationTask, 2)}
	s.enqueueAsync(input, nil, ContentModerationInput{Text: "extracted"}, "hash")
	s.enqueueRecord(input, nil, &ContentModerationLog{}, "hash", true, true)
	require.Len(t, s.asyncQueue, 2)
	for range 2 {
		task := <-s.asyncQueue
		require.Nil(t, task.input.Body)
		require.Equal(t, "m", task.input.Model, "the scalar fields the worker reads are kept")
	}
	require.Len(t, input.Body, 4096, "the caller's own value is untouched")
}

// 意图路由里会活过 Decide 的后台任务都不捕获带着请求体的输入。
func TestIntentRouteBackgroundClosuresDoNotCaptureInput(t *testing.T) {
	raw, err := os.ReadFile("intent_route_service.go")
	require.NoError(t, err)
	source := string(raw)
	for _, call := range []string{"s.store.GetSession(", "s.store.TouchSession(", "s.store.InitSession("} {
		idx := strings.Index(source, call)
		require.Positive(t, idx, call)
		line := source[idx:]
		line = line[:strings.Index(line, "\n")]
		require.NotContains(t, line, "in.", "%s must be called with values taken out of the input beforehand", call)
	}
}

// 组件开关关闭时控制器仍然存在，但不访问磁盘，也没有请求会成为候选。
func TestProvideRequestBodySpillAlwaysHasControl(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spill")
	settings := &bodySpillFakeSettings{values: map[string]string{SettingKeyRequestBodySpill: `{"enabled":true,"group_ids":[4]}`}}
	gateway := &OpenAIGatewayService{}
	spill := ProvideRequestBodySpill(bodySpillTestConfig(dir, false), nil, settings, gateway)
	t.Cleanup(spill.Stop)
	require.Nil(t, spill.Store())
	control := spill.Control()
	require.NotNil(t, control)
	require.Same(t, control, gateway.RequestBodySpill(), "the gateway service gets the same controller")
	require.Equal(t, BodySpillSettings{Enabled: true, GroupIDs: []int64{4}}, control.Settings(), "settings are loaded at start")
	require.False(t, control.active())
	_, err := os.Stat(dir)
	require.ErrorIs(t, err, os.ErrNotExist)

	var none *OpenAIGatewayService
	require.Nil(t, none.RequestBodySpill())
	none.SetRequestBodySpill(control)
}

// OpenCode 会话头里的会话号不得指向请求体的内存：请求头要活到上游返回。
func TestOpenCodeSessionHeaderDoesNotAliasRequestBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"prompt_cache_key":"cache-key-0123456789","input":"` + strings.Repeat("x", 4096) + `"}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rememberOpenCodeInboundBody(c, body)

	headers := http.Header{}
	applyOpenCodeSessionHeader(c, &Account{Type: AccountTypeAPIKey}, "https://opencode.ai/zen/v1/responses", headers)
	session := headers.Get(openCodeSessionHeader)
	require.Equal(t, "cache-key-0123456789", session, "the session still comes from the request body")

	start := uintptr(unsafe.Pointer(unsafe.SliceData(body)))
	at := uintptr(unsafe.Pointer(unsafe.StringData(session)))
	require.False(t, at >= start && at < start+uintptr(cap(body)), "the header value is its own copy")
}

// 恢复熔断途中又达到熔断条件：新的熔断不会被这次恢复的「解除阻断」覆盖，控制器
// 状态与存储组件的阻断位始终一致。
func TestBodySpillResetBreakerDoesNotClobberNewTrip(t *testing.T) {
	fx := newSpillFixture(t)
	fx.breakerEvents(200, 200, 1)
	require.True(t, fx.store.isBlocked(bodyspill.BlockBreaker))

	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.store.mu.Lock()
	fx.store.onSetBlocked = func(reason bodyspill.BlockReason, blocked bool) {
		if reason == bodyspill.BlockBreaker && !blocked {
			once.Do(func() { close(entered); <-proceed })
		}
	}
	fx.store.mu.Unlock()

	reset := make(chan struct{})
	go func() { fx.control.ResetBreaker(); close(reset) }()
	<-entered
	// 恢复正卡在「解除存储阻断」这一步：此时发生的事件必须等它完成，不能插进去。
	retripped := make(chan struct{})
	go func() { fx.breakerEvents(200, 200, 1); close(retripped) }()
	select {
	case <-retripped:
		t.Fatal("events were counted in the middle of a reset")
	case <-time.After(50 * time.Millisecond):
	}
	close(proceed)
	<-reset
	<-retripped

	status := fx.control.Status()
	require.True(t, status.State.Breaker.Tripped, "the new trip stands")
	require.True(t, fx.store.isBlocked(bodyspill.BlockBreaker), "and the store is still blocked by it")
}
