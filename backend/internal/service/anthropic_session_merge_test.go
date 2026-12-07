//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// --- config ---

func TestNormalizeAnthropicSessionMergeConfig(t *testing.T) {
	cfg, err := NormalizeAnthropicSessionMergeConfig(AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{
		{GroupID: 50, Mode: " Observe ", APIKeyIDs: []int64{478, 478}, UAPrefixes: []string{" ReactorNetty/ ", "reactornetty/"}},
		{GroupID: 51},
	}})
	require.NoError(t, err)
	g := cfg.Groups[0]
	require.Equal(t, AnthropicSessionMergeModeObserve, g.Mode)
	require.Equal(t, []int64{478}, g.APIKeyIDs)
	require.Equal(t, []int64{}, g.UserIDs)
	require.Equal(t, []string{"ReactorNetty/"}, g.UAPrefixes, "trimmed, case-insensitive duplicates dropped")
	require.Equal(t, 30, g.WindowMinutes)
	require.Equal(t, 4, g.Buckets)
	require.Equal(t, AnthropicSessionMergeModeOff, cfg.Groups[1].Mode)
	require.Equal(t, []string{}, cfg.Groups[1].UAPrefixes)

	for name, bad := range map[string]AnthropicSessionMergeConfig{
		"duplicate group":   {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1}, {GroupID: 1}}},
		"bad group":         {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 0}}},
		"bad mode":          {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, Mode: "on"}}},
		"bad key":           {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, APIKeyIDs: []int64{-1}}}},
		"empty prefix":      {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, UAPrefixes: []string{"ReactorNetty/", ""}}}},
		"blank prefix":      {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, UAPrefixes: []string{" "}}}},
		"window too small":  {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, WindowMinutes: 4}}},
		"window too large":  {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, WindowMinutes: 241}}},
		"buckets too large": {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, Buckets: 33}}},
		"buckets negative":  {Groups: []AnthropicSessionMergeGroupRule{{GroupID: 1, Buckets: -1}}},
	} {
		_, err := NormalizeAnthropicSessionMergeConfig(bad)
		require.Error(t, err, name)
	}
}

func TestAnthropicSessionMergeEmptyPrefixKeepsOldConfig(t *testing.T) {
	svc, repo := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "observe", UAPrefixes: []string{"ReactorNetty/"}})
	before := repo.data[SettingKeyAnthropicSessionMergePolicy]
	_, err := svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{
		{GroupID: 50, Mode: "apply", UAPrefixes: []string{"ReactorNetty/", ""}},
	}}, "")
	require.Error(t, err)
	require.Equal(t, before, repo.data[SettingKeyAnthropicSessionMergePolicy])
	view, err := svc.Config(context.Background())
	require.NoError(t, err)
	require.Equal(t, AnthropicSessionMergeModeObserve, view.Groups[0].Mode)
}

func TestAnthropicSessionMergeConfigID(t *testing.T) {
	a, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "observe"})
	repoB := newFailoverSettingRepo()
	b := NewAnthropicSessionMergeService(repoB)
	saved, err := a.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "apply"}}}, "")
	require.NoError(t, err)
	repoB.data[SettingKeyAnthropicSessionMergePolicy] = repoAValue(t, a)
	require.Equal(t, saved.ConfigID, a.Stats(context.Background()).ConfigID)
	require.Equal(t, saved.ConfigID, b.Stats(context.Background()).ConfigID, "another instance loading the same setting reports the same id")
	require.Len(t, saved.ConfigID, 12)
}

func repoAValue(t *testing.T, svc *AnthropicSessionMergeService) string {
	t.Helper()
	repo, ok := svc.settings.(*failoverSettingRepo)
	require.True(t, ok)
	return repo.data[SettingKeyAnthropicSessionMergePolicy]
}

func sessionMergeServiceForTest(t *testing.T, rules ...AnthropicSessionMergeGroupRule) (*AnthropicSessionMergeService, *failoverSettingRepo) {
	t.Helper()
	repo := newFailoverSettingRepo()
	svc := NewAnthropicSessionMergeService(repo)
	if len(rules) > 0 {
		_, err := svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: rules}, "")
		require.NoError(t, err)
	}
	return svc, repo
}

// --- decision ---

const sessionMergeUA = "ReactorNetty/1.1.12"

func sessionMergeGin(t *testing.T, body string, header http.Header) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	for k, vs := range header {
		for _, v := range vs {
			c.Request.Header.Add(k, v)
		}
	}
	if c.Request.Header.Get("User-Agent") == "" {
		c.Request.Header.Set("User-Agent", sessionMergeUA)
	}
	return c
}

// sessionMergeScope runs Capture and ScopeFor the way the handler does and
// returns the scope plus the context carrying it.
func sessionMergeScope(t *testing.T, svc *AnthropicSessionMergeService, c *gin.Context, body string, group, user, key int64) (*AnthropicSessionMergeScope, context.Context) {
	t.Helper()
	req := svc.Capture(c, []byte(body), len(body), svc.now())
	ctx := WithAnthropicSessionMergeRequest(c.Request.Context(), req)
	scope := svc.ScopeFor(ctx, groupID(group), user, key, nil)
	ctx = WithAnthropicSessionMergeScope(ctx, scope)
	c.Request = c.Request.WithContext(ctx)
	return scope, ctx
}

