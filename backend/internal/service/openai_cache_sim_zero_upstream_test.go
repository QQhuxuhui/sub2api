package service

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/cachesim"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func boostZeroExtra(enabled bool) map[string]any {
	return map[string]any{openAICacheSimulationKey: map[string]any{"enabled": enabled, openAICacheSimBoostZeroUpstreamKey: true}}
}

// zeroSimContext is a gin context of a by-user request with history share ratio.
func zeroSimContext(t *testing.T, ratio float64) (*gin.Context, *memCacheSimUserStore, *cachesim.State) {
	t.Helper()
	c, _, store, state := zeroSimContextRec(t, ratio)
	return c, store, state
}

func zeroSimContextRec(t *testing.T, ratio float64) (*gin.Context, *httptest.ResponseRecorder, *memCacheSimUserStore, *cachesim.State) {
	t.Helper()
	store := &memCacheSimUserStore{}
	SetOpenAICacheSimUserStore(store)
	t.Cleanup(func() { SetOpenAICacheSimUserStore(nil) })
	c, rec := newRewriteTestContext(t, "gpt-5.4")
	state := cachesim.New()
	c.Request = c.Request.WithContext(WithOpenAICacheSimUserPlan(cachesim.WithState(c.Request.Context(), state), activeUserPlan(ratio)))
	return c, rec, store, state
}

func zeroRewrite(c *gin.Context, account *Account) openAIResponseModelRewrite {
	return newOpenAIResponseModelRewrite(c, account, "gpt-5.4", "gpt-5.4")
}

// web-gpt style: no input_tokens_details at all.
const webGPTCompleted = `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10000,"output_tokens":7,"total_tokens":10007}}}`

func TestOpenAICacheSimBoostZero_Config(t *testing.T) {
	require.False(t, simTestAccount(nil).OpenAICacheSimBoostZeroUpstream())
	require.False(t, simTestAccount(simEnabledExtra(80, 90)).OpenAICacheSimBoostZeroUpstream())
	require.True(t, simTestAccount(boostZeroExtra(false)).OpenAICacheSimBoostZeroUpstream(), "independent of enabled")
	require.False(t, (&Account{Platform: PlatformAnthropic, Extra: boostZeroExtra(true)}).OpenAICacheSimBoostZeroUpstream())
	bad := map[string]any{openAICacheSimulationKey: map[string]any{openAICacheSimBoostZeroUpstreamKey: "yes"}}
	require.False(t, simTestAccount(bad).OpenAICacheSimBoostZeroUpstream())
	require.Error(t, ValidateOpenAICacheSimulationExtra(PlatformOpenAI, bad))
	require.NoError(t, ValidateOpenAICacheSimulationExtra(PlatformOpenAI, boostZeroExtra(true)))
	// The account's own simulation settings are unaffected by the extra key.
	require.False(t, simTestAccount(boostZeroExtra(false)).OpenAICacheSimulation().Enabled)
}

func TestOpenAICacheSimUserCeilingZero(t *testing.T) {
	cfg := userSimConfig(82, 88)
	require.Zero(t, openAICacheSimUserCeilingZero(cfg, 0.9, true, 10000, 0, 0, false), "no permission")
	require.Equal(t, 8960, openAICacheSimUserCeilingZero(cfg, 0.9, true, 10000, 0, 0, true))
	require.Zero(t, openAICacheSimUserCeilingZero(cfg, 0, true, 10000, 0, 0, true), "new conversation")
	require.Zero(t, openAICacheSimUserCeilingZero(cfg, 0.9, false, 10000, 0, 0, true), "not Responses shape")
	require.Zero(t, openAICacheSimUserCeilingZero(cfg, 0.9, true, 1000, 0, 0, true), "under 1024")
	require.Zero(t, openAICacheSimUserCeilingZero(cfg, 0.5, true, 1500, 0, 0, true), "ceiling under the minimum lift")
	require.Equal(t, 8960, openAICacheSimUserCeilingZero(cfg, 0.9, true, 10000, 2000, 0, false), "cached>0 unchanged")
	require.Equal(t, openAICacheSimUserCeiling(cfg, 0.9, true, 10000, 2000, 0), openAICacheSimUserCeilingZero(cfg, 0.9, true, 10000, 2000, 0, true))
}

