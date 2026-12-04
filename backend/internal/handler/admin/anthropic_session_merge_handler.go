package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// SessionMergeConfig GET /admin/anthropic-failover/session-merge
func (h *AnthropicFailoverHandler) SessionMergeConfig(c *gin.Context) {
	cfg, err := h.sessionMergeService.Config(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

// UpdateSessionMergeConfig PUT /admin/anthropic-failover/session-merge
func (h *AnthropicFailoverHandler) UpdateSessionMergeConfig(c *gin.Context) {
	// Strict decoding: a misspelled filter field (api_key_id for
	// api_key_ids) would otherwise be dropped and leave the filter empty,
	// which means "no restriction" and widens the rollout.
	var body struct {
		Groups           *[]service.AnthropicSessionMergeGroupRule `json:"groups"`
		ExpectedConfigID string                                    `json:"expected_config_id"`
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, sessionMergeMaxConfigBody+1))
	if err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if len(raw) > sessionMergeMaxConfigBody {
		response.BadRequest(c, "Invalid request: body too large")
		return
	}
	// A repeated field keeps only its last value when decoded, so
	// "api_key_ids":[478] followed by "api_key_ids":[] would silently drop
	// the filter. Refuse any repeated member name (case-folded, as
	// encoding/json matches field names case-insensitively).
	if err := sessionMergeRejectDuplicateKeys(raw); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if dec.More() {
		response.BadRequest(c, "Invalid request: trailing data")
		return
	}
	// groups is required: a missing or null list would clear every rule.
	// {"groups":[]} stays the explicit way to clear.
	if body.Groups == nil {
		response.BadRequest(c, "Invalid request: groups is required")
		return
	}
	cfg := service.AnthropicSessionMergeConfig{Groups: *body.Groups}
	saved, err := h.sessionMergeService.UpdateConfig(c.Request.Context(), cfg, body.ExpectedConfigID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, saved)
}

// SessionMergeStats GET /admin/anthropic-failover/session-merge/stats
// Counters are per process: the response names the instance that served it.
func (h *AnthropicFailoverHandler) SessionMergeStats(c *gin.Context) {
	response.Success(c, h.sessionMergeService.Stats(c.Request.Context()))
}

// sessionMergeMaxConfigBody bounds the config PUT body (200 groups with full
// filter lists fit well within it).
const sessionMergeMaxConfigBody = 4 << 20

var (
	sessionMergeTopKeys = map[string]struct{}{"groups": {}, "expected_config_id": {}}
	// Must list every json tag of service.AnthropicSessionMergeGroupRule
	// (TestSessionMergeRuleKeysMatchStruct keeps them in step).
	sessionMergeRuleKeys = map[string]struct{}{
		"group_id": {}, "mode": {}, "user_ids": {}, "api_key_ids": {},
		"ua_prefixes": {}, "window_minutes": {}, "buckets": {},
	}
)

// sessionMergeRejectDuplicateKeys checks the config PUT body before it is
// decoded: every member name must be exactly one of the documented field
// names (no case or Unicode folding, which encoding/json would apply when
// binding), and appear at most once per object. Otherwise a second spelling
// of api_key_ids could bind to the same field and replace the key filter.
func sessionMergeRejectDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	type frame struct {
		object  bool
		allowed map[string]struct{}
		keys    map[string]struct{}
		wantKey bool
		lastKey string
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				var allowed map[string]struct{}
				switch {
				case top == nil:
					allowed = sessionMergeTopKeys
				case !top.object && len(stack) == 2 && stack[0].lastKey == "groups":
					allowed = sessionMergeRuleKeys
				default:
					return errors.New("unexpected nested object")
				}
				if top != nil && top.object {
					top.wantKey = true
				}
				stack = append(stack, &frame{object: true, allowed: allowed, keys: map[string]struct{}{}, wantKey: true})
			case '[':
				if top != nil && top.object {
					top.wantKey = true
				}
				stack = append(stack, &frame{})
			case '}', ']':
				stack = stack[:len(stack)-1]
			}
		case string:
			if top != nil && top.object && top.wantKey {
				if _, ok := top.allowed[v]; !ok {
					return fmt.Errorf("unknown field %q", v)
				}
				if _, dup := top.keys[v]; dup {
					return fmt.Errorf("duplicate field %q", v)
				}
				top.keys[v] = struct{}{}
				top.lastKey = v
				top.wantKey = false
				continue
			}
			if top != nil && top.object {
				top.wantKey = true
			}
		default:
			if top != nil && top.object {
				top.wantKey = true
			}
		}
	}
}