func sessionMergeDecision(t *testing.T, body string, header http.Header) string {
	t.Helper()
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	c := sessionMergeGin(t, body, header)
	scope, _ := sessionMergeScope(t, svc, c, body, 50, 2, 478)
	if scope != nil {
		return anthropicSessionMergeCandidate
	}
	st := svc.Stats(context.Background())
	require.Len(t, st.Groups, 1)
	for reason, n := range st.Groups[0].Windows[0].Skipped {
		if n > 0 {
			return reason
		}
	}
	return ""
}

func TestAnthropicSessionMergeEligibility(t *testing.T) {
	const msgs = `"messages":[{"role":"user","content":"line one"}]`
	ccUID := `{\"device_id\":\"` + strings.Repeat("a", 64) + `\",\"account_uuid\":\"\",\"session_id\":\"11111111-2222-4333-8444-555555555555\"}`
	legacyUID := "user_" + strings.Repeat("b", 64) + "_account__session_11111111-2222-4333-8444-555555555555"
	cases := []struct {
		name   string
		body   string
		header http.Header
		want   string
	}{
		{"no metadata", `{"model":"m",` + msgs + `}`, nil, anthropicSessionMergeCandidate},
		{"metadata without user_id", `{"model":"m","metadata":{},` + msgs + `}`, nil, anthropicSessionMergeCandidate},
		{"blank user_id", `{"model":"m","metadata":{"user_id":"   "},` + msgs + `}`, nil, anthropicSessionMergeCandidate},
		{"bare hex", `{"model":"m","metadata":{"user_id":"7ae61ce6eb600356f58b803a6ad4b982"},` + msgs + `}`, nil, anthropicSessionMergeCandidate},
		{"escaped bare hex", `{"model":"m","metadata":{"user_id":"7ae61ce6eb600356"},` + msgs + `}`, nil, anthropicSessionMergeCandidate},
		{"claude code json", `{"model":"m","metadata":{"user_id":"` + ccUID + `"},` + msgs + `}`, nil, anthropicSessionMergeSkipHasSession},
		{"claude code legacy", `{"model":"m","metadata":{"user_id":"` + legacyUID + `"},` + msgs + `}`, nil, anthropicSessionMergeSkipHasSession},
		{"unknown string", `{"model":"m","metadata":{"user_id":"customer-42"},` + msgs + `}`, nil, anthropicSessionMergeSkipUnknownUserID},
		{"user_id null", `{"model":"m","metadata":{"user_id":null},` + msgs + `}`, nil, anthropicSessionMergeSkipUserIDType},
		{"user_id number", `{"model":"m","metadata":{"user_id":12},` + msgs + `}`, nil, anthropicSessionMergeSkipUserIDType},
		{"metadata null", `{"model":"m","metadata":null,` + msgs + `}`, nil, anthropicSessionMergeSkipMetadataType},
		{"metadata string", `{"model":"m","metadata":"x",` + msgs + `}`, nil, anthropicSessionMergeSkipMetadataType},
		{"metadata case variant", `{"model":"m","Metadata":{"user_id":"abc"},` + msgs + `}`, nil, anthropicSessionMergeSkipMetadataCase},
		{"duplicate metadata", `{"model":"m","metadata":{},"metadata":{},` + msgs + `}`, nil, anthropicSessionMergeSkipDuplicateKey},
		{"duplicate user_id", `{"model":"m","metadata":{"user_id":"","user_id":""},` + msgs + `}`, nil, anthropicSessionMergeSkipDuplicateKey},
		{"no user message", `{"model":"m","messages":[{"role":"assistant","content":"x"}]}`, nil, anthropicSessionMergeSkipNoFirstUser},
		{"empty user content", `{"model":"m","messages":[{"role":"user","content":""}]}`, nil, anthropicSessionMergeSkipNoFirstUser},
		{"billing block", `{"model":"m","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.300; cc_entrypoint=cli;"}],"metadata":{"user_id":"abcdef12"},` + msgs + `}`, nil, anthropicSessionMergeSkipCCProxied},
		{"claude cli", `{"model":"m",` + msgs + `}`, http.Header{"User-Agent": {"claude-cli/2.1.334 (external, cli)"}}, anthropicSessionMergeSkipClaudeCLI},
		{"cc session header", `{"model":"m",` + msgs + `}`, http.Header{"X-Claude-Code-Session-Id": {"abc"}}, anthropicSessionMergeSkipSessionHeader},
		{"cc session header nbsp", `{"model":"m",` + msgs + `}`, http.Header{"X-Claude-Code-Session-Id": {" "}}, anthropicSessionMergeSkipSessionHeader},
		{"cc session header long", `{"model":"m",` + msgs + `}`, http.Header{"X-Claude-Code-Session-Id": {strings.Repeat("s", 256)}}, anthropicSessionMergeSkipSessionHeader},
		{"cc session header second value", `{"model":"m",` + msgs + `}`, http.Header{"X-Claude-Code-Session-Id": {"", "real"}}, anthropicSessionMergeSkipSessionHeader},
		{"x-session-id", `{"model":"m",` + msgs + `}`, http.Header{"X-Session-Id": {"conv-1"}}, anthropicSessionMergeSkipSessionHeader},
		{"x-session-id second value", `{"model":"m",` + msgs + `}`, http.Header{"X-Session-Id": {"\x01", "conv-1"}}, anthropicSessionMergeSkipSessionHeader},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, sessionMergeDecision(t, tc.body, tc.header))
		})
	}
}

