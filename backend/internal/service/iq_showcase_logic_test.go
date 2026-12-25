//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestIQShowcaseLogicRound(t *testing.T) {
	var systems []string
	reply := func(prompt string) (int, string) {
		if strings.HasPrefix(prompt, "q1") {
			return 200, chatSSE("想一想\n答案：42")
		}
		return 200, chatSSE("答案：C")
	}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		msgs := gjson.GetBytes(body, "messages").Array()
		if len(msgs) == 2 {
			systems = append(systems, msgs[0].Get("content").String())
		}
		for name := range r.Header {
			require.NotContains(t, strings.ToLower(name), "probe", "nothing marks the request as internal")
		}
		status, text := reply(msgs[len(msgs)-1].Get("content").String())
		w.Header().Set("X-Client-Request-ID", "abc")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text))
	}))
	defer gw.Close()
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, gw, true)
	run := func() *IQShowcaseRun {
		s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", iqShowcaseTriggerManual)
		return repo.runs[len(repo.runs)-1]
	}

	got := run()
	require.Equal(t, IQProbeRunScored, got.Status)
	require.InDelta(t, 0.25, *got.Score, 1e-9, "weights count")
	require.Equal(t, []any{int64(1), 4, 2, iqShowcaseTriggerManual}, []any{got.SetID, got.SetRevision, got.LogicRev, got.Trigger})
	require.Equal(t, []string{"be brief"}, systems)
	require.Equal(t, "client:abc", repo.answers[0].RequestID)
	require.Equal(t, IQShowcaseRoutePending, repo.answers[0].RouteState)
	require.NotNil(t, repo.answers[0].RequestedAt)

	reply = func(string) (int, string) { return 500, `{"error":"no account for sk-secret-key-123456"}` }
	got = run()
	require.Equal(t, IQProbeRunInvalid, got.Status)
	require.Nil(t, got.Score)
	require.Equal(t, 2, got.ErrorCount)
	require.Contains(t, got.Message, "500")
	raw, _ := json.Marshal(repo.answers)
	require.NotContains(t, got.Message+string(raw), "sk-secret-key-123456")

	repo.keys[9].UserRole = RoleUser
	got = run()
	require.Equal(t, IQProbeRunSkipped, got.Status)
	require.Contains(t, got.Message, "administrator")
	require.Empty(t, repo.answers)
	repo.keys[9].UserRole = RoleAdmin
	repo.sets[0].Questions = nil
	require.Equal(t, IQProbeRunSkipped, run().Status)
}

func TestIQShowcaseLogicRound_KeyMovedMidRound(t *testing.T) {
	for _, movedAt := range []string{"q1", "q2"} {
		repo := newIQShowcaseFakeRepo()
		asked := 0
		gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			asked++
			if strings.Contains(string(body), movedAt) {
				repo.keys[9] = iqShowcaseTestKey(999)
			}
			_, _ = w.Write([]byte(chatSSE("答案：42")))
		}))
		newIQShowcaseTestService(repo, gw, true).executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", iqShowcaseTriggerManual)
		gw.Close()
		got := repo.runs[len(repo.runs)-1]
		require.Equal(t, IQProbeRunInvalid, got.Status, movedAt)
		require.Nil(t, got.Score, movedAt)
		require.Contains(t, got.Message, "Key", movedAt)
		if movedAt == "q1" {
			require.Equal(t, 1, asked, "nothing more is sent to the other group")
		}
	}
}

func TestIQShowcaseAnswer_NeverKeepsTheKey(t *testing.T) {
	const key = "sk-secret-key-123456"
	q := &IQProbeQuestion{ExpectedAnswer: "42", JudgeType: "exact", Weight: 1}
	a := newIQShowcaseAnswer(q, &iqShowcaseExchange{Text: "答案：sk-secret-**key-123456**"}, nil, key)
	require.NotEmpty(t, a.ExtractedAnswer)
	require.NotContains(t, a.ExtractedAnswer, key)

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`data: {"model":"` + key + `","choices":[{"delta":{"content":"答案：42"}}]}` + "\n\n" + chatSSE("")))
	}))
	defer gw.Close()
	repo := newIQShowcaseFakeRepo()
	newIQShowcaseTestService(repo, gw, true).executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", iqShowcaseTriggerManual)
	require.NotEmpty(t, repo.answers)
	for _, a := range repo.answers {
		require.NotEmpty(t, a.ResponseModel)
		require.NotContains(t, a.ResponseModel, key)
	}
}

