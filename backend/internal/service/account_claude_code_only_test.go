//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func ccOnlyExtra() map[string]any { return map[string]any{AccountExtraClaudeCodeOnly: true} }

// 夹具账号优先级 1 < 2 < 3；账号 1 打开「仅限 Claude Code」。
func newClaudeCodeOnlyFixture(t *testing.T, bindings map[string]int64) *magnetFixture {
	t.Helper()
	f := newMagnetFixture(t, bindings)
	f.repo.accounts[0].Extra = ccOnlyExtra()
	return f
}

func TestAccountIsClaudeCodeOnly(t *testing.T) {
	require.False(t, (*Account)(nil).IsClaudeCodeOnly())
	require.False(t, (&Account{Platform: PlatformAnthropic}).IsClaudeCodeOnly())
	require.False(t, (&Account{Platform: PlatformAnthropic, Extra: map[string]any{AccountExtraClaudeCodeOnly: false}}).IsClaudeCodeOnly())
	require.False(t, (&Account{Platform: PlatformAntigravity, Extra: ccOnlyExtra()}).IsClaudeCodeOnly())
	for _, typ := range []string{AccountTypeAPIKey, AccountTypeOAuth, AccountTypeSetupToken} {
		require.True(t, (&Account{Platform: PlatformAnthropic, Type: typ, Extra: ccOnlyExtra()}).IsClaudeCodeOnly())
	}

	acc := &Account{Platform: PlatformAnthropic, Extra: ccOnlyExtra()}
	require.True(t, claudeCodeOnlyBlocks(context.Background(), acc), "没有标识视为非客户端")
	require.True(t, claudeCodeOnlyBlocks(SetClaudeCodeClient(context.Background(), false), acc))
	require.False(t, claudeCodeOnlyBlocks(SetClaudeCodeClient(context.Background(), true), acc))
}

func TestClaudeCodeOnly_Selection(t *testing.T) {
	for _, loadBatch := range []bool{true, false} {
		f := newClaudeCodeOnlyFixture(t, map[string]int64{"bound": 1})
		f.svc.cfg.Gateway.Scheduling.LoadBatchEnabled = loadBatch

		other := f.ctx(nil)
		require.Equal(t, int64(2), f.selectAccount(t, other, "new", nil).Account.ID, "非客户端跳过受限账号")
		require.Equal(t, int64(2), f.selectAccount(t, other, "bound", nil).Account.ID, "粘性绑在受限账号也跳过")
		require.Equal(t, int64(2), f.mem.binding("bound"), "改绑到实际接单的账号")

		cc := SetClaudeCodeClient(f.ctx(nil), true)
		require.Equal(t, int64(1), f.selectAccount(t, cc, "cc", nil).Account.ID, "客户端仍按优先级使用")
		require.Equal(t, int64(1), f.selectAccount(t, cc, "cc", nil).Account.ID)
		require.Equal(t, int64(1), f.mem.binding("cc"))
	}
}

func TestClaudeCodeOnly_WaitPlanClearsRestrictedBinding(t *testing.T) {
	f := newClaudeCodeOnlyFixture(t, map[string]int64{"s": 1})
	f.conc.acquireResults = map[int64]bool{1: false, 2: false, 3: false}
	res := f.selectAccount(t, f.ctx(nil), "s", nil)
	require.NotNil(t, res.WaitPlan)
	require.Equal(t, int64(2), res.Account.ID, "排队也不会排到受限账号")
	require.Zero(t, f.mem.binding("s"), "排队时旧绑定也已清除")
}

func TestClaudeCodeOnly_SwitchOffKeepsBehaviour(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"bound": 1})
	require.Equal(t, int64(1), f.selectAccount(t, f.ctx(nil), "new", nil).Account.ID)
	require.Equal(t, int64(1), f.selectAccount(t, f.ctx(nil), "bound", nil).Account.ID)
	require.Zero(t, f.mem.rawDels)
}

