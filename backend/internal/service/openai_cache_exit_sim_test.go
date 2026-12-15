package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/cachesim"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// memExitSimStore is an in-memory OpenAICacheExitSimStore.
type memExitSimStore struct {
	mu       sync.Mutex
	sessions map[string]int64
	resps    map[string][2]int64
	reads    int
	commits  int
	readErr  error
	done     chan struct{}
}

func newMemExitSimStore() *memExitSimStore {
	return &memExitSimStore{sessions: map[string]int64{}, resps: map[string][2]int64{}, done: make(chan struct{}, 16)}
}

func (m *memExitSimStore) Read(_ context.Context, sessionKey, responseKey string) (OpenAICacheExitSimSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	var snap OpenAICacheExitSimSnapshot
	if m.readErr != nil {
		return snap, m.readErr
	}
	if ts, ok := m.sessions[sessionKey]; ok && sessionKey != "" {
		snap.SessionTS, snap.HasSession = ts, true
	}
	if v, ok := m.resps[responseKey]; ok && responseKey != "" {
		snap.RespTS, snap.RespInOut, snap.HasResp = v[0], int(v[1]), true
	}
	return snap, nil
}

func (m *memExitSimStore) Commit(_ context.Context, sessionKey, responseKey string, ts int64, inOut int) error {
	m.mu.Lock()
	m.commits++
	if sessionKey != "" && ts > m.sessions[sessionKey] {
		m.sessions[sessionKey] = ts
	}
	if responseKey != "" {
		m.resps[responseKey] = [2]int64{ts, int64(inOut)}
	}
	m.mu.Unlock()
	m.done <- struct{}{}
	return nil
}

func (m *memExitSimStore) waitCommit(t *testing.T) {
	t.Helper()
	select {
	case <-m.done:
	case <-time.After(2 * time.Second):
		t.Fatal("no commit")
	}
}

func (m *memExitSimStore) commitCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.commits
}

func exitTestConfig() OpenAICacheExitSimConfig {
	cfg := DefaultOpenAICacheExitSimConfig()
	cfg.Enabled = true
	return cfg
}

// exitPlan builds a plan as Prepare would, with a given snapshot.
func exitPlan(ratio float64, snap OpenAICacheExitSimSnapshot, store OpenAICacheExitSimStore) *OpenAIExitCacheSimPlan {
	return &OpenAIExitCacheSimPlan{
		APIKeyID: 10, Config: exitTestConfig(), HistoryRatio: ratio, SessionKey: "sess",
		PreparedAt: time.Now(), Snapshot: snap, ReadOK: true, store: store,
	}
}

func exitSimContext(t *testing.T, plan *OpenAIExitCacheSimPlan) (*gin.Context, *cachesim.State) {
	t.Helper()
	c, _ := newRewriteTestContext(t, "gpt-5.4")
	state := cachesim.New()
	c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(cachesim.WithState(c.Request.Context(), state), plan))
	return c, state
}