func TestOpenAICacheSimUserDecideMin(t *testing.T) {
	bp := openAICacheSimBasisPoints
	win := OpenAICacheSimUserWindow{WT: 100000, WC: 85000, HT: 100000, HC: 85000}
	require.Equal(t, 640, openAICacheSimUserDecideMin(win, 2000, 0, 1792, bp(82), bp(88), bp(84), 0))
	require.Zero(t, openAICacheSimUserDecideMin(win, 2000, 0, 1792, bp(82), bp(88), bp(84), 1024), "lift from zero below the minimum")
	require.Equal(t, 640, openAICacheSimUserDecideMin(win, 2000, 256, 1792, bp(82), bp(88), bp(84), 1024), "minimum only applies from zero")
	require.Equal(t, 8448, openAICacheSimUserDecideMin(OpenAICacheSimUserWindow{}, 10000, 0, 9000, bp(82), bp(88), bp(85), 1024))
}

func TestOpenAICacheSimSuccessTerminalPayload(t *testing.T) {
	cases := map[string]bool{
		webGPTCompleted: true,
		`{"type":"response.completed","response":{"usage":{"input_tokens":1}}}`:                        true,
		`{"type":"response.done","response":{"status":"completed","usage":{"input_tokens":1}}}`:        true,
		`{"type":"response.done","response":{"status":"incomplete","usage":{"input_tokens":1}}}`:       false,
		`{"type":"response.in_progress","response":{"usage":{"input_tokens":1}}}`:                      false,
		`{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":1}}}`:         false,
		`{"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":1}}}`: false,
		`{"type":"error","error":{"message":"x"}}`:                                                     false,
		`{"object":"response","status":"completed","usage":{"input_tokens":1}}`:                        true,
		`{"status":"completed","usage":{"input_tokens":1}}`:                                            true,
		`{"usage":{"input_tokens":1}}`:                                                                 true,
		`{"object":"response","status":"cancelled","usage":{"input_tokens":1}}`:                        false,
		`{"object":"response","status":"failed","error":{"code":"x"},"usage":{"input_tokens":1}}`:      false,
		`{"object":"chat.completion","usage":{"prompt_tokens":1}}`:                                     false,
		`{"object":"response","status":"completed"}`:                                                   false,
	}
	for payload, want := range cases {
		require.Equal(t, want, openAICacheSimSuccessTerminalPayload([]byte(payload)), payload)
	}
}

func TestOpenAICacheSimBoostZero_LiftsWebGPTAndRecordAgrees(t *testing.T) {
	c, store, _ := zeroSimContext(t, 0.95)
	account := simTestAccount(boostZeroExtra(false))
	out := zeroRewrite(c, account).applyJSON([]byte(webGPTCompleted))
	shown := int(gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	require.GreaterOrEqual(t, shown, 1024)
	require.LessOrEqual(t, shown, 9472)
	require.Zero(t, shown%128)
	require.Equal(t, int64(10000), gjson.GetBytes(out, "response.usage.input_tokens").Int(), "total unchanged")
	require.Equal(t, 1, store.decides)

	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "z1", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 10000, OutputTokens: 7}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: account}))
	require.Equal(t, shown, repo.lastLog.CacheReadTokens, "client and billing agree")
	require.NotNil(t, repo.lastLog.RawCacheReadTokens)
	require.Zero(t, *repo.lastLog.RawCacheReadTokens)
	require.NotNil(t, repo.lastLog.CacheSimReachableTokens)
	require.Equal(t, 9472, *repo.lastLog.CacheSimReachableTokens)
	require.Zero(t, store.counts, "the decision already counted the request")
}

