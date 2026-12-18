package service

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/redis/go-redis/v9"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/intentrouter"
	"github.com/Wei-Shaw/sub2api/ent/predicate"
	"github.com/Wei-Shaw/sub2api/internal/domain"
)

const (
	intentJevEndpoint            = "https://api.typesafe.ai/v1/systemone"
	intentJevDefaultModel        = "jev-latest"
	intentJevDefaultThreshold    = 0.5
	intentJevDefaultHealthThres  = 0.7
	intentJevDefaultTimelyThres  = 0.9
	intentJevDefaultMaxTurns     = 3
	intentJevDefaultTimeoutMS    = 1000
	intentJevDefaultSample       = 100
	intentJevDefaultLowBalance   = 1.0
	intentJevUSDPerMTok          = 0.042 // jev-1.13/1.14 list price, input tokens only
	intentJevCNYPerUSD           = 7.0
	intentJevStatsDays           = 8
	intentJevFailuresBeforePause = 2
	intentJevFirstPause          = time.Minute
	intentJevMaxPause            = 10 * time.Minute
	// Only the latest user message is judged, cut to this many runes: probes
	// say what they are early, and input tokens are what Jev bills.
	intentJevMaxTextRunes   = 4000
	intentJevMaxAnswerBytes = 64 << 10
	// A Jev hit has no keyword to center on; reviewers get the message head.
	intentJevHitExcerpt = 320

	// The question Jev answers with a probability. Measured on captured
	// traffic (docs/2026-10-28_jev-probe-classifier.md): about 98% of probes
	// caught and 1.2% of real short requests misjudged at a 0.5 threshold.
	intentJevProbeQuestion = "The `state` is the latest message a client sent to an AI model through an API relay. " +
		"It is a test or probe of the AI model itself (a benchmark puzzle with one fixed answer, a model-fingerprinting question, " +
		"an 'SVG of a pelican riding a bicycle' style drawing benchmark, a random number or random choice sampling test, " +
		"an arithmetic or string task demanding output in an exact format, or a connectivity check like 'reply OK' / 'hi'), " +
		"sent to judge which model answers or how capable it is, rather than a genuine request from someone doing real work."

	// The second question, asked only with health checks on. Measured on a
	// day of live traffic: at 0.7 it caught every sub2api channel-monitor
	// challenge (several wordings) and 99.9% of other liveness checks, and
	// 0.2% of intelligence probes.
	intentJevHealthQuestion = "The `state` is a liveness or health check of an API endpoint: it only verifies that the model answers at all and correctly in a trivial way. " +
		"Examples: 'hi', 'ping', 'reply with exactly OK', echo a fixed token or health_ code, call a probe/health tool once, or a trivial " +
		"arithmetic challenge (one small addition or subtraction, often with worked examples like 'Q: 3 + 5 = ? A: 8') whose only purpose is to confirm the channel works. " +
		"It does NOT measure intelligence: no puzzles, no multi-step reasoning, no knowledge or identity questions, no drawing, no random-number sequences, no long outputs."
)

// intentJevTimelyQuestion is deliberately generic: it names no topic, so Jev
// judges by itself whether the answer depends on facts that change over time.
// Measured before shipping: time-sensitive questions 0.74-0.97 (also when the
// user forbids searching), others 0.02-0.13; about 1% of live coding traffic
// at 0.9; asking it moved no probe or health verdict on 300 live messages.
const intentJevTimelyQuestion = "The `state` is the latest message a user sent to an AI assistant. Answering it correctly requires current " +
	"real-world information that may have changed after the assistant's training data was collected, so the answer " +
	"must be looked up rather than recalled from memory."

// intentJevDayZone is the zone daily statistics roll over in (the operators'
// day, not UTC).
var intentJevDayZone = time.FixedZone("CST", 8*3600)

// intentJevAnswer is one Jev verdict and what it was billed. Health is the
// health-check probability, nil when that question was not asked. Timely is
// the time-sensitivity probability, nil when not asked or not usable.
type intentJevAnswer struct {
	P      float64
	Health *float64
	Timely *float64
	// Anim is the animation probability, nil when not asked or not usable.
	Anim   *float64
	Tokens int64
}

// intentJevQuestions selects the optional questions asked next to the probe
// question on one call.
type intentJevQuestions struct {
	Health bool
	Timely bool
	Anim   bool
	// AnimOnly asks the animation question alone, without the probe question;
	// the answer's P is then 0 and a missing animation answer is an error.
	AnimOnly bool
}

// intentJevStatusError is a non-200 answer from Jev.
type intentJevStatusError struct {
	Status int
	Body   string
}

func (e *intentJevStatusError) Error() string {
	return fmt.Sprintf("jev returned %d: %s", e.Status, e.Body)
}

