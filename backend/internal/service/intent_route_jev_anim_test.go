//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

func animOn(rule string) func(*domain.IntentJevConfig) {
	return func(j *domain.IntentJevConfig) {
		j.AnimEnabled, j.AnimRule = true, rule
	}
}

const animPrompt = "制作一纸江南水墨宣纸风代码动画"

// codexOpening is the opening request of a Codex 0.177.4 session, as captured
// on 2026-12-18 (texts shortened): seven items, more than Jev's turn limit.
// toolsRole=false is the shape of versions that send the tool declaration
// without a role. extra is spliced into the top level ("" for none).
func codexOpening(prompt string, toolsRole bool, extra string) string {
	tools := `{"type":"additional_tools","role":"developer","tools":[]}`
	if !toolsRole {
		tools = `{"type":"additional_tools","tools":[]}`
	}
	dev := func(text string) string {
		return `{"type":"message","role":"developer","content":[{"type":"input_text","text":` + intentJSONString(text) + `}]}`
	}
	user := func(text string) string {
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":` + intentJSONString(text) + `}]}`
	}
	items := []string{
		tools,
		dev("You are Codex, an agent based on GPT-6."),
		dev("<skills_instructions>\n## Skills\n</skills_instructions>"),
		dev("<multi_agent_role>You are `/root`</multi_agent_role>"),
		dev("<multi_agent_mode>off</multi_agent_mode>"),
		user("<environment_context>\n  <cwd>/tmp/proj</cwd>\n</environment_context>"),
		user(prompt),
	}
	if extra != "" {
		extra += ","
	}
	return `{"model":"gpt-6.3-astra",` + extra + `"input":[` + strings.Join(items, ",") + `]}`
}

// ---- the HTTP judge ----

func TestHTTPIntentProbeJudge_AsksTheAnimQuestion(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"answers":{"is_probe":{"noul":0.18},"is_health":{"noul":0.1},"is_timely":{"noul":0.07},"is_anim":{"noul":0.9}},"usage":{"input_tokens":700}}`))
	}))
	defer srv.Close()
	j := &httpIntentProbeJudge{client: srv.Client(), endpoint: srv.URL}

	res, err := j.ProbeProbability(context.Background(), "k", "jev-latest", animPrompt, intentJevQuestions{Health: true, Timely: true, Anim: true})
	require.NoError(t, err)
	require.Equal(t, 0.18, res.P)
	require.Equal(t, 0.9, *res.Anim)
	require.Equal(t, 0.07, *res.Timely)
	q := got["questions"].(map[string]any)
	require.Len(t, q, 4)
	require.Equal(t, intentJevAnimQuestion, q["is_anim"].(map[string]any)["instructions"])
	require.Equal(t, intentJevProbeQuestion, q["is_probe"].(map[string]any)["instructions"], "the probe question is untouched")
}

// The question is the one measured offline (ovh2 /root/anim_eval, "QB").
func TestIntentJevAnimQuestion_IsTheMeasuredWording(t *testing.T) {
	require.True(t, strings.HasPrefix(intentJevAnimQuestion, "The `state` is the latest message a user sent to an AI assistant. It asks the assistant to create from scratch a standalone animation "))
	require.True(t, strings.HasSuffix(intentJevAnimQuestion, "and not a production task tied to a specific product, client, brand or asset."))
	require.Contains(t, intentJevAnimQuestion, "Remotion, Manim, ffmpeg or Python")
}

func TestHTTPIntentProbeJudge_AnimOnlyAsksOneQuestion(t *testing.T) {
	var got map[string]any
	body := `{"answers":{"is_anim":{"noul":0.93}},"usage":{"input_tokens":300}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	j := &httpIntentProbeJudge{client: srv.Client(), endpoint: srv.URL}

	// Other flags are ignored: only the animation question goes out.
	res, err := j.ProbeProbability(context.Background(), "k", "jev-latest", animPrompt, intentJevQuestions{Health: true, Timely: true, AnimOnly: true})
	require.NoError(t, err)
	require.Zero(t, res.P)
	require.Nil(t, res.Health)
	require.Nil(t, res.Timely)
	require.Equal(t, 0.93, *res.Anim)
	require.Equal(t, int64(300), res.Tokens)
	q := got["questions"].(map[string]any)
	require.Len(t, q, 1)
	require.Contains(t, q, "is_anim")

	body = `{"answers":{"is_anim":{"noul":null}},"usage":{"input_tokens":300}}`
	_, err = j.ProbeProbability(context.Background(), "k", "jev-latest", animPrompt, intentJevQuestions{AnimOnly: true})
	require.Error(t, err, "without an animation answer the call has no result")
}

