//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Account rule of the sticky magnet: an account whose recent results (all
// models, all magnet groups) are mostly failures is neither kept nor a return
// target, even when the deciding session has no history there (12-09 observe:
// 1209 0 successes still kept; 1158/1208 mostly failing still return targets).

const magnetHaiku = "claude-haiku-5-5"

// otherGroupCtx is a Messages request of another magnet group without a
// scope: it records account signals but no session results.
func (f *magnetFixture) otherGroupCtx(gid int64) context.Context {
	return WithAnthropicStickyMagnetHealth(context.Background(), &AnthropicStickyMagnetHealth{GroupID: gid, svc: &AnthropicStickyMagnetService{store: f.mem}})
}

// accountResults records outcomes on account from requests without a session.
func (f *magnetFixture) accountResults(ctx context.Context, accountID int64, model, seq string) {
	for _, r := range seq {
		if r == 'f' {
			RecordStickyMagnetFailure(ctx, f.account(accountID), model, "")
		} else {
			RecordStickyMagnetSuccess(ctx, f.account(accountID), model, "")
		}
	}
}

// captureMagnetLogs collects the gateway.sticky_magnet records logged while
// fn runs.
func captureMagnetLogs(t *testing.T, fn func()) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)
	fn()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		if rec["msg"] == "gateway.sticky_magnet" {
			out = append(out, rec)
		}
	}
	return out
}

func magnetEvents(recs []map[string]any, event string) []map[string]any {
	var out []map[string]any
	for _, r := range recs {
		if r["event"] == event {
			out = append(out, r)
		}
	}
	return out
}

func TestStickyMagnetAccountRule_Tripped(t *testing.T) {
	cases := []struct {
		f, s    int
		tripped bool
	}{
		{9, 0, false}, // 样本不足 10
		{10, 0, true},
		{9, 3, true},  // 恰好 75%
		{9, 4, false}, // 69%
		{30, 10, true},
		{29, 11, false},
	}
	for _, c := range cases {
		got := StickyMagnetHealthCounts{AccountFailures: c.f, AccountSuccesses: c.s}.accountTripped()
		require.Equal(t, c.tripped, got, "%d 败 %d 成", c.f, c.s)
	}
}

// 场景 1：1209 全败、会话是新的（会话级凑不够），账号窗口单独命中即不保留。
func TestStickyMagnetAccountRule_FailingAccountNotPreservedForNewSession(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.accountResults(ctx, 1, magnetHaiku, strings.Repeat("f", 9))
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "9 次样本不足，仍保留")

	g := newMagnetFixture(t, map[string]int64{"s": 1})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	g.accountResults(gctx, 1, magnetHaiku, strings.Repeat("f", 10))
	var recs []map[string]any
	recs = captureMagnetLogs(t, func() { g.failoverFrom(t, gctx, 1) })
	require.Equal(t, int64(2), g.mem.binding("s"), "账号整体失败占比达阈值：不保留，按原逻辑改绑")
	skips := magnetEvents(recs, "skip_preserve")
	require.Len(t, skips, 1)
	require.Equal(t, "account", skips[0]["tripped"])
	require.EqualValues(t, 10, skips[0]["account_failures"])
}

func TestStickyMagnetAccountRule_ObserveLogsSkipAndKeptCounts(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeObserve))
	f.accountResults(ctx, 1, magnetModel, strings.Repeat("f", 10))
	recs := captureMagnetLogs(t, func() { f.failoverFrom(t, ctx, 1) })
	skips := magnetEvents(recs, "would_skip_preserve")
	require.Len(t, skips, 1)
	require.Equal(t, "account", skips[0]["tripped"])
	require.Empty(t, magnetEvents(recs, "would_preserve"))

	g := newMagnetFixture(t, map[string]int64{"s": 1})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeObserve))
	g.accountResults(gctx, 1, magnetModel, "fs")
	recs = captureMagnetLogs(t, func() { g.failoverFrom(t, gctx, 1) })
	kept := magnetEvents(recs, "would_preserve")
	require.Len(t, kept, 1)
	require.Equal(t, true, kept[0]["health_checked"])
	require.EqualValues(t, 1, kept[0]["account_failures"])
	require.EqualValues(t, 1, kept[0]["account_successes"])
}

