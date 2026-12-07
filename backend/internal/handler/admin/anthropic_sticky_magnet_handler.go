package admin

import (
	"io"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// StickyMagnetConfig GET /admin/anthropic-failover/sticky-magnet
func (h *AnthropicFailoverHandler) StickyMagnetConfig(c *gin.Context) {
	if h.stickyMagnetService == nil {
		response.Success(c, service.AnthropicStickyMagnetConfig{Groups: []service.AnthropicStickyMagnetGroupRule{}})
		return
	}
	cfg, err := h.stickyMagnetService.Config(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

// UpdateStickyMagnetConfig PUT /admin/anthropic-failover/sticky-magnet
func (h *AnthropicFailoverHandler) UpdateStickyMagnetConfig(c *gin.Context) {
	if h.stickyMagnetService == nil {
		response.InternalError(c, "sticky magnet service unavailable")
		return
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	cfg, err := service.DecodeAnthropicStickyMagnetConfig(raw)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	saved, err := h.stickyMagnetService.UpdateConfig(c.Request.Context(), cfg)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, saved)
}
