//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// healthCtx is a Messages request context: scope plus health marker.
func (f *magnetFixture) healthCtx(scope *AnthropicStickyMagnetScope) context.Context {
	return WithAnthropicStickyMagnetHealth(f.ctx(scope), &AnthropicStickyMagnetHealth{GroupID: f.gid, svc: scope.svc})
}

func (f *magnetFixture) account(id int64) *Account {
	return f.repo.accountsByID[id]
}

// results records a sequence ("f"/"s") of this session's outcomes on account.
func (f *magnetFixture) results(ctx context.Context, accountID int64, model, seq string) {
	for _, r := range seq {
		if r == 'f' {
			RecordStickyMagnetFailure(ctx, f.account(accountID), model, "s")
		} else {
			RecordStickyMagnetSuccess(ctx, f.account(accountID), model, "s")
		}
	}
}

// failoverFrom simulates the scheduler after account was excluded by a
// failure: the request moves on, the binding write goes through the cache.
func (f *magnetFixture) failoverFrom(t *testing.T, ctx context.Context, accountID int64) *AccountSelectionResult {
	t.Helper()
	return f.selectAccount(t, ctx, "s", map[int64]struct{}{accountID: {}})
}

func TestStickyMagnetHealth_IncidentStopsPreserveAfterMajorityFailures(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))

	f.results(ctx, 1, magnetModel, "ff")
	res := f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(2), res.Account.ID)
	require.Equal(t, int64(1), f.mem.binding("s"), "两次失败还不构成多数，仍保留原号")

	f.results(ctx, 1, magnetModel, "f")
	res = f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(2), res.Account.ID)
	require.Equal(t, int64(2), f.mem.binding("s"), "原号连续失败 3 次后不再保留，按原逻辑改绑")
	require.Zero(t, f.mem.rawSets, "改绑仍走条件写")
}

func TestStickyMagnetHealth_OccasionalErrorKeepsPreserve(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.results(ctx, 1, magnetModel, "fsfsf")
	// 3 败 2 成：失败多数，退出保留（D11 原话：败≥3 且败>成）。
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(2), f.mem.binding("s"))

	g := newMagnetFixture(t, map[string]int64{"s": 1})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	g.results(gctx, 1, magnetModel, "fs")
	g.failoverFrom(t, gctx, 1)
	require.Equal(t, int64(1), g.mem.binding("s"), "偶发一次失败不改变保留")
}

func TestStickyMagnetHealth_HaikuMinorityKeepsBinding(t *testing.T) {
	// 场景 B：1158 只对 haiku 失败，opus 成功，haiku 占少数或一半。
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	for i := 0; i < 3; i++ {
		f.results(ctx, 1, "claude-haiku-5-5", "f")
		f.results(ctx, 1, magnetModel, "s")
	}
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "haiku 失败不占多数时 opus 会话留在原号")
}

func TestStickyMagnetHealth_RecentWindowOfSix(t *testing.T) {
	// 成成成成败败败：第 3 败时最近 6 条为 3 成 3 败，仍保留；第 4 败退出。
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.results(ctx, 1, magnetModel, "ssssfff")
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"))
	f.results(ctx, 1, magnetModel, "f")
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(2), f.mem.binding("s"))
}

func TestStickyMagnetHealth_OldResultsLeaveTheWindow(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	old := time.Now().Add(-16 * time.Minute)
	for i := 0; i < 3; i++ {
		require.NoError(t, f.mem.RecordHealthFailure(ctx, StickyMagnetHealthEvent{AccountID: 1, Model: magnetModel, GroupID: f.gid, SessionHash: "s", At: old, TTL: time.Hour, WindowSize: StickyMagnetSessionWindowSize}))
	}
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "15 分钟前的失败不再计入")
}