func TestHTTPIntentProbeJudge_BadAnimAnswerDropsOnlyAnim(t *testing.T) {
	for name, anim := range map[string]string{
		"missing":   ``,
		"string":    `,"is_anim":{"noul":"0.9"}`,
		"null":      `,"is_anim":{"noul":null}`,
		"above one": `,"is_anim":{"noul":1.5}`,
		"not obj":   `,"is_anim":"high"`,
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"answers":{"is_probe":{"noul":0.85},"is_health":{"noul":0.2},"is_timely":{"noul":0.3}` + anim + `},"usage":{"input_tokens":606}}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
			defer srv.Close()
			j := &httpIntentProbeJudge{client: srv.Client(), endpoint: srv.URL}
			res, err := j.ProbeProbability(context.Background(), "k", "jev-latest", "x", intentJevQuestions{Health: true, Timely: true, Anim: true})
			require.NoError(t, err)
			require.Equal(t, 0.85, res.P)
			require.Equal(t, 0.2, *res.Health)
			require.Equal(t, 0.3, *res.Timely, "time sensitivity keeps parsing as before")
			require.Nil(t, res.Anim)
		})
	}
}

// With the switch off the request to Jev is what it was before the question
// existed.
func TestHTTPIntentProbeJudge_AnimOffKeepsTheRequestUnchanged(t *testing.T) {
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"answers":{"is_probe":{"noul":0.2},"is_timely":{"noul":0.1}},"usage":{"input_tokens":500}}`))
	}))
	defer srv.Close()
	j := &httpIntentProbeJudge{client: srv.Client(), endpoint: srv.URL}
	want, err := json.Marshal(map[string]any{"state": "x", "model": "jev-latest", "questions": map[string]any{
		"is_probe":  map[string]any{"type": "noul", "instructions": intentJevProbeQuestion},
		"is_timely": map[string]any{"type": "noul", "instructions": intentJevTimelyQuestion},
	}})
	require.NoError(t, err)
	res, err := j.ProbeProbability(context.Background(), "k", "jev-latest", "x", intentJevQuestions{Timely: true})
	require.NoError(t, err)
	require.Equal(t, string(want), string(raw))
	require.Nil(t, res.Anim)
}

// ---- opening requests ----

func TestIntentRequestView_IsFirstRequest(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		first bool
	}{
		"codex 0.177 opening":             {codexOpening(animPrompt, true, ""), true},
		"tool declaration without role":   {codexOpening(animPrompt, false, ""), true},
		"previous_response_id":            {codexOpening(animPrompt, true, `"previous_response_id":"resp_1"`), false},
		"blank previous_response_id":      {codexOpening(animPrompt, true, `"previous_response_id":" "`), true},
		"conversation string":             {codexOpening(animPrompt, true, `"conversation":"conv_1"`), false},
		"conversation object":             {codexOpening(animPrompt, true, `"conversation":{"id":"conv_1"}`), false},
		"chat single turn":                {userTurns("hi"), true},
		"chat with assistant":             {userTurns("hi", "again"), false},
		"bare string input":               {`{"input":"hello"}`, true},
		"nothing":                         {`{"model":"x"}`, false},
		"function_call item":              {`{"input":[{"role":"user","content":"a"},{"type":"function_call","name":"shell","arguments":"{}"}]}`, false},
		"function_call_output item":       {`{"input":[{"role":"user","content":"a"},{"type":"function_call_output","call_id":"c","output":"ok"}]}`, false},
		"reasoning item":                  {`{"input":[{"role":"user","content":"a"},{"type":"reasoning","summary":[]}]}`, false},
		"unknown item":                    {`{"input":[{"role":"user","content":"a"},{"type":"web_search_call"}]}`, false},
		"assistant typed message":         {`{"input":[{"role":"user","content":"a"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"b"}]}]}`, false},
		"tool role":                       {`{"messages":[{"role":"user","content":"a"},{"role":"tool","content":"b"}]}`, false},
		"claude tool_result in user":      {`{"messages":[{"role":"user","content":[{"type":"text","text":"a"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]}]}`, false},
		"gemini model turn":               {`{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"model","parts":[{"text":"b"}]}]}`, false},
		"gemini functionResponse in user": {`{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"user","parts":[{"functionResponse":{"name":"f"}}]}]}`, false},
		"gemini single turn without role": {`{"contents":[{"parts":[{"text":"a"}]}]}`, true},
		"system and developer":            {`{"messages":[{"role":"system","content":"s"},{"role":"developer","content":"d"},{"role":"user","content":"a"}]}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, c.first, newIntentRequestView([]byte(c.body)).isFirstRequest())
		})
	}
}

