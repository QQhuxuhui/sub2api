//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// magnetMem is one in-memory state behind both the sticky cache and the
// magnet store, like the real Redis keys.
type magnetMem struct {
	*mockGatewayCacheForPlatform
	*magnetHealthMem

	mu        sync.Mutex
	bindings  map[string]int64
	cooldown  map[string]bool
	observed  map[string]bool
	expires   map[string]int // successful compare-and-expire per binding value "session:value"
	rawSets   int            // unconditional Set calls that reached the inner cache
	rawDels   int
	rawExpire int

	getErr      error
	commitErr   error
	commitForce *StickyMagnetCommitResult
}

func newMagnetMem(bindings map[string]int64) *magnetMem {
	if bindings == nil {
		bindings = map[string]int64{}
	}
	return &magnetMem{
		mockGatewayCacheForPlatform: &mockGatewayCacheForPlatform{},
		magnetHealthMem:             newMagnetHealthMem(),
		bindings:                    bindings,
		cooldown:                    map[string]bool{},
		observed:                    map[string]bool{},
		expires:                     map[string]int{},
	}
}

func (m *magnetMem) binding(session string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bindings[session]
}

// GatewayCache sticky methods.
func (m *magnetMem) GetSessionAccountID(_ context.Context, _ int64, session string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return 0, m.getErr
	}
	id, ok := m.bindings[session]
	if !ok {
		return 0, ErrStickySessionNotFound
	}
	return id, nil
}

func (m *magnetMem) SetSessionAccountID(_ context.Context, _ int64, session string, accountID int64, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rawSets++
	m.bindings[session] = accountID
	return nil
}

func (m *magnetMem) RefreshSessionTTL(_ context.Context, _ int64, _ string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rawExpire++
	return nil
}

func (m *magnetMem) DeleteSessionAccountID(_ context.Context, _ int64, session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rawDels++
	delete(m.bindings, session)
	return nil
}

// AnthropicStickyMagnetStore.
func (m *magnetMem) CompareAndSetSticky(_ context.Context, _ int64, session string, old, newID int64, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.bindings[session]
	if (old == 0 && ok) || (old != 0 && cur != old) {
		return false, nil
	}
	m.bindings[session] = newID
	return true, nil
}

func (m *magnetMem) CompareAndExpireSticky(_ context.Context, _ int64, session string, value int64, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bindings[session] != value {
		return false, nil
	}
	m.expires[fmt.Sprintf("%s:%d", session, value)]++
	return true, nil
}

func (m *magnetMem) CompareAndDeleteSticky(_ context.Context, _ int64, session string, value int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bindings[session] != value {
		return false, nil
	}
	delete(m.bindings, session)
	return true, nil
}

func (m *magnetMem) InReturnCooldown(_ context.Context, _ int64, session string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cooldown[session], nil
}

func (m *magnetMem) MarkReturnObserved(_ context.Context, _ int64, session string, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.observed[session] {
		return false, nil
	}
	m.observed[session] = true
	return true, nil
}

