//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// magnetHandlerMem is the sticky cache and the magnet store over one map.
type magnetHandlerMem struct {
	service.GatewayCache
	mu       sync.Mutex
	bindings map[string]int64
	cooldown map[string]bool
}

func (m *magnetHandlerMem) GetSessionAccountID(_ context.Context, _ int64, s string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.bindings[s]
	if !ok {
		return 0, service.ErrStickySessionNotFound
	}
	return id, nil
}
func (m *magnetHandlerMem) SetSessionAccountID(_ context.Context, _ int64, s string, id int64, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bindings[s] = id
	return nil
}
func (m *magnetHandlerMem) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}
func (m *magnetHandlerMem) DeleteSessionAccountID(_ context.Context, _ int64, s string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.bindings, s)
	return nil
}
func (m *magnetHandlerMem) CompareAndSetSticky(_ context.Context, _ int64, s string, old, id int64, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.bindings[s]
	if (old == 0 && ok) || (old != 0 && cur != old) {
		return false, nil
	}
	m.bindings[s] = id
	return true, nil
}
func (m *magnetHandlerMem) CompareAndExpireSticky(_ context.Context, _ int64, s string, v int64, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bindings[s] == v, nil
}
func (m *magnetHandlerMem) CompareAndDeleteSticky(_ context.Context, _ int64, s string, v int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bindings[s] != v {
		return false, nil
	}
	delete(m.bindings, s)
	return true, nil
}
func (m *magnetHandlerMem) InReturnCooldown(_ context.Context, _ int64, s string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cooldown[s], nil
}
func (m *magnetHandlerMem) MarkReturnObserved(context.Context, int64, string, time.Duration) (bool, error) {
	return true, nil
}
func (m *magnetHandlerMem) CommitReturn(_ context.Context, _ int64, s string, old, id int64, _ time.Duration, _ time.Duration) (service.StickyMagnetCommitResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.bindings[s]
	if cur == id {
		return service.StickyMagnetCommitAlready, nil
	}
	if m.cooldown[s] {
		return service.StickyMagnetCommitCooldown, nil
	}
	if cur != old {
		return service.StickyMagnetCommitConflict, nil
	}
	m.bindings[s] = id
	m.cooldown[s] = true
	return service.StickyMagnetCommitOK, nil
}

// magnetUpstream answers per account.
type magnetUpstream struct {
	service.HTTPUpstream
	mu     sync.Mutex
	status map[int64]int
	calls  []int64
}

func (u *magnetUpstream) DoWithTLS(_ *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, accountID)
	status := u.status[accountID]
	u.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4.5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	if status != http.StatusOK {
		body = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: ioNopCloser(body)}, nil
}

type nopReadCloser struct{ *strings.Reader }

func (nopReadCloser) Close() error { return nil }

func ioNopCloser(s string) nopReadCloser { return nopReadCloser{strings.NewReader(s)} }

const magnetSession = "11111111-2222-3333-4444-555555555555"

