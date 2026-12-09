package service

import (
	"fmt"
	"maps"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Lifting from zero ("boost_zero_upstream").
//
// Some upstreams never report a prompt cache at all (for example a ChatGPT
// web reverse proxy: its usage has no input_tokens_details). The by-user
// simulation only lifts requests that already carry cache reads, so on such
// an account it never acts. An account may opt in to let the by-user
// simulation lift a continued Responses conversation from zero, bounded by
// the request's own history share like any other lift. The switch lives in
// the account's openai_cache_simulation object and is read from the account
// the request was sent to; it is independent of that object's "enabled".
//
// Two rules keep the client, billing and the Redis windows consistent:
//   - A by-user decision is only taken on a response's successful final
//     usage. A dropped attempt (an intermediate or failed frame before a
//     retry on another account) must not fix the decision the retried
//     attempt then reuses (the State is one per HTTP request).
//   - A usage is only touched when the cache reads the rewrite reads equal
//     the ones billing reads (openAICacheReadTokensFromUsage).

const (
	openAICacheSimBoostZeroUpstreamKey = "boost_zero_upstream"
	// openAICacheSimZeroMinLift: a real prompt cache hit is never smaller
	// than the minimum cacheable prefix, so a lift from zero is either 0 or
	// at least this.
	openAICacheSimZeroMinLift = openAICacheSimMinPromptTokens
)

// parseOpenAICacheSimBoostZeroUpstream reads the switch from the
// openai_cache_simulation object: absent means false.
func parseOpenAICacheSimBoostZeroUpstream(raw map[string]any) (bool, error) {
	if raw == nil {
		return false, nil
	}
	v, exists := raw[openAICacheSimBoostZeroUpstreamKey]
	if !exists {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", openAICacheSimBoostZeroUpstreamKey)
	}
	return b, nil
}

// OpenAICacheSimBoostZeroUpstream reports whether the account lets the
// by-user simulation lift its zero cache reads. It does not depend on the
// account's own simulation switch.
func (a *Account) OpenAICacheSimBoostZeroUpstream() bool {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return false
	}
	raw, ok := a.Extra[openAICacheSimulationKey].(map[string]any)
	if !ok {
		return false
	}
	b, err := parseOpenAICacheSimBoostZeroUpstream(raw)
	return err == nil && b
}

// openAICacheSimSuccessTerminalPayload reports whether a payload carries a
// response's successful final usage. The same upstream completion is judged
// alike whether it is delivered as an SSE event (with type) or as the inner
// response a buffered SSE-to-JSON conversion keeps (without type).
func openAICacheSimSuccessTerminalPayload(data []byte) bool {
	return openAICacheSimSuccessTerminal(data, false, "", "")
}

// openAICacheSimSuccessTerminal is openAICacheSimSuccessTerminalPayload with
// what the transport knows about a payload without a type: sseFrame reports a
// streamed frame, whose effective event type is eventType (from its event:
// line); buffered is the terminal event type a buffered SSE-to-JSON
// conversion took the payload from.
func openAICacheSimSuccessTerminal(data []byte, sseFrame bool, eventType, buffered string) bool {
	root := gjson.ParseBytes(data)
	if !root.IsObject() {
		return false
	}
	statusOK := func(resp gjson.Result) bool {
		status := resp.Get("status")
		return !status.Exists() || status.Type == gjson.Null || strings.TrimSpace(status.String()) == "completed"
	}
	successType := func(t string) bool {
		t = strings.TrimSpace(t)
		return t == "response.completed" || t == "response.done"
	}
	// The response body carrying the usage: the event's response, or the
	// frame itself when it has no response wrapper.
	body := func() gjson.Result {
		if resp := root.Get("response"); resp.IsObject() {
			return resp
		}
		return root
	}
	if typ := root.Get("type"); typ.Exists() {
		return successType(typ.String()) && statusOK(body())
	}
	if sseFrame || eventType != "" {
		// A streamed frame is final only when its event says so.
		return successType(eventType) && statusOK(body())
	}
	if buffered != "" && !successType(buffered) {
		return false
	}
	if obj := root.Get("object"); obj.Exists() && obj.String() != "response" {
		return false
	}
	if errField := root.Get("error"); errField.Exists() && errField.Type != gjson.Null {
		return false
	}
	return root.Get("usage").IsObject() && statusOK(root)
}

// openAICacheSimBufferedTerminalKey marks, on the gin context, the terminal
// event type a buffered SSE-to-JSON conversion took its response from.
const openAICacheSimBufferedTerminalKey = "openai_cache_sim_buffered_terminal"

