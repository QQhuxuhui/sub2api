//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

const oaMagnetGroupID = int64(16)
const oaMagnetModel = "gpt-6.3-astra"
const oaMagnetSession = "sess-1"

func oaMagnetKey() string { return "openai:" + oaMagnetSession }

type oaMagnetFixture struct {
	svc    *OpenAIGatewayService
	magnet *OpenAIStickyMagnetService
	mem    *magnetMem
	conc   *stubConcurrencyCache
	repo   *stubOpenAIAccountRepo
	gid    int64
}

// Accounts: 1 priority 1 (best), 2 priority 2 (bound), 3 priority 3.
func newOAMagnetFixture(t *testing.T, mode string, threshold int) *oaMagnetFixture {
	t.Helper()
	gid := oaMagnetGroupID
	mk := func(id int64, prio int) Account {
		return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Priority: prio, Status: StatusActive, Schedulable: true, Concurrency: 10, GroupIDs: []int64{gid}}
	}
	repo := &stubOpenAIAccountRepo{accounts: []Account{mk(1, 1), mk(2, 2), mk(3, 3)}}
	mem := newMagnetMem(map[string]int64{oaMagnetKey(): 2})
	conc := &stubConcurrencyCache{}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	cfg.Gateway.OpenAIWS.SessionHashDualWriteOld = true
	cfg.Gateway.OpenAIWS.SessionHashReadOldFallback = true
	svc := &OpenAIGatewayService{
		accountRepo:        repo,
		cache:              mem,
		cfg:                cfg,
		concurrencyService: NewConcurrencyService(conc),
	}
	magnet := NewOpenAIStickyMagnetService(newFailoverSettingRepo(), mem, svc)
	if mode != "" {
		_, err := magnet.UpdateConfig(context.Background(), OpenAIStickyMagnetConfig{Groups: []OpenAIStickyMagnetGroupRule{{GroupID: gid, Mode: mode, LoadThreshold: threshold}}})
		require.NoError(t, err)
	}
	return &oaMagnetFixture{svc: svc, magnet: magnet, mem: mem, conc: conc, repo: repo, gid: gid}
}

