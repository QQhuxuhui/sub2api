package admin

import (
	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// AnthropicCacheFillHandler 管理端「换号规则」页的「缓存兜底」标签：按分组的缓存断点兜底开关。
type AnthropicCacheFillHandler struct {
	cacheFillService *service.AnthropicCacheFillService
}

// NewAnthropicCacheFillHandler 构造。
func NewAnthropicCacheFillHandler(cacheFillService *service.AnthropicCacheFillService) *AnthropicCacheFillHandler {
	return &AnthropicCacheFillHandler{cacheFillService: cacheFillService}
}

// Config GET /admin/anthropic-failover/cache-fill
func (h *AnthropicCacheFillHandler) Config(c *gin.Context) {
	cfg, err := h.cacheFillService.Config(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

// Update PUT /admin/anthropic-failover/cache-fill
func (h *AnthropicCacheFillHandler) Update(c *gin.Context) {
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
