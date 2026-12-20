//go:build unit

package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ---- 桩 ----

type interactionsAccountRepo struct {
	service.AccountRepository
	mu       sync.Mutex
	accounts map[int64]*service.Account
}

func (r *interactionsAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	account, ok := r.accounts[id]
	if !ok {
		return nil, service.ErrAccountNotFound
	}
	cp := *account
	return &cp, nil
}

func (r *interactionsAccountRepo) ListByGroup(_ context.Context, groupID int64) ([]service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []service.Account
	for _, a := range r.accounts {
		if a.Status != service.StatusActive {
			continue
		}
		for _, g := range a.GroupIDs {
			if g == groupID {
				out = append(out, *a)
			}
		}
	}
	return out, nil
}

func (r *interactionsAccountRepo) SetRateLimited(context.Context, int64, time.Time) error { return nil }
func (r *interactionsAccountRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return nil
}

type interactionsBindingStub struct {
	mu       sync.Mutex
	bindings map[string]service.GeminiInteractionBinding
	setErr   error
	getErr   error
	sets     int
}

func (b *interactionsBindingStub) Get(_ context.Context, id string) (*service.GeminiInteractionBinding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.getErr != nil {
		return nil, b.getErr
	}
	v, ok := b.bindings[id]
	if !ok {
		return nil, service.ErrGeminiInteractionBindingNotFound
	}
	return &v, nil
}

func (b *interactionsBindingStub) Set(_ context.Context, id string, v service.GeminiInteractionBinding, _ time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sets++
	if b.setErr != nil {
		return b.setErr
	}
	b.bindings[id] = v
	return nil
}

type interactionsUpstreamCall struct {
	accountID int64
	method    string
	path      string
	body      string
}

type interactionsHandlerUpstream struct {
	service.HTTPUpstream
	mu      sync.Mutex
	calls   []interactionsUpstreamCall
	respond func(call interactionsUpstreamCall) (int, string, string)
}

func (u *interactionsHandlerUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	var raw []byte
	if req.Body != nil {
		raw, _ = io.ReadAll(req.Body)
	}
	call := interactionsUpstreamCall{accountID: accountID, method: req.Method, path: req.URL.Path, body: string(raw)}
	u.mu.Lock()
	u.calls = append(u.calls, call)
	u.mu.Unlock()
	status, contentType, body := http.StatusOK, "application/json", fmt.Sprintf(`{"id":"int_new_%d","object":"interaction","usage":{"total_input_tokens":1000,"total_cached_tokens":0,"total_output_tokens":10,"total_thought_tokens":5}}`, accountID)
	if u.respond != nil {
		status, contentType, body = u.respond(call)
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (u *interactionsHandlerUpstream) snapshot() []interactionsUpstreamCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]interactionsUpstreamCall(nil), u.calls...)
}

type interactionsEnv struct {
	h        *GatewayHandler
	upstream *interactionsHandlerUpstream
	bindings *interactionsBindingStub
	usage    *cachedBillingUsageRepo
	apiKey   *service.APIKey
	group    *service.Group
	repo     *interactionsAccountRepo
	accounts map[int64]*service.Account
}

