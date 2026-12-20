//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type interactionsUpstreamFunc struct {
	calls atomic.Int32
	mu    sync.Mutex
	reqs  []*http.Request
	fn    func(req *http.Request, n int) (*http.Response, error)
}

func (u *interactionsUpstreamFunc) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	n := int(u.calls.Add(1))
	u.mu.Lock()
	u.reqs = append(u.reqs, req)
	u.mu.Unlock()
	return u.fn(req, n)
}

func (u *interactionsUpstreamFunc) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func interactionsJSONResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func interactionsSSEResponse(body io.Reader) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(body)}
}

type interactionsRateLimitRepo struct {
	AccountRepository
	rateLimited atomic.Int32
}

func (r *interactionsRateLimitRepo) SetRateLimited(context.Context, int64, time.Time) error {
	r.rateLimited.Add(1)
	return nil
}

func (r *interactionsRateLimitRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return nil
}

func newInteractionsTestService(fn func(req *http.Request, n int) (*http.Response, error)) (*GeminiMessagesCompatService, *interactionsUpstreamFunc) {
	up := &interactionsUpstreamFunc{fn: fn}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxSameAccountRetriesGemini = 1
	return &GeminiMessagesCompatService{httpUpstream: up, cfg: cfg, accountRepo: &interactionsRateLimitRepo{}}, up
}

func newInteractionsTestContext(ctx context.Context) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", nil).WithContext(ctx)
	return c, rec
}

func interactionsTestAccount() *Account {
	return &Account{ID: 1201, Name: "aistudio", Platform: PlatformGemini, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k-1", "base_url": "http://upstream.local", GeminiInteractionsCredentialKey: true}}
}

const interactionsOKBody = `{"id":"int_1797693522176657552_3248465","object":"interaction","model":"gemini-3-flash-preview","status":"completed","usage":{"total_input_tokens":763,"total_cached_tokens":100,"total_output_tokens":170,"total_thought_tokens":311,"total_tool_use_tokens":7,"total_tokens":1244}}`

func TestGeminiInteractionsUsageMapping(t *testing.T) {
	u := geminiInteractionsUsage{available: true, input: 763, cached: 100, output: 170, thought: 311, toolUse: 7}
	got := u.claudeUsage()
	require.Equal(t, 663, got.InputTokens)
	require.Equal(t, 100, got.CacheReadInputTokens)
	require.Equal(t, 481, got.OutputTokens)
	require.Equal(t, 0, (geminiInteractionsUsage{input: 5, cached: 9}).claudeUsage().InputTokens)
}

func TestValidGeminiInteractionID(t *testing.T) {
	require.True(t, ValidGeminiInteractionID("int_1797693471773718523_3248283"))
	require.True(t, ValidGeminiInteractionID("v1_Abc-123.x=~:"))
	for _, bad := range []string{"", "a/b", "a?b", "a#b", "a%2F", "a b", "a\"b", "a\\b", strings.Repeat("x", 513), "中文"} {
		require.Falsef(t, ValidGeminiInteractionID(bad), "%q", bad)
	}
}

func TestIsGeminiInteractionsAccount(t *testing.T) {
	require.True(t, IsGeminiInteractionsAccount(interactionsTestAccount()))
	off := interactionsTestAccount()
	off.Credentials[GeminiInteractionsCredentialKey] = false
	require.False(t, IsGeminiInteractionsAccount(off))
	noKey := interactionsTestAccount()
	noKey.Credentials["api_key"] = " "
	require.False(t, IsGeminiInteractionsAccount(noKey))
	oauth := interactionsTestAccount()
	oauth.Type = AccountTypeOAuth
	require.False(t, IsGeminiInteractionsAccount(oauth))
	other := interactionsTestAccount()
	other.Platform = PlatformAntigravity
	require.False(t, IsGeminiInteractionsAccount(other))
}

func TestForwardInteractionsNonStreamBindsAndBills(t *testing.T) {
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusOK, interactionsOKBody), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	var boundID string
	res, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{
		Method: http.MethodPost, Body: []byte(`{"model":"m-up","input":"hi"}`), OriginalModel: "m", MappedModel: "m-up",
		OnInteractionID: func(_ context.Context, id string) error {
			require.Empty(t, rec.Body.String(), "binding must be written before the response")
			boundID = id
			return nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, "int_1797693522176657552_3248465", boundID)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, interactionsOKBody, rec.Body.String())
	require.Equal(t, 663, res.Usage.InputTokens)
	require.Equal(t, 100, res.Usage.CacheReadInputTokens)
	require.Equal(t, 481, res.Usage.OutputTokens)
	require.Equal(t, "m", res.Model)
	require.Equal(t, "m-up", res.UpstreamModel)
	require.Equal(t, "gemini-3-flash-preview", res.UpstreamResponseModel)

	req := up.reqs[0]
	require.Equal(t, "http://upstream.local/v1beta/interactions", req.URL.String())
	require.Equal(t, "k-1", req.Header.Get("x-goog-api-key"))
}

