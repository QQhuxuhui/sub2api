package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// A client that does not send groups/overrides (the old exit card) keeps the
// stored ones; sending them replaces them.
func TestOpenAICacheUpdateExitSimulation_PreservesOperatorFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestSettingRepo()
	repo.values[service.SettingKeyOpenAICacheExitSim] = `{"enabled":true,"group_ids":[4],"groups":[{"group_id":4,"level":80}],"overrides":[{"kind":"user","id":14,"mode":"off"}]}`
	h := &OpenAICacheHandler{settingService: service.NewSettingService(repo, nil)}
	r := gin.New()
	r.PUT("/exit-sim", h.UpdateExitSimulation)
	put := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/exit-sim", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	table := `"gap_ratios":[{"max_seconds":30,"ratio":90},{"max_seconds":0,"ratio":40}],"unknown_ratio":95`

	w := put(`{"enabled":true,"group_ids":[4,8],` + table + `}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	cfg, err := service.ParseOpenAICacheExitSimConfig(repo.values[service.SettingKeyOpenAICacheExitSim])
	require.NoError(t, err)
	require.Equal(t, []int64{4, 8}, cfg.GroupIDs)
	require.Equal(t, []service.OpenAICacheExitSimGroup{{GroupID: 4, Level: 80}}, cfg.Groups)
	require.Len(t, cfg.Overrides, 1)

	w = put(`{"enabled":true,"group_ids":[4],` + table + `,"groups":[],"overrides":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	cfg, err = service.ParseOpenAICacheExitSimConfig(repo.values[service.SettingKeyOpenAICacheExitSim])
	require.NoError(t, err)
	require.Empty(t, cfg.Groups)
	require.Empty(t, cfg.Overrides)

	w = put(`{"enabled":true,"group_ids":[4],` + table + `,"groups":[{"group_id":4,"level":101}]}`)
	require.Equal(t, http.StatusBadRequest, w.Code)
}