// newInteractionsEnv 构造 gemini 分组 54，accounts 中的账号都开启 Interactions。
func newInteractionsEnv(t *testing.T, accountIDs ...int64) *interactionsEnv {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model_pricing.json"), []byte(`{"gemini-3-flash-preview":{
		"litellm_provider":"gemini","mode":"chat","input_cost_per_token":0.000001,"output_cost_per_token":0.00001}}`), 0o644))
	cfg := &config.Config{}
	cfg.Pricing.DataDir = dir
	cfg.Pricing.UpdateIntervalHours = 100000
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxSameAccountRetriesGemini = 0
	pricing := service.NewPricingService(cfg, nil)
	require.NoError(t, pricing.Initialize())
	billing := service.NewBillingService(cfg, pricing)

	groupID := int64(54)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive, RateMultiplier: 1, AllowImageGeneration: true}
	accounts := map[int64]*service.Account{}
	var scheduled []*service.Account
	for _, id := range accountIDs {
		account := &service.Account{ID: id, Name: fmt.Sprintf("acc-%d", id), Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k", "base_url": fmt.Sprintf("http://up%d.local", id), service.GeminiInteractionsCredentialKey: true},
			Status:      service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 1,
			GroupIDs: []int64{groupID}, AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}}}
		accounts[id] = account
		scheduled = append(scheduled, account)
	}
	repo := &interactionsAccountRepo{accounts: accounts}
	userRepo := &cachedBillingUserRepo{balance: 500}
	usage := &cachedBillingUsageRepo{}
	bcs := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(bcs.Stop)
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: scheduled}, nil, nil, nil, nil)
	gw := service.NewGatewayService(repo, &fakeGroupRepo{group: group}, usage, nil, userRepo, nil, nil, nil, cfg, snapshot, nil,
		billing, nil, &service.BillingCacheService{}, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	upstream := &interactionsHandlerUpstream{}
	compat := service.NewGeminiMessagesCompatService(repo, nil, nil, nil, nil, nil, upstream, nil, cfg)
	bindings := &interactionsBindingStub{bindings: map[string]service.GeminiInteractionBinding{}}
	h := &GatewayHandler{
		gatewayService:            gw,
		geminiCompatService:       compat,
		billingCacheService:       bcs,
		concurrencyHelper:         NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatNone, 0),
		geminiInteractionBindings: bindings,
		maxAccountSwitchesGemini:  3,
		cfg:                       cfg,
	}
	apiKey := &service.APIKey{ID: 7, UserID: 3, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 3, Concurrency: 10, Balance: 500}}
	return &interactionsEnv{h: h, upstream: upstream, bindings: bindings, usage: usage, apiKey: apiKey, group: group, repo: repo, accounts: accounts}
}

func (e *interactionsEnv) serve(method, target, body string, params gin.Params, call func(*gin.Context)) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, e.group))
	c.Params = params
	c.Set(string(middleware.ContextKeyAPIKey), e.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: e.apiKey.UserID, Concurrency: 10})
	call(c)
	return rec
}

func (e *interactionsEnv) create(body string) *httptest.ResponseRecorder {
	return e.serve(http.MethodPost, "/v1beta/interactions", body, nil, e.h.GeminiInteractionsCreate)
}

func (e *interactionsEnv) get(id string) *httptest.ResponseRecorder {
	return e.serve(http.MethodGet, "/v1beta/interactions/x", "", gin.Params{{Key: "interactionID", Value: id}}, e.h.GeminiInteractionsGet)
}

func (e *interactionsEnv) usageCount() int {
	e.usage.mu.Lock()
	defer e.usage.mu.Unlock()
	return len(e.usage.logs)
}

// ---- 测试 ----

func TestGeminiInteractionsCreate_FirstTurnBindsAndBills(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"hi","store":true}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	calls := env.upstream.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, "/v1beta/interactions", calls[0].path)
	b, ok := env.bindings.bindings["int_new_1201"]
	require.True(t, ok)
	require.Equal(t, service.GeminiInteractionBinding{AccountID: 1201, UserID: 3, GroupID: 54}, b)

	require.Eventually(t, func() bool { return env.usageCount() == 1 }, time.Second, 10*time.Millisecond)
	log := env.usage.first()
	require.Equal(t, 1000, log.InputTokens)
	require.Equal(t, 15, log.OutputTokens)
}

func TestGeminiInteractionsCreate_StoreFalseDoesNotBind(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"hi","store":false}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Zero(t, env.bindings.sets)
}

func TestGeminiInteractionsCreate_ContinuationStaysOnBoundAccount(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.bindings.bindings["int_prev"] = service.GeminiInteractionBinding{AccountID: 1216, UserID: 3, GroupID: 54}
	for i := 0; i < 5; i++ {
		rec := env.create(`{"model":"gemini-3-flash-preview","input":"again","previous_interaction_id":"int_prev"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	for _, call := range env.upstream.snapshot() {
		require.EqualValues(t, 1216, call.accountID)
		require.Contains(t, call.body, `"previous_interaction_id":"int_prev"`)
	}
	require.Equal(t, 1216, int(env.bindings.bindings["int_new_1216"].AccountID))
}

func TestGeminiInteractionsCreate_OtherUsersInteractionIsNotFound(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	env.bindings.bindings["int_prev"] = service.GeminiInteractionBinding{AccountID: 1201, UserID: 99, GroupID: 54}
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","previous_interaction_id":"int_prev"}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsCreate_UnknownInteractionIsNotFound(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","previous_interaction_id":"int_gone"}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsCreate_BoundAccountMovedOutOfGroupIsNotFound(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.bindings.bindings["int_prev"] = service.GeminiInteractionBinding{AccountID: 1216, UserID: 3, GroupID: 54}
	env.accounts[1216].GroupIDs = []int64{99}
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","previous_interaction_id":"int_prev"}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsCreate_BoundAccountDisabledIsUnavailable(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.bindings.bindings["int_prev"] = service.GeminiInteractionBinding{AccountID: 1216, UserID: 3, GroupID: 54}
	env.accounts[1216].Status = service.StatusDisabled
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","previous_interaction_id":"int_prev"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsUnavailableMessage)
	require.Empty(t, env.upstream.snapshot(), "must not fail over to another account")
}

func TestGeminiInteractionsCreate_BoundAccountUpstreamFailureDoesNotFailOver(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.bindings.bindings["int_prev"] = service.GeminiInteractionBinding{AccountID: 1216, UserID: 3, GroupID: 54}
	env.upstream.respond = func(interactionsUpstreamCall) (int, string, string) {
		return http.StatusServiceUnavailable, "application/json", `{"error":{"code":503,"message":"busy"}}`
	}
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","previous_interaction_id":"int_prev"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsUnavailableMessage)
	calls := env.upstream.snapshot()
	require.Len(t, calls, 1)
	require.EqualValues(t, 1216, calls[0].accountID)
}