func TestForwardInteractionsStreamURLHasAltSSE(t *testing.T) {
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader("data: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_1\"}}\n\n")), nil
	})
	c, _ := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.Equal(t, "alt=sse", up.reqs[0].URL.RawQuery)
}

func TestForwardInteractionsStoreDisabledSkipsBinding(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusOK, `{"object":"interaction","usage":{"total_input_tokens":3}}`), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	res, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	require.NoError(t, err, "without a binding callback a missing id is not an error")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 3, res.Usage.InputTokens)
}

func TestForwardInteractionsInvalidUpstreamIDIsUnknownOutcome(t *testing.T) {
	for _, body := range []string{`{"usage":{}}`, `{"id":"bad/id"}`} {
		svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
			return interactionsJSONResponse(http.StatusOK, body), nil
		})
		c, rec := newInteractionsTestContext(context.Background())
		called := false
		_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`),
			OnInteractionID: func(context.Context, string) error { called = true; return nil }})
		var unknown *GeminiInteractionUnknownOutcomeError
		require.ErrorAs(t, err, &unknown)
		require.False(t, called)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Contains(t, rec.Body.String(), geminiInteractionsMsgInvalidID)
	}
}

func TestForwardInteractionsInvalidJSONIsUnknownOutcome(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusOK, `{"id":`), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	var unknown *GeminiInteractionUnknownOutcomeError
	require.ErrorAs(t, err, &unknown)
	require.Equal(t, http.StatusBadGateway, rec.Code)
}

func TestForwardInteractionsBindFailureWritesNothing(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusOK, interactionsOKBody), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { return ErrGeminiInteractionBindingConflict }})
	var bindErr *GeminiInteractionBindPersistError
	require.ErrorAs(t, err, &bindErr)
	require.ErrorIs(t, err, ErrGeminiInteractionBindingConflict)
	require.Empty(t, rec.Body.String())
	require.False(t, c.Writer.Written())
}

const interactionsStreamOK = "event: interaction.created\n" +
	"data: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_s1\",\"status\":\"in_progress\"}}\n\n" +
	"data: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"hi\"}}\n\n" +
	"data: {\"event_type\":\"interaction.completed\",\"interaction\":{\"id\":\"int_s1\",\"model\":\"gemini-x\",\"usage\":{\"total_input_tokens\":50,\"total_cached_tokens\":0,\"total_output_tokens\":4,\"total_thought_tokens\":6}}}\n\n"

func TestForwardInteractionsStreamBindsBeforeFirstWrite(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(": keepalive\n\n" + interactionsStreamOK)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	var boundID string
	res, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(_ context.Context, id string) error {
			require.False(t, c.Writer.Written(), "nothing may reach the client before the binding is stored")
			boundID = id
			return nil
		}})
	require.NoError(t, err)
	require.Equal(t, "int_s1", boundID)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, ": keepalive\n\n"+interactionsStreamOK, rec.Body.String(), "events are passed through unchanged")
	require.Equal(t, 50, res.Usage.InputTokens)
	require.Equal(t, 10, res.Usage.OutputTokens)
	require.Equal(t, "gemini-x", res.UpstreamResponseModel)
	require.NotNil(t, res.FirstTokenMs)
	require.True(t, res.Stream)
}

func TestForwardInteractionsStreamCompletedFirstEventBinds(t *testing.T) {
	body := "data: {\"event_type\":\"interaction.completed\",\"interaction\":{\"id\":\"int_c\",\"usage\":{\"total_input_tokens\":9,\"total_output_tokens\":1}}}\n\n"
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(body)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	var boundID string
	res, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(_ context.Context, id string) error { boundID = id; return nil }})
	require.NoError(t, err)
	require.Equal(t, "int_c", boundID)
	require.Equal(t, body, rec.Body.String())
	require.Equal(t, 9, res.Usage.InputTokens)
}

func TestForwardInteractionsStreamExplicitErrorBeforeCreatedFailsOver(t *testing.T) {
	body := ": ping\n\nevent: error\ndata: {\"error\":{\"code\":503,\"message\":\"overloaded\"}}\n\n"
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(body)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { return nil }})
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Contains(t, string(failoverErr.ResponseBody), "overloaded")
	require.Empty(t, rec.Body.String())
	require.False(t, c.Writer.Written())
}

func TestForwardInteractionsStreamEOFBeforeCreatedIsUnknownOutcome(t *testing.T) {
	for name, body := range map[string]string{
		"empty":            "",
		"heartbeat only":   ": ping\n\n",
		"half created evt": "data: {\"event_type\":\"interaction.cre",
	} {
		t.Run(name, func(t *testing.T) {
			svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				return interactionsSSEResponse(strings.NewReader(body)), nil
			})
			c, rec := newInteractionsTestContext(context.Background())
			_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
				OnInteractionID: func(context.Context, string) error { return nil }})
			var unknown *GeminiInteractionUnknownOutcomeError
			require.ErrorAs(t, err, &unknown)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.Contains(t, rec.Body.String(), "may or may not have been created")
			require.EqualValues(t, 1, up.calls.Load(), "the request must not be replayed")
		})
	}
}

func TestForwardInteractionsStreamCreatedBindFailureLogsAndReturns(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(interactionsStreamOK)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { return errors.New("redis down") }})
	var bindErr *GeminiInteractionBindPersistError
	require.ErrorAs(t, err, &bindErr)
	require.Equal(t, "int_s1", bindErr.InteractionID)
	require.Empty(t, rec.Body.String())
}

func TestForwardInteractionsStreamIncompleteAfterCreatedStillReturnsResult(t *testing.T) {
	body := "data: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_p\"}}\n\ndata: {\"event_type\":\"step.delta\"}\n\n"
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(body)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	res, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { return nil }})
	require.NoError(t, err)
	require.Equal(t, body, rec.Body.String())
	require.Zero(t, res.Usage.InputTokens)
}

func TestForwardInteractionsStreamKeepsReadingAfterClientDisconnect(t *testing.T) {
	pr, pw := io.Pipe()
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(pr), nil
	})
	clientCtx, cancelClient := context.WithCancel(context.Background())
	c, _ := newInteractionsTestContext(clientCtx)
	bound := make(chan struct{})
	go func() {
		_, _ = io.WriteString(pw, "data: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_d\"}}\n\n")
		<-bound
		cancelClient()
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(pw, "data: {\"event_type\":\"interaction.completed\",\"interaction\":{\"id\":\"int_d\",\"usage\":{\"total_input_tokens\":42,\"total_output_tokens\":3}}}\n\n")
		_ = pw.Close()
	}()
	res, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { close(bound); return nil }})
	require.NoError(t, err)
	require.Equal(t, 42, res.Usage.InputTokens, "usage after the client left is still billed")
	require.True(t, res.ClientDisconnect)
}

func TestForwardInteractionsTransportErrorAfterSendIsNotReplayed(t *testing.T) {
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	var unknown *GeminiInteractionUnknownOutcomeError
	require.ErrorAs(t, err, &unknown)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.EqualValues(t, 1, up.calls.Load())
}

func TestForwardInteractionsDialErrorFailsOver(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
}

func TestForwardInteractions429RetriesThenFailsOver(t *testing.T) {
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusTooManyRequests, `{"error":{"code":429,"message":"slow down"}}`), nil
	})
	c, _ := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.EqualValues(t, 2, up.calls.Load(), "one same-account retry with MaxSameAccountRetriesGemini=1")
}

func TestForwardInteractionsPlain400PassesThrough(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusBadRequest, `{"error":{"code":400,"message":"bad input","status":"INVALID_ARGUMENT"}}`), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "bad input")
}

func TestForwardInteractionsGet404PassesThroughUnchanged(t *testing.T) {
	notFound := `{"error":{"code":404,"message":"interaction \"int_x\" was not found","status":"NOT_FOUND"}}`
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(http.StatusNotFound, notFound), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodGet, InteractionID: "int_x"})
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, notFound, rec.Body.String())
	require.Equal(t, "http://upstream.local/v1beta/interactions/int_x", up.reqs[0].URL.String())
	require.Equal(t, http.MethodGet, up.reqs[0].Method)
}

func TestForwardInteractionsWatchdogIdleWritesGatewayTimeout(t *testing.T) {
	oldTick := geminiInteractionsWatchdogTick
	geminiInteractionsWatchdogTick = 10 * time.Millisecond
	t.Cleanup(func() { geminiInteractionsWatchdogTick = oldTick })

	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		<-req.Context().Done() // 上游迟迟不回响应头
		return nil, req.Context().Err()
	})
	svc.cfg.Gateway.StreamDataIntervalTimeout = 1
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`)})
	var unknown *GeminiInteractionUnknownOutcomeError
	require.ErrorAs(t, err, &unknown)
	require.Equal(t, http.StatusGatewayTimeout, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsMsgStalled)
	require.EqualValues(t, 1, up.calls.Load())
}

