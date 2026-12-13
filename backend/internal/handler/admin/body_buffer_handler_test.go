//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type bodyBufferHandlerSettings struct {
	service.SettingRepository
	mu     sync.Mutex
	value  string
	setErr error
}

func (s *bodyBufferHandlerSettings) GetValue(context.Context, string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.value == "" {
		return "", service.ErrSettingNotFound
	}
	return s.value, nil
}

func (s *bodyBufferHandlerSettings) Set(_ context.Context, _ string, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	s.value = value
	return nil
}

type bodyBufferHandlerRepo struct {
	listStart, listEnd time.Time
}

func (r *bodyBufferHandlerRepo) UpsertInstanceSnapshot(context.Context, time.Time, string, []byte) error {
	return nil
}

func (r *bodyBufferHandlerRepo) ScanMinutes(_ context.Context, start, end time.Time, _ bool, _ func(service.BodyBufferMinuteRow) error) error {
	r.listStart, r.listEnd = start, end
	return nil
}

func (r *bodyBufferHandlerRepo) DeleteMinutesBefore(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func newBodyBufferHandlerRouter(h *BodyBufferHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/metrics", h.GetMetrics)
	router.GET("/groups", h.GetGroups)
	router.GET("/settings", h.GetSettings)
	router.PUT("/settings", h.UpdateSettings)
	return router
}

func bodyBufferDo(router *gin.Engine, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestBodyBufferHandlerSettings(t *testing.T) {
	settings := &bodyBufferHandlerSettings{}
	obs := service.NewBodyBufferObservationService(&bodyBufferHandlerRepo{}, settings)
	router := newBodyBufferHandlerRouter(NewBodyBufferHandler(obs))

	w := bodyBufferDo(router, http.MethodGet, "/settings", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.True(t, gjson.GetBytes(w.Body.Bytes(), "data.enabled").Bool(), "默认开启")

	w = bodyBufferDo(router, http.MethodPut, "/settings", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.False(t, gjson.GetBytes(w.Body.Bytes(), "data.enabled").Bool())
	require.Equal(t, "false", settings.value)
	enabled, _ := obs.Enabled()
	require.False(t, enabled, "保存后本实例立即生效")

	// enabled 必填：空对象不得被当成 false。
	w = bodyBufferDo(router, http.MethodPut, "/settings", `{}`)
	require.Equal(t, http.StatusBadRequest, w.Code)
	w = bodyBufferDo(router, http.MethodPut, "/settings", `not json`)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "false", settings.value)

	settings.setErr = errors.New("db down")
	w = bodyBufferDo(router, http.MethodPut, "/settings", `{"enabled":true}`)
	require.GreaterOrEqual(t, w.Code, 500)
	enabled, _ = obs.Enabled()
	require.False(t, enabled, "写库失败不改变本地状态")
}

func TestBodyBufferHandlerMetrics(t *testing.T) {
	repo := &bodyBufferHandlerRepo{}
	obs := service.NewBodyBufferObservationService(repo, &bodyBufferHandlerSettings{})
	router := newBodyBufferHandlerRouter(NewBodyBufferHandler(obs))

	end := time.Now().UTC().Truncate(time.Minute)
	start := end.Add(-time.Hour)
	target := "/metrics?start_time=" + start.Format(time.RFC3339) + "&end_time=" + end.Add(30*time.Second).Format(time.RFC3339)

	w := bodyBufferDo(router, http.MethodGet, target+"&group_id=4", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	data := gjson.GetBytes(w.Body.Bytes(), "data")
	require.Equal(t, int64(60), data.Get("bucket_seconds").Int())
	require.Equal(t, int64(60), data.Get("points.#").Int())
	require.Equal(t, "http_body", data.Get("family").String())
	require.Equal(t, start.Format(time.RFC3339), data.Get("effective_start").String())
	require.Equal(t, end.Format(time.RFC3339), data.Get("effective_end").String())
	require.Equal(t, gjson.Null, data.Get("points.0.data").Type, "没有数据的展示桶为 null")
	require.True(t, data.Get("points.0.incomplete").Bool())
	require.True(t, data.Get("coverage.memory_is_global").Bool())
	require.Equal(t, start.Add(-10*time.Minute), repo.listStart, "向前多读 10 分钟作实例覆盖的前置状态")
	require.Equal(t, end, repo.listEnd)

	require.Equal(t, int64(10), data.Get("recent.minutes").Int())
	require.Equal(t, gjson.Null, data.Get("recent.budget_used").Type)

	groupsTarget := strings.Replace(target, "/metrics", "/groups", 1)
	gw := bodyBufferDo(router, http.MethodGet, groupsTarget, "")
	require.Equal(t, http.StatusOK, gw.Code, gw.Body.String())
	require.Equal(t, int64(0), gjson.GetBytes(gw.Body.Bytes(), "data.groups.#").Int())
	require.True(t, gjson.GetBytes(gw.Body.Bytes(), "data.groups").IsArray(), "没有数据时是空数组而不是 null")
	require.Equal(t, http.StatusBadRequest, bodyBufferDo(router, http.MethodGet, "/groups", "").Code)
	require.Equal(t, http.StatusBadRequest, bodyBufferDo(router, http.MethodGet, "/groups?start_time="+end.Format(time.RFC3339)+"&end_time="+start.Format(time.RFC3339), "").Code)

	// 响应必须是合法 JSON（不含 NaN/Inf）。
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &decoded))

	for _, bad := range []string{
		"/metrics",
		"/metrics?start_time=nope&end_time=" + end.Format(time.RFC3339),
		"/metrics?start_time=" + start.Format(time.RFC3339) + "&end_time=nope",
		target + "&group_id=abc",
		target + "&group_id=-1",
		target + "&family=nope",
		"/metrics?start_time=" + end.Format(time.RFC3339) + "&end_time=" + start.Format(time.RFC3339),
		"/metrics?start_time=" + end.Add(-8*24*time.Hour).Format(time.RFC3339) + "&end_time=" + end.Format(time.RFC3339),
	} {
		require.Equal(t, http.StatusBadRequest, bodyBufferDo(router, http.MethodGet, bad, "").Code, bad)
	}
}

func TestBodyBufferHandlerWithoutService(t *testing.T) {
	router := newBodyBufferHandlerRouter(NewBodyBufferHandler(nil))
	now := time.Now().UTC()
	target := "/metrics?start_time=" + now.Add(-time.Hour).Format(time.RFC3339) + "&end_time=" + now.Format(time.RFC3339)
	require.Equal(t, http.StatusServiceUnavailable, bodyBufferDo(router, http.MethodGet, target, "").Code)
	require.Equal(t, http.StatusServiceUnavailable, bodyBufferDo(router, http.MethodGet, strings.Replace(target, "/metrics", "/groups", 1), "").Code)
	require.Equal(t, http.StatusServiceUnavailable, bodyBufferDo(router, http.MethodPut, "/settings", `{"enabled":true}`).Code)
	w := bodyBufferDo(router, http.MethodGet, "/settings", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.False(t, gjson.GetBytes(w.Body.Bytes(), "data.enabled").Bool())
}