func TestAnthropicSessionMergeScopeFilters(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t,
		AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply", APIKeyIDs: []int64{478}, UAPrefixes: []string{"ReactorNetty/"}},
		AnthropicSessionMergeGroupRule{GroupID: 51, Mode: "off"},
	)
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	scope, _ := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	require.NotNil(t, scope)
	scope, _ = sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 479)
	require.Nil(t, scope, "other key in the same group")
	scope, _ = sessionMergeScope(t, svc, sessionMergeGin(t, body, http.Header{"User-Agent": {"Go-http-client/2.0"}}), body, 50, 2, 478)
	require.Nil(t, scope, "other UA")
	scope, _ = sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 51, 2, 478)
	require.Nil(t, scope, "group off")
	st := svc.Stats(context.Background())
	require.Equal(t, int64(1), st.Groups[0].Windows[0].Skipped[anthropicSessionMergeSkipUAFiltered])

	// The scope follows the group the scheduler resolves to.
	c := sessionMergeGin(t, body, nil)
	req := svc.Capture(c, []byte(body), len(body), time.Now())
	ctx := WithAnthropicSessionMergeRequest(context.Background(), req)
	to50 := func(context.Context, *int64) *int64 { return groupID(50) }
	require.NotNil(t, svc.ScopeFor(ctx, groupID(51), 2, 478, to50))
	to51 := func(context.Context, *int64) *int64 { return groupID(51) }
	require.Nil(t, svc.ScopeFor(ctx, groupID(50), 2, 478, to51))
}

func TestAnthropicSessionMergeInactiveAtEntryStaysSkipped(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t)
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	c := sessionMergeGin(t, body, nil)
	req := svc.Capture(c, []byte(body), len(body), time.Now())
	require.Nil(t, req, "nothing on: nothing captured")
	_, err := svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "apply"}}}, "")
	require.NoError(t, err)
	ctx := WithAnthropicSessionMergeRequest(context.Background(), req)
	require.Nil(t, svc.ScopeFor(ctx, groupID(50), 2, 478, nil))
	st := svc.Stats(context.Background())
	require.Equal(t, int64(1), st.Groups[0].Windows[0].Skipped[anthropicSessionMergeSkipInactive])
}

func TestAnthropicSessionMergeTooLargeUsesRawLength(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	c := sessionMergeGin(t, body, nil)
	req := svc.Capture(c, []byte(body), anthropicSessionMergeMaxBodyBytes+1, time.Now())
	require.NotNil(t, req)
	require.True(t, req.tooLarge)
	require.Nil(t, req.body, "an oversized request keeps no body reference")
	ctx := WithAnthropicSessionMergeRequest(context.Background(), req)
	require.Nil(t, svc.ScopeFor(ctx, groupID(50), 2, 478, nil))
	require.Equal(t, "", req.decision, "no eligibility parsing ran")
}

// --- session ids ---

func sessionMergeUserID(t *testing.T, svc *AnthropicSessionMergeService, body string, header http.Header) string {
	t.Helper()
	scope, _ := sessionMergeScope(t, svc, sessionMergeGin(t, body, header), body, 50, 2, 478)
	require.NotNil(t, scope)
	return scope.UserID
}

func sessionMergeSessionID(t *testing.T, uid string) string {
	t.Helper()
	parsed := ParseMetadataUserID(uid)
	require.NotNil(t, parsed, "synthetic user_id must parse")
	require.True(t, parsed.IsNewFormat)
	require.Len(t, parsed.DeviceID, 64)
	require.Equal(t, "", parsed.AccountUUID)
	return parsed.SessionID
}