// PostgreSQL refuses NUL and invalid UTF-8 in text columns.
func TestIQShowcaseLogicRound_StorableText(t *testing.T) {
	for _, status := range []int{200, 500} {
		gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			if status != 200 {
				_, _ = w.Write([]byte("bad\x00 \xff body"))
				return
			}
			_, _ = w.Write([]byte(`data: {"model":"m\u0000","choices":[{"delta":{"content":"答案：4\u00002"}}]}` + "\n\n" + chatSSE("")))
		}))
		repo := newIQShowcaseFakeRepo()
		newIQShowcaseTestService(repo, gw, true).executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", iqShowcaseTriggerManual)
		gw.Close()
		require.Len(t, repo.answers, 2)
		for _, a := range repo.answers {
			require.NotEmpty(t, a.ResponseText+a.ErrorMessage)
			for _, text := range []string{a.ResponseText, a.ExtractedAnswer, a.ResponseModel, a.ErrorMessage, repo.runs[0].Message} {
				require.NotContains(t, text, "\x00")
				require.True(t, utf8.ValidString(text))
			}
		}
	}
}

func TestIQShowcaseLogicRound_TimeLimitStopAndLostLease(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "q2") {
			select {
			case <-r.Context().Done():
			case <-block:
			}
			return
		}
		_, _ = w.Write([]byte(chatSSE("答案：42")))
	}))
	defer gw.Close()

	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, gw, true)
	s.logicTimeout = 200 * time.Millisecond
	s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", "schedule")
	require.Len(t, repo.runs, 1)
	require.Equal(t, IQProbeRunInvalid, repo.runs[0].Status)
	require.Equal(t, []int{2, 1, 1}, []int{repo.runs[0].TotalCount, repo.runs[0].CorrectCount, repo.runs[0].ErrorCount})
	require.Contains(t, repo.runs[0].Message, "1/2")
	require.Len(t, repo.answers, 1)

	repo = newIQShowcaseFakeRepo()
	repo.renewLost = true
	s = newIQShowcaseTestService(repo, gw, true)
	s.renewEvery = 20 * time.Millisecond
	s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", "schedule")
	require.Empty(t, repo.runs, "a lost lease drops the round")
	require.Equal(t, 1, repo.released)

	repo = newIQShowcaseFakeRepo()
	s = newIQShowcaseTestService(repo, gw, true)
	time.AfterFunc(100*time.Millisecond, s.cancel)
	s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", "schedule")
	require.Empty(t, repo.runs, "a shutdown drops the round")
	require.Equal(t, 1, repo.released)
}

func TestBuildIQShowcaseRequest_System(t *testing.T) {
	paths := map[string]string{
		IQShowcaseProtocolOpenAIResponses:   "instructions",
		IQShowcaseProtocolOpenAIChat:        `messages.#(role=="system").content`,
		IQShowcaseProtocolAnthropicMessages: "system",
		IQShowcaseProtocolGemini:            "systemInstruction.parts.0.text",
	}
	for protocol, path := range paths {
		for _, system := range []string{"", "be brief"} {
			req, err := BuildIQShowcaseRequest(context.Background(), "http://x", "k", &IQShowcaseItem{Protocol: protocol, Model: "m", Prompt: "p", System: system})
			require.NoError(t, err)
			body, _ := io.ReadAll(req.Body)
			require.Equal(t, system, gjson.GetBytes(body, path).String(), protocol)
			require.Equal(t, system != "", gjson.GetBytes(body, path).Exists(), protocol)
		}
	}
}

func TestIQShowcaseStream_ModelAndUsage(t *testing.T) {
	cases := map[string]string{
		IQShowcaseProtocolOpenAIResponses:   sse(`{"type":"response.completed","response":{"model":"m","usage":{"input_tokens":10,"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3}}}}`),
		IQShowcaseProtocolOpenAIChat:        sse(`{"model":"m","choices":[{"delta":{},"finish_reason":"stop"}]}`, `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":7,"completion_tokens_details":{"reasoning_tokens":3}}}`),
		IQShowcaseProtocolAnthropicMessages: sse(`{"type":"message_start","message":{"model":"m","usage":{"input_tokens":4,"cache_read_input_tokens":6,"output_tokens":1}}}`, `{"type":"message_delta","usage":{"output_tokens":7}}`, `{"type":"message_stop"}`),
		IQShowcaseProtocolGemini:            sse(`{"modelVersion":"m","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"thoughtsTokenCount":3}}`),
	}
	for protocol, body := range cases {
		st := &iqShowcaseStreamState{protocol: protocol}
		require.NoError(t, st.read(strings.NewReader(body)), protocol)
		require.Equal(t, []any{"m", int64(10), int64(7)}, []any{st.model, st.inputTokens, st.outputTokens}, protocol)
	}
}