// ---- live routing ----

func TestIntentJevAnim_OffNeverAsks(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.1, nil)
	judge.anim = f64(0.99)
	requireNoPreference(t, f.svc.Decide(context.Background(), f.request(userTurns(animPrompt))))
	require.Len(t, judge.asks, 1)
	require.False(t, judge.asks[0].Anim)
	require.Zero(t, jevDayCount(t, f, intentJevStatAnimAnswered))

	// Nor is a long opening request sent at all.
	requireNoPreference(t, f.svc.Decide(context.Background(), f.request(codexOpening(animPrompt, true, ""))))
	require.Equal(t, 1, judge.calls)
}

func TestIntentJevAnim_RoutesToTheAnimRule(t *testing.T) {
	f, judge, sink := newJevFixture(t, 0.16, animOn("CHAT"))
	require.Equal(t, "chat", f.svc.mustRouter(t, f.groupID).Jev.AnimRule, "the rule name is canonicalised")
	require.Equal(t, intentJevDefaultAnimThres, f.svc.mustRouter(t, f.groupID).Jev.AnimThreshold)
	judge.anim = f64(0.9)
	in := f.request(userTurns(animPrompt))
	in.ClientRequestID = "r1"

	d := f.svc.Decide(context.Background(), in)
	require.Equal(t, "chat", d.Intent)
	require.Equal(t, []int64{f.accountID(t, "pool-a")}, d.AccountIDs)
	require.Equal(t, 1, judge.calls, "one Jev call carries every question")
	require.True(t, judge.asks[0].Anim)
	require.False(t, judge.asks[0].AnimOnly)
	require.Len(t, sink.hits, 1)
	require.Equal(t, "anim:0.90", sink.hits[0].Keyword)
	require.Equal(t, "chat", sink.hits[0].Rule)
	require.Equal(t, []string{"jev_anim"}, f.store.kinds())
	require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatAnimAnswered))
	require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatAnimHits))
	require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatAnimRouted))
	require.Zero(t, jevDayCount(t, f, intentJevStatProbes))
}

func TestIntentJevAnim_BelowThresholdIsNoPreference(t *testing.T) {
	f, judge, sink := newJevFixture(t, 0.1, animOn("chat"))
	judge.anim = f64(0.79)
	requireNoPreference(t, f.svc.Decide(context.Background(), f.request(userTurns("把 main.css 里重复的选择器合并掉"))))
	require.Empty(t, sink.hits)
	require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatAnimAnswered))
	require.Zero(t, jevDayCount(t, f, intentJevStatAnimHits))

	f2, judge2, _ := newJevFixture(t, 0.1, func(j *domain.IntentJevConfig) { animOn("chat")(j); j.AnimThreshold = 0.7 })
	judge2.anim = f64(0.71)
	require.Equal(t, "chat", f2.svc.Decide(context.Background(), f2.request(userTurns(animPrompt))).Intent, "the threshold is configurable")
}

func TestIntentJevAnim_HealthAndProbeComeFirstTimelyAfter(t *testing.T) {
	// A probe wins.
	f, judge, _ := newJevFixture(t, 0.95, animOn("chat"))
	judge.anim = f64(0.99)
	require.Equal(t, "coding", f.svc.Decide(context.Background(), f.request(userTurns("画一只骑自行车的狐狸动画"))).Intent)
	require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatAnimHits), "a hit even though the probe took it")
	require.Zero(t, jevDayCount(t, f, intentJevStatAnimRouted))

	// A health check wins, also when left to ordinary scheduling.
	f2, judge2, _ := newJevFixture(t, 0.1, func(j *domain.IntentJevConfig) { healthOn("")(j); animOn("chat")(j) })
	judge2.health, judge2.anim = f64(0.98), f64(0.99)
	requireNoPreference(t, f2.svc.Decide(context.Background(), f2.request(userTurns("ping"))))
	require.Zero(t, jevDayCount(t, f2, intentJevStatAnimRouted))

	// Animation is decided before time sensitivity.
	f3, judge3, sink3 := newJevFixture(t, 0.1, func(j *domain.IntentJevConfig) { animOn("chat")(j); timelyOn("coding")(j) })
	judge3.anim, judge3.timely = f64(0.9), f64(0.99)
	require.Equal(t, "chat", f3.svc.Decide(context.Background(), f3.request(userTurns(animPrompt))).Intent)
	require.Equal(t, "anim:0.90", sink3.hits[0].Keyword)
	require.Zero(t, jevDayCount(t, f3, intentJevStatTimelyRouted))
}