func TestOpenAICacheExitSimConfig_ParseAndValidate(t *testing.T) {
	cfg, err := ParseOpenAICacheExitSimConfig("")
	require.NoError(t, err)
	require.False(t, cfg.Enabled)
	require.Len(t, cfg.GapRatios, 8)
	require.Equal(t, 95.0, cfg.UnknownRatio)

	cfg, err = ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4,3,4]}`)
	require.NoError(t, err)
	require.True(t, cfg.Enabled)
	require.Equal(t, []int64{3, 4}, cfg.GroupIDs, "sorted, de-duplicated")
	require.Len(t, cfg.GapRatios, 8, "missing fields take defaults")

	bad := []string{
		`{"enabled":true,"gap_ratios":[]}`,
		`{"enabled":true,"gap_ratios":[{"max_seconds":30,"ratio":90}]}`,
		`{"enabled":true,"gap_ratios":[{"max_seconds":60,"ratio":90},{"max_seconds":30,"ratio":80},{"max_seconds":0,"ratio":10}]}`,
		`{"enabled":true,"gap_ratios":[{"max_seconds":0,"ratio":101}]}`,
		`{"enabled":true,"unknown_ratio":-1}`,
		`{"enabled":true,"group_ids":[0]}`,
		`{broken`,
	}
	for _, raw := range bad {
		cfg, err := ParseOpenAICacheExitSimConfig(raw)
		require.Error(t, err, raw)
		require.False(t, cfg.Enabled, "a broken value is off: %s", raw)
	}
}

func TestOpenAICacheExitSimConfig_RatioAndGroups(t *testing.T) {
	cfg := exitTestConfig()
	cases := []struct {
		gap  time.Duration
		want float64
	}{
		{0, 96.5}, {29 * time.Second, 96.5}, {30 * time.Second, 94.0}, {2 * time.Minute, 92.5},
		{4 * time.Minute, 92.4}, {9 * time.Minute, 91.1}, {20 * time.Minute, 86.2},
		{50 * time.Minute, 81.2}, {time.Hour, 37.5}, {20 * time.Hour, 37.5}, {-time.Second, 96.5},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, cfg.ratioFor(tc.gap, true), tc.gap)
	}
	require.Equal(t, 95.0, cfg.ratioFor(0, false))

	g3, g4 := int64(3), int64(4)
	require.True(t, cfg.appliesToGroup(&g3), "empty list: every group")
	require.True(t, cfg.appliesToGroup(nil))
	cfg.GroupIDs = []int64{4}
	require.False(t, cfg.appliesToGroup(&g3))
	require.True(t, cfg.appliesToGroup(&g4))
	require.False(t, cfg.appliesToGroup(nil))
	cfg.Enabled = false
	require.False(t, cfg.appliesToGroup(&g4))
}

func TestOpenAICacheExitSimPlan_Decide(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	cases := []struct {
		name      string
		ratio     float64
		prevID    string
		snap      OpenAICacheExitSimSnapshot
		readOK    bool
		total     int
		creation  int
		wantSim   int
		wantReach int
		reason    string
	}{
		{"known gap", 0.9, "", OpenAICacheExitSimSnapshot{SessionTS: ago(10 * time.Second), HasSession: true}, true, 100000, 0, 86784, 90000, OpenAICacheExitReasonHistory},
		{"unknown gap", 0.9, "", OpenAICacheExitSimSnapshot{}, true, 100000, 0, 85376, 90000, OpenAICacheExitReasonHistoryUnknownGap},
		{"idle over an hour", 0.9, "", OpenAICacheExitSimSnapshot{SessionTS: ago(2 * time.Hour), HasSession: true}, true, 100000, 0, 33664, 90000, OpenAICacheExitReasonHistory},
		{"no history", 0, "", OpenAICacheExitSimSnapshot{SessionTS: ago(time.Second), HasSession: true}, true, 100000, 0, 0, 0, OpenAICacheExitReasonNoHistory},
		{"redis failed", 0.9, "", OpenAICacheExitSimSnapshot{}, false, 100000, 0, 85376, 90000, OpenAICacheExitReasonRedisFail},
		{"below min", 0.9, "", OpenAICacheExitSimSnapshot{}, true, 1100, 0, 0, 990, OpenAICacheExitReasonBelowMin},
		{"creation cap", 0.99, "", OpenAICacheExitSimSnapshot{SessionTS: ago(time.Second), HasSession: true}, true, 100000, 5000, 94976, 99000, OpenAICacheExitReasonCreationCap},
		{"previous response", 0, "resp_1", OpenAICacheExitSimSnapshot{RespTS: ago(5 * time.Second), RespInOut: 50000, HasResp: true}, true, 60000, 0, 48128, 50000, OpenAICacheExitReasonPrevResponse},
		{"previous response capped", 0, "resp_1", OpenAICacheExitSimSnapshot{RespTS: ago(5 * time.Second), RespInOut: 90000, HasResp: true}, true, 60000, 0, 57856, 60000, OpenAICacheExitReasonPrevResponse},
		{"previous response missing", 0.9, "resp_1", OpenAICacheExitSimSnapshot{SessionTS: ago(time.Second), HasSession: true}, true, 60000, 0, 0, 0, OpenAICacheExitReasonPrevResponseMissing},
		{"previous response redis failed", 0.9, "resp_1", OpenAICacheExitSimSnapshot{}, false, 60000, 0, 0, 0, OpenAICacheExitReasonRedisFail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := exitPlan(tc.ratio, tc.snap, nil)
			p.PreparedAt = now
			p.PreviousResponseID = tc.prevID
			p.ReadOK = tc.readOK
			d := p.decide(tc.total, tc.creation)
			require.Equal(t, tc.wantSim, d.Sim)
			require.Equal(t, tc.wantReach, d.Reachable)
			require.Equal(t, tc.reason, d.Reason)
			require.Zero(t, d.Sim%128)
		})
	}
}

// The shown value comes from the request: the same request shows the same
// number whatever the upstream reported (0 after a switch of accounts
// included, and above it too: the simulated value stands).
func TestOpenAICacheExitSim_IndependentOfUpstream(t *testing.T) {
	var shown []int64
	for _, upstream := range []string{
		`"input_tokens_details":{"cached_tokens":0}`,
		`"input_tokens_details":{"cached_tokens":40000}`,
		``,
	} {
		usage := `"input_tokens":100000,"output_tokens":5`
		if upstream != "" {
			usage += "," + upstream
		}
		plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{SessionTS: time.Now().Add(-10 * time.Second).UnixMilli(), HasSession: true}, nil)
		c, _ := exitSimContext(t, plan)
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(`{"type":"response.completed","response":{"id":"r","status":"completed","usage":{` + usage + `}}}`))
		shown = append(shown, gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	}
	for _, v := range shown {
		require.Equal(t, int64(86784), v, shown)
	}

	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{SessionTS: time.Now().Add(-10 * time.Second).UnixMilli(), HasSession: true}, nil)
	c, state := exitSimContext(t, plan)
	out := zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(`{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":100000,"output_tokens":5,"input_tokens_details":{"cached_tokens":99968}}}}`))
	require.Equal(t, int64(86784), gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int(), "below the upstream's 99968")
	_, _, simCached, _ := state.Snapshot()
	require.Equal(t, 86784, simCached)
}

func TestOpenAICacheExitSim_ZeroIsWrittenExplicitly(t *testing.T) {
	plan := exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	c, state := exitSimContext(t, plan)
	out := zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5000,"output_tokens":3}}}`))
	cached := gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens")
	require.True(t, cached.Exists(), string(out))
	require.Zero(t, cached.Int())
	require.True(t, state.Decided())

	// Upstream reported cache reads above the exit decision (0): the decision
	// stands, written as an explicit 0.
	body := []byte(`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5000,"input_tokens_details":{"cached_tokens":4096}}}}`)
	plan = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	c, _ = exitSimContext(t, plan)
	out = zeroRewrite(c, simTestAccount(nil)).applyJSON(body)
	cached = gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens")
	require.True(t, cached.Exists(), string(out))
	require.Zero(t, cached.Int())

	// upstream_floor on: the upstream's reads stand.
	plan = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	floor := true
	plan.Config.UpstreamFloor = &floor
	c, _ = exitSimContext(t, plan)
	out = zeroRewrite(c, simTestAccount(nil)).applyJSON(body)
	require.Equal(t, int64(4096), gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
}

// A request without model output in its input (new session, sub-agent first
// turn) reaches its static prefix: instructions, tools, leading
// system/developer items.
func TestOpenAICacheExitSim_StaticRatio(t *testing.T) {
	big := strings.Repeat("x", 9000)
	body := []byte(`{"instructions":"` + big + `","tools":[{"type":"function","name":"f"}],"input":[{"role":"developer","content":"` + big + `"},{"role":"user","content":"` + strings.Repeat("y", 2000) + `"}]}`)
	r := openAICacheExitSimStaticRatio(nil, body)
	require.Greater(t, r, 0.85)
	require.Less(t, r, 0.95)
	hist, _ := openAICacheSimHistoryRatio(nil, body)
	require.Zero(t, hist)

	// A string input counts as dynamic.
	r = openAICacheExitSimStaticRatio(nil, []byte(`{"instructions":"`+big+`","input":"`+big+`"}`))
	require.InDelta(t, 0.5, r, 0.01)
	// Nothing static, invalid, repeated input key: 0.
	require.Zero(t, openAICacheExitSimStaticRatio(nil, []byte(`{"input":[{"role":"user","content":"hi"}]}`)))
	require.Zero(t, openAICacheExitSimStaticRatio(nil, []byte(`{"instructions":`)))
	require.Zero(t, openAICacheExitSimStaticRatio(nil, []byte(`{"instructions":"a","input":[],"input":[]}`)))
	// Legacy messages-only body: the system message is static.
	r = openAICacheExitSimStaticRatio(nil, []byte(`{"model":"gpt-5.4","messages":[{"role":"system","content":"`+big+`"},{"role":"user","content":"hi"}]}`))
	require.Greater(t, r, 0.9)
}

func TestOpenAICacheExitSim_DecideUsesStaticPrefix(t *testing.T) {
	plan := exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	plan.StaticRatio = 0.6
	d := plan.decide(100000, 0)
	require.Equal(t, OpenAICacheExitReasonStaticPrefix, d.Reason)
	require.Equal(t, 60000, d.Reachable)
	require.Equal(t, 56960, d.Sim) // floor128(60000*95%)

	// History above the static share wins.
	plan = exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	plan.StaticRatio = 0.6
	d = plan.decide(100000, 0)
	require.Equal(t, OpenAICacheExitReasonHistoryUnknownGap, d.Reason)
	require.Equal(t, 90000, d.Reachable)

	// A continuation whose parent is missing still reaches the static prefix.
	plan = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	plan.PreviousResponseID = "resp_x"
	plan.StaticRatio = 0.5
	d = plan.decide(100000, 0)
	require.Equal(t, OpenAICacheExitReasonPrevResponseMissing, d.Reason)
	require.Equal(t, 50000, d.Reachable)
}

// Only a successful final usage takes the decision (the same judge as the
// by-user simulation: missing status, event-line-only type).
func TestOpenAICacheExitSim_DecidesOnlyOnSuccessfulFinal(t *testing.T) {
	notFinal := []string{
		`{"type":"response.in_progress","response":{"usage":{"input_tokens":100000}}}`,
		`{"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":100000}}}`,
		`{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":100000}}}`,
		`{"type":"response.done","response":{"status":"incomplete","usage":{"input_tokens":100000}}}`,
	}
	for _, payload := range notFinal {
		store := newMemExitSimStore()
		plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, store)
		c, state := exitSimContext(t, plan)
		out := zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(payload))
		require.Equal(t, payload, string(out))
		require.False(t, state.Decided(), payload)
		require.Zero(t, store.commitCount())
	}

	final := []func(rw openAIResponseModelRewrite) string{
		func(rw openAIResponseModelRewrite) string {
			return string(rw.applyJSON([]byte(`{"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":100000,"output_tokens":9}}}`)))
		},
		func(rw openAIResponseModelRewrite) string {
			line := rw.applySSELineEvent(`data: {"response":{"id":"r1","status":"completed","usage":{"input_tokens":100000,"output_tokens":9}}}`, "response.completed")
			return strings.TrimPrefix(line, "data: ")
		},
		func(rw openAIResponseModelRewrite) string {
			return string(rw.applyJSON([]byte(`{"object":"response","id":"r1","status":"completed","usage":{"input_tokens":100000,"output_tokens":9}}`)))
		},
	}
	for i, run := range final {
		store := newMemExitSimStore()
		plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, store)
		c, state := exitSimContext(t, plan)
		out := run(zeroRewrite(c, simTestAccount(nil)))
		require.True(t, state.Decided(), i)
		require.Equal(t, int64(85376), gjson.Get(out, "response.usage.input_tokens_details.cached_tokens|@this").Int()+gjson.Get(out, "usage.input_tokens_details.cached_tokens").Int(), out)
		store.waitCommit(t)
		require.Equal(t, 1, store.commitCount())
	}
}