func (m *magnetMem) CommitReturn(_ context.Context, groupID int64, session string, expectedOld, newID int64, _ time.Duration, _ time.Duration, health StickyMagnetHealthCheck) (StickyMagnetCommitResult, error) {
	if m.unhealthy(groupID, session, newID, health) {
		return StickyMagnetCommitUnhealthy, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.commitErr != nil {
		return StickyMagnetCommitConflict, m.commitErr
	}
	if m.commitForce != nil {
		return *m.commitForce, nil
	}
	cur := m.bindings[session]
	if cur == newID {
		return StickyMagnetCommitAlready, nil
	}
	if m.cooldown[session] {
		return StickyMagnetCommitCooldown, nil
	}
	if cur != expectedOld {
		return StickyMagnetCommitConflict, nil
	}
	m.bindings[session] = newID
	m.cooldown[session] = true
	return StickyMagnetCommitOK, nil
}

const magnetGroupID = int64(18)
const magnetModel = "claude-opus-5-5"

type magnetFixture struct {
	svc   *GatewayService
	mem   *magnetMem
	conc  *mockConcurrencyCache
	repo  *mockAccountRepoForPlatform
	group *Group
	gid   int64
}

// Accounts: 1 priority 2 (cheap), 2 priority 9, 3 priority 20 (expensive).
func newMagnetFixture(t *testing.T, bindings map[string]int64) *magnetFixture {
	t.Helper()
	gid := magnetGroupID
	mk := func(id int64, prio int) Account {
		return Account{
			ID: id, Platform: PlatformAnthropic, Priority: prio, Status: StatusActive, Schedulable: true, Concurrency: 10,
			AccountGroups: []AccountGroup{{AccountID: id, GroupID: gid}},
		}
	}
	repo := &mockAccountRepoForPlatform{accounts: []Account{mk(1, 2), mk(2, 9), mk(3, 20)}, accountsByID: map[int64]*Account{}}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	group := &Group{ID: gid, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true}
	cfg := testConfig()
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	mem := newMagnetMem(bindings)
	conc := &mockConcurrencyCache{}
	svc := &GatewayService{
		accountRepo:        repo,
		groupRepo:          &mockGroupRepoForGateway{groups: map[int64]*Group{gid: group}},
		cache:              wrapGatewayCacheWithStickyMagnet(mem),
		cfg:                cfg,
		concurrencyService: NewConcurrencyService(conc),
	}
	return &magnetFixture{svc: svc, mem: mem, conc: conc, repo: repo, group: group, gid: gid}
}

func (f *magnetFixture) scope(mode string) *AnthropicStickyMagnetScope {
	return &AnthropicStickyMagnetScope{
		Mode: mode, GroupID: f.gid, UserID: 148, Cooldown: 10 * time.Minute, Threshold: 100,
		svc:    &AnthropicStickyMagnetService{store: f.mem},
		lookup: f.svc.AnthropicStickyMagnetAccountUsable,
	}
}

func (f *magnetFixture) ctx(scope *AnthropicStickyMagnetScope) context.Context {
	ctx := context.WithValue(context.Background(), ctxkey.Group, f.group)
	return WithAnthropicStickyMagnetScope(ctx, scope)
}

func (f *magnetFixture) selectAccount(t *testing.T, ctx context.Context, session string, excluded map[int64]struct{}) *AccountSelectionResult {
	t.Helper()
	res, err := f.svc.SelectAccountWithLoadAwareness(ctx, &f.gid, session, magnetModel, excluded, "", 148)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.NotNil(t, res.Account)
	return res
}

func TestStickyMagnet_ReturnMovesSessionToHigherPriority(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	scope := f.scope(AnthropicStickyMagnetModeApply)
	ctx := f.ctx(scope)

	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(1), res.Account.ID, "低优先级粘性应回流到最高优先级可用号")
	require.Equal(t, int64(1), f.mem.binding("s"))
	require.True(t, f.mem.cooldown["s"], "回流后应进入冷却")
	require.True(t, AnthropicStickyMagnetReturnedFromContext(ctx), "回流请求应带计费标记")
}

func TestStickyMagnet_CooldownKeepsSticky(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.mem.cooldown["s"] = true
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))

	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(3), res.Account.ID)
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.False(t, AnthropicStickyMagnetReturnedFromContext(ctx))
}

func TestStickyMagnet_NoReturnWhenBetterAccountsFullOrBelowThreshold(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.conc.loadMap = map[int64]*AccountLoadInfo{1: {AccountID: 1, LoadRate: 100}, 2: {AccountID: 2, LoadRate: 60}}
	scope := f.scope(AnthropicStickyMagnetModeApply)
	scope.Threshold = 50
	res := f.selectAccount(t, f.ctx(scope), "s", nil)
	require.Equal(t, int64(3), res.Account.ID, "更优号负载不低于阈值时不回流")
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.False(t, f.mem.cooldown["s"])
}

func TestStickyMagnet_NoReturnWhenBetterAccountExcludedOrModelUnsupported(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	// 账号 2 不支持本模型，账号 1 被本请求排除。
	f.repo.accounts[1].Credentials = map[string]any{"model_mapping": map[string]any{"claude-haiku-5-5": "claude-haiku-5-5"}}
	res := f.selectAccount(t, f.ctx(f.scope(AnthropicStickyMagnetModeApply)), "s", map[int64]struct{}{1: {}})
	require.Equal(t, int64(3), res.Account.ID)
	require.Equal(t, int64(3), f.mem.binding("s"))
}