func TestStickyMagnetHealth_ReturnSkipsTargetWithModelStreak(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	// 其他会话在账号 1 上对本模型连续失败 3 次。
	for i := 0; i < 3; i++ {
		RecordStickyMagnetFailure(ctx, f.account(1), magnetModel, "")
	}
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(2), res.Account.ID, "目标对本模型连败时跳过它，回流到下一个健康的更优号")
	require.Equal(t, int64(2), f.mem.binding("s"))

	// 任一成功清零后恢复回流资格。
	g := newMagnetFixture(t, map[string]int64{"s": 3})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	for i := 0; i < 3; i++ {
		RecordStickyMagnetFailure(gctx, g.account(1), magnetModel, "")
	}
	RecordStickyMagnetSuccess(gctx, g.account(1), magnetModel, "")
	require.Equal(t, int64(1), g.selectAccount(t, gctx, "s", nil).Account.ID)
}

func TestStickyMagnetHealth_ReturnSkipsTargetWhereSessionFailed(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.results(ctx, 1, "claude-haiku-5-5", "fff") // 模型不同，但会话在账号 1 上失败占多数
	RecordStickyMagnetSuccess(ctx, f.account(1), "claude-haiku-5-5", "")
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(2), res.Account.ID)
}

func TestStickyMagnetHealth_ReadErrorMeansMagnetOff(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.mem.healthErr = errors.New("redis down")
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(3), res.Account.ID, "健康未知不主动回流")
	require.False(t, f.mem.cooldown["s"])

	g := newMagnetFixture(t, map[string]int64{"s": 1})
	g.mem.healthErr = errors.New("redis down")
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	g.failoverFrom(t, gctx, 1)
	require.Equal(t, int64(2), g.mem.binding("s"), "读不到健康时不保留（等于关闭）")
}

func TestStickyMagnetHealth_CommitUnhealthyChangesNothing(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	unhealthy := StickyMagnetCommitUnhealthy
	f.mem.commitForce = &unhealthy
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(3), res.Account.ID, "提交时复核不健康：不回流，走原粘性")
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.False(t, AnthropicStickyMagnetReturnedFromContext(ctx), "不得留下回流计费标记")
}

func TestStickyMagnetHealth_FailureOnReturnTargetClearsIt(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	scope := f.scope(AnthropicStickyMagnetModeApply)
	ctx := f.healthCtx(scope)
	require.Equal(t, int64(1), f.selectAccount(t, ctx, "s", nil).Account.ID)
	require.Equal(t, int64(1), scope.returnedTarget())
	RecordStickyMagnetFailure(ctx, f.account(1), magnetModel, "s")
	require.Zero(t, scope.returnedTarget(), "回流目标失败后本请求不再沿用它")
}

func TestStickyMagnetHealth_IneligibleAccountsActAsOff(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	f.repo.accounts[0].Type = AccountTypeBedrock
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(2), f.mem.binding("s"), "Bedrock 原号不保留")

	g := newMagnetFixture(t, map[string]int64{"s": 3})
	g.repo.accounts[0].Type = AccountTypeBedrock
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	require.Equal(t, int64(2), g.selectAccount(t, gctx, "s", nil).Account.ID, "Bedrock 不作回流目标")

	RecordStickyMagnetFailure(gctx, g.account(1), magnetModel, "s")
	require.Zero(t, g.mem.writes, "不采集不适用账号")
}

func TestStickyMagnetHealth_CountTokensKeepsOldPreserve(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	scope := f.scope(AnthropicStickyMagnetModeApply)
	f.results(f.healthCtx(scope), 1, magnetModel, "fff")
	// count_tokens: scope only, no health marker.
	f.failoverFrom(t, f.ctx(scope), 1)
	require.Equal(t, int64(1), f.mem.binding("s"))
}

func TestStickyMagnetHealth_ObserveOnlyLogs(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeObserve))
	f.results(ctx, 1, magnetModel, "fff")
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(2), f.mem.binding("s"), "observe 写入直通")

	g := newMagnetFixture(t, map[string]int64{"s": 3})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeObserve))
	for i := 0; i < 3; i++ {
		RecordStickyMagnetFailure(gctx, g.account(1), magnetModel, "")
	}
	require.Equal(t, int64(3), g.selectAccount(t, gctx, "s", nil).Account.ID)
	require.False(t, g.mem.cooldown["s"])
	require.True(t, g.mem.logOnce["sticky_magnet_skiplog:18:s"], "observe 记录 would_skip_return")
}

