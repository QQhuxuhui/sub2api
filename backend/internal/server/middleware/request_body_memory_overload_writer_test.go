package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestBodyMemoryOverloadErrorShapeByProtocol(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const message = "Request body buffering capacity is exhausted; retry later"
	reject := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		require.True(t, RejectRequestBodyMemoryOverload(c, pkghttputil.ErrRequestBodyMemoryBudget))
		require.True(t, c.IsAborted())
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Equal(t, "1", w.Header().Get("Retry-After"))
		return w
	}

	for _, path := range []string{"/v1/responses", "/responses", "/v1/chat/completions", "/backend-api/codex/responses"} {
		t.Run("openai "+path, func(t *testing.T) {
			var got map[string]map[string]any
			require.NoError(t, json.Unmarshal(reject(path).Body.Bytes(), &got))
			// 可重试的服务端错误：不能带 invalid_request_error / model_not_found。
			require.Equal(t, map[string]any{"message": message, "type": "service_unavailable"}, got["error"])
		})
	}

	// Google、Anthropic 协议沿用通用写入器，输出与改动前逐字节相同。
	for _, tt := range []struct {
		path   string
		writer GatewayErrorWriter
	}{
		{"/v1beta/models/gemini-pro:generateContent", GoogleErrorWriter},
		{"/antigravity/v1beta/models/x:streamGenerateContent", GoogleErrorWriter},
		{"/v1beta/interactions", GoogleErrorWriter},
		{"/v1/interactions", GoogleErrorWriter},
		{"/v1/messages", AnthropicErrorWriter},
	} {
		t.Run(tt.path, func(t *testing.T) {
			want := httptest.NewRecorder()
			wc, _ := gin.CreateTestContext(want)
			wc.Request = httptest.NewRequest(http.MethodPost, tt.path, nil)
			tt.writer(wc, http.StatusServiceUnavailable, message)
			require.Equal(t, want.Body.String(), reject(tt.path).Body.String())
		})
	}

	t.Run("other errors are not handled", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		require.False(t, RejectRequestBodyMemoryOverload(c, http.ErrBodyReadAfterClose))
		require.False(t, c.IsAborted())
	})
}
