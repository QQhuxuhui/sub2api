package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Exit cache simulation endpoints of the 「上游缓存」page
// (service/openai_cache_exit_sim.go).

// GetExitSimulation GET /admin/openai-cache/exit-sim
func (h *OpenAICacheHandler) GetExitSimulation(c *gin.Context) {
	cfg, err := h.settingService.GetOpenAICacheExitSim(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"config": cfg})
}

// UpdateExitSimulation PUT /admin/openai-cache/exit-sim (body: the full
// configuration).
func (h *OpenAICacheHandler) UpdateExitSimulation(c *gin.Context) {
	var req service.OpenAICacheExitSimConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if err := req.Validate(); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	saved, err := h.settingService.SetOpenAICacheExitSim(c.Request.Context(), req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"config": saved})
}
