package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type fillInstructionsRepo struct {
	SettingRepository

	mu    sync.Mutex
	value string
	err   error
	// block 非 nil 时 GetValue 先读出当前值再阻塞，模拟“读到旧值后才返回”。
	block   chan struct{}
	entered chan struct{}
}

func (r *fillInstructionsRepo) GetValue(context.Context, string) (string, error) {
	r.mu.Lock()
	value, err, block, entered := r.value, r.err, r.block, r.entered
	r.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if block != nil {
		<-block
	}
	return value, err
}

func (r *fillInstructionsRepo) Set(_ context.Context, _, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.value = value
	return nil
}

func resetOpenAIFillInstructionsForTest(t *testing.T) {
	t.Helper()
	reset := func() {
		require.Eventually(t, func() bool { return !openAIFillInstructionsRefreshing.Load() }, time.Second, time.Millisecond)
		openAIFillInstructionsCache.Store(nil)
		openAIFillInstructionsGen.Add(1)
	}
	reset()
	t.Cleanup(reset)
}

func newFillInstructionsService(repo SettingRepository) *OpenAIGatewayService {
	cfg := structuredInputRetryTestConfig()
	return &OpenAIGatewayService{cfg: cfg, settingService: NewSettingService(repo, &config.Config{})}
}

// enableFillInstructions 保存开关，缓存立即生效。
func enableFillInstructions(t *testing.T, s *OpenAIGatewayService, groupIDs ...int64) {
	t.Helper()
	_, err := s.settingService.SetOpenAIFillInstructionsGroupIDs(context.Background(), groupIDs)
	require.NoError(t, err)
}

func fillInstructionsContext(path string, groupID int64) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	if groupID > 0 {
		c.Set("api_key", &APIKey{ID: 1, GroupID: &groupID})
	}
	return c
}

func fillInstructionsAccount() *Account {
	return &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}}
}

func TestFillOpenAIEmptyInstructions_Body(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	enableFillInstructions(t, s, 4)

	for name, body := range map[string]string{
		"missing": `{"model":"m","input":"hi"}`,
		"null":    `{"model":"m","instructions":null,"input":"hi"}`,
		"empty":   `{"model":"m","instructions":"","input":"hi"}`,
		"blank":   `{"model":"m","instructions":" \n\t ","input":"hi"}`,
	} {
		t.Run(name, func(t *testing.T) {
			original := []byte(body)
			got := s.fillOpenAIEmptyInstructions(fillInstructionsContext("/v1/responses", 4), fillInstructionsAccount(), original)
			require.Equal(t, ".", gjson.GetBytes(got, "instructions").String())
			require.Equal(t, "hi", gjson.GetBytes(got, "input").String())
			require.Equal(t, body, string(original), "不得修改入参")
		})
	}

	for name, body := range map[string]string{
		"present": `{"instructions":"be brief","input":"hi"}`,
		"array":   `{"instructions":[],"input":"hi"}`,
		"number":  `{"instructions":1}`,
		"notJSON": `hello`,
		"jsonArr": `[1]`,
		"nothing": ``,
	} {
		t.Run(name, func(t *testing.T) {
			got := s.fillOpenAIEmptyInstructions(fillInstructionsContext("/v1/responses", 4), fillInstructionsAccount(), []byte(body))
			require.Equal(t, body, string(got))
		})
	}
}

func TestFillOpenAIEmptyInstructions_Conditions(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	enableFillInstructions(t, s, 4)
	body := []byte(`{"model":"m","input":"hi"}`)

	unchanged := func(name string, c *gin.Context, account *Account) {
		t.Helper()
		got := s.fillOpenAIEmptyInstructions(c, account, body)
		require.Equal(t, string(body), string(got), name)
		require.Same(t, &body[0], &got[0], name+"：应返回入参切片")
	}
	ok := fillInstructionsContext("/v1/responses", 4)
	oauth := fillInstructionsAccount()
	oauth.Type = AccountTypeOAuth
	grok := fillInstructionsAccount()
	grok.Platform = PlatformGrok
	passthrough := fillInstructionsAccount()
	passthrough.Extra = map[string]any{"openai_passthrough": true}
	require.True(t, passthrough.IsOpenAIPassthroughEnabled())

	unchanged("nil account", ok, nil)
	unchanged("oauth", ok, oauth)
	unchanged("grok", ok, grok)
	unchanged("passthrough", ok, passthrough)
	unchanged("nil context", nil, fillInstructionsAccount())
	unchanged("compact", fillInstructionsContext("/v1/responses/compact", 4), fillInstructionsAccount())
	unchanged("no api key", fillInstructionsContext("/v1/responses", 0), fillInstructionsAccount())
	unchanged("other group", fillInstructionsContext("/v1/responses", 3), fillInstructionsAccount())

	enableFillInstructions(t, s)
	unchanged("disabled", ok, fillInstructionsAccount())
}

func TestFillOpenAIEmptyInstructions_BuildUpstreamRequest(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	body := []byte(`{"model":"m","input":"hi"}`)
	outbound := func() []byte {
		c := fillInstructionsContext("/v1/responses", 4)
		req, err := s.buildUpstreamRequest(context.Background(), c, fillInstructionsAccount(), body, "sk-test", true, "", false)
		require.NoError(t, err)
		sent, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.EqualValues(t, len(sent), req.ContentLength)
		return sent
	}

	enableFillInstructions(t, s)
	require.Equal(t, string(body), string(outbound()))
	enableFillInstructions(t, s, 4)
	require.Equal(t, ".", gjson.GetBytes(outbound(), "instructions").String())
	require.Equal(t, `{"model":"m","input":"hi"}`, string(body))
}