func (f *oaMagnetFixture) ctx() context.Context {
	group := &Group{ID: f.gid, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	return withOpenAIStickyMagnetRequest(ctx, openAIStickyMagnetRequest{})
}

func (f *oaMagnetFixture) selectAccount(t *testing.T, ctx context.Context, excluded map[int64]struct{}) *AccountSelectionResult {
	t.Helper()
	res, err := f.svc.selectAccountWithLoadAwareness(ctx, &f.gid, PlatformOpenAI, oaMagnetSession, oaMagnetModel, excluded, false, "", false)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.NotNil(t, res.Account)
	return res
}

func (f *oaMagnetFixture) failMany(accountID int64, n int) {
	for i := 0; i < n; i++ {
		_ = f.mem.RecordHealthFailure(context.Background(), StickyMagnetHealthEvent{AccountID: accountID, At: time.Now(), TTL: time.Minute, AccountWindowSize: StickyMagnetAccountWindowSize})
	}
}

func TestOpenAIStickyMagnetConfig_DecodeNormalize(t *testing.T) {
	_, err := DecodeOpenAIStickyMagnetConfig([]byte(`{"groups":[{"group_id":1,"mode":"apply","user_ids":[1]}]}`))
	require.Error(t, err, "user_ids 不属于 OpenAI 配置，应拒绝")
	_, err = DecodeOpenAIStickyMagnetConfig([]byte(`{"groups":[]} {}`))
	require.Error(t, err)

	cfg, err := NormalizeOpenAIStickyMagnetConfig(OpenAIStickyMagnetConfig{Groups: []OpenAIStickyMagnetGroupRule{{GroupID: 3, Mode: " Observe "}}})
	require.NoError(t, err)
	require.Equal(t, []OpenAIStickyMagnetGroupRule{{GroupID: 3, Mode: "observe", CooldownMinutes: 10, LoadThreshold: 100}}, cfg.Groups)

	for _, bad := range []OpenAIStickyMagnetGroupRule{
		{GroupID: 0, Mode: "apply"},
		{GroupID: 1, Mode: "bogus"},
		{GroupID: 1, Mode: "apply", CooldownMinutes: 241},
		{GroupID: 1, Mode: "apply", LoadThreshold: 101},
	} {
		_, err := NormalizeOpenAIStickyMagnetConfig(OpenAIStickyMagnetConfig{Groups: []OpenAIStickyMagnetGroupRule{bad}})
		require.Error(t, err, "%+v", bad)
		require.Contains(t, err.Error(), openAIStickyMagnetConfigInvalid)
	}
	_, err = NormalizeOpenAIStickyMagnetConfig(OpenAIStickyMagnetConfig{Groups: []OpenAIStickyMagnetGroupRule{{GroupID: 1}, {GroupID: 1}}})
	require.Error(t, err, "重复分组应拒绝")
}

func TestOpenAIStickyMagnetConfig_SaveAndReload(t *testing.T) {
	repo := newFailoverSettingRepo()
	svc := NewOpenAIStickyMagnetService(repo, newMagnetMem(nil), nil)
	saved, err := svc.UpdateConfig(context.Background(), OpenAIStickyMagnetConfig{Groups: []OpenAIStickyMagnetGroupRule{{GroupID: 7, Mode: "apply", CooldownMinutes: 5, LoadThreshold: 80}}})
	require.NoError(t, err)
	require.Equal(t, 80, saved.Groups[0].LoadThreshold)
	loaded, err := NewOpenAIStickyMagnetService(repo, newMagnetMem(nil), nil).Config(context.Background())
	require.NoError(t, err)
	require.Equal(t, saved, loaded)
}

func TestOpenAIStickyMagnet_OffKeepsSticky(t *testing.T) {
	f := newOAMagnetFixture(t, "", 0)
	res := f.selectAccount(t, f.ctx(), nil)
	require.Equal(t, int64(2), res.Account.ID, "未开启时保持粘连号")
	require.Equal(t, int64(2), f.mem.binding(oaMagnetKey()))

	f2 := newOAMagnetFixture(t, AnthropicStickyMagnetModeOff, 0)
	res = f2.selectAccount(t, f2.ctx(), nil)
	require.Equal(t, int64(2), res.Account.ID)
}

func TestOpenAIStickyMagnet_ApplyReturnsAndStartsCooldown(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	res := f.selectAccount(t, f.ctx(), nil)
	require.Equal(t, int64(1), res.Account.ID, "应回流到优先级 1")
	require.True(t, res.Acquired)
	require.Equal(t, int64(1), f.mem.binding(oaMagnetKey()))
	require.True(t, f.mem.cooldown[oaMagnetKey()])

	// 冷却中：再次被挤到 2 后不回流。
	f.mem.bindings[oaMagnetKey()] = 2
	res = f.selectAccount(t, f.ctx(), nil)
	require.Equal(t, int64(2), res.Account.ID)
}

func TestOpenAIStickyMagnet_ObserveOnlyLogs(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeObserve, 0)
	res := f.selectAccount(t, f.ctx(), nil)
	require.Equal(t, int64(2), res.Account.ID, "观察模式不改选")
	require.Equal(t, int64(2), f.mem.binding(oaMagnetKey()))
	require.True(t, f.mem.observed[oaMagnetKey()], "应记录一次 would_return")
	require.False(t, f.mem.cooldown[oaMagnetKey()])
}