func TestIQShowcaseErrors_NeverKeepPartOfTheKey(t *testing.T) {
	key := "sk-secret-key-123456"
	st := &iqShowcaseStreamState{apiKey: key}
	// The key straddles the cut.
	require.NotContains(t, st.clip(strings.Repeat("x", iqShowcaseMaxErrorBytes-5)+key), "sk-se")
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(strings.Repeat(key, 1000)))}
	require.NotContains(t, readIQShowcaseErrorBody(resp, key), "sk-")
}

func TestNextIQShowcaseAlert(t *testing.T) {
	it := iqShowcaseTestItem()
	it.AlertLowEnabled, it.AlertInvalidEnabled, it.AlertState = true, true, IQProbeAlertOK
	step := func(status string, score float64, rev int) *IQShowcaseAlertUpdate {
		run := &IQShowcaseRun{Status: status, LogicRev: 2, SetID: 1, SetRevision: rev, Model: "<m>"}
		if status == IQProbeRunScored {
			run.Score = &score
		}
		u := nextIQShowcaseAlert(it, run)
		if u != nil {
			it.AlertTold = it.AlertTold && it.LogicStateVer == u.StateVer
			it.LogicStateVer, it.ConsecutiveLow, it.ConsecutiveInvalid, it.AlertState = u.StateVer, u.ConsecutiveLow, u.ConsecutiveInvalid, u.State
			if u.ClearPending {
				it.AlertPendingKind = ""
			}
			if u.Kind != "" {
				it.AlertPendingKind = u.Kind
			}
		}
		return u
	}
	require.Empty(t, step(IQProbeRunScored, 0.1, 1).Kind)
	require.Nil(t, step(IQProbeRunSkipped, 0, 1), "a skipped round changes nothing")
	u := step(IQProbeRunScored, 0.1, 1)
	require.Equal(t, IQProbeAlertLow, u.Kind)
	require.Contains(t, u.Body, "得分偏低")
	var mail iqShowcaseMail
	require.NoError(t, json.Unmarshal([]byte(u.Body), &mail))
	require.NotContains(t, mail.HTML, "<m>", "names are escaped")
	require.Empty(t, step(IQProbeRunScored, 0.1, 1).Kind, "only once")
	u = step(IQProbeRunScored, 0.9, 1)
	require.Empty(t, u.Kind)
	require.True(t, u.ClearPending, "recovered before the mail went out: neither is sent")
	step(IQProbeRunScored, 0.1, 1)
	step(IQProbeRunScored, 0.1, 1)
	it.AlertPendingKind, it.AlertTold = "", true // sent
	require.Equal(t, IQProbeAlertOK, step(IQProbeRunScored, 0.9, 1).Kind)

	it.AlertPendingKind, it.AlertTold = "", false
	step(IQProbeRunInvalid, 0, 1)
	step(IQProbeRunInvalid, 0, 1)
	require.Equal(t, 1, step(IQProbeRunInvalid, 0, 2).ConsecutiveInvalid, "edited questions start the count again")
	step(IQProbeRunInvalid, 0, 2)
	require.Equal(t, IQProbeAlertInvalid, step(IQProbeRunInvalid, 0, 2).Kind)

	it.AlertLowEnabled, it.AlertPendingKind, it.AlertTold = false, "", true
	require.Equal(t, IQProbeAlertOK, step(IQProbeRunScored, 0.1, 2).Kind, "without the low alert any score is a recovery")

	for _, stop := range []func(*IQShowcaseItem){func(i *IQShowcaseItem) { i.Enabled = false }, func(i *IQShowcaseItem) { i.LogicEnabled = false }} {
		stopped := iqShowcaseTestItem()
		stopped.AlertInvalidEnabled, stopped.AlertInvalidRounds = true, 1
		run := &IQShowcaseRun{Status: IQProbeRunInvalid}
		require.Equal(t, IQProbeAlertInvalid, nextIQShowcaseAlert(stopped, run).Kind)
		stop(stopped)
		require.Nil(t, nextIQShowcaseAlert(stopped, run), "a manual round of a stopped item is history only")
	}
}