// markOpenAICacheSimBufferedTerminal records the terminal event type of a
// buffered SSE-to-JSON conversion before its body is rewritten: the inner
// response it keeps carries no type, and may carry no status either.
func markOpenAICacheSimBufferedTerminal(c *gin.Context, completed bool, terminalType string) {
	if c == nil {
		return
	}
	if completed {
		terminalType = "response.completed"
	}
	if strings.TrimSpace(terminalType) == "" {
		terminalType = "unknown"
	}
	c.Set(openAICacheSimBufferedTerminalKey, terminalType)
}

// openAICacheSimBufferedTerminalType is the terminal type to record: only a
// response actually taken out as one JSON carries it; when the SSE body is
// returned as is, frames without a type are not trusted as final.
func openAICacheSimBufferedTerminalType(extracted bool, terminalType string) string {
	if !extracted {
		return ""
	}
	return terminalType
}

func openAICacheSimBufferedTerminalFrom(c *gin.Context) string {
	if c == nil {
		return ""
	}
	return c.GetString(openAICacheSimBufferedTerminalKey)
}

// successTerminal judges a payload with what this request's transport knows.
func (r *openAICacheSimRequest) successTerminal(data []byte) bool {
	return openAICacheSimSuccessTerminal(data, r.sseFrame, r.sseEventType, r.bufferedTerminal)
}

// preserveOpenAICacheSimBoostZeroUpstream keeps the account's switch when an
// account update sends an openai_cache_simulation object without it (an
// editor that does not know the key); an explicit value still wins.
func preserveOpenAICacheSimBoostZeroUpstream(account *Account, normalized map[string]any) {
	if account == nil || normalized == nil {
		return
	}
	obj, ok := normalized[openAICacheSimulationKey].(map[string]any)
	if !ok {
		return
	}
	if _, provided := obj[openAICacheSimBoostZeroUpstreamKey]; provided {
		return
	}
	if account.OpenAICacheSimBoostZeroUpstream() {
		obj = maps.Clone(obj)
		obj[openAICacheSimBoostZeroUpstreamKey] = true
		normalized[openAICacheSimulationKey] = obj
	}
}

// openAICacheSimSelectedCached mirrors the cache-read field applyUsageAt reads
// from an OpenAI-shaped usage (0 when none exists).
func openAICacheSimSelectedCached(usage gjson.Result) int {
	for _, f := range []string{
		"input_tokens_details.cached_tokens",
		"prompt_tokens_details.cached_tokens",
		"cache_read_input_tokens",
		"cache_read_tokens",
		"cached_tokens",
	} {
		if v := usage.Get(f); v.Exists() {
			return int(v.Int())
		}
	}
	return 0
}

// openAICacheSimFrameHasReadConflict reports whether a payload's usages
// disagree: one reads differently in the rewrite and in billing, or two
// usages differ in total input, cache reads or cache writes. Such a frame
// must not take a request's first decision: the decision would be reused on
// a usage it was not made for, and billing may read another one.
func openAICacheSimFrameHasReadConflict(data []byte) bool {
	type key struct{ total, cached, creation int64 }
	var first *key
	for _, prefix := range openAICacheSimUsagePrefixes {
		usage := gjson.GetBytes(data, prefix)
		if !usage.IsObject() {
			continue
		}
		cached := openAICacheSimSelectedCached(usage)
		if cached != openAICacheReadTokensFromUsage(usage) {
			return true
		}
		total := usage.Get("input_tokens")
		if !total.Exists() {
			total = usage.Get("prompt_tokens")
		}
		k := key{total.Int(), int64(cached), int64(openAICacheCreationTokensFromUsage(usage))}
		if first == nil {
			first = &k
		} else if *first != k {
			return true
		}
	}
	return false
}

// applySSELineEvent is applySSELine with the frame's SSE event type, for
// upstreams that name the event only on its event: line.
func (r openAIResponseModelRewrite) applySSELineEvent(line, eventType string) string {
	if r.cacheSim != nil {
		r.cacheSim.sseFrame, r.cacheSim.sseEventType = true, strings.TrimSpace(eventType)
		defer func() { r.cacheSim.sseFrame, r.cacheSim.sseEventType = false, "" }()
	}
	return r.applySSELine(line)
}

// openAICacheSimUserUsageGate decides, for one OpenAI-shaped usage of a
// by-user request, whether the rewrite may decide on it and whether it may
// lift from zero. selected is the cache-read value the rewrite read.
//
// hold: leave the usage as it is (no decision, no Redis count).
func (r *openAICacheSimRequest) openAICacheSimUserUsageGate(usage gjson.Result, selected int, success bool) (hold, zeroOK bool) {
	if r == nil || r.user == nil {
		return false, false
	}
	billed := openAICacheReadTokensFromUsage(usage)
	if billed != selected {
		// The rewrite and billing disagree on the raw cache reads: changing
		// this usage could show the client something billing never saw.
		return true, false
	}
	if !r.state.Decided() && !success {
		return true, false
	}
	return false, success && r.boostZero && billed == 0
}