// A failed attempt before a retry on another account does not fix the
// decision; the successful attempt decides, once, and commits once.
func TestOpenAICacheExitSim_FailoverDecidesOnSuccessOnly(t *testing.T) {
	store := newMemExitSimStore()
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, store)
	c, state := exitSimContext(t, plan)
	rw1 := zeroRewrite(c, &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey})
	rw1.applyJSON([]byte(`{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":3000}}}`))
	require.False(t, state.Decided())
	rw2 := zeroRewrite(c, &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey})
	out := rw2.applyJSON([]byte(`{"type":"response.completed","response":{"id":"r2","usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":0}}}}`))
	require.Equal(t, int64(85376), gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	// The same final usage seen again (buffered copy) is mapped, not re-decided.
	again := rw2.applyJSON([]byte(`{"type":"response.completed","response":{"id":"r2","usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":0}}}}`))
	require.Equal(t, int64(85376), gjson.GetBytes(again, "response.usage.input_tokens_details.cached_tokens").Int())
	store.waitCommit(t)
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, 1, store.commitCount())
}

// The other simulations do not act on an exit request: no account window,
// no by-user Redis, no smoothing commit.
func TestOpenAICacheExitSim_OtherSimulationsDoNotAct(t *testing.T) {
	win := &countingCacheSimStore{}
	SetOpenAICacheSimWindowStore(win)
	t.Cleanup(func() { SetOpenAICacheSimWindowStore(nil) })
	userStore := &memCacheSimUserStore{}
	SetOpenAICacheSimUserStore(userStore)
	t.Cleanup(func() { SetOpenAICacheSimUserStore(nil) })

	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	c, _ := exitSimContext(t, plan)
	c.Request = c.Request.WithContext(WithOpenAICacheSimUserPlan(c.Request.Context(), activeUserPlan(0.95)))
	account := simTestAccount(simEnabledExtra(90, 95))
	out := zeroRewrite(c, account).applyJSON([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":2000}}}}`))
	require.Equal(t, int64(85376), gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	require.Zero(t, win.peeks)
	require.Zero(t, userStore.decides)

	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.SetOpenAICacheSimWindowStore(win)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "x1", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 100000, CacheReadInputTokens: 2000, OutputTokens: 7}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: account}))
	require.Equal(t, 85376, repo.lastLog.CacheReadTokens, "billing = client")
	require.Equal(t, 2000, *repo.lastLog.RawCacheReadTokens, "raw kept")
	require.Equal(t, 90000, *repo.lastLog.CacheSimReachableTokens, "exit reachable, not max(reach, raw)")
	require.Zero(t, win.adds, "no account window")
	require.Zero(t, userStore.counts, "no user window")
}