func TestStickyMagnet_PreserveWhenBoundAccountExcludedForThisRequest(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	res := f.selectAccount(t, ctx, "s", map[int64]struct{}{1: {}})
	require.Equal(t, int64(2), res.Account.ID, "原号被本请求排除时换到别的号")
	require.Equal(t, int64(1), f.mem.binding("s"), "原号仍可调度，绑定不应被改写")
	require.Zero(t, f.mem.rawSets, "apply 下不得有无条件写")

	// 处理器转发后的绑定写入同样被拦。
	require.NoError(t, f.svc.BindStickySession(ctx, &f.gid, "s", 2))
	require.Equal(t, int64(1), f.mem.binding("s"))
	require.Positive(t, f.mem.expires["s:1"], "保留时应续期原绑定")
}

func TestStickyMagnet_PreserveWhenBoundAccountLacksModel(t *testing.T) {
	// haiku 场景：原号不支持本次模型，本次落到别的号，会话仍绑原号。
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	f.repo.accounts[0].Credentials = map[string]any{"model_mapping": map[string]any{"claude-opus-5-5": "claude-opus-5-5"}}
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	res, err := f.svc.SelectAccountWithLoadAwareness(ctx, &f.gid, "s", "claude-haiku-5-5", nil, "", 148)
	require.NoError(t, err)
	require.NotEqual(t, int64(1), res.Account.ID)
	require.Equal(t, int64(1), f.mem.binding("s"))
}

func TestStickyMagnet_RebindWhenBoundAccountUnschedulable(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	f.repo.accounts[0].Schedulable = false
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(2), res.Account.ID)
	require.Equal(t, int64(2), f.mem.binding("s"), "原号不可调度时照常改绑")
}

func TestStickyMagnet_ObserveChangesNothingAndLogsOnce(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeObserve))
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(3), res.Account.ID)
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.True(t, f.mem.observed["s"], "observe 应记一次回流机会")
	require.False(t, f.mem.cooldown["s"])

	marked, _ := f.mem.MarkReturnObserved(context.Background(), f.gid, "s", time.Minute)
	require.False(t, marked, "同一冷却窗口内不重复记录")

	// observe 下保留判断不改变写入语义。
	ctx2 := f.ctx(f.scope(AnthropicStickyMagnetModeObserve))
	require.NoError(t, f.svc.BindStickySession(ctx2, &f.gid, "s", 2))
	require.Equal(t, int64(2), f.mem.binding("s"))
}

func TestStickyMagnet_CommitConflictOrErrorKeepsOriginalFlow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(m *magnetMem)
	}{
		{"conflict", func(m *magnetMem) { r := StickyMagnetCommitConflict; m.commitForce = &r }},
		{"cooldown", func(m *magnetMem) { r := StickyMagnetCommitCooldown; m.commitForce = &r }},
		{"error", func(m *magnetMem) { m.commitErr = errors.New("timeout") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMagnetFixture(t, map[string]int64{"s": 3})
			tc.setup(f.mem)
			ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
			res := f.selectAccount(t, ctx, "s", nil)
			require.Equal(t, int64(3), res.Account.ID, "提交失败时走原粘性")
			require.Equal(t, int64(3), f.mem.binding("s"))
			require.False(t, AnthropicStickyMagnetReturnedFromContext(ctx))
		})
	}
}

func TestStickyMagnet_CommitAlreadyUsesTarget(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	r := StickyMagnetCommitAlready
	f.mem.commitForce = &r
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	res := f.selectAccount(t, ctx, "s", nil)
	require.Equal(t, int64(1), res.Account.ID)
	require.True(t, AnthropicStickyMagnetReturnedFromContext(ctx))
}

