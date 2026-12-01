package admin

import (
	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// CacheFillConfig GET /admin/anthropic-failover/cache-fill
func (h *AnthropicFailoverHandler) CacheFillConfig(c *gin.Context) {
	cfg, err := h.cacheFillService.Config(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

// UpdateCacheFillConfig PUT /admin/anthropic-failover/cache-fill
func (h *AnthropicFailoverHandler) UpdateCacheFillConfig(c *gin.Context) {
	var cfg service.AnthropicCacheFillConfig
	if err := c.ShouldBindJSON(&cfg); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	saved, err := h.cacheFillService.UpdateConfig(c.Request.Context(), cfg)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, saved)
}
