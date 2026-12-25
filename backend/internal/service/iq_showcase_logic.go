package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	iqShowcaseTriggerSchedule = "schedule"
	iqShowcaseTriggerManual   = "manual"

	// clientRequestIDPrefix is how the usage log stores the gateway's own
	// request ID (see resolveUsageBillingRequestID).
	iqShowcaseClientRequestIDPrefix = "client:"
)

// iqShowcaseExchange is one request through the gateway and what came back.
// Its text never contains the API key.
type iqShowcaseExchange struct {
	Text            string
	HTTPStatus      int
	Model           string
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	LatencyMs       int64
	FirstTokenMs    int64
	Route           IQShowcaseRoute
}

// ask sends one streaming request the way a client of the group would. The
// exchange is never nil; it carries whatever was learned before a failure.
// ctx carries the deadline.
func (s *IQShowcaseService) ask(ctx context.Context, apiKey string, item *IQShowcaseItem) (*iqShowcaseExchange, error) {
	ex := &iqShowcaseExchange{}
	req, err := BuildIQShowcaseRequest(ctx, s.baseURL, apiKey, item)
	if err != nil {
		return ex, fmt.Errorf("build request: %w", err)
	}
	started := time.Now()
	ex.Route = IQShowcaseRoute{RequestedAt: &started, RouteState: IQShowcaseRouteUnknown}
	defer func() { ex.LatencyMs = time.Since(started).Milliseconds() }()
	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ex, fmt.Errorf("timeout or cancelled: %w", err)
		}
		return ex, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	ex.HTTPStatus = resp.StatusCode
	if id := strings.TrimSpace(resp.Header.Get("X-Client-Request-ID")); id != "" && len(id) <= 128 {
		ex.Route.RequestID, ex.Route.RouteState = iqShowcaseClientRequestIDPrefix+id, IQShowcaseRoutePending
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return ex, fmt.Errorf("gateway returned %d: %s", resp.StatusCode, readIQShowcaseErrorBody(resp, apiKey))
	}
	st := &iqShowcaseStreamState{protocol: item.Protocol, apiKey: apiKey}
	err = st.read(resp.Body)
	// PostgreSQL refuses NUL and invalid UTF-8, which would lose the whole round.
	ex.Model, ex.InputTokens, ex.OutputTokens, ex.ReasoningTokens = intentHitDBText(redactIQShowcaseKey(st.model, apiKey)), st.inputTokens, st.outputTokens, st.reasoningTokens
	if !st.firstText.IsZero() {
		ex.FirstTokenMs = st.firstText.Sub(started).Milliseconds()
	}
	ex.Text = intentHitDBText(redactIQShowcaseKey(st.text.String(), apiKey))
	if err != nil && ctx.Err() != nil {
		return ex, fmt.Errorf("timeout or cancelled: %w", err)
	}
	return ex, err
}

func readIQShowcaseErrorBody(resp *http.Response, apiKey string) string {
	const limit = iqShowcaseMaxErrorBytes * 2
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	body := redactIQShowcaseKey(string(raw), apiKey)
	if len(raw) == limit {
		// The cut may have left the start of a key at the end.
		for n := len(apiKey) - 1; n > 0; n-- {
			if cut, ok := strings.CutSuffix(body, apiKey[:n]); ok {
				body = cut
				break
			}
		}
	}
	return truncateIQShowcaseError(body)
}