func TestGeminiInteractionsCreate_FirstTurnFailsOverToAnotherAccount(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.upstream.respond = func(call interactionsUpstreamCall) (int, string, string) {
		if len(env.upstream.calls) == 1 {
			return http.StatusServiceUnavailable, "application/json", `{"error":{"code":503,"message":"busy"}}`
		}
		return http.StatusOK, "application/json", fmt.Sprintf(`{"id":"int_ok_%d","usage":{"total_input_tokens":1}}`, call.accountID)
	}
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls := env.upstream.snapshot()
	require.Len(t, calls, 2)
	require.NotEqual(t, calls[0].accountID, calls[1].accountID)
}

func TestGeminiInteractionsCreate_GroupWithoutEnabledAccountsIsNotFound(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	env.accounts[1201].Credentials[service.GeminiInteractionsCredentialKey] = false
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x"}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsUnsupportedMessage)
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsCreate_RequestValidation(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	cases := map[string]struct {
		target string
		body   string
	}{
		"stream false with alt=sse": {"/v1beta/interactions?alt=sse", `{"model":"gemini-3-flash-preview","stream":false}`},
		"background":                {"/v1beta/interactions", `{"model":"gemini-3-flash-preview","background":true}`},
		"missing model":             {"/v1beta/interactions", `{"input":"x"}`},
		"invalid previous id":       {"/v1beta/interactions", `{"model":"gemini-3-flash-preview","previous_interaction_id":"a/b"}`},
		"not an object":             {"/v1beta/interactions", `[1]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := env.serve(http.MethodPost, tc.target, tc.body, nil, env.h.GeminiInteractionsCreate)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsCreate_BindFailureIs503WithoutBilling(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.bindings.setErr = errors.New("redis down")
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsBindFailedMessage)
	require.Len(t, env.upstream.snapshot(), 1, "no replay on another account")
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, env.usageCount())
}

func TestGeminiInteractionsCreate_BindingStoreDownIs503(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	env.bindings.getErr = errors.New("redis down")
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","previous_interaction_id":"int_prev"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), geminiInteractionsStoreDownMessage)
}

func TestGeminiInteractionsCreate_ImageGenerationGate(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	env.group.AllowImageGeneration = false
	for _, body := range []string{
		`{"model":"gemini-3-pro-image-preview","input":"draw"}`,
		`{"model":"gemini-3-flash-preview","input":"draw","response_modalities":["IMAGE"]}`,
	} {
		rec := env.create(body)
		require.Equal(t, http.StatusBadRequest, rec.Code, body)
	}
	// 账号映射到生图模型后再拦一次。
	env.accounts[1201].Credentials["model_mapping"] = map[string]any{"gemini-3-flash-preview": "gemini-3-pro-image-preview"}
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsCreate_AccountModelMappingRewritesBody(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	env.accounts[1201].Credentials["model_mapping"] = map[string]any{"gemini-3-flash-preview": "gemini-3-flash-up"}
	rec := env.create(`{"model":"gemini-3-flash-preview","input":"x","generation_config":{"thinking_level":"high"}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls := env.upstream.snapshot()
	require.Contains(t, calls[0].body, `"model":"gemini-3-flash-up"`)
	require.Contains(t, calls[0].body, `"thinking_level":"high"`)
}

func TestGeminiInteractionsGet_RoutesToBoundAccountWithoutBilling(t *testing.T) {
	env := newInteractionsEnv(t, 1201, 1216)
	env.bindings.bindings["int_prev"] = service.GeminiInteractionBinding{AccountID: 1216, UserID: 3, GroupID: 54}
	env.upstream.respond = func(interactionsUpstreamCall) (int, string, string) {
		return http.StatusOK, "application/json", `{"id":"int_prev","usage":{"total_input_tokens":5}}`
	}
	rec := env.get("int_prev")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls := env.upstream.snapshot()
	require.Len(t, calls, 1)
	require.EqualValues(t, 1216, calls[0].accountID)
	require.Equal(t, http.MethodGet, calls[0].method)
	require.Equal(t, "/v1beta/interactions/int_prev", calls[0].path)
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, env.usageCount())
}

func TestGeminiInteractionsGet_OwnershipAndValidation(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	env.bindings.bindings["int_other"] = service.GeminiInteractionBinding{AccountID: 1201, UserID: 99, GroupID: 54}
	require.Equal(t, http.StatusNotFound, env.get("int_other").Code)
	require.Equal(t, http.StatusNotFound, env.get("int_missing").Code)
	require.Equal(t, http.StatusNotFound, env.get("bad%id").Code)
	require.Empty(t, env.upstream.snapshot())
}

func TestGeminiInteractionsPreamble_RejectsNonGeminiGroups(t *testing.T) {
	env := newInteractionsEnv(t, 1201)
	for _, platform := range []string{service.PlatformComposite, service.PlatformAntigravity, service.PlatformOpenAI} {
		env.group.Platform = platform
		rec := env.create(`{"model":"gemini-3-flash-preview","input":"x"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, platform)
	}
	require.Empty(t, env.upstream.snapshot())
}