func TestOpenAICacheSimBoostZero_NotLifted(t *testing.T) {
	t.Run("switch off", func(t *testing.T) {
		c, store, _ := zeroSimContext(t, 0.95)
		out := zeroRewrite(c, simTestAccount(simEnabledExtra(85, 85))).applyJSON([]byte(webGPTCompleted))
		require.JSONEq(t, webGPTCompleted, string(out))
		require.Zero(t, store.decides, "a usage without cache reads is not decided on")
	})
	t.Run("new conversation", func(t *testing.T) {
		c, _, _ := zeroSimContext(t, 0)
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(webGPTCompleted))
		require.False(t, gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Exists())
	})
	t.Run("explicit zero kept when nothing reachable", func(t *testing.T) {
		c, _, _ := zeroSimContext(t, 0.05)
		data := `{"type":"response.completed","response":{"usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":0}}}}`
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
		require.Equal(t, int64(0), gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	})
	t.Run("incomplete response", func(t *testing.T) {
		c, store, _ := zeroSimContext(t, 0.95)
		data := `{"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":10000}}}`
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
		require.JSONEq(t, data, string(out))
		require.Zero(t, store.decides)
	})
	t.Run("billing reads a positive alias", func(t *testing.T) {
		c, store, _ := zeroSimContext(t, 0.95)
		data := `{"type":"response.completed","response":{"usage":{"input_tokens":10000,"cached_tokens":0,"prompt_cache_hit_tokens":2048}}}`
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
		require.JSONEq(t, data, string(out))
		require.Zero(t, store.decides)
		data = `{"type":"response.completed","response":{"usage":{"input_tokens":10000,"prompt_cache_hit_tokens":2048}}}`
		out = zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
		require.JSONEq(t, data, string(out), "no cache-read field is filled in")
	})
}

func TestOpenAICacheSimBoostZero_NonStreamingShapes(t *testing.T) {
	for _, data := range []string{
		`{"object":"response","status":"completed","usage":{"input_tokens":10000,"output_tokens":7}}`,
		`{"status":"completed","usage":{"input_tokens":10000,"output_tokens":7}}`, // SSE-to-JSON keeps the inner response
		`{"usage":{"input_tokens":10000,"output_tokens":7}}`,
	} {
		c, _, _ := zeroSimContext(t, 0.95)
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
		require.GreaterOrEqual(t, gjson.GetBytes(out, "usage.input_tokens_details.cached_tokens").Int(), int64(1024), data)
	}
}

func TestOpenAICacheSimBoostZero_StreamAndBufferedAgree(t *testing.T) {
	// The same completion (inner response without status) delivered as an SSE
	// event and as the inner response of a buffered conversion.
	c1, _, _ := zeroSimContext(t, 0.95)
	streamed := zeroRewrite(c1, simTestAccount(boostZeroExtra(true))).applySSELine(`data: {"type":"response.completed","response":{"usage":{"input_tokens":10000}}}`)
	require.Contains(t, streamed, `"cached_tokens":`)
	c2, _, _ := zeroSimContext(t, 0.95)
	buffered := zeroRewrite(c2, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(`{"usage":{"input_tokens":10000}}`))
	require.True(t, gjson.GetBytes(buffered, "usage.input_tokens_details.cached_tokens").Exists())
}

func TestOpenAICacheSimUser_DecidesOnlyOnSuccessfulFinalUsage(t *testing.T) {
	c, store, state := zeroSimContext(t, 0.95)
	rw := zeroRewrite(c, simTestAccount(boostZeroExtra(true)))
	mid := `data: {"type":"response.in_progress","response":{"usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":2000}}}}`
	require.Equal(t, mid, rw.applySSELine(mid), "an intermediate usage stays as it is, even with cache reads")
	require.False(t, state.Decided())
	require.Zero(t, store.decides)
	final := rw.applySSELine(`data: {"type":"response.completed","response":{"usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":2000}}}}`)
	require.True(t, state.Decided())
	require.Greater(t, gjson.Get(final[len("data: "):], "response.usage.input_tokens_details.cached_tokens").Int(), int64(2000))
	require.Equal(t, 1, store.decides)
}

