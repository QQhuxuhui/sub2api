//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// 合并上游 v0.2.30 的 T7：选号结果在返回前按调度分组 hydrate，Simple 模式开启分组隔离时
// 会拒绝不属于该组的账号。意图路由的显式账号规则本就跨组，改为按目标账号自己的分组 hydrate；
// 令牌（API Key）规则的嵌套选号结果不带上游新增的 EffectiveGroup/SelectionCtx；
// 通用网关 newSelectionResult 在 hydrate 失败时自己释放槽位，调用处不能再释放一次。

func TestIntentRouteHydrationGroup(t *testing.T) {
	preferred := int64Ptr(10)
	for name, tc := range map[string]struct {
		account   *Account
		preferred *int64
		want      *int64
	}{
		"nil account keeps preferred": {account: nil, preferred: preferred, want: preferred},
		"member of preferred group via GroupIDs": {
			account: &Account{ID: 1, GroupIDs: []int64{7, 10}}, preferred: preferred, want: preferred,
		},
		"member of preferred group via AccountGroups": {
			account: &Account{ID: 1, AccountGroups: []AccountGroup{{AccountID: 1, GroupID: 10}}}, preferred: preferred, want: preferred,
		},
		"other group via GroupIDs takes first positive id": {
			account: &Account{ID: 1, GroupIDs: []int64{0, 99, 98}, AccountGroups: []AccountGroup{{AccountID: 1, GroupID: 77}}}, preferred: preferred, want: int64Ptr(99),
		},
		"other group via AccountGroups only": {
			account: &Account{ID: 1, AccountGroups: []AccountGroup{{AccountID: 1, GroupID: 0}, {AccountID: 1, GroupID: 77}}}, preferred: preferred, want: int64Ptr(77),
		},
		"ungrouped account hydrates without a group": {
			account: &Account{ID: 1}, preferred: preferred, want: nil,
		},
		"ungrouped account with nil preferred keeps nil": {
			account: &Account{ID: 1}, preferred: nil, want: nil,
		},
		"grouped account with nil preferred moves to its own group": {
			account: &Account{ID: 1, GroupIDs: []int64{5}}, preferred: nil, want: int64Ptr(5),
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := intentRouteHydrationGroup(tc.account, tc.preferred)
			if tc.want == nil {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, *tc.want, *got)
			if tc.account != nil {
				require.True(t, tc.account.matchesSchedulingGroup(got), "the account must pass isolation under the group it is hydrated with")
			}
		})
	}
}

func TestDetachIntentRouteNestedSelection(t *testing.T) {
	require.Nil(t, detachIntentRouteNestedSelection(nil))
	result := &AccountSelectionResult{
		Account:        &Account{ID: 1},
		Acquired:       true,
		EffectiveGroup: &Group{ID: 20},
		SelectionCtx:   context.Background(),
	}
	got := detachIntentRouteNestedSelection(result)
	require.Same(t, result, got)
	require.Nil(t, got.EffectiveGroup)
	require.Nil(t, got.SelectionCtx)
	require.Equal(t, int64(1), got.Account.ID, "everything else is kept")
	require.True(t, got.Acquired)
}

func simpleIsolationConfig(base *config.Config) *config.Config {
	cfg := *base
	cfg.RunMode = config.RunModeSimple
	cfg.SimpleMode.GroupIsolation = true
	cfg.Gateway.Scheduling.DbFallbackEnabled = true
	cfg.Gateway.Scheduling.LoadBatchEnabled = false
	return &cfg
}

// hydrateCountingRepo 记录每个账号的 GetByID 次数；failFrom>0 时，failID 的第 failFrom 次及以后读取失败，
// 用来让「选号时读得到、hydrate 时读不到」。
type hydrateCountingRepo struct {
	AccountRepository
	failID   int64
	failFrom int
	calls    map[int64]int
}

func (r *hydrateCountingRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.calls == nil {
		r.calls = map[int64]int{}
	}
	r.calls[id]++
	if r.failFrom > 0 && id == r.failID && r.calls[id] >= r.failFrom {
		return nil, errors.New("hydrate read failed")
	}
	return r.AccountRepository.GetByID(ctx, id)
}

// ---- Simple 模式分组隔离：显式账号规则跨组仍能选中 ----