func TestClaudeCodeOnly_LegacySelectors(t *testing.T) {
	f := newClaudeCodeOnlyFixture(t, map[string]int64{"single": 1, "mixed": 1})
	ctx := f.ctx(nil)

	acc, err := f.svc.selectAccountForModelWithPlatform(ctx, &f.gid, "single", magnetModel, nil, PlatformAnthropic)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID)
	require.Equal(t, int64(2), f.mem.binding("single"))

	acc, err = f.svc.selectAccountWithMixedScheduling(ctx, &f.gid, "mixed", magnetModel, nil, PlatformAnthropic)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID)
	require.Equal(t, int64(2), f.mem.binding("mixed"))
}

func TestClaudeCodeOnly_ModelRouting(t *testing.T) {
	f := newClaudeCodeOnlyFixture(t, map[string]int64{"s": 1})
	f.group.ModelRoutingEnabled = true
	f.group.ModelRouting = map[string][]int64{magnetModel: {1, 3}}
	require.Equal(t, int64(3), f.selectAccount(t, f.ctx(nil), "s", nil).Account.ID, "路由名单内同样跳过")
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.Equal(t, int64(1), f.selectAccount(t, SetClaudeCodeClient(f.ctx(nil), true), "cc", nil).Account.ID)
}

func TestClaudeCodeOnly_StickyMagnetNeitherReturnsNorPreserves(t *testing.T) {
	f := newClaudeCodeOnlyFixture(t, map[string]int64{"up": 3, "bound": 1, "cc": 3})
	require.Equal(t, int64(2), f.selectAccount(t, f.ctx(f.scope(AnthropicStickyMagnetModeApply)), "up", nil).Account.ID, "回流只能到不受限的更优号")

	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	require.Equal(t, int64(2), f.selectAccount(t, ctx, "bound", nil).Account.ID)
	require.Equal(t, int64(2), f.mem.binding("bound"), "受限账号的绑定不被回流保护")

	// count_tokens 走旧路径：没有选号观察值，按账号可用性判断。
	f.mem.bindings["count"] = 1
	acc, err := f.svc.SelectAccountForModel(f.ctx(f.scope(AnthropicStickyMagnetModeApply)), &f.gid, "count", magnetModel)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID)
	require.Equal(t, int64(2), f.mem.binding("count"))

	cc := SetClaudeCodeClient(f.ctx(f.scope(AnthropicStickyMagnetModeApply)), true)
	require.Equal(t, int64(1), f.selectAccount(t, cc, "cc", nil).Account.ID, "客户端照常回流")
}

func TestClaudeCodeOnly_OnlyRestrictedAccountLeft(t *testing.T) {
	f := newClaudeCodeOnlyFixture(t, nil)
	excluded := map[int64]struct{}{2: {}, 3: {}}
	_, err := f.svc.SelectAccountWithLoadAwareness(f.ctx(nil), &f.gid, "", magnetModel, excluded, "", 148)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)

	_, err = f.svc.selectAccountForModelWithPlatform(f.ctx(nil), &f.gid, "", magnetModel, excluded, PlatformAnthropic)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorContains(t, err, "client_restricted=1")
	require.ErrorContains(t, err, "model_rate_limited=0")
}

func TestClaudeCodeOnly_DropBinding(t *testing.T) {
	f := newClaudeCodeOnlyFixture(t, map[string]int64{"s": 1, "open": 2})
	ctx := context.Background()
	drop := func(ctx context.Context, platform, session string, bound int64) int64 {
		return f.svc.DropClaudeCodeOnlySessionBinding(ctx, platform, &f.gid, session, bound)
	}

	require.Equal(t, int64(1), drop(SetClaudeCodeClient(ctx, true), PlatformAnthropic, "s", 1), "客户端不动")
	require.Equal(t, int64(1), drop(ctx, PlatformGemini, "s", 1), "其他平台不动")
	require.Equal(t, int64(2), drop(ctx, PlatformAnthropic, "open", 2), "未受限不动")
	require.Equal(t, int64(99), drop(ctx, PlatformAnthropic, "s", 99), "读不到账号不动")
	require.Equal(t, int64(1), f.mem.binding("s"))

	require.Zero(t, drop(ctx, PlatformAnthropic, "s", 1))
	require.Zero(t, f.mem.binding("s"))

	// 读到受限账号之后，别的请求已改绑到 2：不能误删。
	f.mem.bindings["s"] = 2
	require.Zero(t, drop(ctx, PlatformAnthropic, "s", 1))
	require.Equal(t, int64(2), f.mem.binding("s"))
}
