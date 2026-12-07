//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNormalizeAnthropicStickyMagnetConfig(t *testing.T) {
	cfg, err := NormalizeAnthropicStickyMagnetConfig(AnthropicStickyMagnetConfig{Groups: []AnthropicStickyMagnetGroupRule{
		{GroupID: 18, Mode: " Apply ", UserIDs: []int64{148, 3, 148}},
	}})
	require.NoError(t, err)
	rule := cfg.Groups[0]
	require.Equal(t, AnthropicStickyMagnetModeApply, rule.Mode)
	require.Equal(t, []int64{3, 148}, rule.UserIDs)
	require.Equal(t, 10, rule.CooldownMinutes)
	require.Equal(t, 100, rule.LoadThreshold)

	bad := []AnthropicStickyMagnetGroupRule{
		{GroupID: 0, Mode: "apply"},
		{GroupID: 18, Mode: "maybe"},
		{GroupID: 18, Mode: "apply", UserIDs: []int64{-1}},
		{GroupID: 18, Mode: "apply", CooldownMinutes: 241},
		{GroupID: 18, Mode: "apply", LoadThreshold: 101},
		{GroupID: 18, Mode: "apply", LoadThreshold: -5},
	}
	for _, r := range bad {
		_, err := NormalizeAnthropicStickyMagnetConfig(AnthropicStickyMagnetConfig{Groups: []AnthropicStickyMagnetGroupRule{r}})
		require.Error(t, err, "%+v", r)
	}
	_, err = NormalizeAnthropicStickyMagnetConfig(AnthropicStickyMagnetConfig{Groups: []AnthropicStickyMagnetGroupRule{{GroupID: 18}, {GroupID: 18}}})
	require.Error(t, err, "重复分组")
}

func TestDecodeAnthropicStickyMagnetConfigRejectsUnknownFields(t *testing.T) {
	_, err := DecodeAnthropicStickyMagnetConfig([]byte(`{"groups":[{"group_id":18,"mode":"apply","user_id":[148]}]}`))
	require.Error(t, err, "拼错的字段不能被静默忽略成全组生效")
	cfg, err := DecodeAnthropicStickyMagnetConfig([]byte(`{"groups":[{"group_id":18,"mode":"apply","user_ids":[148]}]}`))
	require.NoError(t, err)
	require.Equal(t, []int64{148}, cfg.Groups[0].UserIDs)
}

func stickyMagnetServiceForTest(t *testing.T, rules ...AnthropicStickyMagnetGroupRule) *AnthropicStickyMagnetService {
	t.Helper()
	svc := NewAnthropicStickyMagnetService(newFailoverSettingRepo(), newMagnetMem(nil), nil)
	_, err := svc.UpdateConfig(context.Background(), AnthropicStickyMagnetConfig{Groups: rules})
	require.NoError(t, err)
	return svc
}

func TestAnthropicStickyMagnetScopeFor(t *testing.T) {
	groups := map[int64]*Group{
		18: {ID: 18, Platform: PlatformAnthropic},
		19: {ID: 19, Platform: PlatformAnthropic},
		30: {ID: 30, Platform: "composite"},
	}
	resolve := func(_ context.Context, id *int64) *Group { return groups[*id] }
	svc := stickyMagnetServiceForTest(t,
		AnthropicStickyMagnetGroupRule{GroupID: 18, Mode: "apply", CooldownMinutes: 5, LoadThreshold: 80},
		AnthropicStickyMagnetGroupRule{GroupID: 19, Mode: "observe", UserIDs: []int64{148}},
		AnthropicStickyMagnetGroupRule{GroupID: 30, Mode: "apply"},
	)
	gid := func(v int64) *int64 { return &v }
	ctx := context.Background()

	scope := svc.ScopeFor(ctx, gid(18), PlatformAnthropic, 7, resolve, nil)
	require.NotNil(t, scope, "名单为空时全组生效")
	require.Equal(t, 5*time.Minute, scope.Cooldown)
	require.Equal(t, 80, scope.Threshold)

	require.NotNil(t, svc.ScopeFor(ctx, gid(19), PlatformAnthropic, 148, resolve, nil))
	require.Nil(t, svc.ScopeFor(ctx, gid(19), PlatformAnthropic, 7, resolve, nil), "名单外用户不生效")
	require.Nil(t, svc.ScopeFor(ctx, gid(18), PlatformAntigravity, 7, resolve, nil), "强制反重力等非 anthropic 目标平台不生效")
	require.Nil(t, svc.ScopeFor(ctx, gid(30), PlatformAnthropic, 7, resolve, nil), "composite 分组不生效")
	require.Nil(t, svc.ScopeFor(ctx, gid(18), PlatformAnthropic, 0, resolve, nil), "无用户身份不生效")
	require.Nil(t, svc.ScopeFor(ctx, gid(77), PlatformAnthropic, 7, resolve, nil), "未配置分组不生效")

	off := stickyMagnetServiceForTest(t, AnthropicStickyMagnetGroupRule{GroupID: 18, Mode: "off"})
	require.Nil(t, off.ScopeFor(ctx, gid(18), PlatformAnthropic, 7, resolve, nil))
}

func TestAnthropicStickyMagnetConfigRoundTrip(t *testing.T) {
	repo := newFailoverSettingRepo()
	repo.data[SettingKeyAnthropicStickyMagnetPolicy] = `{"groups":[{"group_id":18,"mode":"observe"}]}`
	svc := NewAnthropicStickyMagnetService(repo, newMagnetMem(nil), nil)
	cfg, err := svc.Config(context.Background())
	require.NoError(t, err)
	require.Equal(t, AnthropicStickyMagnetModeObserve, cfg.Groups[0].Mode)
	require.Equal(t, 10, cfg.Groups[0].CooldownMinutes)

	empty, err := NewAnthropicStickyMagnetService(newFailoverSettingRepo(), nil, nil).Config(context.Background())
	require.NoError(t, err)
	require.Empty(t, empty.Groups)
}