func TestStickyMagnet_StaleWriteAfterReturnDoesNotRevert(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	// 请求 B 回流到 1。
	ctxB := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	require.Equal(t, int64(1), f.selectAccount(t, ctxB, "s", nil).Account.ID)
	// 请求 A 早先按旧号 3 选号，收尾时写 3：不得把绑定改回。
	scopeA := f.scope(AnthropicStickyMagnetModeApply)
	scopeA.setObservation(stickyMagnetObservation{set: true, groupID: f.gid, accountID: 3, usable: true, priority: 20})
	require.NoError(t, f.svc.BindStickySession(f.ctx(scopeA), &f.gid, "s", 3))
	require.Equal(t, int64(1), f.mem.binding("s"))
	// A 的续期也不得作用到新号。
	require.NoError(t, f.svc.cache.RefreshSessionTTL(f.ctx(scopeA), f.gid, "s", time.Hour))
	require.Zero(t, f.mem.expires["s:1"]-1, "只有回流后的保留续期，没有错号续期")
	require.Zero(t, f.mem.rawExpire)
}

func TestStickyMagnet_SameAccountRetryAfterReturnStaysOnTarget(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	scope := f.scope(AnthropicStickyMagnetModeApply)
	ctx := WithPrefetchedStickySession(f.ctx(scope), 3, f.gid, false)
	require.Equal(t, int64(1), f.selectAccount(t, ctx, "s", nil).Account.ID)
	// 同号重试：排除集合不变，预取仍是 3，应仍打 1。
	require.Equal(t, int64(1), f.selectAccount(t, ctx, "s", nil).Account.ID)
	// 1 被真正排除后换号，绑定仍为 1。
	res := f.selectAccount(t, ctx, "s", map[int64]struct{}{1: {}})
	require.NotEqual(t, int64(1), res.Account.ID)
	require.Equal(t, int64(1), f.mem.binding("s"))
}

func TestStickyMagnet_FirstBindAndReadErrors(t *testing.T) {
	f := newMagnetFixture(t, nil)
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	require.NoError(t, f.svc.BindStickySession(ctx, &f.gid, "new", 2))
	require.Equal(t, int64(2), f.mem.binding("new"), "首次绑定按“期望不存在”条件写入")

	f.mem.getErr = errors.New("redis down")
	require.NoError(t, f.svc.BindStickySession(ctx, &f.gid, "other", 3))
	require.NoError(t, f.svc.cache.DeleteSessionAccountID(ctx, f.gid, "new"))
	f.mem.getErr = nil
	require.Zero(t, f.mem.binding("other"), "读失败时跳过写入")
	require.Equal(t, int64(2), f.mem.binding("new"), "读失败时跳过删除")
	require.Zero(t, f.mem.rawSets+f.mem.rawDels, "不得回退为无条件操作")
}

func TestStickyMagnet_DeleteRules(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := f.ctx(f.scope(AnthropicStickyMagnetModeApply))
	require.NoError(t, f.svc.cache.DeleteSessionAccountID(ctx, f.gid, "s"))
	require.Equal(t, int64(1), f.mem.binding("s"), "原号仍可用时不删")

	f.repo.accounts[0].Schedulable = false
	require.NoError(t, f.svc.cache.DeleteSessionAccountID(ctx, f.gid, "s"))
	require.Zero(t, f.mem.binding("s"), "原号不可用时按期望值删除")
}

func TestStickyMagnet_OutsideScopePassesThrough(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	ctx := context.WithValue(context.Background(), ctxkey.Group, f.group)
	require.NoError(t, f.svc.BindStickySession(ctx, &f.gid, "s", 2))
	require.Equal(t, int64(2), f.mem.binding("s"))
	require.Equal(t, 1, f.mem.rawSets)

	// 其他分组的作用域不影响本组。
	other := f.scope(AnthropicStickyMagnetModeApply)
	other.GroupID = 99
	require.NoError(t, f.svc.BindStickySession(f.ctx(other), &f.gid, "s", 3))
	require.Equal(t, int64(3), f.mem.binding("s"))
}

func TestStickyMagnet_RoutedPathReturnsWithinRoutingList(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.group.ModelRoutingEnabled = true
	f.group.ModelRouting = map[string][]int64{magnetModel: {2, 3}}
	res := f.selectAccount(t, f.ctx(f.scope(AnthropicStickyMagnetModeApply)), "s", nil)
	require.Equal(t, int64(2), res.Account.ID, "只在路由名单内回流")
	require.Equal(t, int64(2), f.mem.binding("s"))
}

