//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

// --- config ---

func TestNormalizeAnthropicCacheFillConfig(t *testing.T) {
	cfg, err := NormalizeAnthropicCacheFillConfig(AnthropicCacheFillConfig{Groups: []AnthropicCacheFillGroupRule{
		{GroupID: 18, Mode: " Observe ", UserIDs: []int64{87, 87}, APIKeyIDs: nil},
		{GroupID: 19},
	}})
	require.NoError(t, err)
	require.Equal(t, AnthropicCacheFillModeObserve, cfg.Groups[0].Mode)
	require.Equal(t, []int64{87}, cfg.Groups[0].UserIDs)
	require.Equal(t, []int64{}, cfg.Groups[0].APIKeyIDs)
	require.Equal(t, AnthropicCacheFillModeOff, cfg.Groups[1].Mode)

	for name, bad := range map[string]AnthropicCacheFillConfig{
		"duplicate group": {Groups: []AnthropicCacheFillGroupRule{{GroupID: 1}, {GroupID: 1}}},
		"bad group":       {Groups: []AnthropicCacheFillGroupRule{{GroupID: 0}}},
		"bad mode":        {Groups: []AnthropicCacheFillGroupRule{{GroupID: 1, Mode: "on"}}},
		"bad user":        {Groups: []AnthropicCacheFillGroupRule{{GroupID: 1, UserIDs: []int64{-1}}}},
	} {
		_, err := NormalizeAnthropicCacheFillConfig(bad)
		require.Error(t, err, name)
	}
}

func cacheFillServiceForTest(t *testing.T, rules ...AnthropicCacheFillGroupRule) (*AnthropicCacheFillService, *cacheFillSettingRepo) {
	t.Helper()
	repo := newCacheFillSettingRepo()
	svc := NewAnthropicCacheFillService(repo)
	if len(rules) > 0 {
		_, err := svc.UpdateConfig(context.Background(), AnthropicCacheFillConfig{Groups: rules})
		require.NoError(t, err)
	}
	return svc, repo
}

func TestAnthropicCacheFillScopeFor(t *testing.T) {
	svc, _ := cacheFillServiceForTest(t,
		AnthropicCacheFillGroupRule{GroupID: 18, Mode: AnthropicCacheFillModeApply, UserIDs: []int64{87}, APIKeyIDs: []int64{416}},
		AnthropicCacheFillGroupRule{GroupID: 20, Mode: AnthropicCacheFillModeObserve},
		AnthropicCacheFillGroupRule{GroupID: 21, Mode: AnthropicCacheFillModeOff},
	)
	ctx := context.Background()
	body := []byte(`{"messages":[]}`)

	scope := svc.ScopeFor(ctx, cacheFillGroupID(18), 87, 416, body, nil)
	require.NotNil(t, scope)
	require.Equal(t, AnthropicCacheFillModeApply, scope.Mode)
	require.Equal(t, body, scope.ClientBody)
	require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(18), 87, 1, body, nil), "both lists must match")
	require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(18), 1, 416, body, nil), "both lists must match")
	require.NotNil(t, svc.ScopeFor(ctx, cacheFillGroupID(20), 1, 1, body, nil), "empty lists do not restrict")
	require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(21), 1, 1, body, nil))
	require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(99), 1, 1, body, nil))
	require.Nil(t, svc.ScopeFor(ctx, nil, 1, 1, body, nil))
	var nilSvc *AnthropicCacheFillService
	require.Nil(t, nilSvc.ScopeFor(ctx, cacheFillGroupID(18), 87, 416, body, nil))

	// The scope follows the group the scheduler resolves to.
	toOff := func(context.Context, *int64) *int64 { return cacheFillGroupID(21) }
	require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(20), 1, 1, body, toOff), "source on, actual group off")
	toObserve := func(context.Context, *int64) *int64 { return cacheFillGroupID(20) }
	scope = svc.ScopeFor(ctx, cacheFillGroupID(21), 1, 1, body, toObserve)
	require.NotNil(t, scope, "source off, actual group on")
	require.Equal(t, int64(20), scope.GroupID)
	unresolved := func(context.Context, *int64) *int64 { return nil }
	require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(20), 1, 1, body, unresolved))
}