func TestForwardInteractionsGatewayDeadlineWritesGatewayTimeout(t *testing.T) {
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	c, rec := newInteractionsTestContext(ctx)
	_, err := svc.ForwardInteractions(ctx, c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	var unknown *GeminiInteractionUnknownOutcomeError
	require.ErrorAs(t, err, &unknown)
	require.Equal(t, http.StatusGatewayTimeout, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsMsgTimedOut)
}

func TestParseGeminiInteractionsSSEEvent(t *testing.T) {
	ev := parseGeminiInteractionsSSEEvent([]byte("event: x\ndata: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"a\"}}\r\n\r\n"))
	require.Equal(t, geminiInteractionsEventCreated, ev.eventType)
	require.Equal(t, "a", ev.data.Get("interaction.id").String())
	ev = parseGeminiInteractionsSSEEvent([]byte("event: error\ndata: not-json\n\n"))
	require.True(t, ev.isError())
}

func TestForwardInteractionsNoRetryAfterClientLeavesDuringBackoff(t *testing.T) {
	clientCtx, cancelClient := context.WithCancel(context.Background())
	svc, up := newInteractionsTestService(func(req *http.Request, n int) (*http.Response, error) {
		cancelClient()
		return interactionsJSONResponse(http.StatusTooManyRequests, `{"error":{"code":429,"message":"slow"}}`), nil
	})
	c, _ := newInteractionsTestContext(clientCtx)
	_, err := svc.ForwardInteractions(clientCtx, c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	require.ErrorIs(t, err, errGeminiInteractionsResponseWritten)
	require.EqualValues(t, 1, up.calls.Load(), "no new paid request after the client left")
}

// interactionsStallingBody 先吐一段数据，然后阻塞到上游 ctx 被取消。
type interactionsStallingBody struct {
	ctx  context.Context
	sent bool
}

func (b *interactionsStallingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, `{"id":"int_`), nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func TestForwardInteractionsNonStreamBodyStallTimesOut(t *testing.T) {
	oldTick := geminiInteractionsWatchdogTick
	geminiInteractionsWatchdogTick = 10 * time.Millisecond
	t.Cleanup(func() { geminiInteractionsWatchdogTick = oldTick })
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(&interactionsStallingBody{ctx: req.Context()})}, nil
			})
			svc.cfg.Gateway.StreamDataIntervalTimeout = 1
			c, rec := newInteractionsTestContext(context.Background())
			done := make(chan error, 1)
			go func() {
				_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: method, InteractionID: "int_x", Body: []byte(`{}`)})
				done <- err
			}()
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("stalled body must not block forever")
			}
			require.Equal(t, http.StatusGatewayTimeout, rec.Code)
			require.Contains(t, rec.Body.String(), geminiInteractionsMsgStalled)
		})
	}
}