func TestStickyMagnetHealth_AttemptNeedsEligibleAndSent(t *testing.T) {
	ctx, attempt := WithStickyMagnetAttempt(context.Background())
	require.False(t, attempt.Counts())
	MarkStickyMagnetUpstreamEligible(ctx)
	require.False(t, attempt.Counts(), "本地发送前失败不计")
	MarkStickyMagnetUpstreamSent(ctx)
	require.True(t, attempt.Counts())
	require.True(t, attempt.CleanSuccess())
	observeStickyMagnetStreamData(ctx, `{"type":"message_delta"}`)
	require.True(t, attempt.CleanSuccess())
	observeStickyMagnetStreamData(ctx, `{"type":"error","error":{"type":"overloaded_error"}}`)
	require.False(t, attempt.CleanSuccess(), "透传流内 error 事件后不算成功")

	ctx2, attempt2 := WithStickyMagnetAttempt(context.Background())
	MarkStickyMagnetUpstreamEligible(ctx2)
	MarkStickyMagnetUpstreamSent(ctx2)
	observeStickyMagnetPassthroughEvent(ctx2, "event: error")
	require.False(t, attempt2.CleanSuccess())
}

// compareMem adds the inner compare-and-bind capability to magnetMem.
type compareMem struct {
	*magnetMem
	compareCalls int
}

func (c *compareMem) CompareAndBindSessionAccountID(_ context.Context, _ int64, session string, accountID int64, replaceable []int64, _ time.Duration) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compareCalls++
	cur, ok := c.bindings[session]
	if !ok || cur == accountID || containsInt64(replaceable, cur) {
		c.bindings[session] = accountID
		return true, nil
	}
	return false, nil
}

func newCompareFixture(t *testing.T, bindings map[string]int64) (*magnetFixture, *compareMem) {
	f := newMagnetFixture(t, bindings)
	cm := &compareMem{magnetMem: f.mem}
	f.svc.cache = wrapGatewayCacheWithStickyMagnet(cm)
	return f, cm
}

func TestStickyMagnetHealth_WrapperKeepsCompareCapability(t *testing.T) {
	f, cm := newCompareFixture(t, map[string]int64{"s": 7})
	_, ok := f.svc.cache.(GatewayStickySessionCompareCache)
	require.True(t, ok, "装饰器必须保留比较写能力，否则 BindStickySessionUnlessRebound 退化为普通写")

	// 无作用域：委托内层，第三方绑定不被覆盖。
	require.NoError(t, f.svc.BindStickySessionUnlessRebound(context.Background(), &f.gid, "s", 2, []int64{1}))
	require.Equal(t, int64(7), f.mem.binding("s"))
	require.Equal(t, 1, cm.compareCalls)
}

func TestStickyMagnetHealth_CompareBindApply(t *testing.T) {
	// 第三方绑定：不动、不续期。
	f, cm := newCompareFixture(t, map[string]int64{"s": 3})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	require.NoError(t, f.svc.BindStickySessionUnlessRebound(ctx, &f.gid, "s", 2, []int64{1}))
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.Zero(t, f.mem.expires["s:3"])
	require.Zero(t, cm.compareCalls)

	// 可替换且健康的原号：保留并续期。
	g, _ := newCompareFixture(t, map[string]int64{"s": 1})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	require.NoError(t, g.svc.BindStickySessionUnlessRebound(gctx, &g.gid, "s", 2, []int64{1}))
	require.Equal(t, int64(1), g.mem.binding("s"))
	require.Positive(t, g.mem.expires["s:1"])

	// 可替换但会话在它上面失败占多数：改绑。
	h, _ := newCompareFixture(t, map[string]int64{"s": 1})
	hctx := h.healthCtx(h.scope(AnthropicStickyMagnetModeApply))
	h.results(hctx, 1, magnetModel, "fff")
	require.NoError(t, h.svc.BindStickySessionUnlessRebound(hctx, &h.gid, "s", 2, []int64{1}))
	require.Equal(t, int64(2), h.mem.binding("s"))

	// 缺键：写入；同值：只续期。
	k, _ := newCompareFixture(t, nil)
	kctx := k.healthCtx(k.scope(AnthropicStickyMagnetModeApply))
	require.NoError(t, k.svc.BindStickySessionUnlessRebound(kctx, &k.gid, "s", 2, nil))
	require.Equal(t, int64(2), k.mem.binding("s"))
	require.NoError(t, k.svc.BindStickySessionUnlessRebound(kctx, &k.gid, "s", 2, nil))
	require.Positive(t, k.mem.expires["s:2"])
}