func TestAnthropicSessionMergeStability(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	now := time.Date(2026, 12, 4, 7, 5, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	turn1 := `{"model":"claude-haiku-5-5","system":"Translate for video A","messages":[{"role":"user","content":"first"}]}`
	turn2 := `{"model":"claude-haiku-5-5","system":"Translate for video A","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"x"},{"role":"user","content":"second"}]}`
	otherModel := `{"model":"claude-opus-5-5","system":"Translate for video A","messages":[{"role":"user","content":"first"}]}`
	s1 := sessionMergeSessionID(t, sessionMergeUserID(t, svc, turn1, nil))
	require.Equal(t, s1, sessionMergeSessionID(t, sessionMergeUserID(t, svc, turn2, nil)), "same conversation")
	require.Equal(t, s1, sessionMergeSessionID(t, sessionMergeUserID(t, svc, otherModel, nil)), "model is not in the seed")

	// Canonical first content: whitespace, key order and escapes do not matter.
	blocksA := `{"model":"m","system":"S","messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`
	blocksB := `{"model":"m","system":"S","messages":[{"role":"user","content":[ { "text" : "hello", "type": "text" } ]}]}`
	require.Equal(t, sessionMergeUserID(t, svc, blocksA, nil), sessionMergeUserID(t, svc, blocksB, nil))

	// UA is part of the seed.
	require.NotEqual(t, s1, sessionMergeSessionID(t, sessionMergeUserID(t, svc, turn1, http.Header{"User-Agent": {"ReactorNetty/1.1.13"}})))

	// Next window rotates.
	now = now.Add(30 * time.Minute)
	require.NotEqual(t, s1, sessionMergeSessionID(t, sessionMergeUserID(t, svc, turn1, nil)))
}

func TestAnthropicSessionMergeSubtitleFlood(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "observe"})
	now := time.Date(2026, 12, 4, 7, 1, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	sessions := map[string]struct{}{}
	for i := 0; i < 1000; i++ {
		body := fmt.Sprintf(`{"model":"claude-haiku-5-5","system":"Translate ONE subtitle line into pt-BR. <video_title>A</video_title>","metadata":{"user_id":"7ae61ce6eb600356f58b803a6ad4b982"},"messages":[{"role":"user","content":"<line>%d</line>"}]}`, i)
		scope, _ := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
		require.NotNil(t, scope)
		sessions[scope.sessionID] = struct{}{}
	}
	require.LessOrEqual(t, len(sessions), 4)
	w := svc.Stats(context.Background()).Groups[0].Windows[0]
	require.Equal(t, int64(1000), w.Eligible)
	require.Equal(t, 1, w.DistinctSeeds)
	require.Equal(t, len(sessions), w.DistinctSessions)

	// A system prompt that changes every request shows up as seed explosion.
	svc2, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "observe"})
	svc2.now = svc.now
	for i := 0; i < 50; i++ {
		body := fmt.Sprintf(`{"model":"m","system":"segment %d","messages":[{"role":"user","content":"x"}]}`, i)
		sessionMergeScope(t, svc2, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	}
	require.Equal(t, 50, svc2.Stats(context.Background()).Groups[0].Windows[0].DistinctSeeds)
}

// --- outbound ---

func TestApplyAnthropicSessionMergeAccountTypes(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	scope, ctx := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	require.NotNil(t, scope)

	out := applyAnthropicSessionMerge(ctx, apiKeyAccountNoPassthrough(), []byte(body))
	require.Equal(t, scope.UserID, gjson.GetBytes(out, "metadata.user_id").String())

	passthrough := apiKeyAccountNoPassthrough()
	passthrough.Extra["anthropic_passthrough"] = true
	require.Equal(t, body, string(applyAnthropicSessionMerge(ctx, passthrough, []byte(body))))
	oauth := &Account{ID: 9, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	require.Equal(t, body, string(applyAnthropicSessionMerge(ctx, oauth, []byte(body))))
	openai := &Account{ID: 9, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.Equal(t, body, string(applyAnthropicSessionMerge(ctx, openai, []byte(body))))
	require.Equal(t, body, string(applyAnthropicSessionMerge(context.Background(), apiKeyAccountNoPassthrough(), []byte(body))), "no scope")

	// Observe counts but never writes.
	obs, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "observe"})
	_, octx := sessionMergeScope(t, obs, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	require.Equal(t, body, string(applyAnthropicSessionMerge(octx, apiKeyAccountNoPassthrough(), []byte(body))))
	w := obs.Stats(context.Background()).Groups[0].Windows[0]
	require.Equal(t, int64(1), w.Outbound)
	require.Equal(t, int64(0), w.Applied)
}

func TestAnthropicSessionMergeBillingHash(t *testing.T) {
	shapes := map[string]string{
		"escaped hex":      `{"model":"m","metadata":{"user_id":"abcdef12"},"messages":[{"role":"user","content":"hi"}]}`,
		"escaped blank":    `{"model":"m","metadata":{"user_id":" "},"messages":[{"role":"user","content":"hi"}]}`,
		"missing metadata": `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		"no user_id":       `{"model":"m","metadata":{},"messages":[{"role":"user","content":"hi"}]}`,
	}
	for name, body := range shapes {
		t.Run(name, func(t *testing.T) {
			svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
			scope, ctx := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
			require.NotNil(t, scope)
			out := applyAnthropicSessionMerge(ctx, apiKeyAccountNoPassthrough(), []byte(body))
			expected, err := sjson.SetBytes([]byte(body), "metadata.user_id", scope.UserID)
			require.NoError(t, err)
			require.Equal(t, string(expected), string(out), "only metadata.user_id changes")
			require.Equal(t, HashUsageRequestPayload([]byte(body)), AnthropicSessionMergeBillingHash(ctx, out))
			other := []byte(`{"model":"m","messages":[{"role":"user","content":"different"}]}`)
			require.Equal(t, HashUsageRequestPayload(other), AnthropicSessionMergeBillingHash(ctx, other))
		})
	}
}

// --- Forward ---

type sessionMergeForwardRun struct {
	svc      *AnthropicSessionMergeService
	upstream *cacheFillUpstream
	gw       *GatewayService
	c        *gin.Context
	ctx      context.Context
	parsed   *ParsedRequest
}

func newSessionMergeForwardRun(t *testing.T, mode, body string, header http.Header, upstream *cacheFillUpstream) *sessionMergeForwardRun {
	t.Helper()
	r := &sessionMergeForwardRun{upstream: upstream}
	if mode != "" {
		r.svc, _ = sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: mode})
	} else {
		r.svc, _ = sessionMergeServiceForTest(t)
	}
	r.gw = failoverOn400TestService(false)
	r.gw.rateLimitService = &RateLimitService{accountRepo: &rateLimitAccountRepoStub{}}
	r.gw.settingService = NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{}}, r.gw.cfg)
	r.gw.httpUpstream = upstream
	gin.SetMode(gin.TestMode)
	r.c, _ = gin.CreateTestContext(httptest.NewRecorder())
	r.c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	for k, vs := range header {
		for _, v := range vs {
			r.c.Request.Header.Add(k, v)
		}
	}
	if r.c.Request.Header.Get("User-Agent") == "" {
		r.c.Request.Header.Set("User-Agent", sessionMergeUA)
	}
	_, r.ctx = sessionMergeScope(t, r.svc, r.c, body, 50, 2, 478)
	var err error
	r.parsed, err = ParseGatewayRequest(NewRequestBodyRef([]byte(body)), PlatformAnthropic)
	require.NoError(t, err)
	return r
}

func (r *sessionMergeForwardRun) forward(account *Account) (*ForwardResult, error) {
	if account == nil {
		account = apiKeyAccountNoPassthrough()
	}
	return r.gw.Forward(r.ctx, r.c, account, r.parsed)
}

// Requests that carry a session signal leave the wire body exactly as with
// the feature off.
func TestForwardSessionMergeSkippedRequestsUnchanged(t *testing.T) {
	ccUID := `{\"device_id\":\"` + strings.Repeat("a", 64) + `\",\"account_uuid\":\"\",\"session_id\":\"11111111-2222-4333-8444-555555555555\"}`
	cases := map[string]struct {
		body   string
		header http.Header
	}{
		"claude code user_id": {`{"model":"claude-opus-5-5","metadata":{"user_id":"` + ccUID + `"},"messages":[{"role":"user","content":"hello"}]}`, nil},
		"claude cli":          {`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello"}]}`, http.Header{"User-Agent": {"claude-cli/2.1.334"}}},
		"session header":      {`{"model":"claude-opus-5-5","metadata":{"user_id":"abcdef12"},"messages":[{"role":"user","content":"hello"}]}`, http.Header{"X-Claude-Code-Session-Id": {"", "s-1"}}},
		"x-session-id":        {`{"model":"claude-opus-5-5","metadata":{"user_id":"abcdef12"},"messages":[{"role":"user","content":"hello"}]}`, http.Header{"X-Session-Id": {"s-1"}}},
		"unknown user_id":     {`{"model":"claude-opus-5-5","metadata":{"user_id":"customer-42"},"messages":[{"role":"user","content":"hello"}]}`, nil},
		"metadata case":       {`{"model":"claude-opus-5-5","Metadata":{"user_id":"abcdef12"},"messages":[{"role":"user","content":"hello"}]}`, nil},
		"proxied claude code": {`{"model":"claude-opus-5-5","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.300; cc_entrypoint=cli;"}],"metadata":{"user_id":"abcdef12"},"messages":[{"role":"user","content":"hello"}]}`, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wire := func(mode string) (string, http.Header) {
				up := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(200, cacheFillOK)}}
				run := newSessionMergeForwardRun(t, mode, tc.body, tc.header, up)
				_, err := run.forward(nil)
				require.NoError(t, err)
				require.Len(t, up.bodies, 1)
				return up.bodies[0], run.c.Request.Header
			}
			off, offHeader := wire("")
			on, onHeader := wire("apply")
			require.Equal(t, off, on)
			require.Equal(t, offHeader.Values("X-Claude-Code-Session-Id"), onHeader.Values("X-Claude-Code-Session-Id"))
		})
	}
}

