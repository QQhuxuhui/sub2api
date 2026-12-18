//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 合并上游 v0.2.30 的 Q5（D6）：上游在 CC→原生 Anthropic 转发里自动加顶层 cache_control
// （applyChatCompletionsAnthropicAutoCache）。二开的「抹掉缓存写入」只对 PlatformOpenAI
// 生效，而 CC→原生 Anthropic 只有多协议供应商（kimi 等，provider_profile.go）才会进入，
// 两者目前无交集，所以没写代码。这里锁定这一现状：哪天 OpenAI 平台能解析出 Anthropic 协议，
// 这些测试会失败，提醒重新评估 D6。

func stripCacheOpenAIAPIKeyAccount(extra map[string]any, credentials map[string]any) *Account {
	creds := map[string]any{"api_key": "sk-test", "base_url": "http://upstream.example"}
	for k, v := range credentials {
		creds[k] = v
	}
	return &Account{
		ID: 9601, Name: "openai-apikey-strip", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Status: StatusActive, Schedulable: true, Credentials: creds, Extra: extra,
	}
}

func TestQ5_OpenAIPlatformIsNotAMultiProtocolProvider(t *testing.T) {
	require.Nil(t, LookupProviderProfile(PlatformOpenAI), "an OpenAI provider profile would let strip-cache accounts reach native Anthropic: re-evaluate D6")
	require.False(t, IsMultiProtocolAPIKeyProvider(PlatformOpenAI))
}

func TestQ5_StripCacheAccountsNeverResolveToAnthropicForChatCompletions(t *testing.T) {
	for name, tc := range map[string]struct {
		account *Account
		want    string
	}{
		"plain api key, strip on by default": {
			account: stripCacheOpenAIAPIKeyAccount(nil, nil),
			want:    APIProtocolResponses,
		},
		"plain api key, strip explicitly on": {
			account: stripCacheOpenAIAPIKeyAccount(map[string]any{openAIStripCacheCreationKey: true}, nil),
			want:    APIProtocolResponses,
		},
		"probe says no Responses → default Chat Completions": {
			account: stripCacheOpenAIAPIKeyAccount(map[string]any{openAIStripCacheCreationKey: true, openai_compat.ExtraKeyResponsesSupported: false}, nil),
			want:    APIProtocolChatCompletions,
		},
		"api_protocol=anthropic credential is ignored on OpenAI": {
			account: stripCacheOpenAIAPIKeyAccount(map[string]any{openAIStripCacheCreationKey: true, openai_compat.ExtraKeyResponsesSupported: false},
				map[string]any{"api_protocol": APIProtocolAnthropic}),
			want: APIProtocolChatCompletions,
		},
		"api_protocol=adaptive credential is ignored on OpenAI": {
			account: stripCacheOpenAIAPIKeyAccount(map[string]any{openAIStripCacheCreationKey: true},
				map[string]any{"api_protocol": APIProtocolAdaptive}),
			want: APIProtocolResponses,
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.True(t, tc.account.StripsOpenAICacheCreation(), "precondition: strip cache creation is on")
			require.False(t, tc.account.IsAnthropicProtocol())
			for _, model := range []string{"claude-opus-5-5", "gpt-5.5"} {
				got := resolveUpstreamProtocol(tc.account, APIProtocolChatCompletions, model, nil)
				require.NotEqual(t, APIProtocolAnthropic, got, "model %s", model)
				require.Equal(t, tc.want, got, "model %s", model)
				// 即便上游模型目录声称只支持 anthropic，非按模型分流账号也不看目录。
				got = resolveUpstreamProtocol(tc.account, APIProtocolChatCompletions, model, []string{APIProtocolAnthropic})
				require.NotEqual(t, APIProtocolAnthropic, got, "model %s with anthropic-only catalog", model)
			}
		})
	}
}

// 走一遍真实的 ForwardAsChatCompletions：开着抹掉缓存写入的普通 OpenAI API Key 账号，
// 用 claude 模型发 CC 请求，上游收到的是原生 Chat Completions，不是 /v1/messages，
// 请求体也没有被加上顶层 cache_control。
func TestQ5_ChatCompletionsOnStripCacheAccountSkipsAnthropicAutoCache(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}],"stream":false}`)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"chatcmpl_q5","object":"chat.completion","model":"claude-opus-5-5","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`,
		)),
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	account := stripCacheOpenAIAPIKeyAccount(map[string]any{openAIStripCacheCreationKey: true, openai_compat.ExtraKeyResponsesSupported: false}, nil)
	require.True(t, account.StripsOpenAICacheCreation())

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	c.Request.Header.Set("Content-Type", "application/json")

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 1)
	path := upstream.lastReq.URL.Path
	require.True(t, strings.HasSuffix(path, "/chat/completions"), "default Chat Completions upstream, got %s", path)
	require.NotContains(t, path, "/messages", "must not enter native Anthropic forwarding")
	require.False(t, gjson.GetBytes(upstream.lastBody, "cache_control").Exists(), "no top-level automatic cache_control: %s", upstream.lastBody)
	require.NotContains(t, string(upstream.lastBody), "cache_control")
}