// intentJevAccountProblem reports errors that retrying cannot fix — a bad
// key, an unpaid account, a blocked region — which switch Jev off.
func intentJevAccountProblem(err error) (int, bool) {
	var statusErr *intentJevStatusError
	if !errors.As(err, &statusErr) {
		return 0, false
	}
	switch statusErr.Status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusUnavailableForLegalReasons:
		return statusErr.Status, true
	}
	return 0, false
}

// intentProbeJudge asks Jev how likely a text is a probe of the model.
type intentProbeJudge interface {
	ProbeProbability(ctx context.Context, apiKey, model, text string, ask intentJevQuestions) (intentJevAnswer, error)
}

type httpIntentProbeJudge struct {
	client   *http.Client
	endpoint string
}

func newHTTPIntentProbeJudge() *httpIntentProbeJudge {
	// The per-request context carries the real deadline.
	return &httpIntentProbeJudge{client: &http.Client{Timeout: 30 * time.Second}, endpoint: intentJevEndpoint}
}

func (j *httpIntentProbeJudge) ProbeProbability(ctx context.Context, apiKey, model, text string, ask intentJevQuestions) (intentJevAnswer, error) {
	if ask.AnimOnly {
		ask = intentJevQuestions{Anim: true, AnimOnly: true}
	}
	askHealth := ask.Health
	questions := map[string]any{}
	if !ask.AnimOnly {
		questions["is_probe"] = map[string]any{"type": "noul", "instructions": intentJevProbeQuestion}
	}
	if ask.Anim {
		questions[intentJevAnimAnswerKey] = map[string]any{"type": "noul", "instructions": intentJevAnimQuestion}
	}
	if askHealth {
		questions["is_health"] = map[string]any{"type": "noul", "instructions": intentJevHealthQuestion}
	}
	if ask.Timely {
		questions["is_timely"] = map[string]any{"type": "noul", "instructions": intentJevTimelyQuestion}
	}
	body, err := json.Marshal(map[string]any{
		"state":     truncateRunes(text, intentJevMaxTextRunes),
		"model":     model,
		"questions": questions,
	})
	if err != nil {
		return intentJevAnswer{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.endpoint, bytes.NewReader(body))
	if err != nil {
		return intentJevAnswer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := j.client.Do(req)
	if err != nil {
		return intentJevAnswer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, intentJevMaxAnswerBytes))
	if err != nil {
		return intentJevAnswer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return intentJevAnswer{}, &intentJevStatusError{Status: resp.StatusCode, Body: truncateRunes(strings.TrimSpace(string(raw)), 200)}
	}
	var parsed struct {
		Answers struct {
			IsProbe struct {
				Noul *float64 `json:"noul"`
			} `json:"is_probe"`
			IsHealth struct {
				Noul *float64 `json:"noul"`
			} `json:"is_health"`
		} `json:"answers"`
		Usage struct {
			InputTokens int64 `json:"input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return intentJevAnswer{}, fmt.Errorf("jev answer is not json: %w", err)
	}
	if ask.AnimOnly {
		anim := parseIntentJevAnim(raw)
		if anim == nil {
			return intentJevAnswer{}, fmt.Errorf("jev answer has no animation probability: %s", truncateRunes(string(raw), 200))
		}
		return intentJevAnswer{Anim: anim, Tokens: parsed.Usage.InputTokens}, nil
	}
	p := parsed.Answers.IsProbe.Noul
	if p == nil || *p < 0 || *p > 1 {
		return intentJevAnswer{}, fmt.Errorf("jev answer has no probability: %s", truncateRunes(string(raw), 200))
	}
	answer := intentJevAnswer{P: *p, Tokens: parsed.Usage.InputTokens}
	if askHealth {
		h := parsed.Answers.IsHealth.Noul
		if h == nil || *h < 0 || *h > 1 {
			return intentJevAnswer{}, fmt.Errorf("jev answer has no health probability: %s", truncateRunes(string(raw), 200))
		}
		answer.Health = h
	}
	if ask.Timely {
		answer.Timely = parseIntentJevTimely(raw)
	}
	if ask.Anim {
		answer.Anim = parseIntentJevAnim(raw)
	}
	return answer, nil
}

// parseIntentJevTimely reads answers.is_timely.noul on its own, apart from the
// probe and health answers: a missing, mistyped or out-of-range value drops
// only the time-sensitivity verdict and never fails the call.
func parseIntentJevTimely(raw []byte) *float64 {
	return parseIntentJevOptional(raw, "is_timely")
}

// parseIntentJevOptional reads answers.<key>.noul of an optional question:
// a missing, null, mistyped or out-of-range value is nil.
func parseIntentJevOptional(raw []byte, key string) *float64 {
	var envelope struct {
		Answers map[string]json.RawMessage `json:"answers"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}
	var answer struct {
		Noul json.RawMessage `json:"noul"`
	}
	if json.Unmarshal(envelope.Answers[key], &answer) != nil {
		return nil
	}
	// json.Unmarshal reads null into a float64 as 0 without an error.
	if trimmed := bytes.TrimSpace(answer.Noul); len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var p float64
	if json.Unmarshal(answer.Noul, &p) != nil || p < 0 || p > 1 {
		return nil
	}
	return &p
}

// intentJevConfig is the hot-path copy of a router's Jev settings.
type intentJevConfig struct {
	Revision      string
	Enabled       bool
	APIKey        string
	Rule          string
	Threshold     float64
	MaxTurns      int
	Timeout       time.Duration
	Model         string
	SamplePercent int
	// Health checks: asked only when HealthEnabled; HealthRule "" leaves
	// them to ordinary scheduling.
	HealthEnabled   bool
	HealthThreshold float64
	HealthRule      string
	// Time sensitivity: asked only when TimelyEnabled, routed to TimelyRule.
	TimelyEnabled   bool
	TimelyThreshold float64
	TimelyRule      string
	AllUsers        bool
	UserIDs         map[int64]struct{}
	// UserKeys narrows a listed user to some of their keys; a user without
	// an entry is covered with all of them.
	UserKeys map[int64]map[int64]struct{}
	// Keyword confirmation, see intent_route_keyword_confirm.go. Keys are
	// lower-cased keywords.
	ConfirmKeywords  map[string]struct{}
	ConfirmThreshold float64

	// Animation: asked only when AnimEnabled, routed to AnimRule
	// (intent_route_jev_anim.go).
	AnimEnabled   bool
	AnimThreshold float64
	AnimRule      string
}

func newIntentJevConfig(apiKey string, in domain.IntentJevConfig) intentJevConfig {
	in = intentJevWithDefaults(in)
	cfg := intentJevConfig{
		Revision:        in.Revision,
		Enabled:         in.Enabled,
		APIKey:          strings.TrimSpace(apiKey),
		Rule:            strings.TrimSpace(in.Rule),
		Threshold:       in.Threshold,
		MaxTurns:        in.MaxTurns,
		Timeout:         time.Duration(in.TimeoutMS) * time.Millisecond,
		Model:           in.Model,
		SamplePercent:   in.SamplePercent,
		HealthEnabled:   in.HealthEnabled,
		HealthThreshold: in.HealthThreshold,
		HealthRule:      strings.TrimSpace(in.HealthRule),
		TimelyEnabled:   in.TimelyEnabled,
		TimelyThreshold: in.TimelyThreshold,
		TimelyRule:      strings.TrimSpace(in.TimelyRule),
		AnimEnabled:     in.AnimEnabled,
		AnimThreshold:   in.AnimThreshold,
		AnimRule:        strings.TrimSpace(in.AnimRule),
		AllUsers:        in.Scope != domain.IntentJevScopeListed,
		UserIDs:         make(map[int64]struct{}, len(in.UserIDs)),
		UserKeys:        make(map[int64]map[int64]struct{}),
	}
	for _, id := range in.UserIDs {
		cfg.UserIDs[id] = struct{}{}
	}
	for _, key := range in.APIKeys {
		if cfg.UserKeys[key.UserID] == nil {
			cfg.UserKeys[key.UserID] = make(map[int64]struct{})
		}
		cfg.UserKeys[key.UserID][key.ID] = struct{}{}
	}
	cfg.setKeywordConfirm(in)
	return cfg
}

// intentJevWithDefaults fills unset fields, so a router saved before Jev
// existed (or before a field was added) reads with the defaults in force.
func intentJevWithDefaults(jev domain.IntentJevConfig) domain.IntentJevConfig {
	if jev.Threshold == 0 {
		jev.Threshold = intentJevDefaultThreshold
	}
	if jev.MaxTurns == 0 {
		jev.MaxTurns = intentJevDefaultMaxTurns
	}
	if jev.TimeoutMS == 0 {
		jev.TimeoutMS = intentJevDefaultTimeoutMS
	}
	if jev.Model = strings.TrimSpace(jev.Model); jev.Model == "" {
		jev.Model = intentJevDefaultModel
	}
	if jev.Scope == "" {
		jev.Scope = domain.IntentJevScopeAll
	}
	if jev.SamplePercent == 0 {
		jev.SamplePercent = intentJevDefaultSample
	}
	if jev.HealthThreshold == 0 {
		jev.HealthThreshold = intentJevDefaultHealthThres
	}
	if jev.TimelyThreshold == 0 {
		jev.TimelyThreshold = intentJevDefaultTimelyThres
	}
	if jev.AnimThreshold == 0 {
		jev.AnimThreshold = intentJevDefaultAnimThres
	}
	if jev.LowBalanceUSD == nil {
		low := intentJevDefaultLowBalance
		jev.LowBalanceUSD = &low
	}
	if jev.ConfirmThreshold == 0 {
		jev.ConfirmThreshold = intentKeywordConfirmDefaultThreshold
	}
	if jev.ConfirmKeywords == nil {
		jev.ConfirmKeywords = []string{}
	}
	if jev.UserIDs == nil {
		jev.UserIDs = []int64{}
	}
	if jev.APIKeys == nil {
		jev.APIKeys = []domain.IntentJevAPIKey{}
	}
	return jev
}

// covers reports whether a request of this user and API key is judged at all.
func (j *intentJevConfig) covers(userID, apiKeyID int64) bool {
	if j.AllUsers {
		return true
	}
	if _, ok := j.UserIDs[userID]; !ok || userID <= 0 {
		return false
	}
	keys := j.UserKeys[userID]
	if len(keys) == 0 {
		return true
	}
	_, ok := keys[apiKeyID]
	return ok
}

// jevRule is the active rule probes are routed to, if Jev is usable at all.
func (c *intentRouterConfig) jevRule() (domain.IntentRule, bool) {
	if c == nil || !c.Jev.Enabled || c.Jev.APIKey == "" {
		return domain.IntentRule{}, false
	}
	return c.rule(c.Jev.Rule)
}

// ---- health: pausing and switching off ----

// intentJevHealth is this instance's view of whether Jev can be asked.
type intentJevHealth struct {
	failures    int
	pauseUntil  time.Time
	lastPause   time.Duration
	reason      string
	lastSuccess time.Time
	// disabled is set the moment an account-level error arrives, before the
	// switch-off reaches the database, so no further request waits on Jev.
	// It holds only for the configuration version it happened under: once the
	// router is saved anywhere (say an admin re-enables Jev on another
	// instance), the new version is asked again.
	disabled         bool
	disabledRevision string
}

func (s *IntentRouterService) jevHealthOf(groupID int64) *intentJevHealth {
	if s.jevHealth == nil {
		s.jevHealth = make(map[int64]*intentJevHealth)
	}
	h := s.jevHealth[groupID]
	if h == nil {
		h = &intentJevHealth{}
		s.jevHealth[groupID] = h
	}
	return h
}

func (s *IntentRouterService) jevAvailable(groupID int64, revision string) bool {
	s.jevMu.Lock()
	defer s.jevMu.Unlock()
	h := s.jevHealthOf(groupID)
	if h.disabled && h.disabledRevision != revision {
		h.disabled, h.disabledRevision = false, ""
	}
	return !h.disabled && !s.now().Before(h.pauseUntil)
}

// jevFailure counts a temporary failure: two in a row pause Jev for a minute;
// a failure right after a pause pauses again for twice as long, up to ten
// minutes.
func (s *IntentRouterService) jevFailure(groupID int64, reason string) {
	s.jevMu.Lock()
	defer s.jevMu.Unlock()
	h := s.jevHealthOf(groupID)
	h.failures++
	h.reason = reason
	pause := time.Duration(0)
	switch {
	case h.lastPause > 0:
		pause = min(h.lastPause*2, intentJevMaxPause)
	case h.failures >= intentJevFailuresBeforePause:
		pause = intentJevFirstPause
	}
	if pause > 0 {
		h.pauseUntil, h.lastPause, h.failures = s.now().Add(pause), pause, 0
	}
}

func (s *IntentRouterService) jevSuccess(groupID int64) {
	s.jevMu.Lock()
	defer s.jevMu.Unlock()
	h := s.jevHealthOf(groupID)
	h.failures, h.lastPause, h.pauseUntil, h.reason = 0, 0, time.Time{}, ""
	h.lastSuccess = s.now()
}

// jevReset forgets the group's health, e.g. after an admin saved the router.
func (s *IntentRouterService) jevReset(groupID int64) {
	s.jevMu.Lock()
	defer s.jevMu.Unlock()
	delete(s.jevHealth, groupID)
}

// jevSwitchOff turns Jev off for the group at once and in the database, with
// the reason the admin page shows. It only ever turns Jev off; an admin turns
// it back on. The database write applies only to the configuration the failed
// call was made with — same revision, same key: if an admin saved meanwhile
// (a new key, Jev re-enabled), that newer configuration is left alone.
func (s *IntentRouterService) jevSwitchOff(cfg *intentRouterConfig, status int, detail string) {
	groupID, revision, apiKey := cfg.GroupID, cfg.Jev.Revision, cfg.Jev.APIKey
	s.jevMu.Lock()
	h := s.jevHealthOf(groupID)
	already := h.disabled && h.disabledRevision == revision
	h.disabled, h.disabledRevision, h.reason = true, revision, fmt.Sprintf("%d %s", status, detail)
	s.jevMu.Unlock()
	if already || s.entClient == nil {
		return
	}
	slog.Warn("intent_route.jev_switched_off", "group_id", groupID, "status", status, "detail", detail)
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		row, err := s.entClient.IntentRouter.Query().Where(intentrouter.GroupIDEQ(groupID)).Only(ctx)
		if err != nil {
			if !dbent.IsNotFound(err) {
				slog.Warn("intent_route.jev_switch_off_failed", "group_id", groupID, "error", err)
			}
			return
		}
		jev := row.Jev
		if !jev.Enabled || jev.Revision != revision || row.JevAPIKey != apiKey {
			return // off already, or saved since: the newer configuration decides
		}
		now := s.now()
		jev.Enabled, jev.AutoDisabledStatus, jev.AutoDisabledDetail, jev.AutoDisabledAt = false, status, detail, &now
		jev.Revision = newIntentJevRevision()
		// Compare-and-set on the revision, so a save racing this write wins.
		n, err := s.entClient.IntentRouter.Update().
			Where(intentrouter.IDEQ(row.ID), intentrouter.JevAPIKeyEQ(apiKey),
				predicate.IntentRouter(func(sel *entsql.Selector) {
					sel.Where(sqljson.ValueEQ(sel.C(intentrouter.FieldJev), revision, sqljson.Path("revision")))
				})).
			SetJev(jev).Save(ctx)
		if err != nil || n == 0 {
			if err != nil {
				slog.Warn("intent_route.jev_switch_off_failed", "group_id", groupID, "error", err)
			}
			return
		}
		_ = s.reloadConfigs(ctx)
	})
}