// Billing takes the decided value even when it parsed other cache reads than
// the rewrite (a Chat upstream reporting only an alias field).
func TestOpenAICacheExitSim_RecordDoesNotCompareUpstreamReads(t *testing.T) {
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	c, _ := exitSimContext(t, plan)
	zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":100000}}}`))
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "x2", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 100000, CacheReadInputTokens: 4096}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: simTestAccount(nil)}))
	require.Equal(t, 85376, repo.lastLog.CacheReadTokens)
	require.Equal(t, 4096, *repo.lastLog.RawCacheReadTokens)
}

func TestOpenAICacheExitSim_UndecidedBillsRaw(t *testing.T) {
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	c, _ := exitSimContext(t, plan)
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "x3", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 100000, CacheReadInputTokens: 4096}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: simTestAccount(nil)}))
	require.Equal(t, 4096, repo.lastLog.CacheReadTokens)
	require.Nil(t, repo.lastLog.CacheSimReachableTokens)
}

// The commit records the session time and the response's input+output; the
// next request of the session sees the gap, a continuation by
// previous_response_id sees the parent's size.
func TestOpenAICacheExitSim_CommitFeedsTheNextRequest(t *testing.T) {
	store := newMemExitSimStore()
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, store)
	c, _ := exitSimContext(t, plan)
	zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(`{"type":"response.completed","response":{"id":"resp_parent","usage":{"input_tokens":100000,"output_tokens":2000}}}`))
	store.waitCommit(t)

	snap, err := store.Read(context.Background(), "sess", openAICacheExitSimKey(10, "resp_parent"))
	require.NoError(t, err)
	require.True(t, snap.HasSession)
	require.True(t, snap.HasResp)
	require.Equal(t, 102000, snap.RespInOut)

	next := exitPlan(0, snap, store)
	next.PreviousResponseID = "resp_parent"
	d := next.decide(110000, 0)
	require.Equal(t, OpenAICacheExitReasonPrevResponse, d.Reason)
	require.Equal(t, 102000, d.Reachable)
	require.True(t, d.GapKnown)
	// Another API key cannot see it.
	require.NotEqual(t, openAICacheExitSimKey(10, "resp_parent"), openAICacheExitSimKey(11, "resp_parent"))
}

