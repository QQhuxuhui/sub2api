//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const (
	idleSwitchCreatedFrame = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n"
	idleSwitchDeltaFrame   = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"
)

// runIdleSwitchStream sends frames to a pool-mode API-key account's stream and
// then leaves the upstream silent until the gateway gives up.
func runIdleSwitchStream(t *testing.T, gateway config.GatewayConfig, policy *OpenAIFailoverPolicy, frames string) (error, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	gateway.MaxLineSize = defaultMaxLineSize
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: gateway}}
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	go func() { _, _ = io.WriteString(pw, frames) }()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request = c.Request.WithContext(WithOpenAIFailoverPolicy(c.Request.Context(), policy))
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
	account := &Account{ID: 1047, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"pool_mode": true, "pool_mode_retry_status_codes": []any{float64(429), float64(502), float64(503)},
	}}
	_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "model", "model")
	return err, rec.Body.String()
}

func TestOpenAIStreamIdleSwitchMarksOnlyOptedInGroups(t *testing.T) {
	// An enabled group whose rule table is empty still opts in.
	enabled := newOpenAIFailoverPolicy(defaultOpenAIFailoverConfig())
	for _, tc := range []struct {
		name          string
		policy        *OpenAIFailoverPolicy
		gateway       config.GatewayConfig
		wantSkip      bool
		wantKeepalive bool
	}{
		{name: "enabled", policy: enabled, gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}, wantSkip: true},
		{name: "enabled after keepalive", policy: enabled, gateway: config.GatewayConfig{StreamDataIntervalTimeout: 2, StreamKeepaliveInterval: 1}, wantSkip: true, wantKeepalive: true},
		{name: "disabled", policy: nil, gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err, body := runIdleSwitchStream(t, tc.gateway, tc.policy, idleSwitchCreatedFrame)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Contains(t, string(failoverErr.ResponseBody), "idle timeout before model output")
			require.Equal(t, tc.wantSkip, failoverErr.SkipSameAccountRetry)
			require.Equal(t, tc.wantKeepalive, body != "")
			// The account's health verdict must not depend on the switch.
			require.True(t, failoverErr.RetryableOnSameAccount)
			_, _, counted := classifyOpenAIAPIKeyHealthFailure(err)
			require.False(t, counted, "idle timeouts must stay out of the API-key health breaker")
		})
	}
}

func TestOpenAIStreamIdleSwitchNeverReplaysPartialOutput(t *testing.T) {
	err, body := runIdleSwitchStream(t, config.GatewayConfig{StreamDataIntervalTimeout: 1},
		newOpenAIFailoverPolicy(defaultOpenAIFailoverConfig()), idleSwitchCreatedFrame+idleSwitchDeltaFrame)
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.NotErrorAs(t, err, &failoverErr)
	require.Contains(t, body, "hello")
	require.Contains(t, body, "stream_timeout")
}

func TestOpenAIStreamIdleSwitchLeavesFirstOutputTimeoutAlone(t *testing.T) {
	err, _ := runIdleSwitchStream(t, config.GatewayConfig{OpenAIFirstOutputTimeoutSeconds: 1},
		newOpenAIFailoverPolicy(defaultOpenAIFailoverConfig()), idleSwitchCreatedFrame)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.NotContains(t, string(failoverErr.ResponseBody), "idle timeout before model output")
	require.False(t, failoverErr.SkipSameAccountRetry)
}

func TestMarkOpenAIStreamIdleSwitchNilSafe(t *testing.T) {
	require.NotPanics(t, func() {
		markOpenAIStreamIdleSwitch(context.Background(), nil)
	})
}
