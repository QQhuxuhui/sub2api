//go:build unit

package routes

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type bodyBufferRouteSettings struct {
	service.SettingRepository
}

func (bodyBufferRouteSettings) GetValue(context.Context, string) (string, error) {
	return "", service.ErrSettingNotFound
}

func (bodyBufferRouteSettings) Set(context.Context, string, string) error { return nil }

func newBodyBufferRouteObservation() *service.BodyBufferObservationService {
	return service.NewBodyBufferObservationService(nil, bodyBufferRouteSettings{})
}

// bodyBufferTestEngine 搭一条最小的网关链：观测包裹层 → 请求体上限与预算 →
// 鉴权桩（分组 4）→ handler。
func bodyBufferTestEngine(obs *service.BodyBufferObservationService, budgetBytes int64, register func(group *gin.RouterGroup)) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	budget := pkghttputil.NewBodyMemoryBudget(budgetBytes)
	group := engine.Group("/")
	group.Use(wrapBodyLimitWithObservation(obs, middleware.RequestBodyLimit(64<<20, budget)))
	group.Use(func(c *gin.Context) {
		groupID := int64(4)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{GroupID: &groupID})
		c.Next()
	})
	register(group)
	return engine
}

func readBodyHandler(c *gin.Context) {
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if middleware.RejectRequestBodyReadError(c, "test", err) {
			return
		}
		c.String(http.StatusBadRequest, "bad body")
		return
	}
	c.String(http.StatusOK, "%d", len(body))
}

func sealBodyBufferSnapshot(t *testing.T, obs *service.BodyBufferObservationService) bodyobs.Snapshot {
	t.Helper()
	var merged bodyobs.Snapshot
	for _, snap := range obs.Aggregator().Seal(true) {
		merged.Totals = append(merged.Totals, snap.Totals...)
		merged.Groups = append(merged.Groups, snap.Groups...)
		merged.Entrances = append(merged.Entrances, snap.Entrances...)
		merged.RetryTotal.Add(snap.RetryTotal)
	}
	return merged
}

func serve(engine *gin.Engine, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func TestBodyBufferWrapSettlesRequest(t *testing.T) {
	obs := newBodyBufferRouteObservation()
	engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) {
		g.POST("/v1/responses", readBodyHandler)
		g.GET("/v1/models", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	})

	body := bytes.Repeat([]byte("a"), 2<<20)
	w := serve(engine, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, http.StatusOK, serve(engine, httptest.NewRequest(http.MethodGet, "/v1/models", nil)).Code)
	require.Equal(t, http.StatusNotFound, serve(engine, httptest.NewRequest(http.MethodPost, "/nope", strings.NewReader("x"))).Code)

	snap := sealBodyBufferSnapshot(t, obs)
	require.ElementsMatch(t, []bodyobs.EntranceEntry{
		{Group: 4, Entrance: "POST /v1/responses", Size: "le_5m", Cell: bodyobs.Cell{Requests: 1, Bytes: 2 << 20}},
		{Group: 4, Entrance: "GET /v1/models", Size: "unknown", Cell: bodyobs.Cell{Requests: 1}},
	}, snap.Entrances)
	require.ElementsMatch(t, []bodyobs.TotalEntry{
		{Family: "http_body", Size: "le_5m", Cell: bodyobs.Cell{Requests: 1, Bytes: 2 << 20}},
		{Family: "other", Size: "unknown", Cell: bodyobs.Cell{Requests: 1}},
	}, snap.Totals)
}

func TestBodyBufferWrapDisabledLeavesChainUntouched(t *testing.T) {
	inner := func(c *gin.Context) { c.Next() }
	require.Equal(t,
		reflectFuncPointer(gin.HandlerFunc(inner)),
		reflectFuncPointer(wrapBodyLimitWithObservation(nil, inner)),
		"没有观测服务时直接返回原中间件")

	obs := newBodyBufferRouteObservation()
	var sawObservation []bool
	handler := func(c *gin.Context) {
		sawObservation = append(sawObservation, bodyobs.FromContext(c.Request.Context()) != nil)
		readBodyHandler(c)
	}
	engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) { g.POST("/v1/responses", handler) })
	post := func() *httptest.ResponseRecorder {
		return serve(engine, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("hello")))
	}

	on := post()
	obs.Aggregator().SetEnabled(false)
	off := post()

	require.Equal(t, []bool{true, false}, sawObservation, "关闭时不建观测对象")
	require.Equal(t, on.Code, off.Code)
	require.Equal(t, on.Body.String(), off.Body.String())
	require.Equal(t, on.Header(), off.Header())

	obs.Aggregator().SetEnabled(true)
	snap := sealBodyBufferSnapshot(t, obs)
	var total int64
	for _, e := range snap.Totals {
		total += e.Requests
	}
	require.Equal(t, int64(1), total, "关闭期间的请求不计")
}

