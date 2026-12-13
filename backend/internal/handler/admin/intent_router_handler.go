package admin

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// IntentRouterHandler manages per-group intent routing.
type IntentRouterHandler struct {
	router *service.IntentRouterService
}

func NewIntentRouterHandler(router *service.IntentRouterService) *IntentRouterHandler {
	return &IntentRouterHandler{router: router}
}

// RouterService exposes the service to the gateway route setup, which installs
// the classification middleware.
func (h *IntentRouterHandler) RouterService() *service.IntentRouterService {
	if h == nil {
		return nil
	}
	return h.router
}

// List returns every configured router.
// GET /api/v1/admin/intent-routers
func (h *IntentRouterHandler) List(c *gin.Context) {
	routers, err := h.router.ListRouters(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, routers)
}

// TargetKeys searches the API keys a rule may target.
// GET /api/v1/admin/intent-routers/target-keys?q=&platform=
func (h *IntentRouterHandler) TargetKeys(c *gin.Context) {
	keys, err := h.router.SearchRuleTargetKeys(c.Request.Context(), c.Query("q"), c.Query("platform"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, keys)
}

// Get returns the router of one group.
// GET /api/v1/admin/intent-routers/:group_id
func (h *IntentRouterHandler) Get(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	router, err := h.router.GetRouter(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, router)
}

// Save creates or replaces the router of one group.
// PUT /api/v1/admin/intent-routers/:group_id
func (h *IntentRouterHandler) Save(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	var req service.IntentRouterInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	router, err := h.router.SaveRouter(c.Request.Context(), groupID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, router)
}

// Delete removes the router of one group and forgets its conversations.
// DELETE /api/v1/admin/intent-routers/:group_id
func (h *IntentRouterHandler) Delete(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	if err := h.router.DeleteRouter(c.Request.Context(), groupID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"message": "deleted"})
}

type intentClassifyTestRequest struct {
	Text string `json:"text" binding:"required"`
}

// Test classifies a sample message with the group's saved router.
// POST /api/v1/admin/intent-routers/:group_id/test
func (h *IntentRouterHandler) Test(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	var req intentClassifyTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	result, err := h.router.TestClassify(c.Request.Context(), groupID, req.Text)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

// ClearCache forgets remembered conversations. group_id=0 clears every group.
// POST /api/v1/admin/intent-routers/:group_id/clear-cache
func (h *IntentRouterHandler) ClearCache(c *gin.Context) {
	groupID, err := strconv.ParseInt(c.Param("group_id"), 10, 64)
	if err != nil || groupID < 0 {
		response.BadRequest(c, "Invalid group ID")
		return
	}
	removed, err := h.router.ClearCache(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"removed": removed})
}

// Events returns the recent routing log, newest first.
// GET /api/v1/admin/intent-routers/events
func (h *IntentRouterHandler) Events(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	events, err := h.router.RecentEvents(c.Request.Context(), limit)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, events)
}

func intentRouteHitQueryFrom(c *gin.Context) service.IntentRouteHitQuery {
	atoi := func(key string) int { n, _ := strconv.Atoi(c.Query(key)); return n }
	atoi64 := func(key string) int64 { n, _ := strconv.ParseInt(c.Query(key), 10, 64); return n }
	return service.IntentRouteHitQuery{
		GroupID:  atoi64("group_id"),
		UserID:   atoi64("user_id"),
		Keyword:  c.Query("keyword"),
		Hours:    atoi("hours"),
		Page:     atoi("page"),
		PageSize: atoi("page_size"),
	}
}

// Hits lists keyword hits, newest first, with the usage of each request.
// GET /api/v1/admin/intent-routers/hits
func (h *IntentRouterHandler) Hits(c *gin.Context) {
	q := intentRouteHitQueryFrom(c)
	hits, total, err := h.router.ListHits(c.Request.Context(), q)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": hits, "total": total})
}

// HitStats sums keyword hits per keyword.
// GET /api/v1/admin/intent-routers/hits/stats
func (h *IntentRouterHandler) HitStats(c *gin.Context) {
	stats, err := h.router.KeywordHitStats(c.Request.Context(), intentRouteHitQueryFrom(c))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, stats)
}