func runMagnetMessages(t *testing.T, bound int64, status map[int64]int) (*magnetHandlerMem, *magnetUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	groupID := int64(9500)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive, RateMultiplier: 1}
	mk := func(id int64, prio int) *service.Account {
		return &service.Account{
			ID: id, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Priority: prio,
			Status: service.StatusActive, Schedulable: true, Concurrency: 5,
			Credentials:   map[string]any{"api_key": "k"},
			Extra:         map[string]any{"anthropic_passthrough": true},
			AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		}
	}
	cheap, pricey := mk(9501, 2), mk(9502, 20)
	mem := &magnetHandlerMem{bindings: map[string]int64{}, cooldown: map[string]bool{}}
	if bound > 0 {
		mem.bindings[magnetSession] = bound
	}
	upstream := &magnetUpstream{status: status}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{cheap, pricey}}, nil, nil, nil, nil)
	rateLimit := service.NewRateLimitService(magnetAccountRepo{}, nil, cfg, nil, nil)
	gw := service.NewGatewayService(
		nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, mem, cfg,
		snapshot, service.NewConcurrencyService(&fakeConcurrencyCache{}), service.NewBillingService(cfg, nil), rateLimit, nil, nil, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil,
	)
	repo := newMagnetSettingRepo()
	magnet := service.NewAnthropicStickyMagnetService(repo, mem, gw)
	_, err := magnet.UpdateConfig(context.Background(), service.AnthropicStickyMagnetConfig{Groups: []service.AnthropicStickyMagnetGroupRule{{GroupID: groupID, Mode: "apply"}}})
	require.NoError(t, err)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	h := &GatewayHandler{
		gatewayService: gw, billingCacheService: billingCache, cfg: cfg, maxAccountSwitches: 3,
		concurrencyHelper:            NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		anthropicStickyMagnetService: magnet,
	}
	body := `{"model":"claude-sonnet-4.5","max_tokens":16,"stream":false,"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"\",\"session_id\":\"` + magnetSession + `\"}"},"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	key := &service.APIKey{ID: 9503, UserID: 9504, GroupID: &groupID, Group: group, User: &service.User{ID: 9504, Balance: 100}}
	c.Set(string(middleware.ContextKeyAPIKey), key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9504})

	h.Messages(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return mem, upstream
}

// magnetAccountRepo absorbs the 529 overload mark so the account stays
// schedulable in the snapshot, the case the preserve rule is about.
type magnetAccountRepo struct{ service.AccountRepository }

func (magnetAccountRepo) SetOverloaded(context.Context, int64, time.Time) error { return nil }

type magnetSettingRepo struct {
	service.SettingRepository
	mu   sync.Mutex
	data map[string]string
}

func newMagnetSettingRepo() *magnetSettingRepo { return &magnetSettingRepo{data: map[string]string{}} }

func (r *magnetSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.data[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *magnetSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data[key] = value
	return nil
}

func TestGatewayMessagesStickyMagnetReturnsToCheaperAccount(t *testing.T) {
	mem, upstream := runMagnetMessages(t, 9502, nil)
	require.Equal(t, []int64{9501}, upstream.calls, "绑在高成本号的会话应回流到便宜号")
	require.Equal(t, int64(9501), mem.bindings[magnetSession])
	require.True(t, mem.cooldown[magnetSession])
}

func TestGatewayMessagesStickyMagnetKeepsBindingAcrossFailover(t *testing.T) {
	mem, upstream := runMagnetMessages(t, 9501, map[int64]int{9501: 529})
	require.Equal(t, int64(9502), upstream.calls[len(upstream.calls)-1], "便宜号失败后换号完成")
	require.Contains(t, upstream.calls, int64(9501))
	require.Equal(t, int64(9501), mem.bindings[magnetSession], "便宜号仍可调度，会话绑定不变")
}

func TestStickyMagnetScopeSkipsForcedPlatform(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(9500)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	magnet := service.NewAnthropicStickyMagnetService(newMagnetSettingRepo(), &magnetHandlerMem{bindings: map[string]int64{}, cooldown: map[string]bool{}}, nil)
	_, err := magnet.UpdateConfig(context.Background(), service.AnthropicStickyMagnetConfig{Groups: []service.AnthropicStickyMagnetGroupRule{{GroupID: groupID, Mode: "apply"}}})
	require.NoError(t, err)
	h := &GatewayHandler{gatewayService: service.NewGatewayService(nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil), anthropicStickyMagnetService: magnet}
	key := &service.APIKey{ID: 1, GroupID: &groupID, Group: group, User: &service.User{ID: 2}}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)
	require.NotNil(t, h.anthropicStickyMagnetCountTokensScope(c, key))

	c.Set(string(middleware.ContextKeyForcePlatform), service.PlatformAntigravity)
	require.Nil(t, h.anthropicStickyMagnetCountTokensScope(c, key), "强制反重力路由不注入作用域")

	var nilHandler *GatewayHandler
	require.Nil(t, nilHandler.anthropicStickyMagnetScope(c, &groupID, service.PlatformAnthropic, 2))
}
