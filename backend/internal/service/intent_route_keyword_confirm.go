package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Keyword confirmation: a short keyword such as "svg" catches the drawing
// benchmarks Jev alone rates below its probe threshold, but also real work
// that merely mentions the word. A keyword listed in ConfirmKeywords only
// routes when Jev rates the message at or above ConfirmThreshold — measured
// on live traffic, real work sat below 0.5 and drawing benchmarks above it.
//
// Jev failing, paused or switched off never loses a probe: the keyword then
// routes exactly as it did before.

const (
	intentKeywordConfirmDefaultThreshold = 0.5
	intentKeywordConfirmMaxKeywords      = 500

	// An agent turn repeats its user message on every tool round trip, so one
	// verdict is reused for a while instead of being bought again each time.
	intentKeywordConfirmCacheTTL = 5 * time.Minute
	intentKeywordConfirmCacheMax = 4096
)

// normalizeIntentKeywordConfirm cleans the confirmation settings: the listed
// keywords are trimmed, de-duplicated and limited to keywords some rule
// actually has (written as the rule writes them).
func normalizeIntentKeywordConfirm(jev *domain.IntentJevConfig, rules []domain.IntentRule) error {
	if jev.ConfirmThreshold == 0 {
		jev.ConfirmThreshold = intentKeywordConfirmDefaultThreshold
	}
	if jev.ConfirmThreshold < 0 || jev.ConfirmThreshold > 1 {
		return infraerrors.BadRequest("INTENT_JEV_INVALID_CONFIRM_THRESHOLD", "jev keyword confirmation threshold must be greater than 0 and at most 1")
	}
	known := make(map[string]string)
	for i := range rules {
		for _, keyword := range rules[i].Keywords {
			if k := intentKeywordConfirmKey(keyword); k != "" {
				if _, dup := known[k]; !dup {
					known[k] = keyword
				}
			}
		}
	}
	kept := make([]string, 0, len(jev.ConfirmKeywords))
	seen := make(map[string]struct{}, len(jev.ConfirmKeywords))
	for _, keyword := range jev.ConfirmKeywords {
		k := intentKeywordConfirmKey(keyword)
		original, ok := known[k]
		if _, dup := seen[k]; !ok || dup {
			continue
		}
		seen[k] = struct{}{}
		kept = append(kept, original)
	}
	if len(kept) > intentKeywordConfirmMaxKeywords {
		return infraerrors.BadRequest("INTENT_JEV_TOO_MANY_CONFIRM_KEYWORDS", fmt.Sprintf("at most %d keywords can require confirmation", intentKeywordConfirmMaxKeywords))
	}
	jev.ConfirmKeywords = kept
	return nil
}

// intentKeywordConfirmKey is how keywords are compared, the same way
// matchKeywords compares them with a message.
func intentKeywordConfirmKey(keyword string) string {
	return strings.ToLower(strings.TrimSpace(keyword))
}

// setKeywordConfirm copies the confirmation settings into the hot config.
func (j *intentJevConfig) setKeywordConfirm(in domain.IntentJevConfig) {
	j.ConfirmThreshold = in.ConfirmThreshold
	if j.ConfirmThreshold <= 0 {
		j.ConfirmThreshold = intentKeywordConfirmDefaultThreshold
	}
	j.ConfirmKeywords = make(map[string]struct{}, len(in.ConfirmKeywords))
	for _, keyword := range in.ConfirmKeywords {
		if k := intentKeywordConfirmKey(keyword); k != "" {
			j.ConfirmKeywords[k] = struct{}{}
		}
	}
}

// keywordNeedsConfirm reports whether a hit on keyword waits for Jev. With
// Jev switched off or without a key, no keyword does.
func (c *intentRouterConfig) keywordNeedsConfirm(keyword string) bool {
	if c == nil || !c.Jev.Enabled || c.Jev.APIKey == "" || len(c.Jev.ConfirmKeywords) == 0 {
		return false
	}
	_, ok := c.Jev.ConfirmKeywords[intentKeywordConfirmKey(keyword)]
	return ok
}

// matchDirectKeywords is matchKeywords restricted to keywords that route
// without confirmation.
func (c *intentRouterConfig) matchDirectKeywords(text string) (domain.IntentRule, string, bool) {
	lower := strings.ToLower(text)
	for _, rule := range c.activeRules() {
		for _, keyword := range rule.Keywords {
			k := intentKeywordConfirmKey(keyword)
			if k == "" || !strings.Contains(lower, k) {
				continue
			}
			if _, confirm := c.Jev.ConfirmKeywords[k]; !confirm {
				return rule, keyword, true
			}
		}
	}
	return domain.IntentRule{}, "", false
}

// intentKeywordConfirmCache remembers recent verdicts by message text. The
// zero value is ready to use.
type intentKeywordConfirmCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]intentKeywordConfirmEntry
}

type intentKeywordConfirmEntry struct {
	p       float64
	expires time.Time
}

func intentKeywordConfirmCacheKey(model, text string) [sha256.Size]byte {
	return sha256.Sum256([]byte(model + "\x00" + text))
}