func TestForwardInteractionsNonStreamSlowHeadersAreNotIdle(t *testing.T) {
	oldTick := geminiInteractionsWatchdogTick
	geminiInteractionsWatchdogTick = 10 * time.Millisecond
	t.Cleanup(func() { geminiInteractionsWatchdogTick = oldTick })
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		time.Sleep(1500 * time.Millisecond) // 非流式整轮生成完才回响应头
		return interactionsJSONResponse(http.StatusOK, interactionsOKBody), nil
	})
	svc.cfg.Gateway.StreamDataIntervalTimeout = 1
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestForwardInteractionsErrorBodyStallTimesOut(t *testing.T) {
	oldTick := geminiInteractionsWatchdogTick
	geminiInteractionsWatchdogTick = 10 * time.Millisecond
	t.Cleanup(func() { geminiInteractionsWatchdogTick = oldTick })
	for name, tc := range map[string]struct {
		method string
		status int
	}{"post 500": {http.MethodPost, http.StatusInternalServerError}, "get 404": {http.MethodGet, http.StatusNotFound}, "post 400": {http.MethodPost, http.StatusBadRequest}} {
		t.Run(name, func(t *testing.T) {
			svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(&interactionsStallingBody{ctx: req.Context()})}, nil
			})
			svc.cfg.Gateway.StreamDataIntervalTimeout = 1
			c, rec := newInteractionsTestContext(context.Background())
			done := make(chan error, 1)
			go func() {
				_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: tc.method, InteractionID: "int_x", Body: []byte(`{}`)})
				done <- err
			}()
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("stalled error body must not block forever")
			}
			require.Equal(t, http.StatusGatewayTimeout, rec.Code)
			require.EqualValues(t, 1, up.calls.Load())
		})
	}
}

