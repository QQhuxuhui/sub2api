package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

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

// upstream_floor: the old exit card sends no groups/overrides, so it always
// reads the stored configuration; an explicit value must still win, and a
// request without the field keeps the stored one.
func TestOpenAICacheUpdateExitSimulation_UpstreamFloor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestSettingRepo()
	repo.values[service.SettingKeyOpenAICacheExitSim] = `{"enabled":true,"group_ids":[4],"groups":[{"group_id":4,"level":20}],"overrides":[]}`
	h := &OpenAICacheHandler{settingService: service.NewSettingService(repo, nil)}
	r := gin.New()
	r.PUT("/exit-sim", h.UpdateExitSimulation)
	table := `"enabled":true,"group_ids":[4],"gap_ratios":[{"max_seconds":30,"ratio":90},{"max_seconds":0,"ratio":40}],"unknown_ratio":95`
	put := func(body string) service.OpenAICacheExitSimConfig {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/exit-sim", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		cfg, err := service.ParseOpenAICacheExitSimConfig(repo.values[service.SettingKeyOpenAICacheExitSim])
		require.NoError(t, err)
		return cfg
	}
	floor := func(cfg service.OpenAICacheExitSimConfig) *bool { return cfg.UpstreamFloor }

	require.Nil(t, floor(put(`{`+table+`}`)), "never set: stays unset")

	cfg := put(`{` + table + `,"upstream_floor":true}`)
	require.NotNil(t, floor(cfg))
	require.True(t, *floor(cfg), "explicit on wins over the stored value")
	require.Len(t, cfg.Groups, 1, "groups kept")

	cfg = put(`{` + table + `}`)
	require.True(t, *floor(cfg), "omitted: stored value kept")

	cfg = put(`{` + table + `,"upstream_floor":false}`)
	require.NotNil(t, floor(cfg))
	require.False(t, *floor(cfg), "explicit off wins")

	cfg = put(`{` + table + `,"groups":[],"overrides":[]}`)
	require.False(t, *floor(cfg), "the operator panel's shape without the field keeps it too")
}

// exitSimBlockingRepo holds the first read of the exit configuration until
// released, so a second save can try to interleave.
type exitSimBlockingRepo struct {
	*testSettingRepo
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (r *exitSimBlockingRepo) GetValue(ctx context.Context, key string) (string, error) {
	r.once.Do(func() {
		close(r.entered)
		<-r.release
	})
	return r.testSettingRepo.GetValue(ctx, key)
}

// The operator panel omits upstream_floor while the exit card turns it on: the
// omitted field is read under the save lock, so the older value is never
// written back over the newer one.
func TestOpenAICacheUpdateExitSimulation_ConcurrentSaveKeepsUpstreamFloor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &exitSimBlockingRepo{testSettingRepo: newTestSettingRepo(), entered: make(chan struct{}), release: make(chan struct{})}
	repo.values[service.SettingKeyOpenAICacheExitSim] = `{"enabled":true,"group_ids":[4],"groups":[],"overrides":[],"upstream_floor":false}`
	h := &OpenAICacheHandler{settingService: service.NewSettingService(repo, nil)}
	r := gin.New()
	r.PUT("/exit-sim", h.UpdateExitSimulation)
	table := `"enabled":true,"group_ids":[4],"gap_ratios":[{"max_seconds":30,"ratio":90},{"max_seconds":0,"ratio":40}],"unknown_ratio":95`
	put := func(body string) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/exit-sim", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); put(`{` + table + `,"groups":[],"overrides":[]}`) }() // operator panel, no field
	<-repo.entered
	go func() { defer wg.Done(); put(`{` + table + `,"upstream_floor":true}`) }() // exit card
	time.Sleep(50 * time.Millisecond)
	close(repo.release)
	wg.Wait()

	cfg, err := service.ParseOpenAICacheExitSimConfig(repo.values[service.SettingKeyOpenAICacheExitSim])
	require.NoError(t, err)
	require.NotNil(t, cfg.UpstreamFloor)
	require.True(t, *cfg.UpstreamFloor)
}
