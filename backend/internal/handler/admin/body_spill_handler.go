package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// BodySpillHandler 提供请求体落盘的运营接口：查看状态、开关与灰度分组、恢复熔断。
type BodySpillHandler struct {
	control *service.RequestBodySpillControl
}

// NewBodySpillHandler 建立处理器；control 为 nil 时查询返回全关的状态，修改返回
// 不可用。
func NewBodySpillHandler(control *service.RequestBodySpillControl) *BodySpillHandler {
	return &BodySpillHandler{control: control}
}

// GetStatus GET /admin/body-buffer/spill
func (h *BodySpillHandler) GetStatus(c *gin.Context) {
	response.Success(c, h.control.Status())
}

type bodySpillSettingsRequest struct {
	Enabled  *bool    `json:"enabled"`
	GroupIDs *[]int64 `json:"group_ids"`
}

// UpdateSettings PUT /admin/body-buffer/spill (body: {"enabled": bool, "group_ids": [int]})
func (h *BodySpillHandler) UpdateSettings(c *gin.Context) {
	var req bodySpillSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if req.Enabled == nil || req.GroupIDs == nil {
		response.BadRequest(c, "enabled and group_ids are required")
		return
	}
	for _, id := range *req.GroupIDs {
		if id <= 0 {
			response.BadRequest(c, "group_ids must be positive integers")
			return
		}
	}
	if h.control == nil {
		response.Error(c, 503, "Request body spill is not available")
		return
	}
	if err := h.control.UpdateSettings(c.Request.Context(), service.BodySpillSettings{Enabled: *req.Enabled, GroupIDs: *req.GroupIDs}); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.control.Status())
}

// ResetBreaker POST /admin/body-buffer/spill/reset-breaker
func (h *BodySpillHandler) ResetBreaker(c *gin.Context) {
	if h.control == nil {
		response.Error(c, 503, "Request body spill is not available")
		return
	}
	h.control.ResetBreaker()
	response.Success(c, h.control.Status())
}
