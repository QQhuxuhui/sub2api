package admin

import (
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// IQShowcaseHandler manages the user-facing IQ showcase items.
type IQShowcaseHandler struct {
	svc *service.IQShowcaseService
}

func NewIQShowcaseHandler(svc *service.IQShowcaseService) *IQShowcaseHandler {
	return &IQShowcaseHandler{svc: svc}
}

// iqShowcaseAdminID is the administrator behind the request: keys the monitor
// creates belong to them.
func iqShowcaseAdminID(c *gin.Context) int64 {
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	return subject.UserID
}

// ListItems GET /api/v1/admin/iq-showcase/items
func (h *IQShowcaseHandler) ListItems(c *gin.Context) {
	items, err := h.svc.ListItems(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

// CreateItem POST /api/v1/admin/iq-showcase/items
func (h *IQShowcaseHandler) CreateItem(c *gin.Context) {
	var req service.IQShowcaseItemInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	item, err := h.svc.CreateItem(c.Request.Context(), iqShowcaseAdminID(c), &req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// UpdateItem PUT /api/v1/admin/iq-showcase/items/:id
func (h *IQShowcaseHandler) UpdateItem(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req service.IQShowcaseItemInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	item, err := h.svc.UpdateItem(c.Request.Context(), iqShowcaseAdminID(c), id, &req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// SetEnabled PUT /api/v1/admin/iq-showcase/items/:id/enabled {"enabled": bool}
// Switches an item without validating the rest, so a broken one can be stopped.
func (h *IQShowcaseHandler) SetEnabled(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		response.BadRequest(c, "Invalid request: enabled is required")
		return
	}
	item, err := h.svc.SetEnabled(c.Request.Context(), id, *req.Enabled)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// SetPublic PUT /api/v1/admin/iq-showcase/items/:id/public {"public": bool}
func (h *IQShowcaseHandler) SetPublic(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req struct {
		Public *bool `json:"public"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Public == nil {
		response.BadRequest(c, "Invalid request: public is required")
		return
	}
	item, err := h.svc.SetPublic(c.Request.Context(), id, *req.Public)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// RebindKey POST /api/v1/admin/iq-showcase/items/:id/rebind-key
func (h *IQShowcaseHandler) RebindKey(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	item, err := h.svc.RebindKey(c.Request.Context(), iqShowcaseAdminID(c), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// AdoptThreshold POST /api/v1/admin/iq-showcase/items/:id/adopt-threshold
func (h *IQShowcaseHandler) AdoptThreshold(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req service.IQShowcaseAdoptRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	item, err := h.svc.AdoptThreshold(c.Request.Context(), id, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// DeleteItem DELETE /api/v1/admin/iq-showcase/items/:id
func (h *IQShowcaseHandler) DeleteItem(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if err := h.svc.DeleteItem(c.Request.Context(), id); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"deleted": true})
}

// RunItem POST /api/v1/admin/iq-showcase/items/:id/run {"check": "svg"|"logic"}
// Without a body the drawing runs, as before there were two checks.
func (h *IQShowcaseHandler) RunItem(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req struct {
		Check string `json:"check"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if err := h.svc.RunNow(c.Request.Context(), id, req.Check); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"started": true})
}

// ListResults GET /api/v1/admin/iq-showcase/items/:id/results?success=&limit=
func (h *IQShowcaseHandler) ListResults(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var success *bool
	if raw := c.Query("success"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			response.BadRequest(c, "Invalid success")
			return
		}
		success = &v
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	results, err := h.svc.ListResults(c.Request.Context(), id, success, limit)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, results)
}

// ListKeyOptions GET /api/v1/admin/iq-showcase/key-options?group_id=
// Only masked keys: the existing group key list returns plaintext keys.
func (h *IQShowcaseHandler) ListKeyOptions(c *gin.Context) {
	groupID, _ := strconv.ParseInt(c.Query("group_id"), 10, 64)
	opts, err := h.svc.ListKeyOptions(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, opts)
}

// Overview GET /api/v1/admin/iq-showcase/overview
func (h *IQShowcaseHandler) Overview(c *gin.Context) {
	out, err := h.svc.Overview(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

// Cards GET /api/v1/admin/iq-showcase/cards?ids=1,2,3
func (h *IQShowcaseHandler) Cards(c *gin.Context) {
	ids, ok := parseIQShowcaseIDs(c.Query("ids"))
	if !ok {
		response.BadRequest(c, "Invalid ids")
		return
	}
	cards, err := h.svc.AdminCardSVGs(c.Request.Context(), ids)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"cards": cards})
}

func parseIQShowcaseIDs(raw string) ([]int64, bool) {
	var ids []int64
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

// ListRuns GET /api/v1/admin/iq-showcase/runs?item_id=&status=&page=&page_size=
func (h *IQShowcaseHandler) ListRuns(c *gin.Context) {
	itemID, _ := strconv.ParseInt(c.Query("item_id"), 10, 64)
	page, pageSize := response.ParsePagination(c)
	runs, total, err := h.svc.ListRuns(c.Request.Context(), service.IQShowcaseRunFilter{
		ItemID: itemID, Status: c.Query("status"), Page: page, PageSize: pageSize,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, runs, total, page, pageSize)
}

// ListAnswers GET /api/v1/admin/iq-showcase/runs/:id/answers
func (h *IQShowcaseHandler) ListAnswers(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	answers, err := h.svc.ListAnswers(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, answers)
}

// ListModels GET /api/v1/admin/iq-showcase/models?group_id=
func (h *IQShowcaseHandler) ListModels(c *gin.Context) {
	groupID, _ := strconv.ParseInt(c.Query("group_id"), 10, 64)
	out, err := h.svc.TopModels(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

// ListPrompts GET /api/v1/admin/iq-showcase/prompts
func (h *IQShowcaseHandler) ListPrompts(c *gin.Context) {
	out, err := h.svc.ListPrompts(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

// SavePrompt POST /api/v1/admin/iq-showcase/prompts
func (h *IQShowcaseHandler) SavePrompt(c *gin.Context) {
	var req struct {
		Prompt string `json:"prompt"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	out, err := h.svc.SavePrompt(c.Request.Context(), req.Prompt)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

// ResetPrompt POST /api/v1/admin/iq-showcase/prompts/reset
func (h *IQShowcaseHandler) ResetPrompt(c *gin.Context) {
	out, err := h.svc.ResetPrompt(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}