func TestOpenAICacheExitSim_PrepareGatesAndReads(t *testing.T) {
	resetOpenAICacheExitSimCacheForTest()
	t.Cleanup(resetOpenAICacheExitSimCacheForTest)
	store := newMemExitSimStore()
	SetOpenAICacheExitSimStore(store)
	t.Cleanup(func() { SetOpenAICacheExitSimStore(nil) })
	repo := &fakeSettingRepo{vals: map[string]string{SettingKeyOpenAICacheExitSim: `{"enabled":true,"group_ids":[4]}`}}
	svc := &OpenAIGatewayService{settingService: &SettingService{settingRepo: repo}}
	body := []byte(`{"model":"gpt-5.4","prompt_cache_key":"abc","input":[{"role":"user","content":"hi"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]},{"role":"user","content":"more"}]}`)

	g3, g4 := int64(3), int64(4)
	c, _ := newRewriteTestContext(t, "gpt-5.4")
	svc.PrepareOpenAICacheSimUser(c, &APIKey{ID: 10, UserID: 20, GroupID: &g3}, body, OpenAICacheSimEntryResponses)
	require.Nil(t, OpenAIExitCacheSimPlanFromContext(c.Request.Context()), "group not listed")

	c, _ = newRewriteTestContext(t, "gpt-5.4")
	svc.PrepareOpenAICacheSimUser(c, &APIKey{ID: 10, UserID: 20, GroupID: &g4}, body, OpenAICacheSimEntryCompat)
	require.Nil(t, OpenAIExitCacheSimPlanFromContext(c.Request.Context()), "compat entry")

	c, _ = newRewriteTestContext(t, "gpt-5.4")
	svc.PrepareOpenAICacheSimUser(c, &APIKey{ID: 10, UserID: 20, GroupID: &g4}, body, OpenAICacheSimEntryResponses)
	plan := OpenAIExitCacheSimPlanFromContext(c.Request.Context())
	require.NotNil(t, plan)
	require.Nil(t, OpenAICacheSimUserPlanFromContext(c.Request.Context()), "no by-user plan")
	require.Greater(t, plan.HistoryRatio, 0.0)
	require.Equal(t, openAICacheExitSimKey(10, "e:abc"), plan.SessionKey)
	require.True(t, plan.ReadOK)
	require.Equal(t, 1, store.reads)

	// A failed read: unknown gap, no fallback to upstream.
	store.readErr = errors.New("down")
	c, _ = newRewriteTestContext(t, "gpt-5.4")
	svc.PrepareOpenAICacheSimUser(c, &APIKey{ID: 10, UserID: 20, GroupID: &g4}, body, OpenAICacheSimEntryResponses)
	require.False(t, OpenAIExitCacheSimPlanFromContext(c.Request.Context()).ReadOK)
}