func TestForwardSessionMergeApplyRewritesOnlyUserID(t *testing.T) {
	body := `{"model":"claude-opus-5-5","metadata":{"user_id":"7ae61ce6eb600356"},"messages":[{"role":"user","content":"hello"}]}`
	upOff := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(200, cacheFillOK)}}
	_, err := newSessionMergeForwardRun(t, "", body, nil, upOff).forward(nil)
	require.NoError(t, err)

	upOn := &cacheFillUpstream{responses: []func() *http.Response{cacheFillJSON(200, cacheFillOK)}}
	run := newSessionMergeForwardRun(t, "apply", body, nil, upOn)
	result, err := run.forward(nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	scope := anthropicSessionMergeScopeFromContext(run.ctx)
	expected, err := sjson.Set(upOff.bodies[0], "metadata.user_id", scope.UserID)
	require.NoError(t, err)
	require.Equal(t, expected, upOn.bodies[0])
	require.Equal(t, HashUsageRequestPayload([]byte(upOff.bodies[0])), AnthropicSessionMergeBillingHash(run.ctx, []byte(upOn.bodies[0])))
	w := run.svc.Stats(context.Background()).Groups[0].Windows[0]
	require.Equal(t, int64(1), w.Applied)
	require.Equal(t, int64(1), w.Outbound)
}

