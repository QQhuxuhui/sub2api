//go:build unit

package admin

import (
	"context"
	"maps"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/stretchr/testify/require"
)

func TestUpdateSettingsGeminiInterruptedBillingWaiver(t *testing.T) {
	key := service.SettingKeyGeminiInterruptedBillingWaiverEnabled
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{key: "false"})

	rec := doUpdateSettings(t, h, map[string]any{key: true}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "true", repo.values[key])
	require.Contains(t, rec.Body.String(), `"`+key+`":true`)

	rec = doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "true", repo.values[key], "未传时保留原值")

	rec = doUpdateSettings(t, h, map[string]any{key: false}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "false", repo.values[key])
}

func TestDiffSettingsReportsGeminiInterruptedBillingWaiver(t *testing.T) {
	before := &service.SystemSettings{}
	after := &service.SystemSettings{GeminiInterruptedBillingWaiverEnabled: true}
	changed := diffSettings(before, after, &service.AuthSourceDefaultSettings{}, &service.AuthSourceDefaultSettings{}, UpdateSettingsRequest{})
	require.Contains(t, changed, service.SettingKeyGeminiInterruptedBillingWaiverEnabled)
}

// interleavedSettingRepo 在首次读取全部设置之后，模拟另一个请求抢先保存了开关。
type interleavedSettingRepo struct {
	*settingHandlerRepoStub
	afterFirstRead func()
}

func (r *interleavedSettingRepo) GetAll(ctx context.Context) (map[string]string, error) {
	values, err := r.settingHandlerRepoStub.GetAll(ctx)
	snapshot := maps.Clone(values)
	if hook := r.afterFirstRead; hook != nil {
		r.afterFirstRead = nil
		hook()
	}
	return snapshot, err
}

func TestUpdateSettingsDoesNotOverwriteConcurrentGeminiInterruptedBillingWaiver(t *testing.T) {
	key := service.SettingKeyGeminiInterruptedBillingWaiverEnabled
	stub := &settingHandlerRepoStub{values: map[string]string{key: "false"}}
	repo := &interleavedSettingRepo{settingHandlerRepoStub: stub, afterFirstRead: func() { stub.values[key] = "true" }}
	svc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Nil(t, repo.afterFirstRead, "交错写入必须发生过")
	require.Equal(t, "true", stub.values[key])
	require.Equal(t, "true", stub.values[service.SettingKeyRiskControlEnabled])
	require.True(t, svc.IsGeminiInterruptedBillingWaiverEnabled(context.Background()))
}