// trickleSSEBody 每 100ms 吐一小段同一行，整行耗时超过停顿上限也不算停顿。
type trickleSSEBody struct {
	chunks []string
}

func (b *trickleSSEBody) Read(p []byte) (int, error) {
	if len(b.chunks) == 0 {
		return 0, io.EOF
	}
	time.Sleep(100 * time.Millisecond)
	n := copy(p, b.chunks[0])
	b.chunks = b.chunks[1:]
	return n, nil
}

func TestForwardInteractionsStreamTrickledLineIsNotIdle(t *testing.T) {
	oldTick := geminiInteractionsWatchdogTick
	geminiInteractionsWatchdogTick = 10 * time.Millisecond
	t.Cleanup(func() { geminiInteractionsWatchdogTick = oldTick })
	line := "data: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_t\"}}\n\n"
	var chunks []string
	for i := 0; i < len(line); i += 4 {
		chunks = append(chunks, line[i:min(i+4, len(line))])
	}
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(&trickleSSEBody{chunks: chunks}), nil
	})
	svc.cfg.Gateway.StreamDataIntervalTimeout = 1
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.Equal(t, line, rec.Body.String())
}

func TestForwardInteractionsNonStreamRetryResetsIdleClock(t *testing.T) {
	oldTick := geminiInteractionsWatchdogTick
	geminiInteractionsWatchdogTick = 10 * time.Millisecond
	t.Cleanup(func() { geminiInteractionsWatchdogTick = oldTick })
	svc, up := newInteractionsTestService(func(req *http.Request, n int) (*http.Response, error) {
		if n == 1 {
			return interactionsJSONResponse(http.StatusTooManyRequests, `{"error":{"code":429,"message":"slow"}}`), nil
		}
		time.Sleep(1500 * time.Millisecond) // 第二次正常长生成，响应头晚于停顿上限
		return interactionsJSONResponse(http.StatusOK, interactionsOKBody), nil
	})
	svc.cfg.Gateway.StreamDataIntervalTimeout = 1
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.EqualValues(t, 2, up.calls.Load())
}

func TestForwardInteractionsStreamNullErrorFieldIsNotRejection(t *testing.T) {
	for _, field := range []string{`null`, `false`, `{}`, `""`} {
		t.Run(field, func(t *testing.T) {
			body := "data: {\"event_type\":\"heartbeat\",\"error\":" + field + "}\n\n"
			svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				return interactionsSSEResponse(strings.NewReader(body)), nil
			})
			c, _ := newInteractionsTestContext(context.Background())
			_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
				OnInteractionID: func(context.Context, string) error { return nil }})
			var unknown *GeminiInteractionUnknownOutcomeError
			require.ErrorAs(t, err, &unknown)
			require.EqualValues(t, 1, up.calls.Load())
		})
	}
}