func TestOpenAIStickyMagnet_SkipCases(t *testing.T) {
	t.Run("previous_response_id", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		ctx := withOpenAIStickyMagnetRequest(f.ctx(), openAIStickyMagnetRequest{hasPreviousResponse: true})
		// 重试清空 ID 后仍视为带过。
		ctx = withOpenAIStickyMagnetRequest(ctx, openAIStickyMagnetRequest{})
		require.Equal(t, int64(2), f.selectAccount(t, ctx, nil).Account.ID)
	})
	t.Run("ws_disabled", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		require.Equal(t, int64(2), f.selectAccount(t, WithOpenAIStickyMagnetDisabled(f.ctx()), nil).Account.ID)
	})
	t.Run("no_request_ctx", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		group := &Group{ID: f.gid, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
		ctx := context.WithValue(context.Background(), ctxkey.Group, group)
		require.Equal(t, int64(2), f.selectAccount(t, ctx, nil).Account.ID)
	})
	t.Run("better_excluded", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		res := f.selectAccount(t, f.ctx(), map[int64]struct{}{1: {}})
		require.Equal(t, int64(2), res.Account.ID, "本次排除的号不作回流目标")
	})
	t.Run("failure_rate_tripped", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		f.failMany(1, 10)
		require.Equal(t, int64(2), f.selectAccount(t, f.ctx(), nil).Account.ID)
	})
	t.Run("load_over_threshold", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 50)
		f.conc.loadMap = map[int64]*AccountLoadInfo{1: {AccountID: 1, LoadRate: 60}}
		f.svc.concurrencyService = NewConcurrencyService(f.conc)
		require.Equal(t, int64(2), f.selectAccount(t, f.ctx(), nil).Account.ID)
	})
	t.Run("full_with_load_factor_above_concurrency", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeObserve, 0)
		lf := 100
		f.repo.accounts[0].Concurrency = 2
		f.repo.accounts[0].LoadFactor = &lf
		f.conc.loadMap = map[int64]*AccountLoadInfo{1: {AccountID: 1, LoadRate: 2, CurrentConcurrency: 2}}
		f.svc.concurrencyService = NewConcurrencyService(f.conc)
		f.selectAccount(t, f.ctx(), nil)
		require.False(t, f.mem.observed[oaMagnetKey()], "满槽号不应被记为可回流目标")
	})
	t.Run("transport_incompatible", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		ctx := withOpenAIStickyMagnetRequest(f.ctx(), openAIStickyMagnetRequest{imagesHighRes: true})
		require.Equal(t, int64(2), f.selectAccount(t, ctx, nil).Account.ID)
	})
	t.Run("not_openai_group", func(t *testing.T) {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
		group := &Group{ID: f.gid, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true}
		ctx := withOpenAIStickyMagnetRequest(context.WithValue(context.Background(), ctxkey.Group, group), openAIStickyMagnetRequest{})
		require.Equal(t, int64(2), f.selectAccount(t, ctx, nil).Account.ID)
	})
}

func TestOpenAIStickyMagnet_UnlimitedConcurrencyOnlyAtThreshold100(t *testing.T) {
	for _, tc := range []struct {
		threshold int
		want      int64
	}{{80, 2}, {100, 1}} {
		f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, tc.threshold)
		f.repo.accounts[0].Concurrency = 0
		require.Equal(t, tc.want, f.selectAccount(t, f.ctx(), nil).Account.ID, "threshold %d", tc.threshold)
	}
}

func TestOpenAIStickyMagnet_CommitConflictReleasesAndKeepsSticky(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	conflict := StickyMagnetCommitConflict
	f.mem.commitForce = &conflict
	res := f.selectAccount(t, f.ctx(), nil)
	require.Equal(t, int64(2), res.Account.ID)
	require.Equal(t, int64(2), f.mem.binding(oaMagnetKey()))

	f2 := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	f2.mem.commitErr = errors.New("redis down")
	require.Equal(t, int64(2), f2.selectAccount(t, f2.ctx(), nil).Account.ID)
}

func TestOpenAIStickyMagnet_LegacyKeySynced(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	f.mem.bindings["openai:legacy-hash"] = 2
	ctx := withOpenAILegacySessionHash(f.ctx(), "legacy-hash")
	require.Equal(t, int64(1), f.selectAccount(t, ctx, nil).Account.ID)
	require.Equal(t, int64(1), f.mem.binding("openai:legacy-hash"), "旧键双写时同步改绑")
}

func TestOpenAIStickyMagnet_OnlyLegacyKeyHitNoReturn(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	delete(f.mem.bindings, oaMagnetKey())
	f.mem.bindings["openai:legacy-hash"] = 2
	ctx := withOpenAILegacySessionHash(f.ctx(), "legacy-hash")
	res := f.selectAccount(t, ctx, nil)
	require.Equal(t, int64(2), res.Account.ID, "主键缺失只旧键命中时不回流")
	require.False(t, f.mem.cooldown[oaMagnetKey()])
}