func TestBodyBufferWrapBudgetRejectAndCancel(t *testing.T) {
	const sixMiB = 6 << 20
	t.Run("读完后拼接预留被拒：已知大小，原因 ingress", func(t *testing.T) {
		obs := newBodyBufferRouteObservation()
		engine := bodyBufferTestEngine(obs, 9<<20, func(g *gin.RouterGroup) { g.POST("/v1/embeddings", readBodyHandler) })
		w := serve(engine, httptest.NewRequest(http.MethodPost, "/v1/embeddings", bytes.NewReader(bytes.Repeat([]byte("a"), sixMiB))))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Contains(t, w.Body.String(), "buffering capacity")
		snap := sealBodyBufferSnapshot(t, obs)
		require.Equal(t, []bodyobs.TotalEntry{
			{Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 1, Bytes: sixMiB, RejectIngress: 1}},
		}, snap.Totals)
	})

	t.Run("读到一半预算耗尽：未知大小", func(t *testing.T) {
		obs := newBodyBufferRouteObservation()
		engine := bodyBufferTestEngine(obs, 1<<20, func(g *gin.RouterGroup) { g.POST("/v1/responses", readBodyHandler) })
		w := serve(engine, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(bytes.Repeat([]byte("a"), sixMiB))))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		snap := sealBodyBufferSnapshot(t, obs)
		require.Equal(t, []bodyobs.TotalEntry{
			{Family: "http_body", Size: "unknown", Cell: bodyobs.Cell{Requests: 1, RejectIngress: 1}},
		}, snap.Totals)
	})

	t.Run("调用点先给出的原因不被覆盖", func(t *testing.T) {
		obs := newBodyBufferRouteObservation()
		engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) {
			g.POST("/v1/images/generations/async", func(c *gin.Context) {
				_, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
				require.NoError(t, err)
				bodyobs.NoteBudgetReject(c.Request.Context(), bodyobs.RejectHandoff)
				require.True(t, middleware.RejectRequestBodyMemoryOverload(c, pkghttputil.ErrRequestBodyMemoryBudget))
			})
		})
		w := serve(engine, httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader("payload")))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		snap := sealBodyBufferSnapshot(t, obs)
		require.Equal(t, []bodyobs.TotalEntry{
			{Family: "http_body", Size: "le_1m", Cell: bodyobs.Cell{Requests: 1, Bytes: 7, RejectHandoff: 1}},
		}, snap.Totals)
	})

	t.Run("客户端取消不算预算拒绝", func(t *testing.T) {
		obs := newBodyBufferRouteObservation()
		engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) { g.POST("/v1/responses", readBodyHandler) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("hello")).WithContext(ctx)
		w := serve(engine, req)
		require.Equal(t, 499, w.Code)
		snap := sealBodyBufferSnapshot(t, obs)
		require.Equal(t, []bodyobs.TotalEntry{
			{Family: "http_body", Size: "unknown", Cell: bodyobs.Cell{Requests: 1}},
		}, snap.Totals)
	})
}

func TestBodyBufferWrapRetryOutcome(t *testing.T) {
	obs := newBodyBufferRouteObservation()
	retried := func(c *gin.Context) {
		_, _ = io.Copy(io.Discard, c.Request.Body)
		bodyobs.NoteAttempt(c.Request.Context())
		bodyobs.NoteAttempt(c.Request.Context())
	}
	engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) {
		g.POST("/v1/responses", func(c *gin.Context) {
			retried(c)
			bodyobs.NoteOutcome(c.Request.Context(), c.Query("gone") == "1")
			c.String(http.StatusOK, "ok")
		})
		g.POST("/v1/chat/completions", func(c *gin.Context) {
			retried(c)
			c.String(http.StatusBadGateway, "upstream failed")
		})
		g.POST("/v1/videos/generations", func(c *gin.Context) {
			retried(c)
			bodyobs.NoteOutcome(c.Request.Context(), false)
			c.String(http.StatusOK, "ok")
		})
	})
	post := func(path string) {
		serve(engine, httptest.NewRequest(http.MethodPost, path, strings.NewReader("x")))
	}
	post("/v1/responses")
	post("/v1/responses?gone=1")
	post("/v1/chat/completions")
	post("/v1/videos/generations")

	snap := sealBodyBufferSnapshot(t, obs)
	require.Equal(t, bodyobs.RetryCell{Requests: 3, Succeeded: 1, Failed: 1, Canceled: 1}, snap.RetryTotal,
		"视频路由不在重试覆盖范围内")
}