func TestStickyMagnet_TopPriorityStickyDoesNothing(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 1})
	res := f.selectAccount(t, f.ctx(f.scope(AnthropicStickyMagnetModeApply)), "s", nil)
	require.Equal(t, int64(1), res.Account.ID)
	require.False(t, f.mem.cooldown["s"])
}

func TestStickyMagnet_NonAnthropicGroupIgnored(t *testing.T) {
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	in := stickyMagnetReturnInput{groupID: &f.gid, group: &Group{ID: f.gid, Platform: PlatformGemini}, platform: PlatformAnthropic,
		sessionHash: "s", stickyAccountID: 3, accountByID: map[int64]*Account{3: &f.repo.accounts[2]}}
	require.Nil(t, f.svc.anthropicStickyMagnetTryReturn(f.ctx(f.scope(AnthropicStickyMagnetModeApply)), in))
}

func TestStickyMagnet_AccountUsableIsReadOnlyAndChecksGroup(t *testing.T) {
	f := newMagnetFixture(t, nil)
	usable, known := f.svc.AnthropicStickyMagnetAccountUsable(context.Background(), f.gid, 1)
	require.True(t, known)
	require.True(t, usable)

	usable, known = f.svc.AnthropicStickyMagnetAccountUsable(context.Background(), 99, 1)
	require.True(t, known)
	require.False(t, usable, "不在组内即不可用")

	_, known = f.svc.AnthropicStickyMagnetAccountUsable(context.Background(), f.gid, 404)
	require.False(t, known, "读取失败为未知")
}

func TestStickyMagnet_RecheckHydratedRejectsChangedAccount(t *testing.T) {
	f := newMagnetFixture(t, nil)
	sticky := &f.repo.accounts[2]
	in := &stickyMagnetReturnInput{groupID: &f.gid, platform: PlatformAnthropic, requestedModel: magnetModel}
	ok := f.svc.stickyMagnetRecheckHydrated(context.Background(), &f.repo.accounts[0], sticky, in)
	require.True(t, ok)

	worse := f.repo.accounts[0]
	worse.Priority = 30
	require.False(t, f.svc.stickyMagnetRecheckHydrated(context.Background(), &worse, sticky, in))
	stopped := f.repo.accounts[0]
	stopped.Schedulable = false
	require.False(t, f.svc.stickyMagnetRecheckHydrated(context.Background(), &stopped, sticky, in))
}

// TestStickyMagnetLayer2GatesMatchScheduler checks the copied layer 2 gates
// against the scheduler: an account each gate rejects is never chosen by
// layer 2 and is never a return candidate.
func TestStickyMagnetLayer2GatesMatchScheduler(t *testing.T) {
	cases := map[string]func(a *Account){
		"unschedulable":     func(a *Account) { a.Schedulable = false },
		"platform":          func(a *Account) { a.Platform = PlatformOpenAI },
		"model_unsupported": func(a *Account) { a.Credentials = map[string]any{"model_mapping": map[string]any{"x": "x"}} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMagnetFixture(t, nil)
			acc := f.repo.accounts[0]
			mutate(&acc)
			in := &stickyMagnetReturnInput{groupID: &f.gid, platform: PlatformAnthropic, requestedModel: magnetModel}
			require.False(t, f.svc.stickyMagnetLayer2Eligible(context.Background(), &acc, in))

			mutate(&f.repo.accounts[0])
			res, err := f.svc.SelectAccountWithLoadAwareness(context.WithValue(context.Background(), ctxkey.Group, f.group), &f.gid, "", magnetModel, nil, "", 0)
			require.NoError(t, err)
			require.NotEqual(t, int64(1), res.Account.ID, "layer2 也应拒绝该账号")
		})
	}
	f := newMagnetFixture(t, nil)
	in := &stickyMagnetReturnInput{groupID: &f.gid, platform: PlatformAnthropic, requestedModel: magnetModel}
	require.True(t, f.svc.stickyMagnetLayer2Eligible(context.Background(), &f.repo.accounts[0], in))
}

