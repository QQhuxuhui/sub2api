package admin

import (
	"errors"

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
	// upstream_floor) keeps the stored ones; each is checked on its own, and
	// the stored value is read under the save lock.
	saved, err := h.settingService.MergeOpenAICacheExitSim(c.Request.Context(), req)
	if errors.Is(err, service.ErrOpenAICacheExitSimInvalid) {
		response.BadRequest(c, err.Error())
		return
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"config": saved})
}