func TestStickyMagnetHealth_StandardStreamErrorFrameIsNoCleanSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(upstream string) (*StickyMagnetAttempt, error) {
		ctx, attempt := WithStickyMagnetAttempt(magnetScanCtx())
		MarkStickyMagnetUpstreamEligible(ctx)
		MarkStickyMagnetUpstreamSent(ctx)
		svc := newMinimalGatewayService()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(upstream))}
		_, err := svc.handleStreamingResponse(ctx, resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
		return attempt, err
	}
	attempt, err := run(sseMessageStartFrame + "data: " + sseDataOnlyConcurrencyError + "\n\n" + "data: [DONE]\n\n")
	require.NoError(t, err, "该序列在现有流程里以 nil 错误结束")
	require.False(t, attempt.CleanSuccess(), "流内 error 帧后的 [DONE] 不得算成功")

	attempt, err = run(sseMessageStartFrame + "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	require.NoError(t, err)
	require.True(t, attempt.CleanSuccess())
}

func TestStickyMagnetHealth_PassthroughMultiLineErrorFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(upstream string) *StickyMagnetAttempt {
		ctx, attempt := WithStickyMagnetAttempt(magnetScanCtx())
		MarkStickyMagnetUpstreamEligible(ctx)
		MarkStickyMagnetUpstreamSent(ctx)
		svc := newMinimalGatewayService()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(upstream))}
		_, _ = svc.handleStreamingResponseAnthropicAPIKeyPassthrough(ctx, resp, c, &Account{ID: 1}, time.Now(), "model")
		return attempt
	}
	require.False(t, run("data: {\ndata: \"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\ndata: [DONE]\n\n").CleanSuccess(), "多行 data 组成的错误帧不得算成功")
	require.False(t, run("data: {\n \ndata: \"type\":\"error\"}\n\ndata: [DONE]\n\n").CleanSuccess(), "只含空格的行不是事件边界")
	require.True(t, run("data: {\"type\":\"message_start\"}\n\ndata: {\"type\":\"message_stop\"}\n\n").CleanSuccess())
	// 正常事件里某一行恰好是嵌套的 {"type":"error"}：按整帧顶层 type 判断，不误判。
	nested := "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"input\":\ndata: {\"type\":\"error\"}}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"
	require.True(t, run(nested).CleanSuccess(), "嵌套 type:error 不是上游错误")
	// 超过扫描上限：从保留的前缀读顶层 type。
	pad := strings.Repeat("x", stickyMagnetSSEScanLimit)
	stop := "data: {\"type\":\"message_stop\"}\n\n"
	require.False(t, run("data: {\"type\":\"error\",\"pad\":\""+pad+"\"}\n\n"+stop).CleanSuccess(), "超限错误帧不得算成功")
	require.True(t, run("data: {\"type\":\"content_block_delta\",\"pad\":\""+pad+"\"}\n\n"+stop).CleanSuccess(), "超限正常帧照常成功")
	require.False(t, run("data: {\"pad\":\""+pad+"\",\"type\":\"content_block_delta\"}\n\n"+stop).CleanSuccess(), "前缀里读不到 type：未知，不算成功")
}

func magnetScanCtx() context.Context {
	return WithAnthropicStickyMagnetHealth(context.Background(), &AnthropicStickyMagnetHealth{GroupID: 18})
}

func TestStickyMagnetHealth_ScannerOffOutsideMagnet(t *testing.T) {
	ctx, _ := WithStickyMagnetAttempt(context.Background())
	require.Nil(t, newStickyMagnetSSEErrorScanner(ctx), "磁性未开启的流不做任何拼接")
	require.Nil(t, newStickyMagnetSSEErrorScanner(magnetScanCtx()), "没有尝试记录时也不拼接")
	var nilScanner *stickyMagnetSSEErrorScanner
	nilScanner.line("data: x") // no panic
}

