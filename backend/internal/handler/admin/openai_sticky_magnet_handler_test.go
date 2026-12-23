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

func TestOpenAIStickyMagnetHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &anthropicFailoverSettingRepo{data: map[string]string{}}
	magnet := service.NewOpenAIStickyMagnetService(repo, nil, nil)
	h := NewOpenAIFailoverHandler(nil, magnet)
	router := gin.New()
	router.GET("/admin/openai-failover/sticky-magnet", h.StickyMagnetConfig)
	router.PUT("/admin/openai-failover/sticky-magnet", h.UpdateStickyMagnetConfig)

	do := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/admin/openai-failover/sticky-magnet", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"groups":[]`)

	require.Equal(t, http.StatusBadRequest, do(http.MethodPut, `{`).Code)
	require.Equal(t, http.StatusBadRequest, do(http.MethodPut, `{"groups":[{"group_id":16,"mode":"apply","user_ids":[1]}]}`).Code, "未知字段必须拒绝")
	rec = do(http.MethodPut, `{"groups":[{"group_id":16,"mode":"apply","cooldown_minutes":999}]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "OPENAI_STICKY_MAGNET_CONFIG_INVALID")

	rec = do(http.MethodPut, `{"groups":[{"group_id":16,"mode":"observe"}]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	var saved struct {
		Data service.OpenAIStickyMagnetConfig `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &saved))
	require.Equal(t, 10, saved.Data.Groups[0].CooldownMinutes)
	require.Equal(t, 100, saved.Data.Groups[0].LoadThreshold)
	require.Contains(t, repo.data[service.SettingKeyOpenAIStickyMagnetPolicy], `"mode":"observe"`)
	require.Contains(t, do(http.MethodGet, "").Body.String(), `"group_id":16`)

	empty := NewOpenAIFailoverHandler(nil, nil)
	r2 := gin.New()
	r2.GET("/x", empty.StickyMagnetConfig)
	r2.PUT("/x", empty.UpdateStickyMagnetConfig)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(`{"groups":[]}`)))
	require.NotEqual(t, http.StatusOK, rec.Code)
}