func TestOpenAICacheSimBoostZero_FailoverUsesTheSuccessfulAttempt(t *testing.T) {
	for _, total := range []int{10000, 12000} {
		c, store, state := zeroSimContext(t, 0.95)
		// First attempt: an account without the switch streams an
		// intermediate usage and then fails.
		first := zeroRewrite(c, simTestAccount(map[string]any{}))
		first.applySSELine(`data: {"type":"response.in_progress","response":{"usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":0}}}}`)
		failed := `data: {"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":0}}}}`
		require.Equal(t, failed, first.applySSELine(failed))
		require.False(t, state.Decided(), "a dropped attempt fixes nothing")
		require.Zero(t, store.decides)
		// Retry on the account with the switch succeeds.
		second := zeroRewrite(c, simTestAccount(boostZeroExtra(true)))
		data := `{"type":"response.completed","response":{"usage":{"input_tokens":` + strconv.Itoa(total) + `,"output_tokens":3}}}`
		out := second.applyJSON([]byte(data))
		require.GreaterOrEqual(t, gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int(), int64(1024), "total %d", total)
		require.Equal(t, 1, store.decides)
		w := store.get(20)
		require.Equal(t, int64(total), w.HT, "the window counts only the successful attempt")
	}
}

func TestOpenAICacheSimBoostZero_FrameWithReadConflictDoesNotDecide(t *testing.T) {
	for _, data := range []string{
		// the conflicting usage on top (billing reads it first), the clean one inside
		`{"type":"response.completed","usage":{"input_tokens":10000,"cached_tokens":0,"prompt_cache_hit_tokens":2048},"response":{"usage":{"input_tokens":10000}}}`,
		// and the other way round
		`{"type":"response.completed","usage":{"input_tokens":10000},"response":{"usage":{"input_tokens":10000,"cached_tokens":0,"prompt_cache_hit_tokens":2048}}}`,
	} {
		c, store, state := zeroSimContext(t, 0.95)
		out := zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
		require.JSONEq(t, data, string(out))
		require.False(t, state.Decided())
		require.Zero(t, store.decides)

		repo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "z2", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 10000, CacheReadInputTokens: 2048, OutputTokens: 7}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: simTestAccount(boostZeroExtra(true))}))
		require.Equal(t, 2048, repo.lastLog.CacheReadTokens, "billing keeps the raw value the client saw")
	}
}

func TestOpenAICacheSimUser_StreamedFrameWithoutEventIsNotFinal(t *testing.T) {
	c, store, state := zeroSimContext(t, 0.95)
	rw := zeroRewrite(c, simTestAccount(boostZeroExtra(true)))
	progress := `data: {"usage":{"input_tokens":10000}}`
	require.Equal(t, progress, rw.applySSELineEvent(progress, ""))
	incomplete := `data: {"type":"response.incomplete","response":{"usage":{"input_tokens":10000}}}`
	require.Equal(t, incomplete, rw.applySSELineEvent(incomplete, "response.incomplete"))
	require.False(t, state.Decided())
	require.Zero(t, store.decides)
}

func TestOpenAICacheSimBoostZero_AccountSimulationUnchanged(t *testing.T) {
	// Without a by-user plan the account simulation does not lift from zero.
	SetOpenAICacheSimWindowStore(&memCacheSimStore{})
	t.Cleanup(func() { SetOpenAICacheSimWindowStore(nil) })
	c, _ := newRewriteTestContext(t, "gpt-5.4")
	c.Request = c.Request.WithContext(cachesim.WithState(context.Background(), cachesim.New()))
	extra := map[string]any{openAICacheSimulationKey: map[string]any{"enabled": true, "lo": 85, "hi": 85, openAICacheSimBoostZeroUpstreamKey: true}}
	out := zeroRewrite(c, simTestAccount(extra)).applyJSON([]byte(webGPTCompleted))
	require.JSONEq(t, webGPTCompleted, string(out))
}