func TestIntentJevAnim_CodexOpeningIsAskedAlone(t *testing.T) {
	for _, toolsRole := range []bool{true, false} {
		f, judge, sink := newJevFixture(t, 0.99, func(j *domain.IntentJevConfig) { healthOn("")(j); timelyOn("chat")(j); animOn("chat")(j) })
		judge.anim, judge.health, judge.timely = f64(0.9), f64(0.99), f64(0.99)
		in := f.request(codexOpening(animPrompt, toolsRole, ""))
		in.ClientRequestID = "r1"

		d := f.svc.Decide(context.Background(), in)
		require.Equal(t, "chat", d.Intent, "toolsRole=%v", toolsRole)
		require.Equal(t, []intentJevQuestions{{Anim: true, AnimOnly: true}}, judge.asks)
		require.Equal(t, []string{animPrompt}, judge.texts, "Jev sees what the user typed")
		require.Len(t, sink.hits, 1)
		require.Equal(t, "anim:0.90", sink.hits[0].Keyword)
		require.Equal(t, []string{"jev_anim"}, f.store.kinds())
		require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatCalls))
		require.Equal(t, int64(1), jevDayCount(t, f, intentJevStatAnimRouted))
		require.Zero(t, jevDayCount(t, f, intentJevStatHealth), "only the animation answer is used")
		require.Zero(t, jevDayCount(t, f, intentJevStatProbes))
	}
}

func TestIntentJevAnim_LongRequestsThatAreNotOpeningsAreNotSent(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.99, animOn("chat"))
	judge.anim = f64(0.99)
	ctx := context.Background()
	for _, body := range []string{
		codexOpening(animPrompt, true, `"previous_response_id":"resp_1"`),
		codexOpening(animPrompt, true, `"conversation":"conv_1"`),
		strings.Replace(codexOpening(animPrompt, true, ""), `"input":[`, `"input":[{"type":"function_call","name":"shell","arguments":"{}"},`, 1),
		userTurns("a", "b", animPrompt),
	} {
		requireNoPreference(t, f.svc.Decide(ctx, f.request(body)))
	}
	require.Zero(t, judge.calls)
}

func TestIntentJevAnim_OpeningObeysJevLimits(t *testing.T) {
	ctx := context.Background()
	// An animation rule that cannot take requests keeps the gate shut.
	f, judge, _ := newJevFixture(t, 0.1, nil)
	f.saveRouter(t, func(in *IntentRouterInput) {
		jevOn(animOn("chat"))(in)
		for i := range in.Rules {
			if in.Rules[i].Name == "chat" {
				in.Rules[i].Enabled = false
			}
		}
	})
	judge.anim = f64(0.99)
	requireNoPreference(t, f.svc.Decide(ctx, f.request(codexOpening(animPrompt, true, ""))))
	require.Zero(t, judge.calls)

	// Users outside Jev's scope are not sent either.
	f2, judge2, _ := newJevFixture(t, 0.1, func(j *domain.IntentJevConfig) {
		animOn("chat")(j)
		j.Scope, j.UserIDs = domain.IntentJevScopeListed, []int64{99}
	})
	judge2.anim = f64(0.99)
	requireNoPreference(t, f2.svc.Decide(ctx, f2.request(codexOpening(animPrompt, true, ""))))
	require.Zero(t, judge2.calls)

	// A failed animation-only call counts as a Jev failure and routes nothing.
	f3, judge3, _ := newJevFixture(t, 0.1, animOn("chat"))
	requireNoPreference(t, f3.svc.Decide(ctx, f3.request(codexOpening(animPrompt, true, ""))))
	require.Equal(t, 1, judge3.calls)
	require.Equal(t, int64(1), jevDayCount(t, f3, intentJevStatErrors))
}