func TestOpenAIStickyMagnet_ProfitGateSkips(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	in := openAIStickyMagnetReturnInput{groupID: &f.gid, platform: PlatformOpenAI, sessionHash: oaMagnetSession, requestedModel: oaMagnetModel, sticky: &f.repo.accounts[1]}
	require.NotNil(t, f.svc.openAIStickyMagnetTryReturn(f.ctx(), in))
	gated := context.WithValue(f.ctx(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{})
	f.mem.bindings[oaMagnetKey()] = 2
	delete(f.mem.cooldown, oaMagnetKey())
	if gatewayProfitControlGateActive(gated) {
		require.Nil(t, f.svc.openAIStickyMagnetTryReturn(gated, in))
	}
}

func TestOpenAIStickyMagnet_RecordOutcome(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	acc := &f.repo.accounts[0]
	f.svc.RecordOpenAIStickyMagnetOutcome(f.ctx(), &f.gid, acc, false)
	f.svc.RecordOpenAIStickyMagnetOutcome(f.ctx(), &f.gid, acc, true)
	require.Len(t, f.mem.accounts[acc.ID], 2)
	require.Equal(t, byte('s'), f.mem.accounts[acc.ID][0][0])

	other := int64(99)
	f.svc.RecordOpenAIStickyMagnetOutcome(context.Background(), &other, acc, false)
	f.svc.RecordOpenAIStickyMagnetOutcome(f.ctx(), nil, acc, false)
	canceled, cancel := context.WithCancel(f.ctx())
	cancel()
	f.svc.RecordOpenAIStickyMagnetOutcome(canceled, &f.gid, acc, false)
	require.Len(t, f.mem.accounts[acc.ID], 2, "未开启分组、分组未知、已取消都不写")

	off := newOAMagnetFixture(t, "", 0)
	off.svc.RecordOpenAIStickyMagnetOutcome(off.ctx(), &off.gid, acc, false)
	require.Zero(t, off.mem.writes)
}

func TestOpenAIStickyMagnetFailureCountable(t *testing.T) {
	require.False(t, OpenAIStickyMagnetFailureCountable(nil))
	require.True(t, OpenAIStickyMagnetFailureCountable(&UpstreamFailoverError{StatusCode: 502}))
	require.False(t, OpenAIStickyMagnetFailureCountable(&UpstreamFailoverError{StatusCode: 502, FailoverRuleID: "r1"}))
	require.False(t, OpenAIStickyMagnetFailureCountable(&UpstreamFailoverError{StatusCode: 429, RequestScopedTransient: true}))
	require.False(t, OpenAIStickyMagnetFailureCountable(&UpstreamFailoverError{StatusCode: 502, Scope: GatewayFailureScopeRequest}))
	require.False(t, OpenAIStickyMagnetFailureCountable(&UpstreamFailoverError{StatusCode: 502, Scope: GatewayFailureScopeProvider}))
	require.False(t, OpenAIStickyMagnetFailureCountable(&UpstreamFailoverError{StatusCode: 400, Stage: GatewayFailureStageRequestCompatibility}))
}

func TestOpenAIStickyMagnet_SelectWithSchedulerSetsRequestContext(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	group := &Group{ID: f.gid, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	res, _, err := f.svc.SelectAccountWithScheduler(ctx, &f.gid, "", oaMagnetSession, oaMagnetModel, nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.Equal(t, int64(1), res.Account.ID, "经调度入口时应带上外层约束并回流")
}

func TestOpenAIStickyMagnetConfig_DecodeRejectsTrailingAndNull(t *testing.T) {
	for _, raw := range []string{`{"groups":[]}}`, `{"groups":[]}]`, `null`, `{"groups":[]} {"groups":[]}`} {
		_, err := DecodeOpenAIStickyMagnetConfig([]byte(raw))
		require.Error(t, err, raw)
	}
	cfg, err := DecodeOpenAIStickyMagnetConfig([]byte(` {"groups":[{"group_id":16,"mode":"apply"}]} `))
	require.NoError(t, err)
	require.Len(t, cfg.Groups, 1)
}

func TestOpenAIStickyMagnet_DisabledContextFromChatKeepsBinding(t *testing.T) {
	f := newOAMagnetFixture(t, AnthropicStickyMagnetModeApply, 0)
	group := &Group{ID: f.gid, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
	ctx := WithOpenAIStickyMagnetDisabled(context.WithValue(context.Background(), ctxkey.Group, group))
	res, _, err := f.svc.SelectAccountWithScheduler(ctx, &f.gid, "", oaMagnetSession, oaMagnetModel, nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.Equal(t, int64(2), res.Account.ID)
	require.Equal(t, int64(2), f.mem.binding(oaMagnetKey()))
	require.False(t, f.mem.cooldown[oaMagnetKey()])
}