// The buffered SSE-to-JSON conversions keep only the inner response: an
// incomplete or cancelled one without a status must not be lifted, a
// completed one must, on both the normal and the passthrough path.
func TestOpenAICacheSimBoostZero_SSEToJSONUsesTheTerminalType(t *testing.T) {
	cases := []struct {
		event string
		lift  bool
	}{
		{"response.completed", true},
		{"response.incomplete", false},
		{"response.cancelled", false},
	}
	for _, passthrough := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprint(passthrough, tc.event), func(t *testing.T) {
				c, rec, store, _ := zeroSimContextRec(t, 0.95)
				account := simTestAccount(boostZeroExtra(true))
				body := "event: " + tc.event + "\ndata: " + `{"type":"` + tc.event + `","response":{"id":"r1","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":10000,"output_tokens":7}}}` + "\n\n"
				svc := newRewriteTestService()
				resp := newRewriteTestUpstreamResponse("text/event-stream", body)
				var err error
				if passthrough {
					_, err = svc.handlePassthroughSSEToJSON(resp, c, account, []byte(body), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleSSEToJSON(resp, c, account, []byte(body), "gpt-5.4", "gpt-5.4")
				}
				require.NoError(t, err)
				out := rec.Body.String()
				cached := gjson.Get(out, "usage.input_tokens_details.cached_tokens")
				if tc.lift {
					require.GreaterOrEqual(t, cached.Int(), int64(1024), out)
					require.Equal(t, 1, store.decides)
				} else {
					require.False(t, cached.Exists(), out)
					require.Zero(t, store.decides, "no Redis count from the rewrite")
				}
			})
		}
	}
}

// An upstream that names the event only on its event: line.
func TestOpenAICacheSimUser_EventLineOnlyTerminal(t *testing.T) {
	t.Run("lift from zero", func(t *testing.T) {
		c, _, _ := zeroSimContext(t, 0.95)
		rw := zeroRewrite(c, simTestAccount(boostZeroExtra(true)))
		line := rw.applySSELineEvent(`data: {"response":{"status":"completed","usage":{"input_tokens":10000}}}`, "response.completed")
		require.GreaterOrEqual(t, gjson.Get(line[len("data: "):], "response.usage.input_tokens_details.cached_tokens").Int(), int64(1024))
	})
	t.Run("positive cache still lifted", func(t *testing.T) {
		c, _, _ := zeroSimContext(t, 0.95)
		rw := zeroRewrite(c, simTestAccount(map[string]any{}))
		line := rw.applySSELineEvent(`data: {"response":{"status":"completed","usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":2000}}}}`, "response.completed")
		require.Greater(t, gjson.Get(line[len("data: "):], "response.usage.input_tokens_details.cached_tokens").Int(), int64(2000))
	})
	t.Run("intermediate event not decided", func(t *testing.T) {
		c, store, state := zeroSimContext(t, 0.95)
		rw := zeroRewrite(c, simTestAccount(boostZeroExtra(true)))
		line := `data: {"response":{"usage":{"input_tokens":10000}}}`
		require.Equal(t, line, rw.applySSELineEvent(line, "response.in_progress"))
		require.False(t, state.Decided())
		require.Zero(t, store.decides)
	})
}

func TestOpenAICacheSimBoostZero_NullRejected(t *testing.T) {
	null := map[string]any{openAICacheSimulationKey: map[string]any{openAICacheSimBoostZeroUpstreamKey: nil}}
	require.Error(t, ValidateOpenAICacheSimulationExtra(PlatformOpenAI, null))
}

func TestOpenAICacheSimBoostZero_FrameWithDifferingUsagesDoesNotDecide(t *testing.T) {
	c, store, state := zeroSimContext(t, 0.95)
	// Cache writes kept (strip off): the two usages differ in what may be lifted.
	extra := boostZeroExtra(true)
	extra[openAIStripCacheCreationKey] = false
	data := `{"type":"response.completed","usage":{"input_tokens":10000},"response":{"usage":{"input_tokens":10000,"cache_creation_input_tokens":9500}}}`
	out := zeroRewrite(c, simTestAccount(extra)).applyJSON([]byte(data))
	require.JSONEq(t, data, string(out))
	require.False(t, state.Decided())
	require.Zero(t, store.decides)

	// Two identical usages still decide once and show the same value.
	c, store, _ = zeroSimContext(t, 0.95)
	data = `{"type":"response.completed","usage":{"input_tokens":10000},"response":{"usage":{"input_tokens":10000}}}`
	out = zeroRewrite(c, simTestAccount(boostZeroExtra(true))).applyJSON([]byte(data))
	top := gjson.GetBytes(out, "usage.input_tokens_details.cached_tokens").Int()
	require.GreaterOrEqual(t, top, int64(1024))
	require.Equal(t, top, gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())
	require.Equal(t, 1, store.decides)
}