func TestAnthropicCacheFillScopeSkipsResolveWhenAllOff(t *testing.T) {
	svc, _ := cacheFillServiceForTest(t, AnthropicCacheFillGroupRule{GroupID: 18, Mode: AnthropicCacheFillModeOff})
	called := false
	resolve := func(context.Context, *int64) *int64 { called = true; return cacheFillGroupID(18) }
	require.Nil(t, svc.ScopeFor(context.Background(), cacheFillGroupID(18), 1, 1, nil, resolve))
	require.False(t, called)
}

func TestAnthropicCacheFillConfigLoad(t *testing.T) {
	ctx := context.Background()

	t.Run("missing key is off", func(t *testing.T) {
		svc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
		require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(18), 1, 1, nil, nil))
	})
	t.Run("first load failure is off", func(t *testing.T) {
		repo := newCacheFillSettingRepo()
		repo.data[SettingKeyAnthropicCacheFillPolicy] = `{"groups":[{"group_id":18,"mode":"apply"}]}`
		repo.getErr = errors.New("db down")
		svc := NewAnthropicCacheFillService(repo)
		require.Nil(t, svc.ScopeFor(ctx, cacheFillGroupID(18), 1, 1, nil, nil))
	})
	t.Run("refresh failure keeps the previous snapshot", func(t *testing.T) {
		repo := newCacheFillSettingRepo()
		repo.data[SettingKeyAnthropicCacheFillPolicy] = `{"groups":[{"group_id":18,"mode":"apply"}]}`
		svc := NewAnthropicCacheFillService(repo)
		require.NotNil(t, svc.ScopeFor(ctx, cacheFillGroupID(18), 1, 1, nil, nil))
		repo.mu.Lock()
		repo.getErr = errors.New("db down")
		repo.mu.Unlock()
		snap := svc.reload(ctx)
		require.NotNil(t, snap)
		require.NotNil(t, svc.ScopeFor(ctx, cacheFillGroupID(18), 1, 1, nil, nil))
	})
}

func TestAnthropicCacheFillCooldown(t *testing.T) {
	svc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
	now := time.Unix(1000, 0)
	svc.now = func() time.Time { return now }
	require.False(t, svc.inCooldown(1, "m"))
	require.True(t, svc.markCooldown(1, "m"))
	require.True(t, svc.inCooldown(1, "m"))
	require.False(t, svc.inCooldown(1, "other"))
	now = now.Add(anthropicCacheFillCooldownTTL)
	require.False(t, svc.inCooldown(1, "m"), "expires after an hour")
}

// --- decision ---

func cacheFillDecide(t *testing.T, mode string, account *Account, clientBody, finalBody string, svc *AnthropicCacheFillService) (*anthropicCacheFill, []byte, bool) {
	t.Helper()
	if svc == nil {
		svc = NewAnthropicCacheFillService(newCacheFillSettingRepo())
	}
	scope := &AnthropicCacheFillScope{Mode: mode, GroupID: 18, UserID: 87, APIKeyID: 416, ClientBody: []byte(clientBody), svc: svc}
	ctx := WithAnthropicCacheFillScope(context.Background(), scope)
	gw := &GatewayService{}
	f := gw.beginAnthropicCacheFill(ctx, nil, account)
	require.NotNil(t, f)
	if finalBody == "" {
		finalBody = clientBody
	}
	out, ok := f.apply([]byte(finalBody), "claude-opus-5-5")
	return f, out, ok
}

func apiKeyAccountNoPassthrough() *Account {
	a := newAnthropicAPIKeyAccountForTest()
	a.Extra["anthropic_passthrough"] = false
	return a
}

