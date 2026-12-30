//go:build unit

package handler

import (
	"context"
	"fmt"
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
	h        *magnetHealthMem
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
func (m *magnetHandlerMem) CommitReturn(_ context.Context, gid int64, s string, old, id int64, _ time.Duration, _ time.Duration, health service.StickyMagnetHealthCheck) (service.StickyMagnetCommitResult, error) {
	if m.health().unhealthy(gid, s, id, health) {
		return service.StickyMagnetCommitUnhealthy, nil
	}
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

func (u *magnetUpstream) DoWithTLS(req *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	service.MarkStickyMagnetUpstreamSent(req.Context()) // like the real transport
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

type magnetEnv struct {
	h        *GatewayHandler
	mem      *magnetHandlerMem
	upstream *magnetUpstream
	key      *service.APIKey
	cheap    *service.Account
}

func runMagnetMessages(t *testing.T, bound int64, status map[int64]int) (*magnetHandlerMem, *magnetUpstream) {
	t.Helper()
	env := newMagnetEnv(t, bound, status)
	require.Equal(t, http.StatusOK, env.run(t))
	return env.mem, env.upstream
}

func newMagnetEnv(t *testing.T, bound int64, status map[int64]int) *magnetEnv {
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
	key := &service.APIKey{ID: 9503, UserID: 9504, GroupID: &groupID, Group: group, User: &service.User{ID: 9504, Balance: 100}}
	return &magnetEnv{h: h, mem: mem, upstream: upstream, key: key, cheap: cheap}
}

// run sends one Messages request of the session and returns the status.
func (e *magnetEnv) run(t *testing.T) int {
	t.Helper()
	body := `{"model":"claude-sonnet-4.5","max_tokens":16,"stream":false,"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"\",\"session_id\":\"` + magnetSession + `\"}"},"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), e.key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9504})

	e.h.Messages(c)
	return rec.Code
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

// magnetHealthMem mirrors the Redis health scripts in memory.
type magnetHealthMem struct {
	hmu       sync.Mutex
	streak    map[string]int
	results   map[string][]string // newest first, "f:<ms>" / "s:<ms>"
	accounts  map[int64][]string  // account results, same format
	logErr    error
	logOnce   map[string]bool
	healthErr error
	writes    int
}

func newMagnetHealthMem() *magnetHealthMem {
	return &magnetHealthMem{streak: map[string]int{}, results: map[string][]string{}, accounts: map[int64][]string{}, logOnce: map[string]bool{}}
}

func magnetStreakKey(accountID int64, model string) string {
	return fmt.Sprintf("%d:%s", accountID, model)
}
func magnetResultsKey(groupID int64, session string, accountID int64) string {
	return fmt.Sprintf("%d:%s:%d", groupID, session, accountID)
}

func (h *magnetHealthMem) record(event service.StickyMagnetHealthEvent, kind string) error {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.healthErr != nil {
		return h.healthErr
	}
	h.writes++
	k := magnetStreakKey(event.AccountID, event.Model)
	if kind == "f" {
		h.streak[k]++
	} else {
		delete(h.streak, k)
	}
	if event.AccountWindowSize > 0 {
		list := append([]string{fmt.Sprintf("%s:%d", kind, event.At.UnixMilli())}, h.accounts[event.AccountID]...)
		if len(list) > event.AccountWindowSize {
			list = list[:event.AccountWindowSize]
		}
		h.accounts[event.AccountID] = list
	}
	if event.SessionHash != "" {
		rk := magnetResultsKey(event.GroupID, event.SessionHash, event.AccountID)
		list := append([]string{fmt.Sprintf("%s:%d", kind, event.At.UnixMilli())}, h.results[rk]...)
		if len(list) > event.WindowSize {
			list = list[:event.WindowSize]
		}
		h.results[rk] = list
	}
	return nil
}

func (h *magnetHealthMem) RecordHealthFailure(_ context.Context, event service.StickyMagnetHealthEvent) error {
	return h.record(event, "f")
}

func (h *magnetHealthMem) RecordHealthSuccess(_ context.Context, event service.StickyMagnetHealthEvent) error {
	return h.record(event, "s")
}

func (h *magnetHealthMem) counts(groupID int64, session, model string, accountID int64, windowStart time.Time) service.StickyMagnetHealthCounts {
	var c service.StickyMagnetHealthCounts
	if model != "" {
		c.ModelFailures = h.streak[magnetStreakKey(accountID, model)]
	}
	if session != "" {
		c.SessionFailures, c.SessionSuccesses = magnetCountResults(h.results[magnetResultsKey(groupID, session, accountID)], windowStart)
	}
	c.AccountFailures, c.AccountSuccesses = magnetCountResults(h.accounts[accountID], windowStart)
	return c
}

func magnetCountResults(list []string, windowStart time.Time) (f, s int) {
	for _, it := range list {
		var ms int64
		fmt.Sscanf(it[2:], "%d", &ms)
		if ms < windowStart.UnixMilli() {
			continue
		}
		if it[0] == 'f' {
			f++
		} else {
			s++
		}
	}
	return f, s
}

func (h *magnetHealthMem) ReadHealth(_ context.Context, groupID int64, session, model string, ids []int64, windowStart time.Time) (map[int64]service.StickyMagnetHealthCounts, error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.healthErr != nil {
		return nil, h.healthErr
	}
	out := map[int64]service.StickyMagnetHealthCounts{}
	for _, id := range ids {
		out[id] = h.counts(groupID, session, model, id, windowStart)
	}
	return out, nil
}

func (h *magnetHealthMem) MarkLogOnce(_ context.Context, key string, _ time.Duration) (bool, error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.logErr != nil {
		return false, h.logErr
	}
	if h.logOnce[key] {
		return false, nil
	}
	h.logOnce[key] = true
	return true, nil
}

// unhealthy is the CommitReturn recheck.
func (h *magnetHealthMem) unhealthy(groupID int64, session string, accountID int64, check service.StickyMagnetHealthCheck) bool {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	c := h.counts(groupID, session, check.Model, accountID, check.WindowStart)
	if c.ModelFailures >= check.ModelFailThreshold {
		return true
	}
	if c.SessionFailures >= check.SessionFailMin && c.SessionFailures > c.SessionSuccesses {
		return true
	}
	if check.AccountWindowSize <= 0 || check.AccountMinSamples <= 0 {
		return false
	}
	n := c.AccountFailures + c.AccountSuccesses
	return n >= check.AccountMinSamples && c.AccountFailures*100 >= n*service.StickyMagnetAccountFailPercent
}

func (m *magnetHandlerMem) health() *magnetHealthMem {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.h == nil {
		m.h = newMagnetHealthMem()
	}
	return m.h
}
func (m *magnetHandlerMem) RecordHealthFailure(ctx context.Context, e service.StickyMagnetHealthEvent) error {
	return m.health().RecordHealthFailure(ctx, e)
}
func (m *magnetHandlerMem) RecordHealthSuccess(ctx context.Context, e service.StickyMagnetHealthEvent) error {
	return m.health().RecordHealthSuccess(ctx, e)
}
func (m *magnetHandlerMem) ReadHealth(ctx context.Context, gid int64, s, model string, ids []int64, ws time.Time) (map[int64]service.StickyMagnetHealthCounts, error) {
	return m.health().ReadHealth(ctx, gid, s, model, ids, ws)
}
func (m *magnetHandlerMem) MarkLogOnce(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return m.health().MarkLogOnce(ctx, key, ttl)
}

// The 12-08 incident: the cheap account keeps failing while staying
// schedulable. The binding is kept for occasional failures, then given up so
// later requests stop starting on the failing account.
func TestGatewayMessagesStickyMagnetLeavesPersistentlyFailingAccount(t *testing.T) {
	env := newMagnetEnv(t, 9501, map[int64]int{9501: 529})
	for i := 1; i <= 2; i++ {
		require.Equal(t, http.StatusOK, env.run(t))
		require.Equal(t, int64(9501), env.mem.bindings[magnetSession], "第 %d 次失败仍保留", i)
	}
	require.Equal(t, http.StatusOK, env.run(t))
	require.Equal(t, int64(9502), env.mem.bindings[magnetSession], "原号连续失败 3 次后改绑")

	env.upstream.mu.Lock()
	env.upstream.calls = nil
	env.upstream.mu.Unlock()
	require.Equal(t, http.StatusOK, env.run(t))
	require.Equal(t, []int64{9502}, env.upstream.calls, "之后的请求不再先打失败号，也不回流到它")
}

func TestGatewayMessagesStickyMagnetRecordsRealOutcomes(t *testing.T) {
	env := newMagnetEnv(t, 0, nil)
	require.Equal(t, http.StatusOK, env.run(t))
	h := env.mem.health()
	require.Positive(t, h.writes, "真实上游成功应写入健康信号")
}

func TestStickyMagnetOutcomesPendingSameAccountRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mem := &magnetHandlerMem{bindings: map[string]int64{}, cooldown: map[string]bool{}}
	groupID := int64(9600)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	magnet := service.NewAnthropicStickyMagnetService(newMagnetSettingRepo(), mem, nil)
	_, err := magnet.UpdateConfig(context.Background(), service.AnthropicStickyMagnetConfig{Groups: []service.AnthropicStickyMagnetGroupRule{{GroupID: groupID, Mode: "apply"}}})
	require.NoError(t, err)
	resolve := func(context.Context, *int64) *service.Group { return group }
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request = c.Request.WithContext(service.WithAnthropicStickyMagnetHealth(c.Request.Context(), magnet.HealthFor(context.Background(), &groupID, service.PlatformAnthropic, resolve)))

	a := &service.Account{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey}
	b := &service.Account{ID: 2, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey}
	fs := NewFailoverState(3, true)
	failErr := &service.UpstreamFailoverError{StatusCode: 503, RetryableOnSameAccount: true}
	streak := func(id int64) int {
		got, err := mem.ReadHealth(context.Background(), groupID, "", "m", []int64{id}, time.Now().Add(-time.Hour))
		require.NoError(t, err)
		return got[id].ModelFailures
	}
	sentAttempt := func(o *stickyMagnetOutcomes) {
		ctx := o.attemptContext(c.Request.Context())
		service.MarkStickyMagnetUpstreamSent(ctx)
		service.MarkStickyMagnetUpstreamEligible(ctx)
	}

	// 计划同号重试，下一轮实际换到别号：原号结算一次失败。
	o := newStickyMagnetOutcomes("m", "")
	sentAttempt(o)
	o.failover(c, a, failErr, FailoverContinue, fs)
	require.Zero(t, streak(1), "挂起，暂不结算")
	o.selected(c, b)
	require.Equal(t, 1, streak(1))

	// 同号重试后成功：不记失败，记成功。
	o2 := newStickyMagnetOutcomes("m", "")
	sentAttempt(o2)
	o2.failover(c, a, failErr, FailoverContinue, fs)
	o2.selected(c, a)
	sentAttempt(o2)
	o2.success(c, a, &service.ForwardResult{})
	require.Zero(t, streak(1), "成功清零")

	// 请求结束仍挂起：按失败结算；未真正发出的尝试不计。
	o3 := newStickyMagnetOutcomes("m", "")
	sentAttempt(o3)
	o3.failover(c, a, failErr, FailoverContinue, fs)
	o3.finish(c)
	require.Equal(t, 1, streak(1))
	o4 := newStickyMagnetOutcomes("m", "")
	o4.attemptContext(c.Request.Context())
	o4.terminal(c, b, failErr)
	require.Zero(t, streak(2), "未发往上游不计")
	sentAttempt(o4)
	o4.terminal(c, b, &service.UpstreamFailoverError{StatusCode: 503, RequestScopedTransient: true})
	require.Zero(t, streak(2), "请求级瞬时故障不计")
}

func TestStickyMagnetOutcomesKeepPendingWhenRetryIsNoCleanSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mem := &magnetHandlerMem{bindings: map[string]int64{}, cooldown: map[string]bool{}}
	groupID := int64(9700)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	magnet := service.NewAnthropicStickyMagnetService(newMagnetSettingRepo(), mem, nil)
	_, err := magnet.UpdateConfig(context.Background(), service.AnthropicStickyMagnetConfig{Groups: []service.AnthropicStickyMagnetGroupRule{{GroupID: groupID, Mode: "apply"}}})
	require.NoError(t, err)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request = c.Request.WithContext(service.WithAnthropicStickyMagnetHealth(c.Request.Context(),
		magnet.HealthFor(context.Background(), &groupID, service.PlatformAnthropic, func(context.Context, *int64) *service.Group { return group })))
	a := &service.Account{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey}

	o := newStickyMagnetOutcomes("m", "")
	ctx := o.attemptContext(c.Request.Context())
	service.MarkStickyMagnetUpstreamEligible(ctx)
	service.MarkStickyMagnetUpstreamSent(ctx)
	o.failover(c, a, &service.UpstreamFailoverError{StatusCode: 503, RetryableOnSameAccount: true}, FailoverContinue, NewFailoverState(3, true))
	o.selected(c, a)
	// 同号重试：流里收到 error 帧后又 [DONE]，Forward 无错误但不是干净成功。
	retryCtx := o.attemptContext(c.Request.Context())
	service.MarkStickyMagnetUpstreamEligible(retryCtx)
	service.MarkStickyMagnetUpstreamSent(retryCtx)
	service.MarkStickyMagnetStreamError(retryCtx)
	o.success(c, a, &service.ForwardResult{})
	o.finish(c)
	got, err := mem.ReadHealth(context.Background(), groupID, "", "m", []int64{1}, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.Equal(t, 1, got[1].ModelFailures, "首次 503 的失败应在请求结束时结算")
}