// newIntentJevRevision draws a revision token; 128 random bits never repeat.
func newIntentJevRevision() string {
	var b [16]byte
	_, _ = cryptorand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ---- the decision ----

// intentJevVerdict is what Jev decided about one request.
type intentJevVerdict struct {
	// Rule is set when the request is routed: to the probe rule, or to the
	// health rule for a health check.
	Rule  domain.IntentRule
	Route bool
	// Decided is true for a health check left to ordinary scheduling: the
	// request is settled and nothing else may classify it.
	Decided bool
	// Label is the hit's keyword column: "jev:0.93" or "health:0.97".
	Label string
	// Answered is set when Jev returned scores; P, Health and Concl are then
	// what it said, for filing doubtful verdicts (intent_route_template.go).
	Answered bool
	P        float64
	Health   *float64
	Concl    uint8
}

// judgeProbe asks Jev about a keyword miss and decides where it goes.
// Requests outside the scope, conversations longer than MaxTurns, turns
// without user text and the share not sampled are not sent; neither is
// anything while Jev is paused or switched off. Any failure means "no
// preference".
//
// With health checks on, a request Jev calls a health check (sub2api's
// channel monitor, "hi", "reply OK") goes to the health rule, or to ordinary
// scheduling when there is none, whatever its probe probability: those
// measure whether the channel is up, not how smart the model is.
func (s *IntentRouterService) judgeProbe(ctx context.Context, cfg *intentRouterConfig, in IntentRouteInput, view intentRequestView, text string) intentJevVerdict {
	rule, ok := cfg.jevRule()
	if !ok || s.judge == nil || text == "" || !cfg.Jev.covers(in.UserID, in.APIKeyID) {
		return intentJevVerdict{}
	}
	// A conversation longer than the turn limit is only judged when it is
	// the opening request and the animation question is on: then that
	// question alone is asked (intent_route_jev_anim.go).
	animOnly := false
	if len(view.turns()) > cfg.Jev.MaxTurns {
		if !cfg.animUsable() || !view.isFirstRequest() {
			return intentJevVerdict{}
		}
		animOnly = true
	}
	if !s.jevAvailable(in.GroupID, cfg.Jev.Revision) {
		return intentJevVerdict{}
	}
	if s.rollPercent() >= cfg.Jev.SamplePercent {
		s.jevCount(in.GroupID, intentJevStatSkipped, 1)
		return intentJevVerdict{}
	}
	started := s.now()
	judgeCtx, cancel := context.WithTimeout(ctx, cfg.Jev.Timeout)
	ask := intentJevQuestions{Health: cfg.Jev.HealthEnabled, Timely: cfg.Jev.TimelyEnabled, Anim: cfg.Jev.AnimEnabled}
	if animOnly {
		ask = intentJevQuestions{Anim: true, AnimOnly: true}
	}
	answer, err := s.judge.ProbeProbability(judgeCtx, cfg.Jev.APIKey, cfg.Jev.Model, text, ask)
	cancel()
	latency := s.now().Sub(started).Milliseconds()
	s.jevCount(in.GroupID, intentJevStatCalls, 1)
	if err != nil {
		s.jevCallFailed(cfg, in.GroupID, latency, err)
		return intentJevVerdict{}
	}
	s.jevSuccess(in.GroupID)
	s.jevSpend(in.GroupID, answer.Tokens)
	if animOnly {
		return s.judgeAnimOnly(cfg, in, answer, latency)
	}
	animHit := s.animHit(cfg, in.GroupID, answer.Anim)
	answered := intentJevVerdict{Answered: true, P: answer.P, Health: answer.Health, Concl: intentJevConclLow}
	switch {
	case answer.Health != nil && *answer.Health >= cfg.Jev.HealthThreshold:
		answered.Concl = intentJevConclHealth
	case answer.P >= cfg.Jev.Threshold:
		answered.Concl = intentJevConclProbe
	}
	withScores := func(v intentJevVerdict) intentJevVerdict {
		v.Answered, v.P, v.Health, v.Concl = true, answered.P, answered.Health, answered.Concl
		return v
	}
	timelyHit := cfg.Jev.TimelyEnabled && answer.Timely != nil && *answer.Timely >= cfg.Jev.TimelyThreshold
	if cfg.Jev.TimelyEnabled && answer.Timely != nil {
		s.jevCount(in.GroupID, intentJevStatTimelyAnswered, 1)
		if timelyHit {
			s.jevCount(in.GroupID, intentJevStatTimelyHits, 1)
		}
	}
	if answer.Health != nil && *answer.Health >= cfg.Jev.HealthThreshold {
		s.jevCount(in.GroupID, intentJevStatHealth, 1)
		verdict := intentJevVerdict{Label: fmt.Sprintf("health:%.2f", *answer.Health)}
		intent := ""
		if healthRule, ok := cfg.rule(cfg.Jev.HealthRule); ok {
			verdict.Rule, verdict.Route, intent = healthRule, true, healthRule.Name
		} else {
			verdict.Decided = true
		}
		s.record(IntentRouteEvent{GroupID: in.GroupID, Kind: "jev_health", Intent: intent, LatencyMS: latency, Detail: fmt.Sprintf("health=%.2f p=%.2f", *answer.Health, answer.P)})
		return withScores(verdict)
	}
	if answer.P < cfg.Jev.Threshold {
		// Animation, then time sensitivity, decide only what health checks
		// and probes leave.
		if animHit {
			if verdict, ok := s.animVerdict(cfg, in.GroupID, latency, *answer.Anim, answer.P); ok {
				return withScores(verdict)
			}
		}
		if timelyHit {
			if timelyRule, ok := cfg.rule(cfg.Jev.TimelyRule); ok {
				s.jevCount(in.GroupID, intentJevStatTimelyRouted, 1)
				s.record(IntentRouteEvent{GroupID: in.GroupID, Kind: "jev_timely", Intent: timelyRule.Name, LatencyMS: latency, Detail: fmt.Sprintf("timely=%.2f p=%.2f", *answer.Timely, answer.P)})
				return withScores(intentJevVerdict{Rule: timelyRule, Route: true, Label: fmt.Sprintf("timely:%.2f", *answer.Timely)})
			}
		}
		return answered
	}
	s.jevCount(in.GroupID, intentJevStatProbes, 1)
	s.record(IntentRouteEvent{GroupID: in.GroupID, Kind: "jev", Intent: rule.Name, LatencyMS: latency, Detail: fmt.Sprintf("p=%.2f", answer.P)})
	return withScores(intentJevVerdict{Rule: rule, Route: true, Label: fmt.Sprintf("jev:%.2f", answer.P)})
}

// jevCallFailed books one failed Jev call: an account problem switches Jev
// off, anything else counts towards its pause.
func (s *IntentRouterService) jevCallFailed(cfg *intentRouterConfig, groupID int64, latency int64, err error) {
	s.jevCount(groupID, intentJevStatErrors, 1)
	detail := truncateRunes(err.Error(), 300)
	s.record(IntentRouteEvent{GroupID: groupID, Kind: "error", LatencyMS: latency, Detail: "jev: " + detail})
	if status, account := intentJevAccountProblem(err); account {
		s.jevSwitchOff(cfg, status, detail)
		return
	}
	var statusErr *intentJevStatusError
	if errors.As(err, &statusErr) && (statusErr.Status == http.StatusBadRequest || statusErr.Status == http.StatusUnprocessableEntity) {
		slog.Error("intent_route.jev_rejected_request", "group_id", groupID, "error", detail)
	}
	s.jevFailure(groupID, detail)
}

func (s *IntentRouterService) rollPercent() int {
	if s.roll != nil {
		return s.roll()
	}
	return rand.IntN(100)
}

// ---- statistics ----

const (
	intentJevStatCalls   = "calls"
	intentJevStatSkipped = "skipped"
	intentJevStatProbes  = "probes"
	intentJevStatHealth  = "health"
	intentJevStatErrors  = "errors"
	// Time sensitivity: answered = the call carried a usable timely answer;
	// hits = at or above the threshold, also when a health check or probe took
	// the request; routed = sent to the timely rule.
	intentJevStatTimelyAnswered = "timely_answered"
	intentJevStatTimelyHits     = "timely_hits"
	intentJevStatTimelyRouted   = "timely_routed"
	intentJevStatTokens         = "tokens"
)

// intentJevStats keeps daily counters and the tokens spent since the admin
// last entered the balance. Redis-backed so restarts do not lose them.
type intentJevStats interface {
	Add(ctx context.Context, groupID int64, day, field string, n int64) error
	AddSpent(ctx context.Context, groupID int64, tokens int64) error
	ResetSpent(ctx context.Context, groupID int64) error
	Day(ctx context.Context, groupID int64, day string) (map[string]int64, error)
	Spent(ctx context.Context, groupID int64) (int64, error)
}

func (s *IntentRouterService) jevDay(t time.Time) string {
	return t.In(intentJevDayZone).Format("20060102")
}

func (s *IntentRouterService) jevCount(groupID int64, field string, n int64) {
	if s.jevStats == nil {
		return
	}
	day := s.jevDay(s.now())
	s.detached(func(ctx context.Context) error { return s.jevStats.Add(ctx, groupID, day, field, n) })
}

func (s *IntentRouterService) jevSpend(groupID int64, tokens int64) {
	if s.jevStats == nil || tokens <= 0 {
		return
	}
	day := s.jevDay(s.now())
	s.detached(func(ctx context.Context) error {
		if err := s.jevStats.Add(ctx, groupID, day, intentJevStatTokens, tokens); err != nil {
			return err
		}
		return s.jevStats.AddSpent(ctx, groupID, tokens)
	})
}

type redisIntentJevStats struct{ rdb *redis.Client }

func intentJevStatsKey(groupID int64, day string) string {
	return fmt.Sprintf("intent_route:jev:stats:%d:%s", groupID, day)
}

func intentJevSpentKey(groupID int64) string {
	return fmt.Sprintf("intent_route:jev:spent:%d", groupID)
}

func (r *redisIntentJevStats) Add(ctx context.Context, groupID int64, day, field string, n int64) error {
	key := intentJevStatsKey(groupID, day)
	pipe := r.rdb.Pipeline()
	pipe.HIncrBy(ctx, key, field, n)
	pipe.Expire(ctx, key, intentJevStatsDays*24*time.Hour)
	_, err := pipe.Exec(ctx)
	return err
}

func (r *redisIntentJevStats) AddSpent(ctx context.Context, groupID int64, tokens int64) error {
	return r.rdb.IncrBy(ctx, intentJevSpentKey(groupID), tokens).Err()
}

func (r *redisIntentJevStats) ResetSpent(ctx context.Context, groupID int64) error {
	return r.rdb.Del(ctx, intentJevSpentKey(groupID)).Err()
}

func (r *redisIntentJevStats) Day(ctx context.Context, groupID int64, day string) (map[string]int64, error) {
	raw, err := r.rdb.HGetAll(ctx, intentJevStatsKey(groupID, day)).Result()
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(raw))
	for field, value := range raw {
		var n int64
		_, _ = fmt.Sscan(value, &n)
		out[field] = n
	}
	return out, nil
}