// 场景 3：1158 只对 haiku 失败、主模型大量成功——账号窗口 <75%，本会话未命中 D11 时仍保留；
// 对照：账号窗口健康但本会话在该号只有 3 条且全败（D11 命中）→ 不保留。
func TestStickyMagnetAccountRule_HaikuOnlyFailuresKeepBinding(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.accountResults(ctx, 1, magnetHaiku, strings.Repeat("f", 8))
	f.accountResults(ctx, 1, magnetModel, strings.Repeat("s", 12))
	f.results(ctx, 1, magnetHaiku, "f")
	f.results(ctx, 1, magnetModel, "s")
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "账号失败 9/22 < 75%，会话未命中：保留")

	g := newMagnetFixture(t, map[string]int64{"s": 1})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	g.accountResults(gctx, 1, magnetModel, strings.Repeat("s", 20))
	g.results(gctx, 1, magnetHaiku, "fff")
	g.failoverFrom(t, gctx, 1)
	require.Equal(t, int64(2), g.mem.binding("s"), "账号健康但会话命中 D11：不保留")
}

// 场景 2：多败偶成（零星成功清零了模型连败）的目标不再作为回流目标；恰好 75% 命中。
func TestStickyMagnetAccountRule_FlakyTargetIsNoReturnTarget(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.accountResults(ctx, 1, magnetModel, "fffsfffsfffs") // 9 败 3 成 = 75%，连败已清零
	var res *AccountSelectionResult
	recs := captureMagnetLogs(t, func() { res = f.selectAccount(t, ctx, "s", nil) })
	require.Equal(t, int64(2), res.Account.ID, "跳过高失败率的账号 1，回流到健康的账号 2")
	require.Equal(t, int64(2), f.mem.binding("s"))
	skips := magnetEvents(recs, "skip_return")
	require.Len(t, skips, 1)
	require.EqualValues(t, 1, skips[0]["account"])
	require.Equal(t, "account", skips[0]["tripped"])
	returns := magnetEvents(recs, "return")
	require.Len(t, returns, 1)
	require.EqualValues(t, 0, returns[0]["to_account_failures"])

	// 再成功一次降到 9/13 < 75%：恢复回流资格。
	g := newMagnetFixture(t, map[string]int64{"s": 3})
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	g.accountResults(gctx, 1, magnetModel, "fffsfffsfffss")
	require.Equal(t, int64(1), g.selectAccount(t, gctx, "s", nil).Account.ID)
}

// 场景 4：恢复后成功稀释到 <75%，再次可保留。
func TestStickyMagnetAccountRule_RecoveryKeepsAgain(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.accountResults(ctx, 1, magnetModel, strings.Repeat("f", 10)+strings.Repeat("s", 4))
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "10/14 = 71% < 75%：保留")
}

func TestStickyMagnetAccountRule_OldAccountResultsLeaveTheWindow(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	old := time.Now().Add(-16 * time.Minute)
	for i := 0; i < 12; i++ {
		require.NoError(t, f.mem.RecordHealthFailure(ctx, StickyMagnetHealthEvent{AccountID: 1, Model: magnetModel, At: old, TTL: time.Hour, WindowSize: StickyMagnetSessionWindowSize, AccountWindowSize: StickyMagnetAccountWindowSize}))
	}
	f.failoverFrom(t, ctx, 1)
	require.Equal(t, int64(1), f.mem.binding("s"), "15 分钟前的账号结果不再计入")
}

// 场景 9：账号窗口来自无会话、两个分组、两个模型的请求，从新会话读取。
func TestStickyMagnetAccountRule_CrossGroupCrossModelWithoutSession(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	g18 := f.otherGroupCtx(f.gid)
	g50 := f.otherGroupCtx(50)
	f.accountResults(g18, 1, magnetModel, "fffff")
	f.accountResults(g50, 1, magnetHaiku, "ffff")
	f.accountResults(g18, 1, magnetHaiku, "ss")
	f.accountResults(g50, 1, magnetModel, "s") // 两个模型的连败都已清零

	counts, err := f.mem.ReadHealth(context.Background(), f.gid, "s", magnetModel, []int64{1}, time.Now().Add(-stickyMagnetHealthTTL))
	require.NoError(t, err)
	c := counts[1]
	require.Equal(t, 9, c.AccountFailures)
	require.Equal(t, 3, c.AccountSuccesses)
	require.Zero(t, c.SessionFailures+c.SessionSuccesses, "无会话的请求不写会话结果")
	require.Zero(t, c.ModelFailures)

	scope := f.scope(AnthropicStickyMagnetModeApply)
	ctx := f.healthCtx(scope)
	check := stickyMagnetPreserveAllowed(ctx, scope, f.gid, "s", 1)
	require.True(t, check.checked)
	require.False(t, check.allowed, "保留：账号窗口命中")

	r := newMagnetFixture(t, map[string]int64{"s": 3})
	r.mem.magnetHealthMem = f.mem.magnetHealthMem
	rctx := r.healthCtx(r.scope(AnthropicStickyMagnetModeApply))
	require.Equal(t, int64(2), r.selectAccount(t, rctx, "s", nil).Account.ID, "回流过滤：账号窗口命中")
	require.True(t, r.mem.unhealthy(r.gid, "s", 1, stickyMagnetHealthCheck(magnetModel, time.Now())), "CommitReturn 复核：账号窗口命中")

	f.accountResults(g50, 1, magnetModel, "s") // 9/13 < 75%
	check = stickyMagnetPreserveAllowed(ctx, scope, f.gid, "s", 1)
	require.True(t, check.allowed)
	require.False(t, r.mem.unhealthy(r.gid, "s", 1, stickyMagnetHealthCheck(magnetModel, time.Now())))
}