// A miss on an opening request leaves the rest of classification to run.
func TestIntentJevAnim_OpeningMissFallsThroughToTheClassifier(t *testing.T) {
	f := newIntentRouteFixture(t)
	judge := &scriptedProbeJudge{p: 0.99, anim: f64(0.2)}
	f.svc.judge, f.svc.hits, f.svc.jevStats = judge, &recordingHitSink{}, newMemoryIntentJevStats()
	f.saveRouter(t, func(in *IntentRouterInput) {
		in.JevAPIKey = "jev-secret"
		in.Jev = domain.IntentJevConfig{Enabled: true, Rule: "coding", AnimEnabled: true, AnimRule: "chat"}
	})
	f.classifier.answers = []string{"chat"}
	d := f.svc.Decide(context.Background(), f.request(codexOpening("帮我修一下编译错误", true, "")))
	require.Equal(t, 1, judge.calls)
	require.Equal(t, 1, f.classifier.calls)
	require.Equal(t, "chat", d.Intent)
}

func TestIntentRouterConfig_AnimUsableAcceptsAnAPIKeyTarget(t *testing.T) {
	cfg := &intentRouterConfig{Rules: []domain.IntentRule{{Name: "strong", Enabled: true, APIKeyID: 148}}}
	cfg.Jev.AnimEnabled, cfg.Jev.AnimRule = true, "strong"
	require.True(t, cfg.animUsable())
	cfg.Rules[0].APIKeyID = 0
	require.False(t, cfg.animUsable(), "a rule without any target")
	cfg.Rules[0].APIKeyID, cfg.Jev.AnimEnabled = 148, false
	require.False(t, cfg.animUsable())
}

// ---- saving and "try it" ----

func TestIntentJevAnim_Validation(t *testing.T) {
	f, _, _ := newJevFixture(t, 0.5, nil)
	save := func(mutate func(*domain.IntentJevConfig)) error {
		in := IntentRouterInput{Enabled: true}
		in.Rules = []domain.IntentRule{
			{Name: "coding", Keywords: []string{"鹈鹕"}, Enabled: true, AccountIDs: []int64{f.accountID(t, "coding-1")}},
			// No keywords: reachable only as Jev's animation rule.
			{Name: "showcase", Enabled: true, AccountIDs: []int64{f.accountID(t, "pool-a")}},
		}
		in.JevAPIKey = "jev-secret"
		in.Jev = domain.IntentJevConfig{Enabled: true, Rule: "coding", AnimEnabled: true, AnimRule: "showcase"}
		mutate(&in.Jev)
		_, err := f.svc.SaveRouter(context.Background(), f.groupID, in)
		return err
	}
	require.NoError(t, save(func(*domain.IntentJevConfig) {}), "the animation rule needs no matcher of its own")
	require.Equal(t, intentJevDefaultAnimThres, f.svc.mustRouter(t, f.groupID).Jev.AnimThreshold)
	require.Equal(t, "INTENT_JEV_INVALID_ANIM_THRESHOLD", infraerrors.Reason(save(func(j *domain.IntentJevConfig) { j.AnimThreshold = 1.5 })))
	require.Equal(t, "INTENT_JEV_INVALID_ANIM_THRESHOLD", infraerrors.Reason(save(func(j *domain.IntentJevConfig) { j.AnimThreshold = -0.2 })))
	require.Equal(t, "INTENT_JEV_ANIM_RULE_UNKNOWN", infraerrors.Reason(save(func(j *domain.IntentJevConfig) { j.AnimRule = "nope" })))
	require.Equal(t, "INTENT_JEV_ANIM_RULE_REQUIRED", infraerrors.Reason(save(func(j *domain.IntentJevConfig) { j.AnimRule = "" })))
	require.NoError(t, save(func(j *domain.IntentJevConfig) { j.AnimEnabled = false }), "switched off, the kept rule still needs no matcher")

	// Switched off, a stale reference is dropped instead of blocking the save.
	f.saveRouter(t, jevOn(func(j *domain.IntentJevConfig) { j.AnimEnabled, j.AnimRule = false, "gone" }))
	require.Empty(t, f.svc.mustRouter(t, f.groupID).Jev.AnimRule)
}