// runLogic asks the item's questions one by one. It never fails: a round that
// cannot start is skipped, and one that runs out of time keeps the answers it
// has but is invalid. Questions cut short by ctx have no answer.
func (s *IQShowcaseService) runLogic(ctx context.Context, item *IQShowcaseItem, trigger string) (*IQShowcaseRun, []*IQShowcaseAnswer) {
	run := &IQShowcaseRun{ItemID: item.ID, GroupID: item.GroupID, APIKeyID: item.APIKeyID, Protocol: item.Protocol,
		Model: item.Model, ReasoningEffort: item.ReasoningEffort, MaxOutputTokens: item.MaxOutputTokens,
		SetID: item.LogicSetID, LogicRev: item.LogicRev, AlertRev: item.AlertRev, Trigger: trigger}
	skip := func(err error) (*IQShowcaseRun, []*IQShowcaseAnswer) {
		run.StartedAt, run.Status, run.Message = s.now(), IQProbeRunSkipped, truncateIQShowcaseError(err.Error())
		return run, nil
	}
	set, err := s.repo.GetLogicSet(ctx, item.LogicSetID)
	if err != nil {
		return skip(fmt.Errorf("load question set: %w", err))
	}
	run.SetID, run.SetName, run.SetRevision = set.ID, set.Name, set.Revision
	apiKey, err := s.loadRunKey(ctx, item)
	if err != nil {
		return skip(err)
	}
	if len(set.Questions) == 0 {
		return skip(errors.New("the question set has no enabled questions"))
	}
	run.StartedAt = s.now()

	answers := make([]*IQShowcaseAnswer, 0, len(set.Questions))
	firstError := ""
	var keyErr error
	for i, q := range set.Questions {
		// The gateway routes by the group the key is in at that moment, so a
		// key that moved would mix another group's answers into the score.
		if i > 0 {
			keyErr = s.recheckRunKey(ctx, item, apiKey)
		}
		if ctx.Err() != nil || keyErr != nil {
			break
		}
		probe := *item
		probe.Prompt, probe.System = buildIQProbePrompt(q.Prompt), q.SystemPrompt
		askCtx, stop := context.WithTimeout(ctx, s.questionTimeout)
		ex, err := s.ask(askCtx, apiKey, &probe)
		stop()
		if ctx.Err() != nil && err != nil {
			break
		}
		a := newIQShowcaseAnswer(q, ex, err, apiKey)
		if a.ErrorMessage != "" && firstError == "" {
			firstError = a.ErrorMessage
		}
		run.InputTokens += a.InputTokens
		run.OutputTokens += a.OutputTokens
		answers = append(answers, a)
	}
	if keyErr == nil {
		keyErr = s.recheckRunKey(ctx, item, apiKey)
	}
	scoreIQShowcaseRun(run, answers, len(set.Questions))
	if keyErr != nil && ctx.Err() == nil {
		run.Status, run.Score = IQProbeRunInvalid, nil
		run.Message = truncateIQShowcaseError(redactIQShowcaseKey("本轮中途 Key 发生变化，不计分："+keyErr.Error(), apiKey))
	}
	if run.Status == IQProbeRunInvalid && run.Message == "" {
		run.Message = firstError
	}
	return run, answers
}

// recheckRunKey fails when the item's key is no longer the one the round
// started with, or may no longer be used for the item's group.
func (s *IQShowcaseService) recheckRunKey(ctx context.Context, item *IQShowcaseItem, apiKey string) error {
	key, err := s.loadRunKey(ctx, item)
	if err == nil && key != apiKey {
		err = errors.New("the API key was replaced")
	}
	return err
}

func newIQShowcaseAnswer(q *IQProbeQuestion, ex *iqShowcaseExchange, err error, apiKey string) *IQShowcaseAnswer {
	res := &AccountProbeResult{Success: err == nil, ResponseText: ex.Text}
	verdict, extracted := iqProbeVerdict(q, res)
	// Extracting removes Markdown marks, which may put a key back together.
	extracted = redactIQShowcaseKey(extracted, apiKey)
	a := &IQShowcaseAnswer{QuestionID: q.ID, QuestionTitle: q.Title, ExpectedAnswer: q.ExpectedAnswer, JudgeType: q.JudgeType,
		Weight: q.Weight, Verdict: verdict, ExtractedAnswer: truncateIQProbeText(extracted), ResponseText: truncateIQProbeText(ex.Text),
		HTTPStatus: ex.HTTPStatus, ResponseModel: truncateIQShowcaseModel(ex.Model), InputTokens: ex.InputTokens, OutputTokens: ex.OutputTokens,
		ReasoningTokens: ex.ReasoningTokens, LatencyMs: ex.LatencyMs, FirstTokenMs: ex.FirstTokenMs, IQShowcaseRoute: ex.Route}
	if err != nil {
		a.ErrorMessage = truncateIQShowcaseError(redactIQShowcaseKey(err.Error(), apiKey))
	}
	return a
}

// truncateIQShowcaseModel fits an upstream-reported name into its column.
func truncateIQShowcaseModel(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200])
	}
	return s
}

// scoreIQShowcaseRun scores a round with the rules of the account probe.
// planned is the number of questions the round set out to ask.
func scoreIQShowcaseRun(run *IQShowcaseRun, answers []*IQShowcaseAnswer, planned int) {
	scored := &IQProbeRun{}
	in := make([]*IQProbeAnswer, 0, len(answers))
	for _, a := range answers {
		in = append(in, &IQProbeAnswer{Verdict: a.Verdict, Weight: a.Weight})
	}
	iqProbeScoreRun(scored, in)
	run.Status, run.Score = scored.Status, scored.Score
	run.TotalCount, run.CorrectCount, run.WrongCount = planned, scored.CorrectCount, scored.WrongCount
	run.FormatErrorCount, run.ErrorCount = scored.FormatErrorCount, scored.ErrorCount
	run.EarnedWeight, run.TotalWeight = scored.EarnedWeight, scored.TotalWeight
	if missing := planned - len(answers); missing > 0 {
		run.ErrorCount += missing
		run.Status, run.Score = IQProbeRunInvalid, nil
		run.Message = fmt.Sprintf("整轮超时，完成 %d/%d 题", len(answers), planned)
	}
}

// ResolveRoutes fills in which account and rule served recent requests.
func (s *IQShowcaseService) ResolveRoutes(ctx context.Context) error {
	return s.repo.ResolveRoutes(ctx)
}