func TestAnthropicCacheFillSkipReasons(t *testing.T) {
	sys3 := `"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}},{"type":"text","text":"b","cache_control":{"type":"ephemeral"}},{"type":"text","text":"c","cache_control":{"type":"ephemeral"}}]`
	for _, tc := range []struct {
		name   string
		body   string
		reason string
	}{
		{"top level", `{"cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":"hi"}]}`, anthropicCacheFillSkipTopLevel},
		{"message breakpoint", `{"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}]},{"role":"assistant","content":"x"},{"role":"user","content":"hi"}]}`, anthropicCacheFillSkipHasBreakpoint},
		{"nested in tool_result", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"r","cache_control":{"type":"ephemeral"}}]}]}]}`, anthropicCacheFillSkipHasBreakpoint},
		{"search_result in tool_result", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"search_result","source":"s","title":"t","content":[{"type":"text","text":"r","cache_control":{"type":"ephemeral"}}]}]}]}]}`, anthropicCacheFillSkipHasBreakpoint},
		{"content document", `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"content","content":[{"type":"text","text":"d","cache_control":{"type":"ephemeral"}}]}},{"type":"text","text":"q"}]}]}`, anthropicCacheFillSkipHasBreakpoint},
		{"three system plus nested", `{` + sys3 + `,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"r","cache_control":{"type":"ephemeral"}}]}]}]}`, anthropicCacheFillSkipHasBreakpoint},
		{"limit", `{"tools":[{"name":"t","input_schema":{},"cache_control":{"type":"ephemeral"}}],` + sys3 + `,"messages":[{"role":"user","content":"hi"}]}`, anthropicCacheFillSkipLimit},
		{"thinking last", `{"messages":[{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"thinking","thinking":"x","signature":"s"}]}]}`, anthropicCacheFillSkipIneligibleBlock},
		{"blank text last", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"  "}]}]}`, anthropicCacheFillSkipIneligibleBlock},
		{"blank string", `{"messages":[{"role":"user","content":"  "}]}`, anthropicCacheFillSkipIneligibleBlock},
		{"empty array", `{"messages":[{"role":"user","content":[]}]}`, anthropicCacheFillSkipIneligibleBlock},
		{"no messages", `{"messages":[]}`, anthropicCacheFillSkipIneligibleBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{AnthropicCacheFillModeObserve, AnthropicCacheFillModeApply} {
				f, out, ok := cacheFillDecide(t, mode, apiKeyAccountNoPassthrough(), tc.body, "", nil)
				require.False(t, ok)
				require.Nil(t, out)
				require.Equal(t, tc.reason, f.skipReason, mode)
			}
		})
	}

	t.Run("tool_use input is not content", func(t *testing.T) {
		body := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"n","input":{"cache_control":{"type":"ephemeral"}}}]},{"role":"user","content":"go"}]}`
		_, _, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), body, "", nil)
		require.True(t, ok)
	})
	t.Run("oauth account", func(t *testing.T) {
		a := apiKeyAccountNoPassthrough()
		a.Type = AccountTypeOAuth
		f, _, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, a, `{"messages":[{"role":"user","content":"hi"}]}`, "", nil)
		require.False(t, ok)
		require.Equal(t, anthropicCacheFillSkipAccountType, f.skipReason)
	})
	t.Run("passthrough account", func(t *testing.T) {
		f, _, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, newAnthropicAPIKeyAccountForTest(), `{"messages":[{"role":"user","content":"hi"}]}`, "", nil)
		require.False(t, ok)
		require.Equal(t, anthropicCacheFillSkipPassthrough, f.skipReason)
	})
	t.Run("cooldown", func(t *testing.T) {
		svc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
		a := apiKeyAccountNoPassthrough()
		svc.markCooldown(a.ID, "claude-opus-5-5")
		f, _, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, a, `{"messages":[{"role":"user","content":"hi"}]}`, "", svc)
		require.False(t, ok)
		require.Equal(t, anthropicCacheFillSkipCooldown, f.skipReason)
	})
	t.Run("no scope", func(t *testing.T) {
		require.Nil(t, (&GatewayService{}).beginAnthropicCacheFill(context.Background(), nil, apiKeyAccountNoPassthrough()))
		var f *anthropicCacheFill
		out, ok := f.apply([]byte(`{}`), "m")
		require.False(t, ok)
		require.Nil(t, out)
		require.False(t, f.shouldRevert(&http.Response{StatusCode: 400}))
		f.finish(nil, nil)
	})
}