// failingResponseWriter 模拟客户端已断开：头可以写，正文写入一律失败。
type failingResponseWriter struct {
	header http.Header
	status int
}

func (w *failingResponseWriter) Header() http.Header       { return w.header }
func (w *failingResponseWriter) WriteHeader(status int)    { w.status = status }
func (w *failingResponseWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// 流式转发在下游写失败后照常收尾并返回成功，handler 会走到成功出口；这类请求
// 必须记为取消，不能抬高重试成功率。
func TestBodyBufferWrapClientWriteFailureIsNotSuccess(t *testing.T) {
	obs := newBodyBufferRouteObservation()
	var writeErrs []error
	var wrapped bool
	engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) {
		g.POST("/v1/responses", func(c *gin.Context) {
			_, _ = io.Copy(io.Discard, c.Request.Body)
			_, wrapped = c.Writer.(*bodyBufferResponseWriter)
			bodyobs.NoteAttempt(c.Request.Context())
			bodyobs.NoteAttempt(c.Request.Context())
			c.Status(http.StatusOK)
			_, err := c.Writer.Write([]byte("data: first\n\n"))
			writeErrs = append(writeErrs, err)
			_, err = c.Writer.WriteString("data: second\n\n")
			writeErrs = append(writeErrs, err)
			// 上游读完、用量照常提交，转发返回 nil 错误，结果里没有断连标记。
			bodyobs.NoteOutcome(c.Request.Context(), false)
		})
	})

	gone := &failingResponseWriter{header: http.Header{}}
	engine.ServeHTTP(gone, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("x")))
	require.True(t, wrapped)
	require.Equal(t, []error{io.ErrClosedPipe, io.ErrClosedPipe}, writeErrs, "写入结果原样透传给 handler")

	ok := httptest.NewRecorder()
	engine.ServeHTTP(ok, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("x")))
	require.Equal(t, "data: first\n\ndata: second\n\n", ok.Body.String())

	snap := sealBodyBufferSnapshot(t, obs)
	require.Equal(t, bodyobs.RetryCell{Requests: 2, Succeeded: 1, Canceled: 1}, snap.RetryTotal)
}

func TestBodyBufferWebSocketClassification(t *testing.T) {
	obs := newBodyBufferRouteObservation()
	engine := bodyBufferTestEngine(obs, 64<<20, func(g *gin.RouterGroup) {
		g.GET("/v1/responses", func(c *gin.Context) { c.Status(http.StatusOK) })
		g.GET("/v1/realtime", func(c *gin.Context) { c.Status(http.StatusOK) })
		g.POST("/v1/responses", readBodyHandler)
	})
	handshake := func(method, path string, body io.Reader) *http.Request {
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Connection", "keep-alive, Upgrade")
		req.Header.Set("Upgrade", "websocket")
		return req
	}
	serve(engine, handshake(http.MethodGet, "/v1/responses", nil))
	serve(engine, handshake(http.MethodGet, "/v1/realtime", nil))
	serve(engine, httptest.NewRequest(http.MethodGet, "/v1/responses", nil)) // 普通 GET
	// 带 Upgrade 头的普通 POST 仍按实际读到的正文统计。
	serve(engine, handshake(http.MethodPost, "/v1/responses", bytes.NewReader(bytes.Repeat([]byte("a"), 6<<20))))

	snap := sealBodyBufferSnapshot(t, obs)
	require.ElementsMatch(t, []bodyobs.TotalEntry{
		{Family: "ws", Size: "le_1m", Cell: bodyobs.Cell{Requests: 2}},
		{Family: "other", Size: "unknown", Cell: bodyobs.Cell{Requests: 1}},
		{Family: "http_body", Size: "gt_5m", Cell: bodyobs.Cell{Requests: 1, Bytes: 6 << 20}},
	}, snap.Totals)
}

