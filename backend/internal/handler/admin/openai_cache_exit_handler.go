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
	// A client that does not send the operator fields (groups, overrides,
	// upstream_floor) keeps the stored ones; each is checked on its own.
	if req.Groups == nil || req.Overrides == nil || req.UpstreamFloor == nil {
		current, err := h.settingService.GetOpenAICacheExitSim(c.Request.Context())
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if req.Groups == nil {
			req.Groups = current.Groups
		}
		if req.Overrides == nil {
			req.Overrides = current.Overrides
		}
		if req.UpstreamFloor == nil {
			req.UpstreamFloor = current.UpstreamFloor
		}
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