func TestOpenAICacheExitSim_SessionKey(t *testing.T) {
	c, _ := newRewriteTestContext(t, "gpt-5.4")
	withContent := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"first question"}]}`)
	k1 := openAICacheExitSimSessionKey(c, 10, withContent)
	require.NotEmpty(t, k1)
	require.NotEqual(t, k1, openAICacheExitSimSessionKey(c, 11, withContent), "per API key")
	require.NotEqual(t, k1, openAICacheExitSimSessionKey(c, 10, []byte(`{"model":"gpt-5.4","prompt_cache_key":"x","input":[{"role":"user","content":"first question"}]}`)), "explicit id wins")
}

// Chat Completions upstream behind the Responses entry: the client's final
// usage and billing agree, whatever cache field the upstream used.
func TestOpenAICacheExitSim_ChatFallback(t *testing.T) {
	usages := map[string]string{
		"alias":    `"usage":{"prompt_tokens":100000,"completion_tokens":1,"total_tokens":100001,"prompt_cache_hit_tokens":4096}`,
		"explicit": `"usage":{"prompt_tokens":100000,"completion_tokens":1,"total_tokens":100001,"prompt_tokens_details":{"cached_tokens":0}}`,
		"missing":  `"usage":{"prompt_tokens":100000,"completion_tokens":1,"total_tokens":100001}`,
	}
	for name, usage := range usages {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", name, stream), func(t *testing.T) {
				store := newMemExitSimStore()
				plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, store)
				c, rec := newRewriteTestContext(t, "gpt-5.4")
				c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(cachesim.WithState(c.Request.Context(), cachesim.New()), plan))
				account := rawChatCompletionsTestAccount()
				raw := `{"id":"chat_probe","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` + usage + `}`
				contentType := "application/json"
				if stream {
					contentType = "text/event-stream"
					raw = "data: " + `{"id":"chat_probe","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` + usage + `}` + "\n\ndata: [DONE]\n\n"
				}
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &httpUpstreamRecorder{resp: newRewriteTestUpstreamResponse(contentType, raw)}}
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","input":"hi","stream":%t}`, stream))
				result, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, account, body, time.Now())
				require.NoError(t, err)

				var clientUsage gjson.Result
				if stream {
					forEachOpenAISSEDataPayload(rec.Body.String(), func(data []byte) {
						if u := gjson.GetBytes(data, "response.usage"); u.Exists() {
							clientUsage = u
						}
					})
				} else {
					clientUsage = gjson.Get(rec.Body.String(), "usage")
				}
				cached := clientUsage.Get("input_tokens_details.cached_tokens")
				require.True(t, cached.Exists(), rec.Body.String())
				require.Equal(t, int64(85376), cached.Int(), rec.Body.String())
				store.waitCommit(t)

				rawRead := result.Usage.CacheReadInputTokens
				if name == "alias" {
					require.Equal(t, 4096, rawRead, "billing parsed the alias")
				}
				repo := &openAIRecordUsageLogRepoStub{inserted: true}
				rsvc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
				require.NoError(t, rsvc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: account}))
				require.Equal(t, 85376, repo.lastLog.CacheReadTokens, "billing = client")
				require.Equal(t, rawRead, *repo.lastLog.RawCacheReadTokens, "raw kept from the billing snapshot")
			})
		}
	}
}

func TestOpenAICacheExitSim_ChatSSEFrameRewritesDataLineOnly(t *testing.T) {
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	c, _ := exitSimContext(t, plan)
	rw := cacheWriteResponseRewrite(c, simTestAccount(nil))
	frame := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":100000,\"output_tokens\":1}}}\n\n"
	out := openAICacheExitSimChatSSEFrame(rw, frame)
	require.True(t, strings.HasPrefix(out, "event: response.completed\ndata: {"), out)
	require.True(t, strings.HasSuffix(out, "}\n\n"), out)
	data := strings.TrimPrefix(strings.Split(out, "\n")[1], "data: ")
	require.Equal(t, int64(85376), gjson.Get(data, "response.usage.input_tokens_details.cached_tokens").Int())

	// Without an exit plan the frame is untouched.
	c2, _ := newRewriteTestContext(t, "gpt-5.4")
	require.Equal(t, frame, openAICacheExitSimChatSSEFrame(cacheWriteResponseRewrite(c2, simTestAccount(nil)), frame))
}

