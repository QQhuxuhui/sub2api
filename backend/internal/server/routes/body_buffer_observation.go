package routes

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// 请求体缓冲观测的入口层：给请求挂观测对象、在请求结束时结算，以及管理端路由。
// 观测关闭时包裹层直接调用原中间件，请求链与未接入观测时完全一致。

// startBodyBufferObservation 启动观测服务并把请求体预算的只读取值交给它。
func startBodyBufferObservation(obs *service.BodyBufferObservationService, budget *pkghttputil.BodyMemoryBudget) {
	if obs == nil {
		return
	}
	obs.Start(budget.Usage)
}

// wrapBodyLimitWithObservation 在请求体上限中间件外面包一层观测。inner 内部会
// c.Next()，所以这里的 defer 在整条下游链返回之后执行。
func wrapBodyLimitWithObservation(obs *service.BodyBufferObservationService, inner gin.HandlerFunc) gin.HandlerFunc {
	if obs == nil {
		return inner
	}
	return func(c *gin.Context) {
		enabled, gen := obs.Enabled()
		if !enabled || c.Request == nil {
			inner(c)
			return
		}
		req := bodyobs.NewRequest(obs.Aggregator(), gen)
		c.Request = c.Request.WithContext(bodyobs.WithRequest(c.Request.Context(), req))
		// 下游可能替换 c.Request（带新的 context），结算要用的取消状态以入口时的
		// context 为准：它随客户端断开或服务端超时而取消。
		entryCtx := c.Request.Context()
		// 只为记下「向客户端写响应失败」而包一层写入器，写入本身原样透传。
		original := c.Writer
		c.Writer = &bodyBufferResponseWriter{ResponseWriter: original, req: req}
		defer func() {
			c.Writer = original
			req.Settle(bodyBufferSettlement(c, entryCtx.Err() != nil))
		}()
		inner(c)
	}
}

// bodyBufferResponseWriter 原样透传所有写入，只在写失败时通知观测对象。
type bodyBufferResponseWriter struct {
	gin.ResponseWriter
	req *bodyobs.Request
}

// Unwrap 让 http.ResponseController 能找到底层写入器（与其他包装写入器一致）。
func (w *bodyBufferResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *bodyBufferResponseWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if err != nil {
		w.req.NoteClientWriteFailed()
	}
	return n, err
}

func (w *bodyBufferResponseWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	if err != nil {
		w.req.NoteClientWriteFailed()
	}
	return n, err
}

func bodyBufferSettlement(c *gin.Context, contextCanceled bool) bodyobs.Settlement {
	method := c.Request.Method
	fullPath := c.FullPath()
	family, retryCovered := classifyBodyBufferEntrance(method, fullPath, isBodyBufferWebSocketHandshake(c.Request))
	entrance := "unmatched"
	if fullPath != "" {
		entrance = method + " " + fullPath
	}
	var groupID int64
	if apiKey, ok := middleware.GetAPIKeyFromContext(c); ok && apiKey != nil && apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	return bodyobs.Settlement{
		GroupID:         groupID,
		Entrance:        entrance,
		Family:          family,
		RetryCovered:    retryCovered,
		ZeroBody:        family == bodyobs.FamilyWS,
		ContextCanceled: contextCanceled,
	}
}

func isBodyBufferWebSocketHandshake(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	if strings.ToLower(strings.TrimSpace(r.Header.Get("Upgrade"))) != "websocket" {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

// classifyBodyBufferEntrance 只按方法、路由模板与是否为 WebSocket 握手归类，
// 与最终上游平台无关。
//
//   - ws：握手的 GET。
//   - google：Gemini / Antigravity 原生入口。
//   - http_body：其余全部非 GET/HEAD/OPTIONS 的路由，即可能经预算读取正文的入口
//     （G1 的入站范围）。不维护白名单，新增路由自动归入。
//   - other：其余。
//
// retryCovered 标出参与重试统计的入口：Responses、Chat Completions、Messages、
// Images 的 POST 路由及其别名。
func classifyBodyBufferEntrance(method, fullPath string, webSocketHandshake bool) (family bodyobs.Family, retryCovered bool) {
	if method == http.MethodGet && webSocketHandshake {
		return bodyobs.FamilyWS, false
	}
	if strings.HasPrefix(fullPath, "/v1beta") || strings.HasPrefix(fullPath, "/antigravity") || middleware.IsGeminiInteractionsV1Path(fullPath) {
		return bodyobs.FamilyGoogle, false
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return bodyobs.FamilyOther, false
	}
	if method != http.MethodPost {
		return bodyobs.FamilyHTTPBody, false
	}
	for _, suffix := range service.BodyBufferRetryRoutes {
		if strings.HasSuffix(fullPath, suffix) {
			return bodyobs.FamilyHTTPBody, true
		}
	}
	return bodyobs.FamilyHTTPBody, false
}

// registerBodyBufferRoutes 注册「请求体缓冲」页面的管理端接口。
func registerBodyBufferRoutes(adminGroup *gin.RouterGroup, h *handler.Handlers) {
	bodyBuffer := admin.NewBodyBufferHandler(h.BodyBufferObservation)
	group := adminGroup.Group("/body-buffer")
	{
		group.GET("/metrics", bodyBuffer.GetMetrics)
		group.GET("/groups", bodyBuffer.GetGroups)
		group.GET("/settings", bodyBuffer.GetSettings)
		group.PUT("/settings", bodyBuffer.UpdateSettings)

		spill := admin.NewBodySpillHandler(h.RequestBodySpill.Control())
		group.GET("/spill", spill.GetStatus)
		group.PUT("/spill", spill.UpdateSettings)
		group.POST("/spill/reset-breaker", spill.ResetBreaker)
	}
}
