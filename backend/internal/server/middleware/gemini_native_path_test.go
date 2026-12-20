package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestIsGeminiNativePath(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1beta/models/x:generateContent": true,
		"/v1beta/interactions":             true,
		"/antigravity/v1beta/models":       true,
		"/v1/interactions":                 true,
		"/v1/interactions/int_1":           true,
		"/v1/interactionsx":                false,
		"/v1/responses":                    false,
		"/v1/messages":                     false,
	} {
		require.Equalf(t, want, IsGeminiNativePath(path), path)
	}
	require.True(t, allowGoogleQueryKey("/v1/interactions"))
	require.False(t, allowGoogleQueryKey("/v1/chat/completions"))
}

func TestGeminiInteractionsV1PathUsesGoogleErrorFormat(t *testing.T) {
	// 超时：两版本都是 Google 格式。
	for _, path := range []string{"/v1beta/interactions", "/v1/interactions", "/v1/interactions/int_1"} {
		body := timeoutErrorBody(path, 30)
		errObj, ok := body["error"].(gin.H)
		require.Truef(t, ok, path)
		require.Equalf(t, http.StatusGatewayTimeout, errObj["code"], path)
	}
	// 重复字段 / 字段冲突：Google 格式（error.status）。
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"/v1beta/interactions", "/v1/interactions"} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		writeGatewayInvalidRequest(c, http.StatusBadRequest, "dup")
		require.Containsf(t, rec.Body.String(), `"status":"INVALID_ARGUMENT"`, path)
	}
	platform, protocol := ingressRejectRoute("/v1/interactions")
	require.Equal(t, "gemini", platform)
	require.Equal(t, "google", protocol)
}