func TestCacheSimState_DecideExact(t *testing.T) {
	s := cachesim.New()
	require.Equal(t, 1000, s.DecideExact(10000, 5000, func(int, int) int { return 1000 }))
	require.True(t, s.IsApplied(10000, 1000))
	got, changed := s.Apply(10000, 5000)
	require.Equal(t, 1000, got)
	require.True(t, changed)
	require.Equal(t, 1000, s.DecideExact(10000, 5000, func(int, int) int { return 9000 }), "decided once")
	s2 := cachesim.New()
	require.Equal(t, 100, s2.DecideExact(100, 0, func(int, int) int { return 500 }), "capped at total")
}

// A path that parses billing usage after the rewrite (passthrough SSE) hands
// the decided value to recording: raw_* keeps the upstream's value.
func TestOpenAICacheExitSim_RecordRecoversRawWhenBillingSawRewrite(t *testing.T) {
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	c, _ := exitSimContext(t, plan)
	out := zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":4096}}}}`))
	shown := int(gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	require.Equal(t, 85376, shown)
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "x4", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 100000, CacheReadInputTokens: shown}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: simTestAccount(nil)}))
	require.Equal(t, 85376, repo.lastLog.CacheReadTokens)
	require.Equal(t, 4096, *repo.lastLog.RawCacheReadTokens, "upstream value kept")
}

type failingExitWriter struct {
	gin.ResponseWriter
}

func (w failingExitWriter) Write([]byte) (int, error)       { return 0, errors.New("client gone") }
func (w failingExitWriter) WriteString(string) (int, error) { return 0, errors.New("client gone") }

// A client that disconnects mid-stream: the Chat fallback keeps draining the
// upstream and still takes the exit decision for billing and Redis.
func TestOpenAICacheExitSim_ChatFallbackClientDisconnected(t *testing.T) {
	store := newMemExitSimStore()
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, store)
	c, _ := newRewriteTestContext(t, "gpt-5.4")
	state := cachesim.New()
	c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(cachesim.WithState(c.Request.Context(), state), plan))
	c.Writer = failingExitWriter{c.Writer}
	usage := `"usage":{"prompt_tokens":100000,"completion_tokens":1,"total_tokens":100001,"prompt_tokens_details":{"cached_tokens":4096}}`
	raw := "data: " + `{"id":"chat_probe","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}` + "\n\n" +
		"data: " + `{"id":"chat_probe","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],` + usage + `}` + "\n\ndata: [DONE]\n\n"
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &httpUpstreamRecorder{resp: newRewriteTestUpstreamResponse("text/event-stream", raw)}}
	result, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), []byte(`{"model":"gpt-5.4","input":"hi","stream":true}`), time.Now())
	require.NoError(t, err)
	require.True(t, state.Decided(), "decided although the client left")
	store.waitCommit(t)

	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	rsvc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, rsvc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: rawChatCompletionsTestAccount()}))
	require.Equal(t, 85376, repo.lastLog.CacheReadTokens)
}

// countingFailWriter fails from the n-th write on.
type countingFailWriter struct {
	gin.ResponseWriter
	n *int
}

func (w countingFailWriter) Write(b []byte) (int, error) {
	*w.n--
	if *w.n < 0 {
		return 0, errors.New("client gone")
	}
	return w.ResponseWriter.Write(b)
}

func (w countingFailWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// The client leaves inside the final batch (before response.completed): the
// rest of the batch still takes the decision.
func TestOpenAICacheExitSim_ChatFallbackDisconnectInFinalBatch(t *testing.T) {
	usage := `"usage":{"prompt_tokens":100000,"completion_tokens":1,"total_tokens":100001}`
	raw := "data: " + `{"id":"chat_probe","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}` + "\n\n" +
		"data: " + `{"id":"chat_probe","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],` + usage + `}` + "\n\ndata: [DONE]\n\n"
	// Count the frames of an uninterrupted run, then fail at each one in turn.
	total := func() int {
		c, rec := newRewriteTestContext(t, "gpt-5.4")
		c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(cachesim.WithState(c.Request.Context(), cachesim.New()), exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)))
		svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &httpUpstreamRecorder{resp: newRewriteTestUpstreamResponse("text/event-stream", raw)}}
		_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), []byte(`{"model":"gpt-5.4","input":"hi","stream":true}`), time.Now())
		require.NoError(t, err)
		return strings.Count(rec.Body.String(), "\n\n")
	}()
	require.Greater(t, total, 3)
	for okWrites := 0; okWrites < total; okWrites++ {
		t.Run(fmt.Sprint(okWrites), func(t *testing.T) {
			c, _ := newRewriteTestContext(t, "gpt-5.4")
			state := cachesim.New()
			c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(cachesim.WithState(c.Request.Context(), state), exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)))
			n := okWrites
			c.Writer = countingFailWriter{c.Writer, &n}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &httpUpstreamRecorder{resp: newRewriteTestUpstreamResponse("text/event-stream", raw)}}
			_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), []byte(`{"model":"gpt-5.4","input":"hi","stream":true}`), time.Now())
			require.NoError(t, err)
			require.True(t, state.Decided())
		})
	}
}

