//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestAnthropicSessionMergeHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &anthropicFailoverSettingRepo{data: map[string]string{}}
	merge := service.NewAnthropicSessionMergeService(repo)
	h := NewAnthropicFailoverHandler(nil, nil, merge, nil)
	router := gin.New()
	router.GET("/admin/anthropic-failover/session-merge", h.SessionMergeConfig)
	router.PUT("/admin/anthropic-failover/session-merge", h.UpdateSessionMergeConfig)
	router.GET("/admin/anthropic-failover/session-merge/stats", h.SessionMergeStats)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}
	const cfgPath = "/admin/anthropic-failover/session-merge"

	rec := do(http.MethodGet, cfgPath, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"groups":[]`)
	require.Contains(t, rec.Body.String(), `"config_id":"`)

	require.Equal(t, http.StatusBadRequest, do(http.MethodPut, cfgPath, `{`).Code)
	rec = do(http.MethodPut, cfgPath, `{"groups":[{"group_id":50,"mode":"apply","ua_prefixes":["ReactorNetty/",""]}]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, "an empty prefix would match every UA")
	require.Contains(t, rec.Body.String(), "ANTHROPIC_SESSION_MERGE_CONFIG_INVALID")
	require.Empty(t, repo.data[service.SettingKeyAnthropicSessionMergePolicy], "nothing saved")

	rec = do(http.MethodPut, cfgPath, `{"groups":[{"group_id":50,"mode":"observe","api_key_ids":[478],"ua_prefixes":["ReactorNetty/"]}]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	var saved struct {
		Data service.AnthropicSessionMergeConfigView `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &saved))
	require.Equal(t, 30, saved.Data.Groups[0].WindowMinutes)
	require.Equal(t, 4, saved.Data.Groups[0].Buckets)
	require.NotEmpty(t, saved.Data.ConfigID)
	require.Contains(t, repo.data[service.SettingKeyAnthropicSessionMergePolicy], `"mode":"observe"`)

	// A misspelled filter field is refused, not dropped (it would widen the scope).
	rec = do(http.MethodPut, cfgPath, `{"groups":[{"group_id":50,"mode":"apply","api_key_id":[478]}]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = do(http.MethodPut, cfgPath, `{"groups":[],"extra":1}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, repo.data[service.SettingKeyAnthropicSessionMergePolicy], `"mode":"observe"`, "nothing changed")

	// groups is required: missing or null would clear every rule.
	for _, bad := range []string{`{}`, `null`, `{"groups":null}`, `{"expected_config_id":"` + saved.Data.ConfigID + `"}`} {
		require.Equal(t, http.StatusBadRequest, do(http.MethodPut, cfgPath, bad).Code, bad)
	}
	require.Contains(t, repo.data[service.SettingKeyAnthropicSessionMergePolicy], `"mode":"observe"`, "rules kept")

	// A repeated field would keep only its last value and drop the filter.
	for _, bad := range []string{
		`{"groups":[{"group_id":50,"mode":"apply","api_key_ids":[478],"api_key_ids":[]}]}`,
		`{"groups":[{"group_id":50,"mode":"apply","api_key_ids":[478],"Api_Key_Ids":[]}]}`,
		"{\"groups\":[{\"group_id\":50,\"mode\":\"apply\",\"api_key_ids\":[478],\"api_key_id\u017f\":[]}]}",
		`{"groups":[],"groups":[]}`,
	} {
		rec = do(http.MethodPut, cfgPath, bad)
		require.Equal(t, http.StatusBadRequest, rec.Code, bad)
	}
	require.Contains(t, repo.data[service.SettingKeyAnthropicSessionMergePolicy], `"api_key_ids":[478]`, "filter kept")

		// A save based on a stale view is a conflict.
	rec = do(http.MethodPut, cfgPath, `{"groups":[],"expected_config_id":"000000000000"}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "ANTHROPIC_SESSION_MERGE_CONFIG_CONFLICT")
	rec = do(http.MethodPut, cfgPath, `{"groups":[{"group_id":50,"mode":"observe","api_key_ids":[478],"ua_prefixes":["ReactorNetty/"]}],"expected_config_id":"`+saved.Data.ConfigID+`"}`)
	require.Equal(t, http.StatusOK, rec.Code)

	rec = do(http.MethodGet, cfgPath+"/stats", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var stats struct {
		Data service.AnthropicSessionMergeStatsView `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &stats))
	require.Equal(t, saved.Data.ConfigID, stats.Data.ConfigID)
	require.NotNil(t, stats.Data.Groups)
}

func TestSessionMergeRejectDuplicateKeys(t *testing.T) {
	ok := []string{
		`{"groups":[{"group_id":1,"api_key_ids":[1,2]},{"group_id":2,"api_key_ids":[]}],"expected_config_id":"x"}`,
		`{"groups":[{"group_id":1,"mode":"apply","user_ids":[],"ua_prefixes":["a","a"],"window_minutes":30,"buckets":4}]}`,
		`{"groups":[]}`,
	}
	for _, s := range ok {
		require.NoError(t, sessionMergeRejectDuplicateKeys([]byte(s)), s)
	}
	bad := []string{
		`{"groups":[],"groups":[]}`,
		`{"groups":[{"group_id":1,"api_key_ids":[478],"api_key_ids":[]}]}`,
		`{"groups":[{"group_id":1,"api_key_ids":[478],"Api_Key_Ids":[]}]}`,
		`{"groups":[{"group_id":1,"api_key_ids":[478],"api_key_id\u017f":[]}]}`,
		"{\"groups\":[{\"group_id\":1,\"api_key_ids\":[478],\"api_key_id\u017f\":[]}]}",
		`{"Groups":[]}`,
		`{"groups":[{"group_id":1,"mode":{"x":1}}]}`,
		`{"extra":{}}`,
	}
	for _, s := range bad {
		require.Error(t, sessionMergeRejectDuplicateKeys([]byte(s)), s)
	}
}

func TestSessionMergeRuleKeysMatchStruct(t *testing.T) {
	typ := reflect.TypeOf(service.AnthropicSessionMergeGroupRule{})
	tags := map[string]struct{}{}
	for i := 0; i < typ.NumField(); i++ {
		tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		tags[tag] = struct{}{}
	}
	require.Equal(t, tags, sessionMergeRuleKeys)
}
