//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const geminiPreludeE2EDelay = 60 * time.Millisecond

// geminiPreludeUpstream answers each call with the next step.
type geminiPreludeUpstream struct {
	service.HTTPUpstream
	mu    sync.Mutex
	steps []func(req *http.Request) (*http.Response, error)
	calls int
}

func (u *geminiPreludeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	step := u.steps[min(u.calls, len(u.steps)-1)]
	u.calls++
	u.mu.Unlock()
	return step(req)
}

func (u *geminiPreludeUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func geminiPreludeResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// slowStep answers after the early event's moment has passed.
func slowStep(status int, contentType, body string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		time.Sleep(geminiPreludeE2EDelay + 60*time.Millisecond)
		return geminiPreludeResponse(status, contentType, body), nil
	}
}

func fastStep(status int, contentType, body string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		return geminiPreludeResponse(status, contentType, body), nil
	}
}

// realHTTPStep sends the request to server over a real transport, so the
// request context's httptrace hooks run.
func realHTTPStep(server *httptest.Server) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		target, _ := url.Parse(server.URL)
		req.URL.Scheme, req.URL.Host, req.Host = target.Scheme, target.Host, target.Host
		return http.DefaultTransport.RoundTrip(req)
	}
}

func serveGeminiPreludeHandler(t *testing.T, accounts int, upstream *geminiPreludeUpstream) (*httptest.ResponseRecorder, *geminiStreamPreludeWriter) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	original := geminiStreamPreludeDelay
	geminiStreamPreludeDelay = func(*service.IntentRouterService, context.Context, int64, int64, int64) (service.OpenAIStreamPreludePlan, bool) {
		return service.OpenAIStreamPreludePlan{MinDelay: geminiPreludeE2EDelay, MaxDelay: geminiPreludeE2EDelay}, true
	}
	t.Cleanup(func() { geminiStreamPreludeDelay = original })

	groupID := int64(9300)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive}
	var list []*service.Account
	for i := 0; i < accounts; i++ {
		id := int64(9301 + i)
		list = append(list, &service.Account{
			ID: id, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k"}, Status: service.StatusActive,
			Schedulable: true, Concurrency: 1, Priority: 1,
			AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		})
	}
	cache := &bucketRecordingSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: list}}
	h, cleanup := newTestGatewayHandlerWithSchedulerCache(t, group, cache)
	t.Cleanup(cleanup)
	h.geminiCompatService = service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, upstream, nil, &config.Config{})
	apiKey := &service.APIKey{
		ID: 9310, UserID: 9311, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 9311, Concurrency: 10, Balance: 100},
	}

	r := gin.New()
	r.Use(middleware.ClientFirstByte())
	r.Use(GeminiStreamPreludeMiddleware(&service.IntentRouterService{}))
	var pw *geminiStreamPreludeWriter
	r.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
		pw = geminiStreamPreludeWriterOf(c)
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
		h.GeminiV1BetaModels(c)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse",
		bytes.NewBufferString(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	req = req.WithContext(context.WithValue(context.Background(), ctxkey.Group, group))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.NotNil(t, pw)
	return rec, pw
}

func TestGeminiStreamPreludeHandler_FailoverAfterPrelude(t *testing.T) {
	upstream := &geminiPreludeUpstream{steps: []func(*http.Request) (*http.Response, error){
		slowStep(http.StatusServiceUnavailable, "application/json", `{"error":{"code":503,"message":"first account down","status":"UNAVAILABLE"}}`),
		fastStep(http.StatusOK, "text/event-stream", geminiPreludeTestChunk),
	}}
	rec, w := serveGeminiPreludeHandler(t, 2, upstream)
	require.Equal(t, 2, upstream.calls)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), "first account down")
	require.True(t, strings.HasPrefix(rec.Body.String(), "data: {}\n\n"), rec.Body.String())
	events := geminiSSEEvents(rec.Body.String())
	require.Len(t, events, 2, rec.Body.String())
	require.Equal(t, "hi", gjson.Get(events[1], "candidates.0.content.parts.0.text").String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, w.outcome)
}

func TestGeminiStreamPreludeHandler_ExhaustedAfterPrelude(t *testing.T) {
	upstream := &geminiPreludeUpstream{steps: []func(*http.Request) (*http.Response, error){
		slowStep(http.StatusServiceUnavailable, "application/json", `{"error":{"code":503,"message":"down","status":"UNAVAILABLE"}}`),
	}}
	rec, w := serveGeminiPreludeHandler(t, 2, upstream)
	require.Equal(t, http.StatusOK, rec.Code)
	events := geminiSSEEvents(rec.Body.String())
	require.Len(t, events, 2, rec.Body.String())
	require.Equal(t, "{}", events[0])
	require.True(t, gjson.Get(events[1], "error.code").Int() >= 500, events[1])
	require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, w.outcome)
}

func TestGeminiStreamPreludeHandler_FastUpstreamUnchanged(t *testing.T) {
	upstream := &geminiPreludeUpstream{steps: []func(*http.Request) (*http.Response, error){
		fastStep(http.StatusOK, "text/event-stream", geminiPreludeTestChunk),
	}}
	rec, w := serveGeminiPreludeHandler(t, 1, upstream)
	require.Equal(t, geminiPreludeTestChunk, rec.Body.String())
	require.Empty(t, w.outcome)
}

func TestGeminiStreamPreludeHandler_HeldWhileUpstreamErrorIsRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.(http.Flusher).Flush()
		time.Sleep(geminiPreludeE2EDelay + 80*time.Millisecond)
		_, _ = io.WriteString(w, `{"error":{"code":400,"message":"bad request body","status":"INVALID_ARGUMENT"}}`)
	}))
	defer server.Close()
	upstream := &geminiPreludeUpstream{steps: []func(*http.Request) (*http.Response, error){realHTTPStep(server)}}
	rec, w := serveGeminiPreludeHandler(t, 1, upstream)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "data: {}")
	require.Empty(t, w.outcome)
}

func TestGeminiStreamPreludeHandler_SlowFirstTokenAfterHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(geminiPreludeE2EDelay + 80*time.Millisecond)
		_, _ = io.WriteString(w, geminiPreludeTestChunk)
	}))
	defer server.Close()
	upstream := &geminiPreludeUpstream{steps: []func(*http.Request) (*http.Response, error){realHTTPStep(server)}}
	rec, w := serveGeminiPreludeHandler(t, 1, upstream)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "data: {}\n\n"+geminiPreludeTestChunk, rec.Body.String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, w.outcome)
}
