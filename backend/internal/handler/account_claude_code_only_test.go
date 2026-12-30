//go:build unit

package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func runClaudeCodeOnlyMessages(t *testing.T, env *magnetEnv, userAgent, system string, maxTokens int) int {
	t.Helper()
	user := fmt.Sprintf(`{\"device_id\":\"%s\",\"account_uuid\":\"\",\"session_id\":\"%s\"}`, strings.Repeat("a", 64), magnetSession)
	body := fmt.Sprintf(`{"model":"claude-sonnet-4.5","max_tokens":%d,"stream":false,%s"metadata":{"user_id":"%s"},"messages":[{"role":"user","content":"hi"}]}`, maxTokens, system, user)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
	for k, v := range map[string]string{
		"Content-Type": "application/json", "User-Agent": userAgent, "X-App": "cli",
		"anthropic-beta": "claude-code-20250219", "anthropic-version": "2023-06-01",
	} {
		c.Request.Header.Set(k, v)
	}
	c.Set(string(middleware.ContextKeyAPIKey), env.key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9504})
	env.h.Messages(c)
	return rec.Code
}

// claudeCodeOnlySettingRepo 没有任何设置项：客户端版本检查按默认放行。
type claudeCodeOnlySettingRepo struct{ service.SettingRepository }

func (claudeCodeOnlySettingRepo) GetValue(context.Context, string) (string, error) {
	return "", service.ErrSettingNotFound
}

func (claudeCodeOnlySettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

func TestGatewayMessagesClaudeCodeOnlyAccount(t *testing.T) {
	const (
		cli      = "claude-cli/2.1.358 (external, cli)"
		ccSystem = `"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}],`
	)
	for _, tc := range []struct {
		name, ua, system string
		maxTokens        int
		want             int64
	}{
		{"普通客户端", "Go-http-client/1.1", ccSystem, 16, 9502},
		{"CLI UA 但缺客户端特征", cli, "", 16, 9502},
		{"真实 Claude Code", cli, ccSystem, 16, 9501},
		{"max_tokens=1 探测沿用放行", cli, "", 1, 9501},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newMagnetEnv(t, 9501, nil)
			env.h.settingService = service.NewSettingService(claudeCodeOnlySettingRepo{}, env.h.cfg)
			env.cheap.Extra[service.AccountExtraClaudeCodeOnly] = true
			require.Equal(t, http.StatusOK, runClaudeCodeOnlyMessages(t, env, tc.ua, tc.system, tc.maxTokens))
			require.Equal(t, []int64{tc.want}, env.upstream.calls)
			require.Equal(t, tc.want, env.mem.bindings[magnetSession])
		})
	}
}

func TestClassifySelectionFailureClientRestricted(t *testing.T) {
	fallback := noAccountErrorClassification{Status: http.StatusServiceUnavailable, ErrType: "api_error"}
	require.Equal(t, http.StatusServiceUnavailable, classifySelectionFailureError(
		fmt.Errorf("no available accounts (total=1 model_rate_limited=0 client_restricted=1)"), fallback).Status)
	require.Equal(t, http.StatusTooManyRequests, classifySelectionFailureError(
		fmt.Errorf("no available accounts (total=2 model_rate_limited=1 client_restricted=1)"), fallback).Status)
	notFound := noAccountErrorClassification{Status: http.StatusNotFound, ModelNotFound: true}
	require.Equal(t, http.StatusNotFound, classifySelectionFailureError(
		fmt.Errorf("no available accounts (total=1 client_restricted=1)"), notFound).Status)
}
