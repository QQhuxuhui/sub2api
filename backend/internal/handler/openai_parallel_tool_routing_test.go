package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMarkOpenAIParallelToolRouting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"input":"do four things","tools":[{"type":"function","name":"a"},{"type":"function","name":"b"}]}`)
	newCtx := func(userAgent, originator string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", userAgent)
		if originator != "" {
			c.Request.Header.Set("originator", originator)
		}
		return c
	}
	// The mark is only observable through selection; a marked ctx differs from its parent.
	marked := func(c *gin.Context, platform string, b []byte) bool {
		parent := context.Background()
		return markOpenAIParallelToolRouting(c, parent, platform, service.OpenAIParallelToolFormatResponses, b) != parent
	}

	require.True(t, marked(newCtx("Go-http-client/2.0", ""), service.PlatformOpenAI, body))
	require.False(t, marked(newCtx("codex_cli_rs/0.178.0 (Ubuntu 22.4.0; x86_64) xterm-256color", ""), service.PlatformOpenAI, body), "Codex CLI is exempt")
	require.False(t, marked(newCtx("Codex Desktop/0.178.0-alpha.5 (Windows 10.0.26300; x86_64)", ""), service.PlatformOpenAI, body), "Codex Desktop is exempt")
	require.False(t, marked(newCtx("Go-http-client/2.0", "codex_cli_rs"), service.PlatformOpenAI, body), "a Codex originator is exempt")
	require.False(t, marked(newCtx("Go-http-client/2.0", ""), service.PlatformGrok, body), "only the OpenAI platform")
	require.False(t, marked(newCtx("Go-http-client/2.0", ""), service.PlatformOpenAI, []byte(`{"input":"x","tools":[{"type":"function","name":"a"}]}`)), "one tool")
	require.False(t, markOpenAIParallelToolRouting(nil, context.Background(), service.PlatformOpenAI, service.OpenAIParallelToolFormatResponses, body) != context.Background())
}
