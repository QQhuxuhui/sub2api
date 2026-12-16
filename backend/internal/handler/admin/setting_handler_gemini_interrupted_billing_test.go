//go:build unit

package admin

import (
	"net/http"
	"testing"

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