// 兼容入口：开关前后的出站正文只多一个顶层 instructions，客户端提示词原样保留；
// 透传账号经兼容入口也不改。
func TestFillOpenAIEmptyInstructions_CompatEntrypoints(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	upstream := &httpUpstreamRecorder{}
	s := newFillInstructionsService(&fillInstructionsRepo{})
	s.httpUpstream = upstream

	entries := map[string]func(c *gin.Context, account *Account){
		"/v1/chat/completions": func(c *gin.Context, account *Account) {
			body := []byte(`{"model":"gpt-5.4","messages":[{"role":"system","content":"my rules"},{"role":"user","content":"hello"}],"stream":false}`)
			_, _ = s.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
		},
		"/v1/messages": func(c *gin.Context, account *Account) {
			body := []byte(`{"model":"gpt-5.4","max_tokens":16,"system":"my rules","messages":[{"role":"user","content":"hello"}],"stream":false}`)
			_, _ = s.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
		},
	}
	for path, run := range entries {
		t.Run(path, func(t *testing.T) {
			outbound := func(account *Account, groups ...int64) []byte {
				enableFillInstructions(t, s, groups...)
				upstream.bodies = nil
				upstream.resp = &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"stop here"}}`)),
				}
				run(fillInstructionsContext(path, 4), account)
				require.NotEmpty(t, upstream.bodies)
				return bytes.Clone(upstream.bodies[0])
			}

			off := outbound(structuredInputRetryTestAccount())
			on := outbound(structuredInputRetryTestAccount(), 4)
			require.Empty(t, gjson.GetBytes(off, "instructions").String())
			require.Equal(t, ".", gjson.GetBytes(on, "instructions").String())
			require.Equal(t, gjson.GetBytes(off, "input").Raw, gjson.GetBytes(on, "input").Raw)
			require.Contains(t, gjson.GetBytes(on, "input").Raw, "my rules")

			passthrough := structuredInputRetryTestAccount()
			if passthrough.Extra == nil {
				passthrough.Extra = map[string]any{}
			}
			passthrough.Extra["openai_passthrough"] = true
			require.Empty(t, gjson.GetBytes(outbound(passthrough, 4), "instructions").String())
		})
	}
}

func TestFillOpenAIEmptyInstructions_HotPathNeverWaitsForDB(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	repo := &fillInstructionsRepo{value: `[4]`, block: make(chan struct{}), entered: make(chan struct{}, 1)}
	s := newFillInstructionsService(repo)

	// 冷启动：读库还卡着，立即按关闭返回。
	require.False(t, s.openAIFillInstructionsEnabled(4))
	<-repo.entered
	require.False(t, s.openAIFillInstructionsEnabled(4))
	close(repo.block)
	require.Eventually(t, func() bool { return s.openAIFillInstructionsEnabled(4) }, time.Second, time.Millisecond)
}

func TestFillOpenAIEmptyInstructions_StaleRefreshCannotOverrideSave(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	repo := &fillInstructionsRepo{value: `[4]`, block: make(chan struct{}), entered: make(chan struct{}, 1)}
	s := newFillInstructionsService(repo)

	require.False(t, s.openAIFillInstructionsEnabled(4))
	<-repo.entered // 刷新已读到旧值 [4]，尚未发布
	enableFillInstructions(t, s)
	close(repo.block)
	require.Eventually(t, func() bool { return !openAIFillInstructionsRefreshing.Load() }, time.Second, time.Millisecond)
	require.False(t, s.openAIFillInstructionsEnabled(4))
}

func TestFillOpenAIEmptyInstructions_LoadErrorKeepsPrevious(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	repo := &fillInstructionsRepo{}
	s := newFillInstructionsService(repo)
	enableFillInstructions(t, s, 4)

	repo.mu.Lock()
	repo.err = errors.New("db down")
	repo.mu.Unlock()
	expired := *openAIFillInstructionsCache.Load()
	expired.expiresAt = 0
	openAIFillInstructionsCache.Store(&expired)

	require.True(t, s.openAIFillInstructionsEnabled(4))
	require.Eventually(t, func() bool {
		return !openAIFillInstructionsRefreshing.Load() && openAIFillInstructionsCache.Load().expiresAt > 0
	}, time.Second, time.Millisecond)
	require.True(t, s.openAIFillInstructionsEnabled(4))
}

func TestFillOpenAIEmptyInstructions_ConcurrentSaves(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(enable bool) {
			defer wg.Done()
			ids := []int64{}
			if enable {
				ids = []int64{4}
			}
			_, _ = s.settingService.SetOpenAIFillInstructionsGroupIDs(context.Background(), ids)
		}(i%2 == 0)
	}
	wg.Wait()
	stored, err := s.settingService.GetOpenAIFillInstructionsGroupIDs(context.Background())
	require.NoError(t, err)
	require.Equal(t, len(stored) == 1, s.openAIFillInstructionsEnabled(4))
}

// chat 入口回退到 raw chat completions 时，只有第一次（responses）出站补点。
func TestFillOpenAIEmptyInstructions_RawChatFallbackUntouched(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`)),
		},
		{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"c","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)),
		},
	}}
	s := newFillInstructionsService(&fillInstructionsRepo{})
	s.httpUpstream = upstream
	enableFillInstructions(t, s, 4)

	body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	c := fillInstructionsContext("/v1/chat/completions", 4)
	_, err := s.ForwardAsChatCompletions(context.Background(), c, structuredInputRetryTestAccount(), body, "", "")
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, ".", gjson.GetBytes(upstream.bodies[0], "instructions").String())
	require.JSONEq(t, string(body), string(upstream.bodies[1]))
}