func TestAnthropicCacheFillApply(t *testing.T) {
	t.Run("string content is upgraded verbatim", func(t *testing.T) {
		body := `{"model":"m","system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"line1\n\"quoted\" ünï"}]}`
		_, out, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), body, "", nil)
		require.True(t, ok)
		content := gjson.GetBytes(out, "messages.0.content")
		require.True(t, content.IsArray())
		require.Equal(t, "line1\n\"quoted\" ünï", content.Get("0.text").String())
		require.Equal(t, `{"type":"ephemeral"}`, content.Get("0.cache_control").Raw)
		require.Equal(t, "1h", gjson.GetBytes(out, "system.0.cache_control.ttl").String(), "client breakpoints untouched")
	})
	t.Run("array content gets only an ephemeral marker", func(t *testing.T) {
		body := `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"tool_result","tool_use_id":"t","content":"r"}]}]}`
		_, out, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), body, "", nil)
		require.True(t, ok)
		require.Equal(t, `{"type":"ephemeral"}`, gjson.GetBytes(out, "messages.0.content.1.cache_control").Raw)
		require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
		withoutMarker := strings.Replace(string(out), `,"cache_control":{"type":"ephemeral"}`, "", 1)
		require.Equal(t, body, withoutMarker, "no other byte changes")
	})
	t.Run("observe leaves the body alone", func(t *testing.T) {
		f, out, ok := cacheFillDecide(t, AnthropicCacheFillModeObserve, apiKeyAccountNoPassthrough(), `{"messages":[{"role":"user","content":"hi"}]}`, "", nil)
		require.False(t, ok)
		require.Nil(t, out)
		require.Empty(t, f.skipReason, "observe records would_inject=true")
		require.False(t, f.applied)
	})
	t.Run("last block removed by a prefilter is not filled further up", func(t *testing.T) {
		client := `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]}`
		final := `{"messages":[{"role":"user","content":[{"type":"text","text":"a"}]}]}`
		f, _, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), client, final, nil)
		require.False(t, ok)
		require.Equal(t, anthropicCacheFillSkipRewritten, f.skipReason)
	})
	t.Run("the only breakpoint removed with its block", func(t *testing.T) {
		client := `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"","cache_control":{"type":"ephemeral"}}]}]}`
		final := `{"messages":[{"role":"user","content":[{"type":"text","text":"a"}]}]}`
		f, _, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), client, final, nil)
		require.False(t, ok)
		require.Equal(t, anthropicCacheFillSkipHasBreakpoint, f.skipReason)
	})
	t.Run("rewritten tool ids still get the breakpoint", func(t *testing.T) {
		client := `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call:1","content":"r"}]}]}`
		final := `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"r"}]}]}`
		_, out, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), client, final, nil)
		require.True(t, ok)
		require.Equal(t, "call_1", gjson.GetBytes(out, "messages.0.content.0.tool_use_id").String())
		require.True(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
	})
	t.Run("cleaning early history keeps the fill", func(t *testing.T) {
		client := `{"messages":[{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"a"}]},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`
		final := `{"messages":[{"role":"user","content":[{"type":"text","text":"a"}]},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`
		_, out, ok := cacheFillDecide(t, AnthropicCacheFillModeApply, apiKeyAccountNoPassthrough(), client, final, nil)
		require.True(t, ok)
		require.True(t, gjson.GetBytes(out, "messages.2.content.0.cache_control").Exists())
	})
}

// --- Forward ---

type cacheFillUpstream struct {
	mu        sync.Mutex
	responses []func() *http.Response
	bodies    []string
	onCall    func(n int)
}

func (u *cacheFillUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	raw, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()
	u.bodies = append(u.bodies, string(raw))
	n := len(u.bodies)
	if u.onCall != nil {
		u.onCall(n)
	}
	idx := n - 1
	if idx >= len(u.responses) {
		idx = len(u.responses) - 1
	}
	return u.responses[idx](), nil
}