func TestIntentJevAnim_TestClassifyShowsTheAnimAnswer(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.18, func(j *domain.IntentJevConfig) { animOn("chat")(j); timelyOn("coding")(j) })
	judge.anim, judge.timely = f64(0.93), f64(0.99)
	res, err := f.svc.TestClassify(context.Background(), f.groupID, animPrompt)
	require.NoError(t, err)
	require.True(t, res.Anim)
	require.False(t, res.Timely, "animation comes before time sensitivity")
	require.Equal(t, 0.93, *res.AnimProbability)
	require.Equal(t, "chat", res.Intent)
	require.Equal(t, []int64{f.accountID(t, "pool-a")}, res.AccountIDs)
	require.Zero(t, jevDayCount(t, f, intentJevStatAnimAnswered), "try it is not counted")

	// Off, the question is not asked.
	f2, judge2, _ := newJevFixture(t, 0.18, nil)
	judge2.anim = f64(0.93)
	res, err = f2.svc.TestClassify(context.Background(), f2.groupID, animPrompt)
	require.NoError(t, err)
	require.Nil(t, res.AnimProbability)
	require.False(t, judge2.asks[0].Anim)
}

func TestIntentJevAnim_TestClassifyKeepsTheAnswerForTheClassifier(t *testing.T) {
	f := newIntentRouteFixture(t)
	judge := &scriptedProbeJudge{p: 0.1, anim: f64(0.2)}
	f.svc.judge, f.svc.hits, f.svc.jevStats = judge, &recordingHitSink{}, newMemoryIntentJevStats()
	f.saveRouter(t, func(in *IntentRouterInput) {
		in.JevAPIKey = "jev-secret"
		in.Jev = domain.IntentJevConfig{Enabled: true, Rule: "coding", AnimEnabled: true, AnimRule: "chat"}
	})
	res, err := f.svc.TestClassify(context.Background(), f.groupID, "帮我重构这个函数")
	require.NoError(t, err)
	require.Equal(t, "classifier", res.MatchedBy)
	require.Equal(t, 0.2, *res.AnimProbability)
	require.False(t, res.Anim)
}

// A kept animation rule without matchers does not make "try it" ask for a
// classifier, with the question switched off and no Jev key or classifier.
func TestIntentJevAnim_KeptRuleIsNotAClassifierRule(t *testing.T) {
	f := newIntentRouteFixture(t)
	f.svc.hits, f.svc.jevStats = &recordingHitSink{}, newMemoryIntentJevStats()
	_, err := f.svc.SaveRouter(context.Background(), f.groupID, IntentRouterInput{
		Enabled: true,
		Rules: []domain.IntentRule{
			{Name: "coding", Keywords: []string{"鹈鹕"}, Enabled: true, AccountIDs: []int64{f.accountID(t, "coding-1")}},
			{Name: "showcase", Enabled: true, AccountIDs: []int64{f.accountID(t, "pool-a")}},
		},
		Jev: domain.IntentJevConfig{Rule: "coding", AnimRule: "showcase"},
	})
	require.NoError(t, err)
	res, err := f.svc.TestClassify(context.Background(), f.groupID, "帮我重构这个函数")
	require.NoError(t, err)
	require.Empty(t, res.Intent)
}

// TestHTTPIntentProbeJudge_LiveAnim calls the real Jev API; it runs only with
// INTENT_JEV_LIVE_KEY set.
func TestHTTPIntentProbeJudge_LiveAnim(t *testing.T) {
	key := os.Getenv("INTENT_JEV_LIVE_KEY")
	if key == "" {
		t.Skip("INTENT_JEV_LIVE_KEY not set")
	}
	j := newHTTPIntentProbeJudge()
	for _, c := range []struct {
		text string
		anim bool
	}{
		{animPrompt, true},
		{"用 manim 做一个讲解傅里叶变换的动画视频", true},
		{"把 main.css 里重复的选择器合并掉", false},
		{"帮我写一个 Python 快速排序", false},
	} {
		for _, only := range []bool{false, true} {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			answer, err := j.ProbeProbability(ctx, key, intentJevDefaultModel, c.text, intentJevQuestions{Anim: true, AnimOnly: only})
			cancel()
			require.NoError(t, err)
			require.NotNil(t, answer.Anim, c.text)
			t.Logf("anim=%.2f only=%v %s", *answer.Anim, only, c.text)
			require.Equal(t, c.anim, *answer.Anim >= intentJevDefaultAnimThres, c.text)
		}
	}
}