// When the buffered conversion takes no single response out, the SSE body is
// returned as is and its frames without a type are not trusted as final.
func TestOpenAICacheSimBoostZero_SSEBodyFallbackDoesNotDecideOnProgress(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprint(passthrough), func(t *testing.T) {
			c, _, store, _ := zeroSimContextRec(t, 0.95)
			account := simTestAccount(boostZeroExtra(true))
			body := "event: response.in_progress\ndata: {\"usage\":{\"input_tokens\":10000}}\n\nevent: response.completed\ndata: {\"usage\":{\"input_tokens\":12000}}\n\n"
			svc := newRewriteTestService()
			resp := newRewriteTestUpstreamResponse("text/event-stream", body)
			if passthrough {
				_, _ = svc.handlePassthroughSSEToJSON(resp, c, account, []byte(body), "gpt-5.4", "gpt-5.4")
			} else {
				_, _ = svc.handleSSEToJSON(resp, c, account, []byte(body), "gpt-5.4", "gpt-5.4")
			}
			require.Zero(t, store.decides)
		})
	}
}

func TestOpenAICacheSimBoostZero_AccountUpdateKeepsSwitch(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: boostZeroExtra(false)}
	legacy := map[string]any{openAICacheSimulationKey: map[string]any{"enabled": true, "lo": 82, "hi": 88, "half_life_minutes": 60, "cap": 95}}
	normalized, err := normalizeOpenAILongContextBillingUpdateExtra(account, &UpdateAccountInput{Extra: legacy})
	require.NoError(t, err)
	require.True(t, (&Account{Platform: PlatformOpenAI, Extra: normalized}).OpenAICacheSimBoostZeroUpstream(), "an editor without the key keeps it")
	require.True(t, (&Account{Platform: PlatformOpenAI, Extra: normalized}).OpenAICacheSimulation().Enabled)

	explicit := map[string]any{openAICacheSimulationKey: map[string]any{"enabled": true, openAICacheSimBoostZeroUpstreamKey: false}}
	normalized, err = normalizeOpenAILongContextBillingUpdateExtra(account, &UpdateAccountInput{Extra: explicit})
	require.NoError(t, err)
	require.False(t, (&Account{Platform: PlatformOpenAI, Extra: normalized}).OpenAICacheSimBoostZeroUpstream(), "explicit false wins")
}

func TestOpenAICacheSimUser_DoneFrameStatusWithoutWrapper(t *testing.T) {
	for _, status := range []string{"incomplete", "cancelled"} {
		c, store, state := zeroSimContext(t, 0.95)
		rw := zeroRewrite(c, simTestAccount(boostZeroExtra(true)))
		line := `data: {"status":"` + status + `","usage":{"input_tokens":10000}}`
		require.Equal(t, line, rw.applySSELineEvent(line, "response.done"))
		require.False(t, state.Decided())
		require.Zero(t, store.decides)
	}
	require.True(t, openAICacheSimSuccessTerminal([]byte(`{"status":"completed","usage":{"input_tokens":1}}`), true, "response.done", ""))
}

func TestOpenAICacheSimBoostZero_NothingReachableSkipsRedis(t *testing.T) {
	c, store, _ := zeroSimContext(t, 0) // new conversation: nothing to lift
	account := simTestAccount(boostZeroExtra(true))
	out := zeroRewrite(c, account).applyJSON([]byte(webGPTCompleted))
	require.JSONEq(t, webGPTCompleted, string(out))
	require.Zero(t, store.decides, "no Redis wait on the response path")

	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "z3", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 10000, OutputTokens: 7}}, APIKey: &APIKey{ID: 10, UserID: 20}, User: &User{ID: 20}, Account: account}))
	require.Zero(t, repo.lastLog.CacheReadTokens)
	require.Equal(t, 1, store.counts, "the record counts the request once")
}