// JevStatus reports whether Jev is answering for the group, its daily usage
// and the estimated balance.
// GET /api/v1/admin/intent-routers/:group_id/jev-status
func (h *IntentRouterHandler) JevStatus(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	status, err := h.router.JevStatus(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

// GetMonitorAnswer returns the group's setting for answering channel-monitor
// challenges by program.
// GET /api/v1/admin/intent-routers/:group_id/monitor-answer
func (h *IntentRouterHandler) GetMonitorAnswer(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	view, err := h.router.GetMonitorProbeAnswer(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, view)
}

// SaveMonitorAnswer stores the group's setting; it takes effect at once.
// PUT /api/v1/admin/intent-routers/:group_id/monitor-answer
func (h *IntentRouterHandler) SaveMonitorAnswer(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	var req domain.MonitorProbeAnswerConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	view, err := h.router.SaveMonitorProbeAnswer(c.Request.Context(), groupID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, view)
}

// MonitorAnswerStatus returns the daily counts and latest answered challenges.
// GET /api/v1/admin/intent-routers/:group_id/monitor-answer/status
func (h *IntentRouterHandler) MonitorAnswerStatus(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	status, err := h.router.MonitorProbeAnswerStatus(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

// GetStreamPrelude returns the group's setting for the early first event of
// OpenAI streams.
// GET /api/v1/admin/intent-routers/:group_id/stream-prelude
func (h *IntentRouterHandler) GetStreamPrelude(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	view, err := h.router.GetOpenAIStreamPrelude(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, view)
}

// SaveStreamPrelude stores the group's setting; it takes effect at once.
// PUT /api/v1/admin/intent-routers/:group_id/stream-prelude
func (h *IntentRouterHandler) SaveStreamPrelude(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	var req domain.OpenAIStreamPreludeConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	view, err := h.router.SaveOpenAIStreamPrelude(c.Request.Context(), groupID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, view)
}

// StreamPreludeStatus returns the daily counts and latest requests that got an
// early event.
// GET /api/v1/admin/intent-routers/:group_id/stream-prelude/status
func (h *IntentRouterHandler) StreamPreludeStatus(c *gin.Context) {
	groupID, ok := parseIDParam(c, "group_id")
	if !ok {
		return
	}
	status, err := h.router.OpenAIStreamPreludeStatus(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

// Templates lists message templates queued for, or given, an admin judgement.
// GET /api/v1/admin/intent-routers/templates
func (h *IntentRouterHandler) Templates(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	pageSize, _ := strconv.Atoi(c.Query("page_size"))
	items, total, err := h.router.ListTemplates(c.Request.Context(), service.IntentRouteTemplateQuery{
		Status: c.Query("status"), Reason: c.Query("reason"), Search: c.Query("q"), Page: page, PageSize: pageSize,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": items, "total": total})
}

type intentTemplateDecisionRequest struct {
	Status   string `json:"status" binding:"required"`
	Revision *int64 `json:"revision" binding:"required"`
}

// DecideTemplate judges a template for every group.
// PUT /api/v1/admin/intent-routers/templates/:key/decision
func (h *IntentRouterHandler) DecideTemplate(c *gin.Context) {
	var req intentTemplateDecisionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	var adminID int64
	if sub, ok := middleware.GetAuthSubjectFromContext(c); ok {
		adminID = sub.UserID
	}
	t, err := h.router.DecideTemplate(c.Request.Context(), c.Param("key"), req.Status, *req.Revision, adminID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, t)
}

// RevokeTemplate returns a judged template to the queue.
// DELETE /api/v1/admin/intent-routers/templates/:key/decision?revision=
func (h *IntentRouterHandler) RevokeTemplate(c *gin.Context) {
	revision, err := strconv.ParseInt(c.Query("revision"), 10, 64)
	if err != nil {
		response.BadRequest(c, "revision is required")
		return
	}
	t, err := h.router.RevokeTemplate(c.Request.Context(), c.Param("key"), revision)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, t)
}

// AllowPrefixes lists the global allow prefixes: messages starting with one
// are never intent-routed.
// GET /api/v1/admin/intent-routers/allow-prefixes
func (h *IntentRouterHandler) AllowPrefixes(c *gin.Context) {
	items, err := h.router.ListAllowPrefixes(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": items, "limit": h.router.IntentAllowPrefixLimit()})
}

type intentAllowPrefixCreateRequest struct {
	Prefix string `json:"prefix" binding:"required"`
}

// CreateAllowPrefix adds an allow prefix.
// POST /api/v1/admin/intent-routers/allow-prefixes
func (h *IntentRouterHandler) CreateAllowPrefix(c *gin.Context) {
	var req intentAllowPrefixCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	item, err := h.router.CreateAllowPrefix(c.Request.Context(), req.Prefix)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

type intentAllowPrefixEnabledRequest struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

// SetAllowPrefixEnabled switches an allow prefix on or off.
// PUT /api/v1/admin/intent-routers/allow-prefixes/:id
func (h *IntentRouterHandler) SetAllowPrefixEnabled(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid prefix ID")
		return
	}
	var req intentAllowPrefixEnabledRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	item, err := h.router.SetAllowPrefixEnabled(c.Request.Context(), id, *req.Enabled)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

// DeleteAllowPrefix removes an allow prefix.
// DELETE /api/v1/admin/intent-routers/allow-prefixes/:id
func (h *IntentRouterHandler) DeleteAllowPrefix(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid prefix ID")
		return
	}
	if err := h.router.DeleteAllowPrefix(c.Request.Context(), id); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"deleted": true})
}