func (u *cacheFillUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func cacheFillJSON(status int, body string) func() *http.Response {
	return func() *http.Response { return cacheFillUpstreamResponse(status, body) }
}

const cacheFillOK = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`
const cacheFillOKNoOutput = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":0}}`
const cacheFillRejected = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.0.content.0.cache_control: Extra inputs are not permitted"}}`
const cacheFillOther400 = `{"type":"error","error":{"type":"invalid_request_error","message":"something else"}}`

type cacheFillForwardCase struct {
	mode     string
	svc      *AnthropicCacheFillService
	account  *Account
	upstream *cacheFillUpstream
	ctx      context.Context
	// scope, when set, is used as is so several Forward calls can share it.
	scope *AnthropicCacheFillScope
}

func runCacheFillForward(t *testing.T, tc cacheFillForwardCase) (*ForwardResult, error, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	svc := cacheFillTestGatewayService()
	svc.rateLimitService = &RateLimitService{accountRepo: &rateLimitAccountRepoStub{}}
	svc.settingService = NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{}}, svc.cfg)
	svc.httpUpstream = tc.upstream
	account := tc.account
	if account == nil {
		account = apiKeyAccountNoPassthrough()
	}
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello"}]}`)
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	require.NoError(t, err)
	ctx := tc.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithValue(ctx, ctxkey.ClientRequestID, "req-1")
	if tc.scope != nil {
		ctx = WithAnthropicCacheFillScope(ctx, tc.scope)
	} else if tc.mode != "" {
		fillSvc := tc.svc
		if fillSvc == nil {
			fillSvc = NewAnthropicCacheFillService(newCacheFillSettingRepo())
		}
		ctx = WithAnthropicCacheFillScope(ctx, &AnthropicCacheFillScope{Mode: tc.mode, GroupID: 18, UserID: 87, APIKeyID: 416, ClientBody: body, svc: fillSvc})
	}
	c.Request = c.Request.WithContext(ctx)
	result, err := svc.Forward(ctx, c, account, parsed)
	return result, err, rec
}

func hasCacheControl(body string) bool { return strings.Contains(body, "cache_control") }

func TestForwardCacheFillRevertsOnRejection(t *testing.T) {
	for _, status := range []int{400, 422} {
		fillSvc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
		up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(status, cacheFillRejected), cacheFillJSON(200, cacheFillOK)}}
		result, err, rec := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, svc: fillSvc, upstream: up})
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 200, rec.Code)
		require.Len(t, up.bodies, 2)
		require.True(t, hasCacheControl(up.bodies[0]), "first attempt carries the fill")
		require.False(t, hasCacheControl(up.bodies[1]), "resend is the client's body")
		require.True(t, fillSvc.inCooldown(201, "claude-opus-5-5"), "upstream named cache_control and the resend succeeded")

		// The next request on the pair is not filled.
		up2 := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(200, cacheFillOK)}}
		_, err, _ = runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, svc: fillSvc, upstream: up2})
		require.NoError(t, err)
		require.Len(t, up2.bodies, 1)
		require.False(t, hasCacheControl(up2.bodies[0]))
	}
}

func TestForwardCacheFillNoCooldownWithoutKeyword(t *testing.T) {
	fillSvc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
	up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(400, cacheFillOther400), cacheFillJSON(200, cacheFillOK)}}
	_, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, svc: fillSvc, upstream: up})
	require.NoError(t, err)
	require.Len(t, up.bodies, 2)
	require.False(t, hasCacheControl(up.bodies[1]))
	require.False(t, fillSvc.inCooldown(201, "claude-opus-5-5"))
}

func TestForwardCacheFillNoCooldownWhenResendFails(t *testing.T) {
	fillSvc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
	up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(400, cacheFillRejected), cacheFillJSON(400, cacheFillOther400)}}
	_, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, svc: fillSvc, upstream: up})
	require.Error(t, err)
	require.Len(t, up.bodies, 2)
	require.False(t, fillSvc.inCooldown(201, "claude-opus-5-5"))
}

func TestForwardCacheFillNoCooldownWithoutOutput(t *testing.T) {
	fillSvc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
	up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(400, cacheFillRejected), cacheFillJSON(200, cacheFillOKNoOutput)}}
	_, _, _ = runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, svc: fillSvc, upstream: up})
	require.Len(t, up.bodies, 2)
	require.False(t, fillSvc.inCooldown(201, "claude-opus-5-5"))
}

func TestForwardCacheFillSkipsResendWhenClientGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	up := &cacheFillUpstream{
		responses: []func() *http.Response{cacheFillJSON(422, cacheFillRejected), cacheFillJSON(200, cacheFillOK)},
		onCall:    func(n int) { cancel() },
	}
	_, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, upstream: up, ctx: ctx})
	require.Error(t, err)
	require.Len(t, up.bodies, 1, "no billable resend after the client left")
}