func TestClassifyBodyBufferEntrance(t *testing.T) {
	cases := []struct {
		method, path string
		handshake    bool
		family       bodyobs.Family
		retry        bool
	}{
		{http.MethodPost, "/v1/responses", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/v1/responses/*subpath", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/responses", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/backend-api/codex/responses", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/v1/chat/completions", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/v1/messages", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/v1/images/generations", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/v1/images/edits", false, bodyobs.FamilyHTTPBody, true},
		{http.MethodPost, "/v1/messages/count_tokens", false, bodyobs.FamilyHTTPBody, false},
		{http.MethodPost, "/v1/embeddings", false, bodyobs.FamilyHTTPBody, false},
		{http.MethodPost, "/v1/images/generations/async", false, bodyobs.FamilyHTTPBody, false},
		{http.MethodPost, "/v1/videos/generations", false, bodyobs.FamilyHTTPBody, false},
		{http.MethodPatch, "/v1/custom-voices/:voice_id", false, bodyobs.FamilyHTTPBody, false},
		{http.MethodDelete, "/v1/custom-voices/:voice_id", false, bodyobs.FamilyHTTPBody, false},
		{http.MethodPost, "/v1/responses", true, bodyobs.FamilyHTTPBody, true},
		{http.MethodGet, "/v1/responses", true, bodyobs.FamilyWS, false},
		{http.MethodGet, "/v1/realtime", true, bodyobs.FamilyWS, false},
		{http.MethodGet, "/v1/live/:call_id", true, bodyobs.FamilyWS, false},
		{http.MethodGet, "/v1/responses", false, bodyobs.FamilyOther, false},
		{http.MethodGet, "/v1/models", false, bodyobs.FamilyOther, false},
		{http.MethodPost, "/v1beta/models/*modelAction", false, bodyobs.FamilyGoogle, false},
		{http.MethodGet, "/v1beta/models", false, bodyobs.FamilyGoogle, false},
		{http.MethodPost, "/antigravity/v1beta/models/*modelAction", false, bodyobs.FamilyGoogle, false},
		{http.MethodPost, "/v1beta/interactions", false, bodyobs.FamilyGoogle, false},
		{http.MethodGet, "/v1beta/interactions/:interactionID", false, bodyobs.FamilyGoogle, false},
		{http.MethodPost, "/v1/interactions", false, bodyobs.FamilyGoogle, false},
		{http.MethodGet, "/v1/interactions/:interactionID", false, bodyobs.FamilyGoogle, false},
		{http.MethodPost, "", false, bodyobs.FamilyHTTPBody, false},
	}
	for _, tc := range cases {
		family, retry := classifyBodyBufferEntrance(tc.method, tc.path, tc.handshake)
		require.Equal(t, tc.family, family, "%s %s", tc.method, tc.path)
		require.Equal(t, tc.retry, retry, "%s %s", tc.method, tc.path)
	}
}

// 用真实注册的路由核对：参与重试统计的路由集合必须恰好是下面这份清单，Gemini 与
// Antigravity 原生路由必须归 google。新增路由若意外命中重试后缀，这个测试会失败。
func TestBodyBufferClassificationOverRegisteredRoutes(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	var retryCovered []string
	families := map[bodyobs.Family]int{}
	for _, route := range router.Routes() {
		family, retry := classifyBodyBufferEntrance(route.Method, route.Path, false)
		families[family]++
		if retry {
			retryCovered = append(retryCovered, route.Path)
		}
		isGoogle := strings.HasPrefix(route.Path, "/v1beta") || strings.HasPrefix(route.Path, "/antigravity") || middleware.IsGeminiInteractionsV1Path(route.Path)
		require.Equal(t, isGoogle, family == bodyobs.FamilyGoogle, route.Path)
		if !isGoogle && route.Method != http.MethodGet && route.Method != http.MethodHead && route.Method != http.MethodOptions {
			require.Equal(t, bodyobs.FamilyHTTPBody, family, "%s %s", route.Method, route.Path)
		}
	}
	sort.Strings(retryCovered)
	require.Equal(t, expectedBodyBufferRetryRoutes, retryCovered)
	require.Positive(t, families[bodyobs.FamilyGoogle])
	require.Positive(t, families[bodyobs.FamilyHTTPBody])
	require.Positive(t, families[bodyobs.FamilyOther])
}