func TestStickyMagnet_PreferSoonestResetFollowsLayer2(t *testing.T) {
	for _, prefer := range []bool{false, true} {
		t.Run(fmt.Sprint(prefer), func(t *testing.T) {
			f := newMagnetFixture(t, map[string]int64{"s": 3})
			f.svc.cfg.Gateway.Scheduling.PreferSoonestReset = prefer
			res := f.selectAccount(t, f.ctx(f.scope(AnthropicStickyMagnetModeApply)), "s", nil)
			require.Equal(t, int64(1), res.Account.ID)
		})
	}
}

func TestStickyMagnet_ServiceWrapsOnlyGatewayCache(t *testing.T) {
	inner := &mockGatewayCacheForPlatform{}
	gw := &GatewayService{cache: inner}
	NewAnthropicStickyMagnetService(newFailoverSettingRepo(), newMagnetMem(nil), gw)
	_, wrapped := gw.cache.(*stickyMagnetGatewayCache)
	require.True(t, wrapped)
	require.Same(t, gw.cache, wrapGatewayCacheWithStickyMagnet(gw.cache), "重复包装应幂等")

	gw2 := &GatewayService{cache: inner}
	NewAnthropicStickyMagnetService(newFailoverSettingRepo(), nil, gw2)
	require.Same(t, GatewayCache(inner), gw2.cache, "无存储时不包装")
}

func TestStickyMagnet_FreshLoadAfterSlotBlocksOvershoot(t *testing.T) {
	// 缓存读数 40% 低于阈值 50；抢槽后实时读数（含本请求）6/10，扣除自己是 50%，不再低于阈值。
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.conc.loadMap = map[int64]*AccountLoadInfo{
		1: {AccountID: 1, LoadRate: 40, CurrentConcurrency: 6},
		2: {AccountID: 2, LoadRate: 100},
	}
	scope := f.scope(AnthropicStickyMagnetModeApply)
	scope.Threshold = 50
	res := f.selectAccount(t, f.ctx(scope), "s", nil)
	require.Equal(t, int64(3), res.Account.ID, "并发会话已占槽时不得越过阈值回流")
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.False(t, f.mem.cooldown["s"])

	// 实时读数扣除自己后 40%：允许回流。
	f2 := newMagnetFixture(t, map[string]int64{"s": 3})
	f2.conc.loadMap = map[int64]*AccountLoadInfo{1: {AccountID: 1, LoadRate: 40, CurrentConcurrency: 5}}
	scope2 := f2.scope(AnthropicStickyMagnetModeApply)
	scope2.Threshold = 50
	require.Equal(t, int64(1), f2.selectAccount(t, f2.ctx(scope2), "s", nil).Account.ID)
}

func TestStickyMagnet_UnlimitedAccountOnlyWithoutThreshold(t *testing.T) {
	// 不限并发（concurrency=0）的号不登记槽位，负载不可测：阈值低于 100% 时不作为回流目标。
	f := newMagnetFixture(t, map[string]int64{"s": 3})
	f.repo.accounts[0].Concurrency = 0
	f.repo.accounts[1].Concurrency = 0
	scope := f.scope(AnthropicStickyMagnetModeApply)
	scope.Threshold = 50
	require.Equal(t, int64(3), f.selectAccount(t, f.ctx(scope), "s", nil).Account.ID)
	require.Equal(t, int64(3), f.mem.binding("s"))
	require.False(t, f.mem.cooldown["s"])

	f2 := newMagnetFixture(t, map[string]int64{"s": 3})
	f2.repo.accounts[0].Concurrency = 0
	require.Equal(t, int64(1), f2.selectAccount(t, f2.ctx(f2.scope(AnthropicStickyMagnetModeApply)), "s", nil).Account.ID, "默认阈值 100% 时照常回流")
}

// magnetHealthMem mirrors the Redis health scripts in memory.
type magnetHealthMem struct {
	hmu       sync.Mutex
	streak    map[string]int
	results   map[string][]string // newest first, "f:<ms>" / "s:<ms>"
	accounts  map[int64][]string  // account results, same format
	logErr    error
	logOnce   map[string]bool
	healthErr error
	writes    int
}

func newMagnetHealthMem() *magnetHealthMem {
	return &magnetHealthMem{streak: map[string]int{}, results: map[string][]string{}, accounts: map[int64][]string{}, logOnce: map[string]bool{}}
}