func TestStickyMagnetHealth_StandardStreamMultiLineErrorFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, attempt := WithStickyMagnetAttempt(magnetScanCtx())
	MarkStickyMagnetUpstreamEligible(ctx)
	MarkStickyMagnetUpstreamSent(ctx)
	svc := newMinimalGatewayService()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	upstream := sseMessageStartFrame + "data: {\ndata: \"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\ndata: [DONE]\n\n"
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(upstream))}
	_, _ = svc.handleStreamingResponse(ctx, resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	require.False(t, attempt.CleanSuccess(), "标准流多行错误帧不得算成功")

	ctx2, attempt2 := WithStickyMagnetAttempt(magnetScanCtx())
	MarkStickyMagnetUpstreamEligible(ctx2)
	MarkStickyMagnetUpstreamSent(ctx2)
	big := sseMessageStartFrame + "data: {\"type\":\"error\",\"pad\":\"" + strings.Repeat("x", stickyMagnetSSEScanLimit) + "\"}\n\ndata: [DONE]\n\n"
	resp2 := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(big))}
	_, _ = svc.handleStreamingResponse(ctx2, resp2, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	require.False(t, attempt2.CleanSuccess(), "标准流超限错误帧不得算成功")
}

func TestStickyMagnetHealth_ResendResetsSentMark(t *testing.T) {
	ctx, attempt := WithStickyMagnetAttempt(context.Background())
	MarkStickyMagnetUpstreamEligible(ctx)
	MarkStickyMagnetUpstreamSent(ctx)
	require.True(t, attempt.Counts())
	BeginStickyMagnetUpstreamSend(ctx) // 内部重发，本地拿客户端失败
	require.False(t, attempt.Counts(), "重发未真正发出时不得沿用上一次的已发出标记")
}

func TestStickyMagnetHealth_MessagesScopeAlwaysWithHealth(t *testing.T) {
	svc := NewAnthropicStickyMagnetService(newFailoverSettingRepo(), newMagnetMem(nil), nil)
	_, err := svc.UpdateConfig(context.Background(), AnthropicStickyMagnetConfig{Groups: []AnthropicStickyMagnetGroupRule{{GroupID: 18, Mode: "apply", UserIDs: []int64{148}}}})
	require.NoError(t, err)
	gid := int64(18)
	resolve := func(context.Context, *int64) *Group { return &Group{ID: 18, Platform: PlatformAnthropic} }
	scope, health := svc.MessagesScopeFor(context.Background(), &gid, PlatformAnthropic, 148, resolve, nil)
	require.NotNil(t, scope)
	require.NotNil(t, health)
	scope, health = svc.MessagesScopeFor(context.Background(), &gid, PlatformAnthropic, 2, resolve, nil)
	require.Nil(t, scope, "名单外无作用域")
	require.NotNil(t, health, "名单外仍采集账号信号")
	calls := 0
	flaky := func(context.Context, *int64) *Group {
		calls++
		if calls == 1 {
			return nil
		}
		return &Group{ID: 18, Platform: PlatformAnthropic}
	}
	scope, health = svc.MessagesScopeFor(context.Background(), &gid, PlatformAnthropic, 148, flaky, nil)
	require.Nil(t, scope)
	require.Nil(t, health)
	require.Equal(t, 1, calls, "只解析一次分组")
}

func TestStickyMagnetHealth_CountTokensKeepsIneligibleBinding(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	f.repo.accounts[0].Type = AccountTypeBedrock
	f.failoverFrom(t, f.ctx(f.scope(AnthropicStickyMagnetModeApply)), 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "count_tokens（无 health）保持原有保留行为")
}

func TestStickyMagnetHealth_ScannerAllocationBounded(t *testing.T) {
	ctx, _ := WithStickyMagnetAttempt(magnetScanCtx())
	big := "data: " + strings.Repeat("x", 8<<20)
	var ms1, ms2 runtime.MemStats
	runtime.ReadMemStats(&ms1)
	s := newStickyMagnetSSEErrorScanner(ctx)
	s.line("data: {\"type\":")
	s.line(big)
	s.line("")
	runtime.ReadMemStats(&ms2)
	require.Less(t, ms2.TotalAlloc-ms1.TotalAlloc, uint64(1<<20), "续行很大时扫描只保留有界前缀，不复制整行")
}
