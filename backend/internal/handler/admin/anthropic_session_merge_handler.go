package admin

import (
	"encoding/json"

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
	dec := json.NewDecoder(c.Request.Body)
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