func magnetStreakKey(accountID int64, model string) string {
	return fmt.Sprintf("%d:%s", accountID, model)
}
func magnetResultsKey(groupID int64, session string, accountID int64) string {
	return fmt.Sprintf("%d:%s:%d", groupID, session, accountID)
}

func (h *magnetHealthMem) record(event StickyMagnetHealthEvent, kind string) error {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.healthErr != nil {
		return h.healthErr
	}
	h.writes++
	k := magnetStreakKey(event.AccountID, event.Model)
	if kind == "f" {
		h.streak[k]++
	} else {
		delete(h.streak, k)
	}
	if event.AccountWindowSize > 0 {
		list := append([]string{fmt.Sprintf("%s:%d", kind, event.At.UnixMilli())}, h.accounts[event.AccountID]...)
		if len(list) > event.AccountWindowSize {
			list = list[:event.AccountWindowSize]
		}
		h.accounts[event.AccountID] = list
	}
	if event.SessionHash != "" {
		rk := magnetResultsKey(event.GroupID, event.SessionHash, event.AccountID)
		list := append([]string{fmt.Sprintf("%s:%d", kind, event.At.UnixMilli())}, h.results[rk]...)
		if len(list) > event.WindowSize {
			list = list[:event.WindowSize]
		}
		h.results[rk] = list
	}
	return nil
}

func (h *magnetHealthMem) RecordHealthFailure(_ context.Context, event StickyMagnetHealthEvent) error {
	return h.record(event, "f")
}

func (h *magnetHealthMem) RecordHealthSuccess(_ context.Context, event StickyMagnetHealthEvent) error {
	return h.record(event, "s")
}

func (h *magnetHealthMem) counts(groupID int64, session, model string, accountID int64, windowStart time.Time) StickyMagnetHealthCounts {
	var c StickyMagnetHealthCounts
	if model != "" {
		c.ModelFailures = h.streak[magnetStreakKey(accountID, model)]
	}
	if session != "" {
		c.SessionFailures, c.SessionSuccesses = magnetCountResults(h.results[magnetResultsKey(groupID, session, accountID)], windowStart)
	}
	c.AccountFailures, c.AccountSuccesses = magnetCountResults(h.accounts[accountID], windowStart)
	return c
}

func magnetCountResults(list []string, windowStart time.Time) (f, s int) {
	for _, it := range list {
		var ms int64
		fmt.Sscanf(it[2:], "%d", &ms)
		if ms < windowStart.UnixMilli() {
			continue
		}
		if it[0] == 'f' {
			f++
		} else {
			s++
		}
	}
	return f, s
}

func (h *magnetHealthMem) ReadHealth(_ context.Context, groupID int64, session, model string, ids []int64, windowStart time.Time) (map[int64]StickyMagnetHealthCounts, error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.healthErr != nil {
		return nil, h.healthErr
	}
	out := map[int64]StickyMagnetHealthCounts{}
	for _, id := range ids {
		out[id] = h.counts(groupID, session, model, id, windowStart)
	}
	return out, nil
}

func (h *magnetHealthMem) MarkLogOnce(_ context.Context, key string, _ time.Duration) (bool, error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.logErr != nil {
		return false, h.logErr
	}
	if h.logOnce[key] {
		return false, nil
	}
	h.logOnce[key] = true
	return true, nil
}

// unhealthy is the CommitReturn recheck.
func (h *magnetHealthMem) unhealthy(groupID int64, session string, accountID int64, check StickyMagnetHealthCheck) bool {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	c := h.counts(groupID, session, check.Model, accountID, check.WindowStart)
	if c.ModelFailures >= check.ModelFailThreshold {
		return true
	}
	if c.SessionFailures >= check.SessionFailMin && c.SessionFailures > c.SessionSuccesses {
		return true
	}
	if check.AccountWindowSize <= 0 || check.AccountMinSamples <= 0 {
		return false
	}
	n := c.AccountFailures + c.AccountSuccesses
	return n >= check.AccountMinSamples && c.AccountFailures*100 >= n*StickyMagnetAccountFailPercent
}
