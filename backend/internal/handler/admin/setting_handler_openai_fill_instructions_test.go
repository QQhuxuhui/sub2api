//go:build unit

package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIFillInstructionsSettingsHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &openAIPriorityTierRepoStub{settingHandlerRepoStub{values: map[string]string{}}}
	h := NewSettingHandler(service.NewSettingService(repo, &config.Config{}), nil, nil, nil, nil, nil, nil)
	do := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(method, "/api/v1/admin/settings/openai-fill-instructions", bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if method == http.MethodGet {
			h.GetOpenAIFillInstructionsSettings(c)
		} else {
			h.UpdateOpenAIFillInstructionsSettings(c)
		}
		return rec
	}

	rec := do(http.MethodGet, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Empty(t, decodeOpenAIPriorityTierGroups(t, rec))

	rec = do(http.MethodPut, `{"group_ids":[7,4,4,0]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{4, 7}, decodeOpenAIPriorityTierGroups(t, rec))
	require.Equal(t, "[4,7]", repo.values[service.SettingKeyOpenAIFillInstructionsGroupIDs])
	require.Equal(t, []int64{4, 7}, decodeOpenAIPriorityTierGroups(t, do(http.MethodGet, "")))

	for _, bad := range []string{`{}`, `not-json`, `{"group_ids":"4"}`} {
		require.Equal(t, http.StatusBadRequest, do(http.MethodPut, bad).Code, bad)
	}
}
