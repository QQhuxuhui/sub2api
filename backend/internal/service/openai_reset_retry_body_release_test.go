//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 合并上游 v0.2.30 的 T1：#9198 的「首输出前连接重置同号重放一次」与二开的「上游 2xx 后
// 提前释放改写体」叠加时，重放会发出空请求体。修复是在两个重放调用点加 body != nil：
// 改写体已释放就不重放，按原错误换号（交给 handler 换到其它账号用入口原文重发）。

// runResetRetryWithBodyRelease 在带请求体预算的上下文里跑一次必触发改写的流式 Forward
// （API Key + use_responses_api + max_tokens，会改写出独立副本），上游按 upstream 脚本应答。
func runResetRetryWithBodyRelease(t *testing.T, earlyRelease bool, upstream *openAIResetRetryUpstream) (*OpenAIForwardResult, error) {
	t.Helper()
	setOpenAIPatchedBodyEarlyReleaseForTest(t, earlyRelease)
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"gpt-5","stream":true,"reasoning":{"effort":"minimal"},"max_tokens":1024,"input":[{"type":"message","role":"user","content":"hi"}]}`)
	budget := httputil.NewBodyMemoryBudget(1 << 20)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(release)
	require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, int64(len(body))))

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID: 9198, Name: "openai-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true},
		Status:      StatusActive, Schedulable: true,
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	return svc.Forward(ctx, c, account, body)
}

func streamResetBeforeOutputResponses() []*http.Response {
	return []*http.Response{
		openAIResetRetryStreamResponse("rid-reset-before-output", &openAIStreamReadThenErrorCloser{
			reader: strings.NewReader(""),
			err:    syscall.ECONNRESET,
		}),
		openAIResetRetryStreamResponse("rid-retry-ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
	}
}

// 上游已回 2xx、改写体已提前释放，随后在首个客户端字节前流内连接重置：
// 不得同号重放（会发出空请求体），上游只被调用一次，返回可换号的 failover 错误。
func TestOpenAIResetRetry_SkippedAfterPatchedBodyReleased(t *testing.T) {
	upstream := &openAIResetRetryUpstream{responses: streamResetBeforeOutputResponses()}

	result, err := runResetRetryWithBodyRelease(t, true, upstream)

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr, "the original failover must reach the handler so another account replays the entry body")
	require.True(t, failoverErr.ConnectionResetBeforeOutput, "precondition: this is the #9198 reset window")
	require.Len(t, upstream.requests, 1, "a released body must not be replayed on the same account")
	require.Len(t, upstream.bodies, 1)
	require.NotEmpty(t, upstream.bodies[0])
	for _, sent := range upstream.bodies {
		require.NotEmpty(t, sent, "an empty request body must never be sent upstream")
	}
}

// 对照组：关闭提前释放（body 仍在）时按上游 #9198 同号重放一次，重放的报文与首次逐字节一致。
func TestOpenAIResetRetry_ReplaysOnceWhenBodyNotReleased(t *testing.T) {
	upstream := &openAIResetRetryUpstream{responses: streamResetBeforeOutputResponses()}

	result, err := runResetRetryWithBodyRelease(t, false, upstream)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 2, "reset before any client byte is replayed exactly once")
	require.Len(t, upstream.bodies, 2)
	require.NotEmpty(t, upstream.bodies[0])
	require.Equal(t, upstream.bodies[0], upstream.bodies[1], "the replay must resend the same request body")
	require.Equal(t, 5, result.Usage.InputTokens)
}

// 提前释放只在上游 2xx 之后发生；响应头之前的传输层重置时改写体尚在，第一个调用点照常重放。
func TestOpenAIResetRetry_TransportResetBeforeHeadersStillReplaysWithEarlyRelease(t *testing.T) {
	upstream := &openAIResetRetryUpstream{
		errors: []error{syscall.ECONNRESET, nil},
		responses: []*http.Response{
			nil,
			openAIResetRetryStreamResponse("rid-retry-after-header-reset", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
		},
	}

	result, err := runResetRetryWithBodyRelease(t, true, upstream)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 2)
	require.Len(t, upstream.bodies, 2)
	require.NotEmpty(t, upstream.bodies[0])
	require.Equal(t, upstream.bodies[0], upstream.bodies[1])
}