func TestSuggestIQShowcaseThreshold(t *testing.T) {
	scores := func(n int, v float64) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = v
		}
		return out
	}
	got := suggestIQShowcaseThreshold(scores(9, 1))
	require.Equal(t, iqShowcaseSuggestCollecting, got.Note)
	require.Nil(t, got.Threshold)
	require.InDelta(t, 0.8, *suggestIQShowcaseThreshold(scores(10, 0.9)).Threshold, 1e-9)
	require.InDelta(t, 0.6, *suggestIQShowcaseThreshold(append(scores(5, 0.6), scores(5, 0.8)...)).Threshold, 1e-9)
	require.Equal(t, iqShowcaseSuggestTooLow, suggestIQShowcaseThreshold(scores(10, 0.1)).Note)
}

func TestIQShowcaseSendPendingAlerts(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, nil, true)
	mail := func(id int64) *IQShowcasePendingAlert {
		return &IQShowcasePendingAlert{ItemID: id, Attempts: 3, Body: `{"subject":"s","html":"h"}`, To: []string{"b"}}
	}
	repo.pending = []*IQShowcasePendingAlert{mail(1), {ItemID: 2, Expired: true}, mail(3), mail(4)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sent := 0
	s.sendMail = func(sendCtx context.Context, only []string, first int, subject, html string) ([]string, error) {
		sent++
		require.Equal(t, []any{[]string{"b"}, 2, "s", "h"}, []any{only, first, subject, html})
		if sent == 1 {
			return nil, errors.New("smtp down")
		}
		cancel()
		require.NoError(t, sendCtx.Err(), "a mail that was started is finished")
		return []string{"c"}, nil
	}
	require.NoError(t, s.SendPendingAlerts(ctx))
	require.Equal(t, []string{"1 false [] <nil>", "3 true [c] <nil>"}, repo.settled)
	require.Len(t, repo.pending, 1, "out of time: the rest is not touched")
	_, err := sendIQAlertMail(context.Background(), nil, nil, nil, 0, "", "")
	require.Error(t, err, "no mail service counts as not sent")
}

func TestSendIQMailTo(t *testing.T) {
	var tried []string
	send := func(to string) error {
		tried = append(tried, to)
		if strings.HasPrefix(to, "bad") {
			return errors.New("refused")
		}
		return nil
	}
	left, err := sendIQMailTo([]string{"a", " bad1 ", "", "b"}, nil, 0, send)
	require.NoError(t, err)
	require.Equal(t, []string{"bad1"}, left)
	tried = nil
	left, err = sendIQMailTo([]string{"a", "bad1", "b"}, left, 0, send)
	require.Error(t, err)
	require.Empty(t, left)
	require.Equal(t, []string{"bad1"}, tried, "nobody gets it twice")
	left, err = sendIQMailTo([]string{"a"}, []string{"bad1"}, 0, send)
	require.NoError(t, err, "whoever was missing is no longer a recipient")
	require.Empty(t, left)
	_, err = sendIQMailTo([]string{" "}, nil, 0, send)
	require.Error(t, err)
}

// Three recipients use up the time of an attempt; the fourth still gets its
// turn on a later one.
func TestSendIQMailTo_SlowRecipientsDoNotBlockTheRest(t *testing.T) {
	recipients, got := []string{"slow1", "slow2", "slow3", "ok"}, 0
	for attempt := 1; attempt <= len(recipients) && got == 0; attempt++ {
		slow := 0
		_, err := sendIQMailTo(recipients, nil, attempt-1, func(to string) error {
			if slow == 3 {
				return context.DeadlineExceeded
			}
			if to != "ok" {
				slow++
				return errors.New("timeout")
			}
			got = attempt
			return nil
		})
		require.Equal(t, got == 0, err != nil)
	}
	require.Equal(t, 2, got)
}

func TestBuiltinIQProbeSet(t *testing.T) {
	set, questions, err := builtinIQProbeSet()
	require.NoError(t, err)
	require.NotEmpty(t, set.Name)
	require.Len(t, questions, 10)
	// The questions must not reach the browser bundle.
	require.NoError(t, filepath.WalkDir("../../../frontend/src", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err == nil {
			for _, q := range questions {
				require.NotContains(t, string(raw), q.Prompt, path)
			}
		}
		return err
	}))
}