func (r *redisIntentJevStats) Spent(ctx context.Context, groupID int64) (int64, error) {
	n, err := r.rdb.Get(ctx, intentJevSpentKey(groupID)).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return n, err
}

// ---- admin status ----

// IntentJevStatus is what the admin page shows about a group's Jev.
type IntentJevStatus struct {
	// State is off | normal | paused | auto_disabled.
	State              string     `json:"state"`
	LastSuccessAt      *time.Time `json:"last_success_at,omitempty"`
	PausedUntil        *time.Time `json:"paused_until,omitempty"`
	Reason             string     `json:"reason,omitempty"`
	AutoDisabledStatus int        `json:"auto_disabled_status,omitempty"`
	AutoDisabledDetail string     `json:"auto_disabled_detail,omitempty"`
	AutoDisabledAt     *time.Time `json:"auto_disabled_at,omitempty"`
	// Days are the daily counters, newest first.
	Days       []IntentJevDayStats `json:"days"`
	USDPerMTok float64             `json:"usd_per_mtok"`
	CNYPerUSD  float64             `json:"cny_per_usd"`
	// Balance is nil until the admin entered one.
	Balance *IntentJevBalance `json:"balance,omitempty"`
}

type IntentJevDayStats struct {
	Date    string  `json:"date"`
	Calls   int64   `json:"calls"`
	Skipped int64   `json:"skipped"`
	Probes  int64   `json:"probes"`
	Health  int64   `json:"health"`
	Errors  int64   `json:"errors"`
	Tokens  int64   `json:"tokens"`
	CostUSD float64 `json:"cost_usd"`

	TimelyAnswered int64 `json:"timely_answered"`
	TimelyHits     int64 `json:"timely_hits"`
	TimelyRouted   int64 `json:"timely_routed"`

	AnimAnswered int64 `json:"anim_answered"`
	AnimHits     int64 `json:"anim_hits"`
	AnimRouted   int64 `json:"anim_routed"`
}

