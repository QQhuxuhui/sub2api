package admin

import (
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
	var cfg service.AnthropicSessionMergeConfig
	if err := c.ShouldBindJSON(&cfg); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	saved, err := h.sessionMergeService.UpdateConfig(c.Request.Context(), cfg)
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
