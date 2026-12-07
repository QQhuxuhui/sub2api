//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestAnthropicCacheFillHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &anthropicFailoverSettingRepo{data: map[string]string{}}
	fill := service.NewAnthropicCacheFillService(repo)
	h := NewAnthropicFailoverHandler(nil, fill, nil, nil)
	router := gin.New()
	router.GET("/admin/anthropic-failover/cache-fill", h.CacheFillConfig)
	router.PUT("/admin/anthropic-failover/cache-fill", h.UpdateCacheFillConfig)

	do := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/admin/anthropic-failover/cache-fill", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"groups":[]`, "empty list is an array, not null")

	require.Equal(t, http.StatusBadRequest, do(http.MethodPut, `{`).Code)
	rec = do(http.MethodPut, `{"groups":[{"group_id":18,"mode":"on"}]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "ANTHROPIC_CACHE_FILL_CONFIG_INVALID")

	rec = do(http.MethodPut, `{"groups":[{"group_id":18,"mode":"apply","user_ids":[87,87]}]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	var saved struct {
		Data service.AnthropicCacheFillConfig `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &saved))
	require.Equal(t, []int64{87}, saved.Data.Groups[0].UserIDs)
	require.Contains(t, repo.data[service.SettingKeyAnthropicCacheFillPolicy], `"mode":"apply"`)

	gid := int64(18)
	require.NotNil(t, fill.ScopeFor(context.Background(), &gid, 87, 1, nil, nil), "saved config applies at once")
	require.Nil(t, fill.ScopeFor(context.Background(), &gid, 88, 1, nil, nil))

	rec = do(http.MethodGet, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"group_id":18`)
}
