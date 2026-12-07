//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestAnthropicStickyMagnetHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &anthropicFailoverSettingRepo{data: map[string]string{}}
	magnet := service.NewAnthropicStickyMagnetService(repo, nil, nil)
	h := NewAnthropicFailoverHandler(nil, nil, nil, magnet)
	router := gin.New()
	router.GET("/admin/anthropic-failover/sticky-magnet", h.StickyMagnetConfig)
	router.PUT("/admin/anthropic-failover/sticky-magnet", h.UpdateStickyMagnetConfig)

	do := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/admin/anthropic-failover/sticky-magnet", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"groups":[]`)

	require.Equal(t, http.StatusBadRequest, do(http.MethodPut, `{`).Code)
	rec = do(http.MethodPut, `{"groups":[{"group_id":18,"mode":"apply","user_id":[148]}]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, "未知字段必须拒绝")
	rec = do(http.MethodPut, `{"groups":[{"group_id":18,"mode":"apply","load_threshold":150}]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "ANTHROPIC_STICKY_MAGNET_CONFIG_INVALID")

	rec = do(http.MethodPut, `{"groups":[{"group_id":18,"mode":"observe","user_ids":[148,148]}]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	var saved struct {
		Data service.AnthropicStickyMagnetConfig `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &saved))
	require.Equal(t, []int64{148}, saved.Data.Groups[0].UserIDs)
	require.Equal(t, 10, saved.Data.Groups[0].CooldownMinutes)
	require.Equal(t, 100, saved.Data.Groups[0].LoadThreshold)
	require.Contains(t, repo.data[service.SettingKeyAnthropicStickyMagnetPolicy], `"mode":"observe"`)

	rec = do(http.MethodGet, "")
	require.Contains(t, rec.Body.String(), `"group_id":18`)

	// 服务缺失时：读返回空配置，写报错。
	empty := NewAnthropicFailoverHandler(nil, nil, nil, nil)
	r2 := gin.New()
	r2.GET("/x", empty.StickyMagnetConfig)
	r2.PUT("/x", empty.UpdateStickyMagnetConfig)
	w := httptest.NewRecorder()
	r2.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	require.Equal(t, http.StatusOK, w.Code)
	w = httptest.NewRecorder()
	r2.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"groups":[]}`)))
	require.Equal(t, http.StatusInternalServerError, w.Code)
}