func TestForwardInteractionsStreamTruncatedErrorEventIsUnknownOutcome(t *testing.T) {
	for name, body := range map[string]string{
		"error name with half json": "event: error\ndata: {\"error\":",
		"error name only":           "event: error\n",
		"half error data":           "data: {\"error\":{\"code\":503,\"message\":\"x\"}}",
	} {
		t.Run(name, func(t *testing.T) {
			svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				return interactionsSSEResponse(strings.NewReader(body)), nil
			})
			c, rec := newInteractionsTestContext(context.Background())
			_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
				OnInteractionID: func(context.Context, string) error { return nil }})
			var unknown *GeminiInteractionUnknownOutcomeError
			require.ErrorAs(t, err, &unknown)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.EqualValues(t, 1, up.calls.Load())
		})
	}
}

func TestForwardInteractionsStreamTrailingPartialAfterCommitIsPassedThrough(t *testing.T) {
	body := "data: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_q\"}}\n\ndata: {\"event_type\":\"step.de"
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(body)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { return nil }})
	require.NoError(t, err)
	require.Equal(t, body, rec.Body.String())
}

func TestForwardInteractionsStreamErrorThenTruncatedCreatedIsUnknownOutcome(t *testing.T) {
	body := "data: {\"event_type\":\"error\"}\n\ndata: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"int_1\"}}\n"
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsSSEResponse(strings.NewReader(body)), nil
	})
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: true, Body: []byte(`{}`),
		OnInteractionID: func(context.Context, string) error { return nil }})
	var unknown *GeminiInteractionUnknownOutcomeError
	require.ErrorAs(t, err, &unknown)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.EqualValues(t, 1, up.calls.Load())
}

func TestForwardInteractionsBindFinishingAfterDeadlineIsNotBilled(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				if stream {
					return interactionsSSEResponse(strings.NewReader("data: {\"event_type\":\"interaction.completed\",\"interaction\":{\"id\":\"int_late\",\"usage\":{\"total_input_tokens\":9}}}\n\n")), nil
				}
				return interactionsJSONResponse(http.StatusOK, interactionsOKBody), nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			c, rec := newInteractionsTestContext(ctx)
			res, err := svc.ForwardInteractions(ctx, c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Stream: stream, Body: []byte(`{}`),
				OnInteractionID: func(context.Context, string) error {
					time.Sleep(100 * time.Millisecond) // 绑定写完时网关已超时
					return nil
				}})
			require.Nil(t, res, "no successful result means no billing")
			var unknown *GeminiInteractionUnknownOutcomeError
			require.ErrorAs(t, err, &unknown)
			require.Equal(t, http.StatusGatewayTimeout, rec.Code)
		})
	}
}

type interactionsCloseTracker struct {
	io.Reader
	closed atomic.Bool
}

func (b *interactionsCloseTracker) Close() error { b.closed.Store(true); return nil }

func TestForwardInteractionsSuccessRacingDeadlineClosesBody(t *testing.T) {
	body := &interactionsCloseTracker{Reader: strings.NewReader(interactionsOKBody)}
	svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		<-req.Context().Done() // 响应恰在截止后到达
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: body}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	c, rec := newInteractionsTestContext(ctx)
	_, err := svc.ForwardInteractions(ctx, c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	var unknown *GeminiInteractionUnknownOutcomeError
	require.ErrorAs(t, err, &unknown)
	require.Equal(t, http.StatusGatewayTimeout, rec.Code)
	require.True(t, body.closed.Load(), "upstream body must be closed")
}

type interactionsErrAfterReader struct {
	prefix string
	done   bool
}

func (r *interactionsErrAfterReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.prefix), nil
	}
	return 0, io.ErrUnexpectedEOF
}

func TestForwardInteractionsGet404IncompleteBodyIs502(t *testing.T) {
	cases := map[string]func() io.Reader{
		"too large":  func() io.Reader { return strings.NewReader(`{"error":"` + strings.Repeat("x", 2048) + `"}`) },
		"read error": func() io.Reader { return &interactionsErrAfterReader{prefix: `{"error":{"code":404`} },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			svc, _ := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(mk())}, nil
			})
			svc.cfg.Gateway.UpstreamResponseReadMaxBytes = 1024
			c, rec := newInteractionsTestContext(context.Background())
			_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsTestAccount(), GeminiInteractionsForwardInput{Method: http.MethodGet, InteractionID: "int_x"})
			require.Error(t, err)
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
		})
	}
}
