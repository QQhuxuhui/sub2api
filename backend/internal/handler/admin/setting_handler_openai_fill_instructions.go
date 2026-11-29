package admin

import (
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"

	"github.com/gin-gonic/gin"
)

// gptniubi 二开：空 instructions 补点开关（见 service/openai_fill_instructions.go）。

// OpenAIFillInstructionsSettings 开启补点的分组 ID 列表。
type OpenAIFillInstructionsSettings struct {
	GroupIDs []int64 `json:"group_ids"`
}

// GetOpenAIFillInstructionsSettings
// GET /api/v1/admin/settings/openai-fill-instructions
func (h *SettingHandler) GetOpenAIFillInstructionsSettings(c *gin.Context) {
	ids, err := h.settingService.GetOpenAIFillInstructionsGroupIDs(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, OpenAIFillInstructionsSettings{GroupIDs: ids})
}

// UpdateOpenAIFillInstructionsSettings
// PUT /api/v1/admin/settings/openai-fill-instructions
func (h *SettingHandler) UpdateOpenAIFillInstructionsSettings(c *gin.Context) {
	var req struct {
		GroupIDs *[]int64 `json:"group_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if req.GroupIDs == nil {
		response.BadRequest(c, "Invalid request: group_ids is required")
		return
	}
	ctx := c.Request.Context()
	previous, _ := h.settingService.GetOpenAIFillInstructionsGroupIDs(ctx)
	saved, err := h.settingService.SetOpenAIFillInstructionsGroupIDs(ctx, *req.GroupIDs)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	slog.Info("openai_fill_instructions_groups_updated", "before", previous, "after", saved)
	response.Success(c, OpenAIFillInstructionsSettings{GroupIDs: saved})
}