func TestForwardCacheFillRevertsOnLastAttempt(t *testing.T) {
	account := apiKeyAccountNoPassthrough()
	account.Credentials["custom_error_codes_enabled"] = true
	account.Credentials["custom_error_codes"] = []any{float64(418)}
	retry := cacheFillJSON(503, `{"type":"error","error":{"type":"api_error","message":"busy"}}`)
	up := &cacheFillUpstream{responses: []func() *http.Response{retry, retry, retry, retry, cacheFillJSON(400, cacheFillRejected), cacheFillJSON(200, cacheFillOK)}}
	result, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, upstream: up, account: account})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, up.bodies, 6, "the revert does not use one of the five attempts")
	require.True(t, hasCacheControl(up.bodies[4]))
	require.False(t, hasCacheControl(up.bodies[5]))
}

func TestForwardCacheFillLaterRetriesUseClientBody(t *testing.T) {
	account := apiKeyAccountNoPassthrough()
	account.Credentials["custom_error_codes_enabled"] = true
	account.Credentials["custom_error_codes"] = []any{float64(418)}
	up := &cacheFillUpstream{responses: []func() *http.Response{
		cacheFillJSON(400, cacheFillRejected),
		cacheFillJSON(503, `{"type":"error","error":{"type":"api_error","message":"busy"}}`),
		cacheFillJSON(200, cacheFillOK),
	}}
	_, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, upstream: up, account: account})
	require.NoError(t, err)
	require.Len(t, up.bodies, 3)
	require.False(t, hasCacheControl(up.bodies[2]))
}

func TestForwardCacheFillOffOrObserveLeavesRequestAlone(t *testing.T) {
	for _, mode := range []string{"", AnthropicCacheFillModeObserve} {
		up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(400, cacheFillRejected), cacheFillJSON(200, cacheFillOK)}}
		_, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: mode, upstream: up})
		require.Error(t, err, "a 400 without a fill is not reverted")
		require.Len(t, up.bodies, 1)
		require.False(t, hasCacheControl(up.bodies[0]))
	}
}

func TestForwardCacheFillPassthroughUnchanged(t *testing.T) {
	up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(200, cacheFillOK)}}
	_, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, upstream: up, account: newAnthropicAPIKeyAccountForTest()})
	require.NoError(t, err)
	require.Len(t, up.bodies, 1)
	require.False(t, hasCacheControl(up.bodies[0]))
}

// The revert's own time is kept out of the 10s retry budget: a slow revert
// must not cost the request its normal same-account retry.
func TestForwardCacheFillRevertTimeOutsideRetryBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("waits past maxRetryElapsed")
	}
	account := apiKeyAccountNoPassthrough()
	account.Credentials["custom_error_codes_enabled"] = true
	account.Credentials["custom_error_codes"] = []any{float64(418)}
	up := &cacheFillUpstream{
		responses: []func() *http.Response{
			cacheFillJSON(400, cacheFillRejected),
			cacheFillJSON(503, `{"type":"error","error":{"type":"api_error","message":"busy"}}`),
			cacheFillJSON(200, cacheFillOK),
		},
		onCall: func(n int) {
			if n == 2 {
				time.Sleep(maxRetryElapsed + 500*time.Millisecond)
			}
		},
	}
	result, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, upstream: up, account: account})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, up.bodies, 3)
}

func TestResolveAnthropicCacheFillGroupIDFollowsClaudeCodeFallback(t *testing.T) {
	restricted, fallback := int64(10), int64(18)
	groupRepo := &mockGroupRepoForGateway{groups: map[int64]*Group{
		restricted: {ID: restricted, Platform: PlatformAnthropic, Status: StatusActive, ClaudeCodeOnly: true, FallbackGroupID: &fallback, Hydrated: true},
		fallback:   {ID: fallback, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true},
	}}
	svc := &GatewayService{groupRepo: groupRepo, cfg: testConfig()}

	got := svc.ResolveAnthropicCacheFillGroupID(context.Background(), &restricted)
	require.NotNil(t, got)
	require.Equal(t, fallback, *got, "a non Claude Code client is scheduled in the fallback group")

	ccCtx := SetClaudeCodeClient(context.Background(), true)
	got = svc.ResolveAnthropicCacheFillGroupID(ccCtx, &restricted)
	require.NotNil(t, got)
	require.Equal(t, restricted, *got)

	missing := int64(99)
	require.Nil(t, svc.ResolveAnthropicCacheFillGroupID(context.Background(), &missing))
	require.Nil(t, svc.ResolveAnthropicCacheFillGroupID(context.Background(), nil))
}

