package admin

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// BodyBufferHandler 提供「请求体缓冲」页面的接口：观测序列与采集开关。
type BodyBufferHandler struct {
	observation *service.BodyBufferObservationService
}

// NewBodyBufferHandler 建立处理器；observation 为 nil 时接口返回不可用。
func NewBodyBufferHandler(observation *service.BodyBufferObservationService) *BodyBufferHandler {
	return &BodyBufferHandler{observation: observation}
}

// GetMetrics GET /admin/body-buffer/metrics?start_time&end_time&group_id&family
func (h *BodyBufferHandler) GetMetrics(c *gin.Context) {
	if h.observation == nil {
		response.Error(c, 503, "Request body buffer observation is not available")
		return
	}
	start, err := time.Parse(time.RFC3339, strings.TrimSpace(c.Query("start_time")))
	if err != nil {
		response.BadRequest(c, "Invalid start_time")
		return
	}
	end, err := time.Parse(time.RFC3339, strings.TrimSpace(c.Query("end_time")))
	if err != nil {
		response.BadRequest(c, "Invalid end_time")
		return
	}
	query := service.BodyBufferMetricsQuery{Start: start, End: end, Family: strings.TrimSpace(c.Query("family"))}
	if raw := strings.TrimSpace(c.Query("group_id")); raw != "" {
		groupID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || groupID < 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		query.GroupID = &groupID
	}
	metrics, err := h.observation.Metrics(c.Request.Context(), query)
	switch {
	case errors.Is(err, service.ErrBodyBufferInvalidRange):
		response.BadRequest(c, "Invalid time range")
	case errors.Is(err, service.ErrBodyBufferInvalidFamily):
		response.BadRequest(c, "Invalid family")
	case err != nil:
		response.ErrorFrom(c, err)
	default:
		response.Success(c, metrics)
	}
}

// GetGroups GET /admin/body-buffer/groups?start_time&end_time
func (h *BodyBufferHandler) GetGroups(c *gin.Context) {
	if h.observation == nil {
		response.Error(c, 503, "Request body buffer observation is not available")
		return
	}
	start, err := time.Parse(time.RFC3339, strings.TrimSpace(c.Query("start_time")))
	if err != nil {
		response.BadRequest(c, "Invalid start_time")
		return
	}
	end, err := time.Parse(time.RFC3339, strings.TrimSpace(c.Query("end_time")))
	if err != nil {
		response.BadRequest(c, "Invalid end_time")
		return
	}
	groups, err := h.observation.Groups(c.Request.Context(), start, end)
	switch {
	case errors.Is(err, service.ErrBodyBufferInvalidRange):
		response.BadRequest(c, "Invalid time range")
	case err != nil:
		response.ErrorFrom(c, err)
	default:
		response.Success(c, groups)
	}
}

// GetSettings GET /admin/body-buffer/settings
func (h *BodyBufferHandler) GetSettings(c *gin.Context) {
	enabled, _ := h.observation.Enabled()
	response.Success(c, gin.H{"enabled": enabled})
}

type bodyBufferSettingsRequest struct {
	Enabled *bool `json:"enabled"`
}

// UpdateSettings PUT /admin/body-buffer/settings (body: {"enabled": bool})
func (h *BodyBufferHandler) UpdateSettings(c *gin.Context) {
	var req bodyBufferSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if req.Enabled == nil {
		response.BadRequest(c, "enabled is required")
		return
	}
	if h.observation == nil {
		response.Error(c, 503, "Request body buffer observation is not available")
		return
	}
	if err := h.observation.SetEnabled(c.Request.Context(), *req.Enabled); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	enabled, _ := h.observation.Enabled()
	response.Success(c, gin.H{"enabled": enabled})
}
