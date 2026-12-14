//go:build unit

package admin

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type bodySpillHandlerSettings struct {
	service.SettingRepository
	mu     sync.Mutex
	values map[string]string
	setErr error
}

func (s *bodySpillHandlerSettings) GetValue(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return value, nil
}

func (s *bodySpillHandlerSettings) Set(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

func newBodySpillHandlerRouter(control *service.RequestBodySpillControl) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := NewBodySpillHandler(control)
	router := gin.New()
	router.GET("/spill", h.GetStatus)
	router.PUT("/spill", h.UpdateSettings)
	router.POST("/spill/reset-breaker", h.ResetBreaker)
	return router
}

// 组件未开启时接口仍可用：能查状态、能保存运营设置（下次以开启状态启动时生效）。
func TestBodySpillHandler(t *testing.T) {
	settings := &bodySpillHandlerSettings{}
	spill := service.ProvideRequestBodySpill(&config.Config{}, nil, settings, nil)
	t.Cleanup(spill.Stop)
	router := newBodySpillHandlerRouter(spill.Control())

	w := bodyBufferDo(router, http.MethodGet, "/spill", "")
	require.Equal(t, http.StatusOK, w.Code)
	data := gjson.GetBytes(w.Body.Bytes(), "data")
	require.False(t, data.Get("enabled").Bool())
	require.Equal(t, "[]", data.Get("group_ids").Raw)
	require.False(t, data.Get("state.component_enabled").Bool())
	require.False(t, data.Get("state.available").Bool())
	require.False(t, data.Get("state.accepting").Bool())
	require.Equal(t, "[]", data.Get("state.blocked_reasons").Raw)
	require.False(t, data.Get("state.breaker.tripped").Bool())
	require.Equal(t, "null", data.Get("state.breaker.tripped_at").Raw)
	require.EqualValues(t, 60, data.Get("config.high_pct").Int())
	require.EqualValues(t, 40, data.Get("config.low_pct").Int())
	require.EqualValues(t, 1<<20, data.Get("config.min_body_bytes").Int())
	require.EqualValues(t, 5000, data.Get("config.read_timeout_ms").Int())
	require.EqualValues(t, 5, data.Get("config.reserve_pct").Int())

	w = bodyBufferDo(router, http.MethodPut, "/spill", `{"enabled":true,"group_ids":[9,4,4]}`)
	require.Equal(t, http.StatusOK, w.Code)
	data = gjson.GetBytes(w.Body.Bytes(), "data")
	require.True(t, data.Get("enabled").Bool())
	require.Equal(t, "[4,9]", data.Get("group_ids").Raw, "去重并排序")
	require.False(t, data.Get("state.accepting").Bool(), "组件未开启，不会真的落盘")
	require.JSONEq(t, `{"enabled":true,"group_ids":[4,9]}`, settings.values[service.SettingKeyRequestBodySpill])

	// 必填字段与取值校验：缺字段不得被当成关闭或空组。
	for _, body := range []string{`{}`, `{"enabled":true}`, `{"group_ids":[4]}`, `{"enabled":true,"group_ids":[0]}`, `{"enabled":true,"group_ids":[-1]}`, `not json`} {
		w = bodyBufferDo(router, http.MethodPut, "/spill", body)
		require.Equal(t, http.StatusBadRequest, w.Code, body)
	}
	require.True(t, spill.Control().Settings().Enabled, "被拒的请求不改变设置")

	// 写库失败：返回错误，内存状态不变。
	settings.setErr = errors.New("db down")
	w = bodyBufferDo(router, http.MethodPut, "/spill", `{"enabled":false,"group_ids":[]}`)
	require.NotEqual(t, http.StatusOK, w.Code)
	require.True(t, spill.Control().Settings().Enabled)
	settings.setErr = nil

	w = bodyBufferDo(router, http.MethodPost, "/spill/reset-breaker", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.True(t, gjson.GetBytes(w.Body.Bytes(), "data.enabled").Bool(), "恢复熔断不改运营开关")
}

// 没有控制器（未装配）：查询返回全关的状态，修改返回不可用。
func TestBodySpillHandlerWithoutControl(t *testing.T) {
	router := newBodySpillHandlerRouter(nil)
	w := bodyBufferDo(router, http.MethodGet, "/spill", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.False(t, gjson.GetBytes(w.Body.Bytes(), "data.enabled").Bool())
	require.Equal(t, "[]", gjson.GetBytes(w.Body.Bytes(), "data.group_ids").Raw)

	w = bodyBufferDo(router, http.MethodPut, "/spill", `{"enabled":true,"group_ids":[4]}`)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	w = bodyBufferDo(router, http.MethodPost, "/spill/reset-breaker", "")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}