// 场景 8：CommitReturn 旧字段构造（账号窗口字段零值）不做账号复核。
func TestStickyMagnetAccountRule_CheckWithoutAccountFieldsSkipsIt(t *testing.T) {
	f := newMagnetFixture(t, nil)
	f.accountResults(f.otherGroupCtx(f.gid), 1, magnetModel, strings.Repeat("f", 10)+"s")
	legacy := StickyMagnetHealthCheck{Model: magnetModel, WindowStart: time.Now().Add(-time.Hour), ModelFailThreshold: 3, SessionWindowSize: 6, SessionFailMin: 3}
	require.False(t, f.mem.unhealthy(f.gid, "s", 1, legacy))
	require.True(t, f.mem.unhealthy(f.gid, "s", 1, stickyMagnetHealthCheck(magnetModel, time.Now())))
}

// 场景 7：apply 的转发后比较写（bind 路径），仅账号窗口命中时改绑。
func TestStickyMagnetAccountRule_CompareBindLeavesFailingAccount(t *testing.T) {
	f, _ := newCompareFixture(t, map[string]int64{"s": 1})
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	f.accountResults(ctx, 1, magnetHaiku, strings.Repeat("f", 10))
	require.NoError(t, f.svc.BindStickySessionUnlessRebound(ctx, &f.gid, "s", 2, []int64{1}))
	require.Equal(t, int64(2), f.mem.binding("s"))
}

// 场景 6：回流批量读失败——不回流；去重写入也失败时按请求去重，两次选号只记一条。
func TestStickyMagnetAccountRule_ReturnReadErrorLoggedOncePerRequest(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.mem.healthErr = errors.New("redis down")
	f.mem.logErr = errors.New("redis down")
	ctx := WithStickyMagnetRequestMarks(f.healthCtx(f.scope(AnthropicStickyMagnetModeObserve)))
	recs := captureMagnetLogs(t, func() {
		require.Equal(t, int64(3), f.selectAccount(t, ctx, "s", nil).Account.ID)
		require.Equal(t, int64(3), f.selectAccount(t, ctx, "s", nil).Account.ID)
	})
	errs := magnetEvents(recs, "would_skip_return")
	require.Len(t, errs, 1)
	require.Equal(t, "read_error", errs[0]["tripped"])
	require.EqualValues(t, 0, errs[0]["account"])
	require.Empty(t, magnetEvents(recs, "would_return"))

	// 去重键可用时按会话去重。
	g := newMagnetFixture(t, map[string]int64{"s": 3})
	g.mem.healthErr = errors.New("redis down")
	gctx := g.healthCtx(g.scope(AnthropicStickyMagnetModeApply))
	recs = captureMagnetLogs(t, func() {
		g.selectAccount(t, gctx, "s", nil)
		g.selectAccount(t, gctx, "s", nil)
	})
	require.Len(t, magnetEvents(recs, "skip_return"), 1)
	require.False(t, g.mem.cooldown["s"])
}

func TestStickyMagnetAccountRule_PreserveReadErrorLogged(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	f.mem.healthErr = errors.New("redis down")
	ctx := f.healthCtx(f.scope(AnthropicStickyMagnetModeApply))
	recs := captureMagnetLogs(t, func() { f.failoverFrom(t, ctx, 1) })
	skips := magnetEvents(recs, "skip_preserve")
	require.Len(t, skips, 1)
	require.Equal(t, "read_error", skips[0]["tripped"])
}

func TestStickyMagnetAccountRule_CountTokensKeptLogSaysUnchecked(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	scope := f.scope(AnthropicStickyMagnetModeObserve)
	recs := captureMagnetLogs(t, func() { f.failoverFrom(t, f.ctx(scope), 1) })
	kept := magnetEvents(recs, "would_preserve")
	require.Len(t, kept, 1)
	require.Equal(t, false, kept[0]["health_checked"])
}
