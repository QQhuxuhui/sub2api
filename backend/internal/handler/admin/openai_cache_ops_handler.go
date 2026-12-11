package admin

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Operator cache page endpoints (service/openai_cache_ops.go). Saving uses
// PUT /admin/openai-cache/exit-sim.

func (h *OpenAICacheHandler) opsError(c *gin.Context, err error) {
	if errors.Is(err, service.ErrOpenAICacheOpsUnavailable) {
		response.Error(c, http.StatusNotImplemented, err.Error())
		return
	}
	response.ErrorFrom(c, err)
}

// OpsOverview GET /admin/openai-cache/ops?hours=24
func (h *OpenAICacheHandler) OpsOverview(c *gin.Context) {
	hours, _ := strconv.Atoi(c.Query("hours"))
	cfg, err := h.settingService.GetOpenAICacheExitSim(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out, err := h.statsService.OpsOverview(c.Request.Context(), cfg, hours)
	if err != nil {
		h.opsError(c, err)
		return
	}
	response.Success(c, out)
}

type openAICacheOpsEstimateRequest struct {
	service.OpenAICacheOpsDraft
	Hours int `json:"hours"`
}

// OpsEstimate POST /admin/openai-cache/ops/estimate (body: a group's draft).
func (h *OpenAICacheHandler) OpsEstimate(c *gin.Context) {
	var req openAICacheOpsEstimateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if req.GroupID <= 0 {
		response.BadRequest(c, "group_id is required")
		return
	}
	cfg, err := h.settingService.GetOpenAICacheExitSim(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out, err := h.statsService.OpsEstimate(c.Request.Context(), cfg, req.OpenAICacheOpsDraft, req.Hours)
	if err != nil {
		if errors.Is(err, service.ErrOpenAICacheOpsUnavailable) {
			h.opsError(c, err)
			return
		}
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, out)
}

// OpsHealth GET /admin/openai-cache/ops/health?group_id=4&hours=24
func (h *OpenAICacheHandler) OpsHealth(c *gin.Context) {
	groupID, err := strconv.ParseInt(c.Query("group_id"), 10, 64)
	if err != nil || groupID <= 0 {
		response.BadRequest(c, "group_id is required")
		return
	}
	hours, _ := strconv.Atoi(c.Query("hours"))
	out, err := h.statsService.OpsHealth(c.Request.Context(), groupID, hours)
	if err != nil {
		h.opsError(c, err)
		return
	}
	response.Success(c, out)
}