func (c *intentKeywordConfirmCache) get(key [sha256.Size]byte, now time.Time) (float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		return 0, false
	}
	return entry.p, true
}

func (c *intentKeywordConfirmCache) put(key [sha256.Size]byte, p float64, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[[sha256.Size]byte]intentKeywordConfirmEntry)
	}
	if len(c.entries) >= intentKeywordConfirmCacheMax {
		for k, entry := range c.entries {
			if !now.Before(entry.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= intentKeywordConfirmCacheMax {
			clear(c.entries)
		}
	}
	c.entries[key] = intentKeywordConfirmEntry{p: p, expires: now.Add(intentKeywordConfirmCacheTTL)}
}

// confirmKeywordHit settles a keyword hit that may need confirmation. It
// returns the rule and keyword to route by, or ok=false when Jev rated the
// message below the confirmation threshold: the request then goes to ordinary
// scheduling, and the declined hit is recorded with no rule for review.
func (s *IntentRouterService) confirmKeywordHit(ctx context.Context, cfg *intentRouterConfig, in IntentRouteInput, view intentRequestView,
	rule domain.IntentRule, keyword string, turn int, text, newest string) (domain.IntentRule, string, bool) {
	if !cfg.keywordNeedsConfirm(keyword) {
		return rule, keyword, true
	}
	// A keyword that needs no confirmation in the same message decides alone.
	if directRule, directKeyword, ok := cfg.matchDirectKeywords(text); ok {
		return directRule, directKeyword, true
	}
	p, asked := s.keywordProbeProbability(ctx, cfg, in, text)
	if !asked || p >= cfg.Jev.ConfirmThreshold {
		return rule, keyword, true
	}
	s.record(IntentRouteEvent{GroupID: in.GroupID, Kind: "keyword_declined", Detail: fmt.Sprintf("%s p=%.2f", keyword, p)})
	s.recordHit(in, view, "", fmt.Sprintf("declined:%.2f:%s", p, keyword), turn, text, newest, intentHitExcerpt(text, keyword, intentRouteHitExcerpt))
	return domain.IntentRule{}, "", false
}

// keywordProbeProbability asks Jev how likely text is a probe. asked is false
// when Jev could not be consulted (paused, failing, timed out). Scope, turn
// limit and sampling do not apply: they bound what Jev looks for on its own,
// while a confirmation only narrows a hit the admin's keyword already made.
func (s *IntentRouterService) keywordProbeProbability(ctx context.Context, cfg *intentRouterConfig, in IntentRouteInput, text string) (p float64, asked bool) {
	if s.judge == nil || text == "" || !s.jevAvailable(in.GroupID, cfg.Jev.Revision) {
		return 0, false
	}
	key := intentKeywordConfirmCacheKey(cfg.Jev.Model, text)
	if p, ok := s.keywordConfirm.get(key, s.now()); ok {
		return p, true
	}
	started := s.now()
	judgeCtx, cancel := context.WithTimeout(ctx, cfg.Jev.Timeout)
	answer, err := s.judge.ProbeProbability(judgeCtx, cfg.Jev.APIKey, cfg.Jev.Model, text, intentJevQuestions{})
	cancel()
	latency := s.now().Sub(started).Milliseconds()
	s.jevCount(in.GroupID, intentJevStatCalls, 1)
	if err != nil {
		s.jevCallFailed(cfg, in.GroupID, latency, err)
		return 0, false
	}
	s.jevSuccess(in.GroupID)
	s.jevSpend(in.GroupID, answer.Tokens)
	s.keywordConfirm.put(key, answer.P, s.now())
	return answer.P, true
}

// testKeywordConfirm is confirmKeywordHit for the admin's "try it": it returns
// the declined result when Jev rates text below the confirmation threshold,
// and nil when the keyword stands (rule and keyword may be replaced by a
// keyword that needs no confirmation). Like the Jev test, it neither pauses
// Jev nor uses the cache, and an error leaves the keyword standing.
func (s *IntentRouterService) testKeywordConfirm(ctx context.Context, cfg *intentRouterConfig, rule *domain.IntentRule, keyword *string, text string) *IntentClassifyTestResult {
	if !cfg.keywordNeedsConfirm(*keyword) {
		return nil
	}
	if directRule, directKeyword, ok := cfg.matchDirectKeywords(text); ok {
		*rule, *keyword = directRule, directKeyword
		return nil
	}
	if s.judge == nil {
		return nil
	}
	started := s.now()
	judgeCtx, cancel := context.WithTimeout(ctx, cfg.Jev.Timeout)
	answer, err := s.judge.ProbeProbability(judgeCtx, cfg.Jev.APIKey, cfg.Jev.Model, text, intentJevQuestions{})
	cancel()
	if err != nil || answer.P >= cfg.Jev.ConfirmThreshold {
		return nil
	}
	p := answer.P
	return &IntentClassifyTestResult{MatchedBy: "keyword_declined", Keyword: *keyword, Answer: fmt.Sprintf("p=%.2f", p), Understood: true,
		LatencyMS: s.now().Sub(started).Milliseconds(), ProbeProbability: &p, AccountIDs: []int64{}}
}
