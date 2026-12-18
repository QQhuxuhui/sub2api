package service

import (
	"fmt"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Code-animation showcase requests: "make an ink-wash animation in code and
// render it to mp4" is how some downstreams now tell models apart, and neither
// keywords nor the probe question catch it (probe scores 0.16-0.27).
//
// intentJevAnimQuestion is asked on the same Jev call as the other questions
// when a router turns it on. Measured before shipping (2026-12-18, live
// traffic of the two biggest keys): at 0.8 all 18 hand-written animation tests
// scored 0.89-0.97, 0 of 300 random real messages and 4 of 200 real messages
// mentioning animation/video reached it — 3 of those 4 were themselves
// drawing tests that had slipped through.
const intentJevAnimQuestion = "The `state` is the latest message a user sent to an AI assistant. It asks the assistant to create from scratch a standalone animation " +
	"or short video made with code (an animated HTML/SVG/Canvas/WebGL/Three.js scene, or a clip rendered with Remotion, Manim, ffmpeg or Python) " +
	"as an open-ended creative showcase, the kind of piece people request to see how capable the model is. It is not a change or fix to an existing " +
	"project, and not a production task tied to a specific product, client, brand or asset."

const (
	intentJevDefaultAnimThres = 0.8
	intentJevAnimAnswerKey    = "is_anim"

	// Animation: answered = the call carried a usable animation answer;
	// hits = at or above the threshold, also when a health check or probe took
	// the request; routed = sent to the animation rule.
	intentJevStatAnimAnswered = "anim_answered"
	intentJevStatAnimHits     = "anim_hits"
	intentJevStatAnimRouted   = "anim_routed"
)

// normalizeIntentJevAnim validates the animation settings of a router being
// saved, like the time-sensitivity ones: the rule is matched without regard
// to case and stored under its real name; a missing rule is an error only
// while Jev and the animation question are both on.
func normalizeIntentJevAnim(jev *domain.IntentJevConfig, rules []domain.IntentRule) error {
	jev.AnimRule = strings.TrimSpace(jev.AnimRule)
	if jev.AnimThreshold <= 0 || jev.AnimThreshold > 1 {
		return infraerrors.BadRequest("INTENT_JEV_INVALID_ANIM_THRESHOLD", "jev animation threshold must be greater than 0 and at most 1")
	}
	active := jev.Enabled && jev.AnimEnabled
	if jev.AnimRule != "" {
		found := false
		for i := range rules {
			if strings.EqualFold(strings.TrimSpace(rules[i].Name), jev.AnimRule) {
				jev.AnimRule, found = strings.TrimSpace(rules[i].Name), true
				break
			}
		}
		switch {
		case found:
		case active:
			return infraerrors.BadRequest("INTENT_JEV_ANIM_RULE_UNKNOWN", "the animation rule \""+jev.AnimRule+"\" does not exist").
				WithMetadata(map[string]string{"name": jev.AnimRule})
		default:
			jev.AnimRule = ""
		}
	}
	if active && jev.AnimRule == "" {
		return infraerrors.BadRequest("INTENT_JEV_ANIM_RULE_REQUIRED", "choose the rule animation requests go to")
	}
	return nil
}

// animUsable reports whether the animation question is on and its rule can
// take requests (enabled, with accounts or an API key).
func (c *intentRouterConfig) animUsable() bool {
	if c == nil || !c.Jev.AnimEnabled {
		return false
	}
	_, ok := c.rule(c.Jev.AnimRule)
	return ok
}

// parseIntentJevAnim reads answers.is_anim.noul; a missing or unusable value
// drops only the animation verdict.
func parseIntentJevAnim(raw []byte) *float64 {
	return parseIntentJevOptional(raw, intentJevAnimAnswerKey)
}

// isFirstRequest reports whether the model has not answered in this
// conversation yet: only system, developer and user turns, no tool calls or
// results anywhere, and no server-side history to continue from. It lets the
// animation question see a coding agent's opening request, which already
// carries more items than Jev's turn limit (Codex 0.177 sends seven).
// Anything it does not recognize counts as "already answered", so unknown
// shapes are never sent.
func (v intentRequestView) isFirstRequest() bool {
	if strings.TrimSpace(gjson.GetBytes(v.body, "previous_response_id").String()) != "" {
		return false
	}
	if conv := gjson.GetBytes(v.body, "conversation"); conv.Exists() {
		switch {
		case conv.Type == gjson.String && strings.TrimSpace(conv.String()) != "":
			return false
		case conv.IsObject() && strings.TrimSpace(conv.Get("id").String()) != "":
			return false
		}
	}
	turns := v.turns()
	if len(turns) == 0 {
		for _, path := range []string{"input", "prompt"} {
			if r := gjson.GetBytes(v.body, path); r.Type == gjson.String {
				return true
			}
		}
		return false
	}
	for _, turn := range turns {
		if !intentTurnBeforeAnyAnswer(turn) {
			return false
		}
	}
	return true
}

// intentTurnBeforeAnyAnswer reports whether one item can appear before the
// model's first answer.
func intentTurnBeforeAnyAnswer(turn gjson.Result) bool {
	if !turn.IsObject() {
		return false
	}
	typ := strings.ToLower(strings.TrimSpace(turn.Get("type").String()))
	role := turn.Get("role")
	if !role.Exists() {
		switch typ {
		case "additional_tools":
			// A tool declaration; some Codex versions give it no role.
			return true
		case "", "message":
			// Gemini allows a turn without a role on single-turn requests.
			if !turn.Get("content").Exists() && !turn.Get("parts").Exists() {
				return false
			}
		default:
			return false
		}
	} else {
		switch strings.ToLower(strings.TrimSpace(role.String())) {
		case "system", "developer", "user":
		default:
			return false
		}
		if typ != "" && typ != "message" && typ != "additional_tools" {
			return false
		}
	}
	return !intentTurnHasToolBlock(turn)
}

// intentTurnHasToolBlock finds tool calls and results nested in a turn:
// Claude tool_use/tool_result blocks and Gemini functionCall/functionResponse
// parts sit inside user or model turns.
func intentTurnHasToolBlock(turn gjson.Result) bool {
	for _, key := range []string{"content", "parts"} {
		blocks := turn.Get(key)
		if !blocks.IsArray() {
			continue
		}
		found := false
		blocks.ForEach(func(_, block gjson.Result) bool {
			switch strings.ToLower(strings.TrimSpace(block.Get("type").String())) {
			case "tool_use", "tool_result", "function_call", "function_call_output", "server_tool_use":
				found = true
			}
			if block.Get("functionCall").Exists() || block.Get("functionResponse").Exists() {
				found = true
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// animVerdict routes a request Jev rated at or above the animation threshold
// to the animation rule; ok is false when the rule cannot take it.
func (s *IntentRouterService) animVerdict(cfg *intentRouterConfig, groupID int64, latency int64, anim, p float64) (intentJevVerdict, bool) {
	rule, ok := cfg.rule(cfg.Jev.AnimRule)
	if !ok {
		return intentJevVerdict{}, false
	}
	s.jevCount(groupID, intentJevStatAnimRouted, 1)
	s.record(IntentRouteEvent{GroupID: groupID, Kind: "jev_anim", Intent: rule.Name, LatencyMS: latency, Detail: fmt.Sprintf("anim=%.2f p=%.2f", anim, p)})
	return intentJevVerdict{Rule: rule, Route: true, Label: fmt.Sprintf("anim:%.2f", anim)}, true
}

// animHit counts the animation answer of one live call and reports whether
// it reached the threshold.
func (s *IntentRouterService) animHit(cfg *intentRouterConfig, groupID int64, anim *float64) bool {
	if !cfg.Jev.AnimEnabled || anim == nil {
		return false
	}
	s.jevCount(groupID, intentJevStatAnimAnswered, 1)
	if *anim < cfg.Jev.AnimThreshold {
		return false
	}
	s.jevCount(groupID, intentJevStatAnimHits, 1)
	return true
}

// judgeAnimOnly asks Jev only the animation question, for a conversation's
// opening request that is longer than the turn limit. A miss or a failure
// leaves the request to the rest of classification. The caller has already
// checked scope, availability and sampling.
func (s *IntentRouterService) judgeAnimOnly(cfg *intentRouterConfig, in IntentRouteInput, answer intentJevAnswer, latency int64) intentJevVerdict {
	if !s.animHit(cfg, in.GroupID, answer.Anim) {
		return intentJevVerdict{}
	}
	verdict, _ := s.animVerdict(cfg, in.GroupID, latency, *answer.Anim, 0)
	return verdict
}
