//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type bypassTestRepo struct {
	mu      sync.Mutex
	valid   map[string]bool
	calls   map[string]int
	lastKey string
}

func newBypassTestRepo(validKeys ...string) *bypassTestRepo {
	r := &bypassTestRepo{valid: map[string]bool{}, calls: map[string]int{}}
	for _, k := range validKeys {
		r.valid[k] = true
	}
	return r
}

func (r *bypassTestRepo) lookup(_ context.Context, key string) (*service.APIKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[key]++
	r.lastKey = key
	if !r.valid[key] {
		return nil, service.ErrAPIKeyNotFound
	}
	user := &service.User{ID: 1, Status: service.StatusActive, Role: service.RoleUser, Balance: 1}
	return &service.APIKey{ID: 1, UserID: 1, Key: key, Status: service.StatusActive, User: user}, nil
}

func (r *bypassTestRepo) delete(key string) {
	r.mu.Lock()
	r.valid[key] = false
	r.mu.Unlock()
}

func (r *bypassTestRepo) callCount(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[key]
}

type bypassObserved struct {
	reason   IngressRejectReason
	rejected bool
	bypassed bool
}

func newBypassRouter(t *testing.T, google bool, threshold int, repo *bypassTestRepo) (*gin.Engine, *service.APIKeyService, *bypassObserved) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := invalidAuthAbuseTestConfig(threshold)
	svc := service.NewAPIKeyService(&stubApiKeyRepo{getByKey: repo.lookup}, nil, nil, nil, nil, nil, cfg)
	obs := &bypassObserved{}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Next()
		obs.reason, obs.rejected = GetIngressRejectReason(c)
		_, obs.bypassed = invalidAuthCacheBypassRetry(c)
	})
	if google {
		r.Use(APIKeyAuthGoogle(svc, cfg))
	} else {
		r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)))
	}
	r.POST("/t", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.POST("/v1beta/models/test:generateContent", func(c *gin.Context) { c.Status(http.StatusOK) })
	return r, svc, obs
}

func bypassReq(t *testing.T, google bool, key string) *http.Request {
	t.Helper()
	if google {
		req := httpRequest(t, "/v1beta/models/test:generateContent", "", "")
		if key != "" {
			req.Header.Set("x-goog-api-key", key)
		}
		return req
	}
	return httpRequest(t, "/t", "", key)
}

func serveBypass(r *gin.Engine, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// 先用有效密钥成功一次（记入指纹），再用无效密钥把 IP 打到封禁。
func warmAndBlock(t *testing.T, r *gin.Engine, google bool, validKey string, threshold int) {
	t.Helper()
	require.Equal(t, http.StatusOK, serveBypass(r, bypassReq(t, google, validKey)).Code)
	for i := 0; i < threshold; i++ {
		w := serveBypass(r, bypassReq(t, google, "bad-key"))
		require.Equal(t, http.StatusUnauthorized, w.Code)
	}
	w := serveBypass(r, bypassReq(t, google, "another-bad-key"))
	require.Equal(t, http.StatusTooManyRequests, w.Code, "IP 应已被封禁")
}

func TestInvalidAuthBypass_ValidKeyPassesWhileIPBlocked(t *testing.T) {
	for _, google := range []bool{false, true} {
		repo := newBypassTestRepo("good-key")
		r, svc, obs := newBypassRouter(t, google, 3, repo)
		warmAndBlock(t, r, google, "good-key", 3)
		before := repo.callCount("good-key")

		w := serveBypass(r, bypassReq(t, google, "good-key"))
		require.Equal(t, http.StatusOK, w.Code, "google=%v", google)
		require.Empty(t, w.Header().Get("Retry-After"))
		require.False(t, obs.rejected)
		require.True(t, obs.bypassed)
		// 测试配置无 L1 缓存：凭指纹放行后由原流程回源查库。
		require.Equal(t, before+1, repo.callCount("good-key"))

		// 未知密钥仍 429，且不查库。
		badCalls := repo.callCount("unknown-key")
		w = serveBypass(r, bypassReq(t, google, "unknown-key"))
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		require.Equal(t, "60", w.Header().Get("Retry-After"))
		require.Equal(t, IngressRejectInvalidAuthRateLimited, obs.reason)
		require.False(t, obs.bypassed)
		require.Equal(t, badCalls, repo.callCount("unknown-key"))

		// 无密钥仍 429。
		w = serveBypass(r, bypassReq(t, google, ""))
		require.Equal(t, http.StatusTooManyRequests, w.Code)

		h := svc.InvalidAuthAbuseHealth()
		require.Equal(t, uint64(1), h.CacheBypassed)
		require.Equal(t, uint64(4), h.Rejected) // warm 末次 + 放行 + unknown + 无密钥
	}
}

func TestInvalidAuthBypass_DeletedKeyReturns429AndStopsLookups(t *testing.T) {
	for _, google := range []bool{false, true} {
		repo := newBypassTestRepo("good-key")
		r, svc, obs := newBypassRouter(t, google, 3, repo)
		warmAndBlock(t, r, google, "good-key", 3)
		repo.delete("good-key")
		before := repo.callCount("good-key")

		w := serveBypass(r, bypassReq(t, google, "good-key"))
		require.Equal(t, http.StatusTooManyRequests, w.Code, "google=%v", google)
		require.Equal(t, "60", w.Header().Get("Retry-After"))
		require.Equal(t, IngressRejectInvalidAuthRateLimited, obs.reason)
		require.False(t, obs.bypassed, "最终 429 时不应保留放行标记")
		require.Equal(t, before+1, repo.callCount("good-key"))
		if google {
			require.Contains(t, w.Body.String(), "RESOURCE_EXHAUSTED")
		} else {
			require.Contains(t, w.Body.String(), "INVALID_AUTH_RATE_LIMITED")
		}
		require.Zero(t, svc.InvalidAuthAbuseHealth().CacheBypassed)

		// 指纹已移除：第二次直接 429，不再查库。
		w = serveBypass(r, bypassReq(t, google, "good-key"))
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		require.Equal(t, before+1, repo.callCount("good-key"))
	}
}

func TestInvalidAuthBypass_NotBlockedNotFoundStill401(t *testing.T) {
	repo := newBypassTestRepo("good-key")
	r, svc, _ := newBypassRouter(t, false, 10, repo)
	require.Equal(t, http.StatusOK, serveBypass(r, bypassReq(t, false, "good-key")).Code)
	repo.delete("good-key")
	w := serveBypass(r, bypassReq(t, false, "good-key"))
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, uint64(1), svc.InvalidAuthAbuseHealth().Recorded)
	require.False(t, svc.IsKnownValidAPIKeyLocal("good-key"), "NotFound 应移除指纹")
}