func TestGatewayIntentRoute_ExplicitAccountCrossGroupUnderSimpleIsolation(t *testing.T) {
	svc := newIntentRouteTargetGatewayFixture(t, nil)
	isoCfg := simpleIsolationConfig(svc.cfg)
	require.True(t, isoCfg.SimpleModeGroupIsolationEnabled())
	svc.schedulerSnapshot = &SchedulerSnapshotService{accountRepo: svc.accountRepo, cfg: isoCfg}

	own := intentTestOwnGroup
	// 前提：隔离确实生效——按请求所在分组 hydrate 账号 21（属于组 20）会被拒绝。
	acc21, err := svc.accountRepo.GetByID(context.Background(), 21)
	require.NoError(t, err)
	_, err = svc.schedulerSnapshot.hydrateSelectedAccount(context.Background(), &own, acc21)
	require.ErrorIs(t, err, ErrNoAvailableAccounts, "precondition: Simple isolation rejects a foreign account")

	decision := &IntentRouteDecision{GroupID: intentTestOwnGroup, Intent: "coding", AccountIDs: []int64{21}}
	ctx := WithIntentRouteDecision(context.Background(), decision)
	result, err := svc.SelectAccountWithLoadAwareness(ctx, &own, "", "claude-3-5-sonnet-20241022", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, int64(21), result.Account.ID, "an explicit account rule crosses groups even under Simple isolation")
	require.Equal(t, int64(21), decision.SelectedAccountID())
}

func TestOpenAIIntentRoute_ExplicitAccountCrossGroupUnderSimpleIsolation(t *testing.T) {
	svc, groupID := newIntentRouteOpenAIFixture(t, foreignOpenAIAccount())
	isoCfg := simpleIsolationConfig(svc.cfg)
	svc.cfg = isoCfg
	svc.schedulerSnapshot = &SchedulerSnapshotService{accountRepo: svc.accountRepo, cfg: isoCfg}

	foreign, err := svc.accountRepo.GetByID(context.Background(), 49001)
	require.NoError(t, err)
	_, err = svc.schedulerSnapshot.hydrateSelectedAccount(context.Background(), groupID, foreign)
	require.ErrorIs(t, err, ErrNoAvailableAccounts, "precondition: Simple isolation rejects a foreign account")

	route := &IntentRouteDecision{Intent: "coding", AccountIDs: []int64{49001}}
	routed, decision := selectOpenAIForIntentTest(t, svc, WithIntentRouteDecision(context.Background(), route), groupID, nil)
	require.Equal(t, int64(49001), routed.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerIntentRoute, decision.Layer)
	require.Equal(t, int64(49001), route.SelectedAccountID())
}

// ---- 令牌目标规则：嵌套选号结果不带 EffectiveGroup/SelectionCtx ----

func TestGatewayIntentRouteKey_NestedSelectionDetachesEffectiveGroup(t *testing.T) {
	svc := newIntentRouteTargetGatewayFixture(t, nil)

	// 对照：直接在目标组里普通选号，上游会写 EffectiveGroup/SelectionCtx。
	target := intentTestTargetGroup
	plain, err := svc.SelectAccountWithLoadAwareness(context.Background(), &target, "", "claude-3-5-sonnet-20241022", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, plain.EffectiveGroup, "precondition: ordinary selection reports its group")
	require.Equal(t, intentTestTargetGroup, plain.EffectiveGroup.ID)
	require.NotNil(t, plain.SelectionCtx)

	decision := keyRuleDecision(intentTestTargetGroup, PlatformAnthropic)
	ctx := WithIntentRouteDecision(context.Background(), decision)
	own := intentTestOwnGroup
	result, err := svc.SelectAccountWithLoadAwareness(ctx, &own, "", "claude-3-5-sonnet-20241022", nil, "", 0)
	require.NoError(t, err)
	require.Equal(t, int64(22), result.Account.ID)
	require.Nil(t, result.EffectiveGroup, "handlers must not swap scheduling key/context/channel mapping to the target group")
	require.Nil(t, result.SelectionCtx)

	// 换号后仍走意图路由（不会被当成嵌套请求跳过），结果同样不带分组。
	result, err = svc.SelectAccountWithLoadAwareness(ctx, &own, "", "claude-3-5-sonnet-20241022", map[int64]struct{}{22: {}}, "", 0)
	require.NoError(t, err)
	require.Equal(t, int64(21), result.Account.ID)
	require.Nil(t, result.EffectiveGroup)
	require.Nil(t, result.SelectionCtx)
}

func TestOpenAIIntentRouteKey_NestedSelectionCarriesNoEffectiveGroup(t *testing.T) {
	svc, groupID := newIntentRouteKeyOpenAIFixture(t)
	route := openAIKeyRuleDecision(99, PlatformOpenAI)
	selection, _ := selectOpenAIForIntentTest(t, svc, WithIntentRouteDecision(context.Background(), route), groupID, nil)
	require.Equal(t, int64(49002), selection.Account.ID)
	require.Nil(t, selection.EffectiveGroup)
	require.Nil(t, selection.SelectionCtx)
}

// ---- hydrate 失败时槽位恰好释放一次 ----