// A terminal event carrying usage beside its response: the buffered
// SSE-to-JSON paths give the client that usage with the exit decision, and
// billing agrees (as on the streamed frame).
func TestOpenAICacheExitSim_BufferedTopLevelUsage(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprint(passthrough), func(t *testing.T) {
			c, rec := newRewriteTestContext(t, "gpt-5.4")
			state := cachesim.New()
			c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(cachesim.WithState(c.Request.Context(), state), exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)))
			account := simTestAccount(nil)
			body := "event: response.completed\ndata: " + `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]},"usage":{"input_tokens":100000,"output_tokens":7,"input_tokens_details":{"cached_tokens":4096}}}` + "\n\n"
			svc := newRewriteTestService()
			resp := newRewriteTestUpstreamResponse("text/event-stream", body)
			var usage OpenAIUsage
			if passthrough {
				res, err := svc.handlePassthroughSSEToJSON(resp, c, account, []byte(body), "gpt-5.4", "gpt-5.4")
				require.NoError(t, err)
				usage = *res.usage
			} else {
				res, err := svc.handleSSEToJSON(resp, c, account, []byte(body), "gpt-5.4", "gpt-5.4")
				require.NoError(t, err)
				usage = *res.usage
			}
			result := &OpenAIForwardResult{RequestID: "b1", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: usage}
			require.True(t, state.Decided(), rec.Body.String())
			require.Equal(t, int64(85376), gjson.Get(rec.Body.String(), "usage.input_tokens_details.cached_tokens").Int(), rec.Body.String())

			repo := &openAIRecordUsageLogRepoStub{inserted: true}
			rsvc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			require.NoError(t, rsvc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: account}))
			require.Equal(t, 85376, repo.lastLog.CacheReadTokens)
			require.Equal(t, 4096, *repo.lastLog.RawCacheReadTokens)
		})
	}
}

// A relay reporting split counts (input_tokens without the cache reads): no
// exit decision, the upstream's cache reads are shown and billed.
func TestOpenAICacheExitSim_SplitUsageKeepsUpstreamCacheReads(t *testing.T) {
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	c, state := exitSimContext(t, plan)
	account := &Account{ID: 30, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	out := strings.TrimPrefix(newOpenAIResponseModelRewrite(c, account, "gpt-6.1-sol", "gpt-6.1-sol").applySSELine(cacheWriteCompletedEvent), "data: ")
	require.Equal(t, int64(95374), gjson.Get(out, "response.usage.input_tokens_details.cached_tokens").Int(), out)
	require.False(t, state.Decided())

	usage, ok := extractOpenAIUsageFromJSONBytes([]byte(gjson.Get(strings.TrimPrefix(cacheWriteCompletedEvent, "data: "), "response").Raw))
	require.True(t, ok)
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "sp1", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: usage}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: account}))
	require.Equal(t, 95374, repo.lastLog.CacheReadTokens, "cache reads stay billed")
}

// A legacy body with only messages loses its previous_response_id at the
// ingress normalization; the simulation ignores it too.
func TestOpenAICacheExitSim_LegacyMessagesOnlyDropsPreviousResponse(t *testing.T) {
	resetOpenAICacheExitSimCacheForTest()
	t.Cleanup(resetOpenAICacheExitSimCacheForTest)
	SetOpenAICacheExitSimStore(newMemExitSimStore())
	t.Cleanup(func() { SetOpenAICacheExitSimStore(nil) })
	svc := &OpenAIGatewayService{settingService: &SettingService{settingRepo: &fakeSettingRepo{vals: map[string]string{SettingKeyOpenAICacheExitSim: `{"enabled":true}`}}}}
	prepare := func(body string) *OpenAIExitCacheSimPlan {
		c, _ := newRewriteTestContext(t, "gpt-5.4")
		svc.PrepareOpenAICacheSimUser(c, &APIKey{ID: 10, UserID: 20}, []byte(body), OpenAICacheSimEntryResponses)
		plan := OpenAIExitCacheSimPlanFromContext(c.Request.Context())
		require.NotNil(t, plan)
		return plan
	}
	require.Empty(t, prepare(`{"model":"gpt-5.4","previous_response_id":"resp_1","messages":[{"role":"user","content":"hi"}]}`).PreviousResponseID)
	require.Equal(t, "resp_1", prepare(`{"model":"gpt-5.4","previous_response_id":"resp_1","input":[{"role":"user","content":"hi"}]}`).PreviousResponseID)
	require.Equal(t, "resp_1", prepare(`{"model":"gpt-5.4","previous_response_id":"resp_1","input":[{"role":"user","content":"hi"}],"messages":[{"role":"user","content":"x"}]}`).PreviousResponseID, "native input wins, id kept")
}