func TestExtractAPIKeyFromHeadersMatchesMiddleware(t *testing.T) {
	cases := []map[string]string{
		{"Authorization": "Bearer  k-bearer  "},
		{"Authorization": "bearer k-lower"},
		{"Authorization": "Basic zzz", "x-api-key": "k-x"},
		{"Authorization": "Bearer ", "x-api-key": "k-x2"},
		{"x-api-key": "k-x3", "x-goog-api-key": "k-goog"},
		{"x-goog-api-key": "k-goog2"},
		{"Authorization": "Bearer k-b", "x-api-key": "k-x4"},
		{"x-api-key": " k-space "},
	}
	for _, headers := range cases {
		repo := newBypassTestRepo()
		cfg := invalidAuthAbuseTestConfig(100)
		svc := service.NewAPIKeyService(&stubApiKeyRepo{getByKey: repo.lookup}, nil, nil, nil, nil, nil, cfg)
		r := gin.New()
		var extracted string
		r.Use(func(c *gin.Context) { extracted = extractAPIKeyFromHeaders(c); c.Next() })
		r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)))
		r.POST("/t", func(c *gin.Context) { c.Status(http.StatusOK) })
		req := httptest.NewRequest(http.MethodPost, "/t", nil)
		req.RemoteAddr = "203.0.113.10:1"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		serveBypass(r, req)
		require.Equal(t, repo.lastKey, extracted, "headers=%v", headers)
		require.NotEmpty(t, extracted)
	}
}

func TestAppendInvalidAuthCacheBypassField(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.Len(t, appendInvalidAuthCacheBypassField(c, nil), 0)
	c.Set(invalidAuthCacheBypassContextKey, int64(0)) // 类型不符视为无标记
	require.Len(t, appendInvalidAuthCacheBypassField(c, nil), 0)
	c.Set(invalidAuthCacheBypassContextKey, nil)
	require.Len(t, appendInvalidAuthCacheBypassField(c, nil), 0)
	c.Set(invalidAuthCacheBypassContextKey, invalidAuthCacheBypassTestRetry)
	fields := appendInvalidAuthCacheBypassField(c, []zap.Field{})
	require.Len(t, fields, 1)
	require.Equal(t, invalidAuthCacheBypassContextKey, fields[0].Key)
}

const invalidAuthCacheBypassTestRetry = 30 * time.Second

func TestRejectInvalidAuthAbuseUnlessCachedNilService(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/t", nil)
	var svc *service.APIKeyService
	require.False(t, rejectInvalidAuthAbuseUnlessCached(c, svc, extractAPIKeyFromHeaders))
	require.False(t, rejectInvalidAuthAbuseUnlessCached(c, nil, extractAPIKeyFromHeaders))
	require.False(t, rejectInvalidAuthAbuseUnlessCached(nil, svc, extractAPIKeyFromHeaders))
}