func TestGatewayIntentRoute_HydrateFailureReleasesSlotOnce(t *testing.T) {
	svc, _ := newIntentRouteGatewayFixture(t, foreignAnthropicAccount(9))
	var acquired, released []int64
	svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released})
	cfg := *svc.cfg
	cfg.Gateway.Scheduling.DbFallbackEnabled = true
	// 第 1 次读取是选号（getSchedulableAccount），第 2 次是 hydrate。
	repo := &hydrateCountingRepo{AccountRepository: svc.accountRepo, failID: 9, failFrom: 2}
	svc.schedulerSnapshot = &SchedulerSnapshotService{accountRepo: repo, cfg: &cfg}

	decision := &IntentRouteDecision{Intent: "coding", AccountIDs: []int64{9}}
	ctx := WithIntentRouteDecision(context.Background(), decision)
	result, err := svc.SelectAccountWithLoadAwareness(ctx, nil, "", "claude-3-5-sonnet-20241022", nil, "", 0)

	require.Nil(t, result)
	require.ErrorIs(t, err, ErrIntentRouteUnavailable)
	require.Equal(t, 2, repo.calls[9], "precondition: the failure happened during hydration")
	require.Equal(t, []int64{9}, acquired)
	require.Equal(t, []int64{9}, released, "the slot must be released exactly once")
	require.Zero(t, decision.SelectedAccountID())
}

func TestOpenAIIntentRoute_HydrateFailureReleasesSlotOnce(t *testing.T) {
	svc, groupID := newIntentRouteOpenAIFixture(t, foreignOpenAIAccount())
	var acquired, released []int64
	svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released})
	cfg := *svc.cfg
	cfg.Gateway.Scheduling.DbFallbackEnabled = true
	repo := &hydrateCountingRepo{AccountRepository: svc.accountRepo, failID: 49001, failFrom: 2}
	svc.schedulerSnapshot = &SchedulerSnapshotService{accountRepo: repo, cfg: &cfg}

	route := &IntentRouteDecision{Intent: "coding", AccountIDs: []int64{49001}}
	selection, _, err := svc.SelectAccountWithScheduler(WithIntentRouteDecision(context.Background(), route), groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)

	require.Nil(t, selection)
	require.ErrorIs(t, err, ErrIntentRouteUnavailable)
	require.GreaterOrEqual(t, repo.calls[49001], 2, "precondition: the failure happened during hydration")
	require.Equal(t, []int64{49001}, acquired)
	require.Equal(t, []int64{49001}, released, "the slot must be released exactly once")
}

// movingGroupAccountRepo 让账号 49001 首次读取时属于组 99，之后读取时已被移到组 100，
// 模拟意图路由确定目标组之后、hydrate 之前账号被管理员挪组。
type movingGroupAccountRepo struct {
	AccountRepository
	reads int
}

func (r *movingGroupAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	acc, err := r.AccountRepository.GetByID(ctx, id)
	if err != nil || acc == nil || id != 49001 {
		return acc, err
	}
	r.reads++
	moved := *acc
	if r.reads > 1 {
		moved.GroupIDs = []int64{100}
		moved.AccountGroups = []AccountGroup{{AccountID: 49001, GroupID: 100}}
	}
	return &moved, nil
}

// 令牌目标组的续链不享受显式账号的跨组豁免：账号在两次读取之间离开目标组 99 时，
// hydrate 仍按目标组校验，不能借"账号自己的组"放行。
func TestOpenAIIntentRouteKey_ContinuationMovedOutOfTargetGroupIsRefused(t *testing.T) {
	ctx := context.Background()
	svc, groupID := newIntentRouteKeyOpenAIFixture(t)
	isoCfg := simpleIsolationConfig(svc.cfg)
	isoCfg.Gateway.OpenAIWS.Enabled = true
	isoCfg.Gateway.OpenAIWS.OAuthEnabled = true
	isoCfg.Gateway.OpenAIWS.APIKeyEnabled = true
	svc.cfg = isoCfg
	svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
	moving := &movingGroupAccountRepo{AccountRepository: svc.accountRepo}
	svc.accountRepo = moving
	svc.schedulerSnapshot = &SchedulerSnapshotService{accountRepo: moving, cfg: isoCfg}
	require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, *groupID, "resp_key", 49001, time.Hour))

	route := &IntentRouteDecision{GroupID: 10, ScopeGroupIDs: []int64{99}}
	selection, _, _ := svc.SelectAccountWithScheduler(WithIntentRouteDecision(ctx, route), groupID, "resp_key", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.Greater(t, moving.reads, 1, "precondition: the account was read again after the target group was settled")
	if selection != nil && selection.Account != nil {
		require.NotEqual(t, int64(49001), selection.Account.ID, "an account that left the API-key rule's group must not be served under it")
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	}
	require.NotEqual(t, int64(49001), route.SelectedAccountID())
}