// A failed Forward that sent the synthetic value turns injection off: the
// next account (failover) receives the original body.
func TestForwardSessionMergeDisabledAfterFailure(t *testing.T) {
	body := `{"model":"claude-opus-5-5","metadata":{"user_id":"7ae61ce6eb600356"},"messages":[{"role":"user","content":"hello"}]}`
	up := &cacheFillUpstream{responses: []func() *http.Response{
		cacheFillJSON(http.StatusServiceUnavailable, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`),
		cacheFillJSON(200, cacheFillOK),
	}}
	run := newSessionMergeForwardRun(t, "apply", body, nil, up)
	_, err := run.forward(nil)
	require.Error(t, err)
	n := len(up.bodies)
	require.GreaterOrEqual(t, n, 1)
	require.True(t, gjson.Get(up.bodies[n-1], "metadata.user_id").String() != "7ae61ce6eb600356", "first Forward carried the synthetic value")

	second := apiKeyAccountNoPassthrough()
	second.ID++
	up.responses = []func() *http.Response{cacheFillJSON(200, cacheFillOK)}
	_, err = run.forward(second)
	require.NoError(t, err)
	require.Equal(t, "7ae61ce6eb600356", gjson.Get(up.bodies[len(up.bodies)-1], "metadata.user_id").String(), "failover sends the original")

	run.c.Writer.WriteHeader(http.StatusOK)
	run.svc.Finish(run.c, anthropicSessionMergeRequestFromContext(run.ctx))
	st := run.svc.Stats(context.Background())
	w := st.Groups[0].Windows[0]
	require.Equal(t, int64(1), w.Applied)
	require.Equal(t, int64(1), w.DisabledAfterFailure)
	require.Equal(t, int64(1), w.Finished)
	require.Equal(t, int64(1), w.FinalOK)
	require.Equal(t, int64(0), st.InflightApply)
}

func TestAnthropicSessionMergeFinishOutcomes(t *testing.T) {
	body := `{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello"}]}`
	cases := map[string]struct {
		prepare func(r *sessionMergeForwardRun)
		result  *ForwardResult
		wantOK  bool
	}{
		"success":           {nil, &ForwardResult{}, true},
		"client disconnect": {nil, &ForwardResult{ClientDisconnect: true}, false},
		"write error": {func(r *sessionMergeForwardRun) {
			_ = r.c.Error(fmt.Errorf("write: broken pipe"))
		}, &ForwardResult{}, false},
		"timed out": {func(r *sessionMergeForwardRun) {
			ctx, cancel := context.WithDeadline(r.c.Request.Context(), time.Now().Add(-time.Second))
			t.Cleanup(cancel)
			r.c.Request = r.c.Request.WithContext(ctx)
		}, &ForwardResult{}, false},
		"504 written": {func(r *sessionMergeForwardRun) {
			r.c.Writer.WriteHeader(http.StatusGatewayTimeout)
		}, &ForwardResult{}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			run := newSessionMergeForwardRun(t, "apply", body, nil, &cacheFillUpstream{})
			scope := anthropicSessionMergeScopeFromContext(run.ctx)
			require.NotNil(t, scope)
			applyAnthropicSessionMerge(run.ctx, apiKeyAccountNoPassthrough(), []byte(body))
			result := tc.result
			var err error
			anthropicSessionMergeForwardDone(scope, &result, &err)
			if tc.prepare != nil {
				tc.prepare(run)
			}
			run.svc.Finish(run.c, scope.req)
			w := run.svc.Stats(context.Background()).Groups[0].Windows[0]
			require.Equal(t, int64(1), w.Finished)
			if tc.wantOK {
				require.Equal(t, int64(1), w.FinalOK)
			} else {
				require.Equal(t, int64(0), w.FinalOK)
			}
		})
	}
}

func TestAnthropicSessionMergeStatsWindows(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	start := time.Date(2026, 12, 4, 7, 0, 0, 0, time.UTC)
	now := start
	svc.now = func() time.Time { return now }
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`

	// Applied in window 0, finishes three windows later: late.
	scope, ctx := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	applyAnthropicSessionMerge(ctx, apiKeyAccountNoPassthrough(), []byte(body))
	for i := 1; i <= 3; i++ {
		now = start.Add(time.Duration(i) * 30 * time.Minute)
		sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	}
	res := &ForwardResult{}
	var err error
	anthropicSessionMergeForwardDone(scope, &res, &err)
	c := sessionMergeGin(t, body, nil)
	c.Writer.WriteHeader(http.StatusOK)
	svc.Finish(c, scope.req)
	st := svc.Stats(context.Background())
	require.Len(t, st.Groups[0].Windows, 2, "current and previous only")
	require.Equal(t, int64(1), st.LateFinished)
	require.Equal(t, int64(1), st.LateFinalOK)
	require.Equal(t, int64(3), st.InflightApply, "three later requests have not finished")
}

// A config switch from apply to observe that lands while ScopeFor is between
// reading the snapshot and registering the scope must not let the request
// start injecting unseen: it is re-decided under the new snapshot.
func TestAnthropicSessionMergeRollbackDuringScopeFor(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	c := sessionMergeGin(t, body, nil)
	req := svc.Capture(c, []byte(body), len(body), time.Now())
	ctx := WithAnthropicSessionMergeRequest(context.Background(), req)
	var savedID string
	resolve := func(context.Context, *int64) *int64 {
		saved, err := svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "observe"}}}, "")
		require.NoError(t, err)
		savedID = saved.ConfigID
		return groupID(50)
	}
	scope := svc.ScopeFor(ctx, groupID(50), 2, 478, resolve)
	require.NotNil(t, scope)
	require.Equal(t, AnthropicSessionMergeModeObserve, scope.Mode, "decided under the new snapshot")
	body2 := applyAnthropicSessionMerge(WithAnthropicSessionMergeScope(ctx, scope), apiKeyAccountNoPassthrough(), []byte(body))
	require.Equal(t, body, string(body2))
	st := svc.Stats(context.Background())
	require.Equal(t, savedID, st.ConfigID)
	require.Equal(t, int64(0), st.InflightApply)
}

// A request that arrived in the previous window but is decided after the
// current window opened is still counted in its own window.
func TestAnthropicSessionMergeLateDecisionKeepsPreviousWindow(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	start := time.Date(2026, 12, 4, 9, 59, 0, 0, time.UTC)
	// Statistics prune by the service clock; pin it to the scenario or the
	// fixed dates fall out of retention as real time passes.
	svc.now = func() time.Time { return start.Add(time.Minute) }
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`

	old := sessionMergeGin(t, body, nil)
	oldReq := svc.Capture(old, []byte(body), len(body), start)
	fresh := sessionMergeGin(t, body, nil)
	freshReq := svc.Capture(fresh, []byte(body), len(body), start.Add(time.Minute))
	require.NotNil(t, svc.ScopeFor(WithAnthropicSessionMergeRequest(context.Background(), freshReq), groupID(50), 2, 478, nil))

	octx := WithAnthropicSessionMergeRequest(context.Background(), oldReq)
	scope := svc.ScopeFor(octx, groupID(50), 2, 478, nil)
	require.NotNil(t, scope)
	octx = WithAnthropicSessionMergeScope(octx, scope)
	applyAnthropicSessionMerge(octx, apiKeyAccountNoPassthrough(), []byte(body))
	res := &ForwardResult{}
	var err error
	anthropicSessionMergeForwardDone(anthropicSessionMergeForwardBegin(octx), &res, &err)
	old.Writer.WriteHeader(http.StatusOK)
	svc.Finish(old, oldReq)

	st := svc.Stats(context.Background())
	require.Len(t, st.Groups[0].Windows, 2)
	prev := st.Groups[0].Windows[1]
	require.Equal(t, start.Truncate(30*time.Minute), prev.WindowStart)
	require.Equal(t, int64(1), prev.Eligible)
	require.Equal(t, int64(1), prev.Outbound)
	require.Equal(t, int64(1), prev.Applied)
	require.Equal(t, int64(1), prev.Finished)
	require.Equal(t, int64(1), prev.FinalOK)
	require.Equal(t, int64(0), st.LateFinished)
}

// After an injected failure the request may succeed through a fallback group
// with the feature off; that success still counts for the first group.
func TestAnthropicSessionMergeSuccessInOffFallbackGroupCounts(t *testing.T) {
	body := `{"model":"claude-opus-5-5","metadata":{"user_id":"7ae61ce6eb600356"},"messages":[{"role":"user","content":"hello"}]}`
	up := &cacheFillUpstream{responses: []func() *http.Response{
		cacheFillJSON(http.StatusServiceUnavailable, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`),
	}}
	run := newSessionMergeForwardRun(t, "apply", body, nil, up)
	_, err := run.forward(nil)
	require.Error(t, err)

	// Fallback group off: the handler writes a nil scope.
	run.ctx = WithAnthropicSessionMergeScope(run.ctx, nil)
	up.responses = []func() *http.Response{cacheFillJSON(200, cacheFillOK)}
	second := apiKeyAccountNoPassthrough()
	second.ID++
	_, err = run.forward(second)
	require.NoError(t, err)
	require.Equal(t, "7ae61ce6eb600356", gjson.Get(up.bodies[len(up.bodies)-1], "metadata.user_id").String())

	run.c.Writer.WriteHeader(http.StatusOK)
	run.svc.Finish(run.c, anthropicSessionMergeRequestFromContext(run.ctx))
	w := run.svc.Stats(context.Background()).Groups[0].Windows[0]
	require.Equal(t, int64(1), w.Finished)
	require.Equal(t, int64(1), w.FinalOK)
}

func TestAnthropicSessionMergeSaveRefusesStaleView(t *testing.T) {
	svc, repo := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	ctx := context.Background()
	loaded, err := svc.Config(ctx)
	require.NoError(t, err)
	// Tab A rolls group 50 back to observe.
	rolledBack, err := svc.UpdateConfig(ctx, AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "observe"}}}, loaded.ConfigID)
	require.NoError(t, err)
	// Tab B, loaded before, edits another group and saves its stale rows.
	_, err = svc.UpdateConfig(ctx, AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "apply"}, {GroupID: 51, Mode: "observe"}}}, loaded.ConfigID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ANTHROPIC_SESSION_MERGE_CONFIG_CONFLICT")
	view, err := svc.Config(ctx)
	require.NoError(t, err)
	require.Equal(t, rolledBack.ConfigID, view.ConfigID)
	require.Contains(t, repo.data[SettingKeyAnthropicSessionMergePolicy], `"mode":"observe"`)
}

// blockingSettingRepo holds Set until released.
type blockingSettingRepo struct {
	*failoverSettingRepo
	entered chan struct{}
	release chan struct{}
}

func (r *blockingSettingRepo) Set(ctx context.Context, key, value string) error {
	close(r.entered)
	<-r.release
	return r.failoverSettingRepo.Set(ctx, key, value)
}

func TestAnthropicSessionMergeSlowSaveDoesNotBlockRequests(t *testing.T) {
	base := newFailoverSettingRepo()
	svc := NewAnthropicSessionMergeService(base)
	_, err := svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "apply"}}}, "")
	require.NoError(t, err)
	repo := &blockingSettingRepo{failoverSettingRepo: base, entered: make(chan struct{}), release: make(chan struct{})}
	svc.settings = repo
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: "observe"}}}, "")
	}()
	<-repo.entered
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	scoped := make(chan *AnthropicSessionMergeScope, 1)
	go func() {
		sc, _ := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
		scoped <- sc
	}()
	select {
	case sc := <-scoped:
		require.NotNil(t, sc)
		require.Equal(t, AnthropicSessionMergeModeApply, sc.Mode, "current config still applies while the save waits")
	case <-time.After(2 * time.Second):
		t.Fatal("ScopeFor blocked behind a pending settings write")
	}
	close(repo.release)
	<-done
}

// Three publishes while one request decides, the last switching to observe:
// the request must not inject, and stats show nothing in flight.
func TestAnthropicSessionMergeRepeatedPublishesNeverInjectStale(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	c := sessionMergeGin(t, body, nil)
	req := svc.Capture(c, []byte(body), len(body), time.Now())
	ctx := WithAnthropicSessionMergeRequest(context.Background(), req)
	n := 0
	anthropicSessionMergeAfterDecideHook = func() {
		n++
		mode := "apply"
		if n >= 3 {
			mode = "observe"
		}
		_, err := svc.UpdateConfig(context.Background(), AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{{GroupID: 50, Mode: mode, Buckets: n}}}, "")
		require.NoError(t, err)
	}
	t.Cleanup(func() { anthropicSessionMergeAfterDecideHook = nil })
	scope := svc.ScopeFor(ctx, groupID(50), 2, 478, nil)
	require.Equal(t, 3, n)
	require.NotNil(t, scope)
	require.Equal(t, AnthropicSessionMergeModeObserve, scope.Mode)
	out := applyAnthropicSessionMerge(WithAnthropicSessionMergeScope(ctx, scope), apiKeyAccountNoPassthrough(), []byte(body))
	require.Equal(t, body, string(out))
	require.Equal(t, int64(0), svc.Stats(context.Background()).InflightApply)
}

func TestAnthropicSessionMergeStatsPruneIdleWindows(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "observe"})
	now := time.Date(2026, 12, 4, 9, 10, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	require.Len(t, svc.Stats(context.Background()).Groups, 1)

	now = now.Add(30 * time.Minute) // 09:40: the 09:00 window is the previous one
	st := svc.Stats(context.Background())
	require.Len(t, st.Groups, 1)
	require.Len(t, st.Groups[0].Windows, 1)
	require.Equal(t, time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), st.Groups[0].Windows[0].WindowStart)

	now = now.Add(2 * time.Hour) // idle: nothing retained
	require.Empty(t, svc.Stats(context.Background()).Groups)
}

// Stats read just after a window boundary moves the old window to prev; the
// first request of the new window must keep it.
func TestAnthropicSessionMergeStatsReadAtBoundaryKeepsPrevious(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply"})
	now := time.Date(2026, 12, 4, 9, 29, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	oldScope, octx := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	applyAnthropicSessionMerge(octx, apiKeyAccountNoPassthrough(), []byte(body))

	now = now.Add(time.Minute) // 09:30
	_ = svc.Stats(context.Background())
	sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)

	res := &ForwardResult{}
	var err error
	anthropicSessionMergeForwardDone(oldScope, &res, &err)
	c := sessionMergeGin(t, body, nil)
	c.Writer.WriteHeader(http.StatusOK)
	svc.Finish(c, oldScope.req)

	st := svc.Stats(context.Background())
	require.Len(t, st.Groups[0].Windows, 2)
	prev := st.Groups[0].Windows[1]
	require.Equal(t, int64(1), prev.Eligible)
	require.Equal(t, int64(1), prev.Applied)
	require.Equal(t, int64(1), prev.Finished)
	require.Equal(t, int64(1), prev.FinalOK)
	require.Equal(t, int64(0), st.LateFinished)
}

// After a rollback with no new traffic and no stats polling, a request that
// finishes past its window's retention counts as late.
func TestAnthropicSessionMergeLateFinishWithoutTraffic(t *testing.T) {
	svc, _ := sessionMergeServiceForTest(t, AnthropicSessionMergeGroupRule{GroupID: 50, Mode: "apply", WindowMinutes: 5})
	now := time.Date(2026, 12, 4, 9, 4, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	scope, ctx := sessionMergeScope(t, svc, sessionMergeGin(t, body, nil), body, 50, 2, 478)
	applyAnthropicSessionMerge(ctx, apiKeyAccountNoPassthrough(), []byte(body))

	now = time.Date(2026, 12, 4, 9, 11, 0, 0, time.UTC)
	res := &ForwardResult{}
	var err error
	anthropicSessionMergeForwardDone(scope, &res, &err)
	c := sessionMergeGin(t, body, nil)
	c.Writer.WriteHeader(http.StatusOK)
	svc.Finish(c, scope.req)

	st := svc.Stats(context.Background())
	require.Equal(t, int64(1), st.LateFinished)
	require.Equal(t, int64(1), st.LateFinalOK)
}