type IntentJevBalance struct {
	SetUSD        float64   `json:"set_usd"`
	SetAt         time.Time `json:"set_at"`
	SpentTokens   int64     `json:"spent_tokens"`
	SpentUSD      float64   `json:"spent_usd"`
	EstimatedUSD  float64   `json:"estimated_usd"`
	LowBalanceUSD float64   `json:"low_balance_usd"`
	Low           bool      `json:"low"`
}

func intentJevCostUSD(tokens int64) float64 {
	return float64(tokens) * intentJevUSDPerMTok / 1e6
}

func (s *IntentRouterService) JevStatus(ctx context.Context, groupID int64) (*IntentJevStatus, error) {
	view, err := s.GetRouter(ctx, groupID)
	if err != nil {
		return nil, err
	}
	jev := view.Jev
	status := &IntentJevStatus{State: "off", Days: []IntentJevDayStats{}, USDPerMTok: intentJevUSDPerMTok, CNYPerUSD: intentJevCNYPerUSD}

	s.jevMu.Lock()
	h := s.jevHealthOf(groupID)
	health := *h
	s.jevMu.Unlock()
	if !health.lastSuccess.IsZero() {
		t := health.lastSuccess
		status.LastSuccessAt = &t
	}
	switch {
	case !jev.Enabled && jev.AutoDisabledAt != nil:
		status.State = "auto_disabled"
		status.AutoDisabledStatus, status.AutoDisabledDetail, status.AutoDisabledAt = jev.AutoDisabledStatus, jev.AutoDisabledDetail, jev.AutoDisabledAt
	case !jev.Enabled:
		status.State = "off"
	case health.disabled && health.disabledRevision == jev.Revision:
		// Switched off a moment ago; the database write is on its way.
		status.State, status.Reason = "auto_disabled", health.reason
	case s.now().Before(health.pauseUntil):
		t := health.pauseUntil
		status.State, status.PausedUntil, status.Reason = "paused", &t, health.reason
	default:
		status.State = "normal"
	}

	if s.jevStats != nil {
		today := s.now()
		for i := 0; i < intentJevStatsDays; i++ {
			day := s.jevDay(today.AddDate(0, 0, -i))
			counts, err := s.jevStats.Day(ctx, groupID, day)
			if err != nil {
				return nil, fmt.Errorf("read jev stats: %w", err)
			}
			status.Days = append(status.Days, IntentJevDayStats{
				Date: day, Calls: counts[intentJevStatCalls], Skipped: counts[intentJevStatSkipped],
				Probes: counts[intentJevStatProbes], Health: counts[intentJevStatHealth], Errors: counts[intentJevStatErrors],
				Tokens: counts[intentJevStatTokens], CostUSD: intentJevCostUSD(counts[intentJevStatTokens]),
				TimelyAnswered: counts[intentJevStatTimelyAnswered], TimelyHits: counts[intentJevStatTimelyHits], TimelyRouted: counts[intentJevStatTimelyRouted],
				AnimAnswered: counts[intentJevStatAnimAnswered], AnimHits: counts[intentJevStatAnimHits], AnimRouted: counts[intentJevStatAnimRouted],
			})
		}
	}
	if jev.BalanceSetAt != nil {
		balance := &IntentJevBalance{SetUSD: jev.BalanceUSD, SetAt: *jev.BalanceSetAt, LowBalanceUSD: *jev.LowBalanceUSD}
		if s.jevStats != nil {
			spent, err := s.jevStats.Spent(ctx, groupID)
			if err != nil {
				return nil, fmt.Errorf("read jev spending: %w", err)
			}
			balance.SpentTokens = spent
		}
		balance.SpentUSD = intentJevCostUSD(balance.SpentTokens)
		balance.EstimatedUSD = balance.SetUSD - balance.SpentUSD
		balance.Low = balance.EstimatedUSD < balance.LowBalanceUSD
		status.Balance = balance
	}
	return status, nil
}
