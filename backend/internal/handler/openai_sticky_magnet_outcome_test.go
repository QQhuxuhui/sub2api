//go:build unit

package handler

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type magnetOutcomeSettings struct {
	service.SettingRepository
	mu   sync.Mutex
	data map[string]string
}

func (r *magnetOutcomeSettings) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.data[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *magnetOutcomeSettings) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data[key] = value
	return nil
}

type magnetOutcomeStore struct {
	service.AnthropicStickyMagnetStore
	mu       sync.Mutex
	failures []int64
	success  []int64
}

func (s *magnetOutcomeStore) RecordHealthFailure(_ context.Context, e service.StickyMagnetHealthEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, e.AccountID)
	return nil
}

func (s *magnetOutcomeStore) RecordHealthSuccess(_ context.Context, e service.StickyMagnetHealthEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.success = append(s.success, e.AccountID)
	return nil
}

func newMagnetOutcomeHandler(t *testing.T, gid int64) (*OpenAIGatewayHandler, *magnetOutcomeStore) {
	t.Helper()
	gw := &service.OpenAIGatewayService{}
	store := &magnetOutcomeStore{}
	magnet := service.NewOpenAIStickyMagnetService(&magnetOutcomeSettings{data: map[string]string{}}, store, gw)
	_, err := magnet.UpdateConfig(context.Background(), service.OpenAIStickyMagnetConfig{Groups: []service.OpenAIStickyMagnetGroupRule{{GroupID: gid, Mode: service.AnthropicStickyMagnetModeApply}}})
	require.NoError(t, err)
	return &OpenAIGatewayHandler{gatewayService: gw}, store
}

func newMagnetOutcomeContext(gid int64) (*gin.Context, context.CancelFunc) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	group := &service.Group{ID: gid, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxkey.Group, group))
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(ctx)
	return c, cancel
}

func TestOpenAIStickyMagnetOutcome_FailureRules(t *testing.T) {
	gid := int64(16)
	h, store := newMagnetOutcomeHandler(t, gid)
	acc := &service.Account{ID: 7, Platform: service.PlatformOpenAI}

	c, cancel := newMagnetOutcomeContext(gid)
	defer cancel()
	h.recordOpenAIStickyMagnetFailure(c, &gid, acc, &service.UpstreamFailoverError{StatusCode: 502})
	h.recordOpenAIStickyMagnetFailure(c, &gid, acc, &service.UpstreamFailoverError{StatusCode: 502})
	require.Equal(t, []int64{7}, store.failures, "同一请求同号重试只记一条")

	c2, cancel2 := newMagnetOutcomeContext(gid)
	defer cancel2()
	h.recordOpenAIStickyMagnetFailure(c2, &gid, acc, &service.UpstreamFailoverError{StatusCode: 502, FailoverRuleID: "r"})
	h.recordOpenAIStickyMagnetFailure(c2, &gid, acc, &service.UpstreamFailoverError{StatusCode: 429, RequestScopedTransient: true})
	h.recordOpenAIStickyMagnetFailure(c2, &gid, acc, &service.UpstreamFailoverError{StatusCode: 400, Stage: service.GatewayFailureStageRequestCompatibility})
	require.Len(t, store.failures, 1, "规则换号、请求级降载、请求兼容错误不记")

	c3, cancel3 := newMagnetOutcomeContext(gid)
	cancel3()
	h.recordOpenAIStickyMagnetFailure(c3, &gid, acc, &service.UpstreamFailoverError{StatusCode: 502})
	require.Len(t, store.failures, 1, "客户端已断开不记")

	other := int64(99)
	c4, cancel4 := newMagnetOutcomeContext(gid)
	defer cancel4()
	h.recordOpenAIStickyMagnetFailure(c4, &other, acc, &service.UpstreamFailoverError{StatusCode: 502})
	require.Len(t, store.failures, 1, "未开启的分组不记")
}

func TestOpenAIStickyMagnetOutcome_Success(t *testing.T) {
	gid := int64(16)
	h, store := newMagnetOutcomeHandler(t, gid)
	acc := &service.Account{ID: 7, Platform: service.PlatformOpenAI}
	c, cancel := newMagnetOutcomeContext(gid)
	defer cancel()
	h.recordOpenAIStickyMagnetSuccess(c, &gid, acc, nil)
	require.Empty(t, store.success)
	h.recordOpenAIStickyMagnetSuccess(c, &gid, acc, &service.OpenAIForwardResult{})
	require.Equal(t, []int64{7}, store.success)
}

func TestOpenAIStickyMagnetContextForChatBody(t *testing.T) {
	base := context.Background()
	require.Equal(t, base, openAIStickyMagnetContextForChatBody(base, []byte(`{"messages":[]}`)))
	require.Equal(t, base, openAIStickyMagnetContextForChatBody(base, []byte(`{"input":"hi","previous_response_id":"  "}`)))
	marked := openAIStickyMagnetContextForChatBody(base, []byte(`{"input":"hi","previous_response_id":"resp_1"}`))
	require.NotEqual(t, base, marked, "带 previous_response_id 的 Responses 形状请求应禁用回流")
}