// A slow rejected attempt (header wait past the budget) must not cost the
// request its same-account retry either.
func TestForwardCacheFillSlowRejectedAttemptOutsideRetryBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("waits past maxRetryElapsed")
	}
	account := apiKeyAccountNoPassthrough()
	account.Credentials["custom_error_codes_enabled"] = true
	account.Credentials["custom_error_codes"] = []any{float64(418)}
	up := &cacheFillUpstream{
		responses: []func() *http.Response{
			cacheFillJSON(400, cacheFillRejected),
			cacheFillJSON(503, `{"type":"error","error":{"type":"api_error","message":"busy"}}`),
			cacheFillJSON(200, cacheFillOK),
		},
		onCall: func(n int) {
			if n == 1 {
				time.Sleep(maxRetryElapsed + 500*time.Millisecond)
			}
		},
	}
	result, err, _ := runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, upstream: up, account: account})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, up.bodies, 3)
}

// stallingBody blocks reads until it is closed, like an upstream that sends
// the error headers and then stops.
type stallingBody struct {
	once   sync.Once
	closed chan struct{}
}

func (b *stallingBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.ErrUnexpectedEOF
}

func (b *stallingBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestForwardCacheFillRevertsWhenErrorBodyStalls(t *testing.T) {
	old := anthropicCacheFillErrorBodyTimeout
	anthropicCacheFillErrorBodyTimeout = 50 * time.Millisecond
	defer func() { anthropicCacheFillErrorBodyTimeout = old }()

	stalled := func() *http.Response {
		return &http.Response{
			StatusCode: 422,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       &stallingBody{closed: make(chan struct{})},
		}
	}
	fillSvc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
	up := &cacheFillUpstream{responses: []func() *http.Response{stalled, cacheFillJSON(200, cacheFillOK)}}
	done := make(chan struct{})
	var result *ForwardResult
	var err error
	go func() {
		defer close(done)
		result, err, _ = runCacheFillForward(t, cacheFillForwardCase{mode: AnthropicCacheFillModeApply, svc: fillSvc, upstream: up})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("revert blocked on a stalled error body")
	}
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, up.bodies, 2)
	require.False(t, hasCacheControl(up.bodies[1]))
	require.False(t, fillSvc.inCooldown(201, "claude-opus-5-5"), "an unread body is not a keyword hit")
}

// A failover re-enters Forward with the same scope: the revert of the first
// call is not remembered, so the next account is filled and reverted on its own.
func TestForwardCacheFillEachForwardFillsAndRevertsOnce(t *testing.T) {
	fillSvc := NewAnthropicCacheFillService(newCacheFillSettingRepo())
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello"}]}`)
	scope := &AnthropicCacheFillScope{Mode: AnthropicCacheFillModeApply, GroupID: 18, UserID: 87, APIKeyID: 416, ClientBody: body, svc: fillSvc}
	countFilled := func(bodies []string) int {
		n := 0
		for _, b := range bodies {
			if hasCacheControl(b) {
				n++
			}
		}
		return n
	}

	busy := cacheFillJSON(503, `{"type":"error","error":{"type":"api_error","message":"busy"}}`)
	first := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(400, cacheFillRejected), busy}}
	_, err, _ := runCacheFillForward(t, cacheFillForwardCase{scope: scope, upstream: first})
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover, "the resend's 503 hands the request to the next account")
	require.GreaterOrEqual(t, len(first.bodies), 2)
	require.True(t, hasCacheControl(first.bodies[0]))
	require.Equal(t, 1, countFilled(first.bodies), "one fill and one revert inside this Forward")
	require.False(t, fillSvc.inCooldown(201, "claude-opus-5-5"), "the request did not succeed")

	next := apiKeyAccountNoPassthrough()
	next.ID = 202
	second := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(400, cacheFillRejected), cacheFillJSON(200, cacheFillOK)}}
	result, err, _ := runCacheFillForward(t, cacheFillForwardCase{scope: scope, upstream: second, account: next})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, second.bodies, 2)
	require.True(t, hasCacheControl(second.bodies[0]), "the next Forward fills again")
	require.False(t, hasCacheControl(second.bodies[1]))
	require.True(t, fillSvc.inCooldown(202, "claude-opus-5-5"))
}
