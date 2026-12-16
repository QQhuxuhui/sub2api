package admin

import (
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// DashboardUserRollupRecomputeRequest 是用户小时汇总重算请求，时间为 RFC3339，区间左闭右开。
type DashboardUserRollupRecomputeRequest struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// RecomputeUserUsageRollups 把 [start, end) 内已发布的小时记脏，由后台作业重算。
// POST /api/v1/admin/dashboard/aggregation/user-rollup/recompute
func (h *DashboardHandler) RecomputeUserUsageRollups(c *gin.Context) {
	if h.aggregationService == nil {
		response.InternalError(c, "Aggregation service not available")
		return
	}
	var req DashboardUserRollupRecomputeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}
	start, err := time.Parse(time.RFC3339, req.Start)
	if err != nil {
		response.BadRequest(c, "Invalid start time")
		return
	}
	end, err := time.Parse(time.RFC3339, req.End)
	if err != nil {
		response.BadRequest(c, "Invalid end time")
		return
	}
	if !end.After(start) {
		response.BadRequest(c, "Invalid time range")
		return
	}
	marked, err := h.aggregationService.TriggerUserUsageRollupRecompute(c.Request.Context(), start, end)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDashboardBackfillTooLarge):
			response.BadRequest(c, "Recompute range too large")
		case errors.Is(err, service.ErrUserUsageRollupUnavailable):
			response.InternalError(c, "User usage rollup not available")
		default:
			response.InternalError(c, "Failed to mark user usage rollup for recompute")
		}
		return
	}
	response.Success(c, gin.H{"status": "accepted", "marked_hours": marked})
}

// GetUserUsageRollupStatus 返回用户小时汇总的水位与回填进度。
// GET /api/v1/admin/dashboard/aggregation/user-rollup/status
func (h *DashboardHandler) GetUserUsageRollupStatus(c *gin.Context) {
	if h.aggregationService == nil {
		response.InternalError(c, "Aggregation service not available")
		return
	}
	status, err := h.aggregationService.GetUserUsageRollupStatus(c.Request.Context())
	if err != nil {
		if errors.Is(err, service.ErrUserUsageRollupUnavailable) {
			response.InternalError(c, "User usage rollup not available")
			return
		}
		response.InternalError(c, "Failed to read user usage rollup status")
		return
	}
	response.Success(c, status)
}
