//go:build unit

package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestJWTAuth_StoresVerifiedTokenVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	user := &service.User{ID: 9, Email: "tv@example.com", Role: "user", Status: service.StatusActive, TokenVersion: 5, TokenVersionResolved: true}

	cfg := &config.Config{}
	cfg.JWT.Secret = "test-jwt-secret-32bytes-long!!!"
	cfg.JWT.AccessTokenExpireMinutes = 60
	userRepo := &stubJWTUserRepo{users: map[int64]*service.User{9: user}}
	authSvc := service.NewAuthService(nil, userRepo, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	userSvc := service.NewUserService(userRepo, nil, nil, nil)

	r := gin.New()
	r.Use(gin.HandlerFunc(NewJWTAuthMiddleware(authSvc, userSvc, nil, nil)))
	r.GET("/protected", func(c *gin.Context) {
		tv, ok := GetAuthTokenVersionFromContext(c)
		c.JSON(http.StatusOK, gin.H{"ok": ok, "tv": tv})
	})

	token, err := authSvc.GenerateToken(context.Background(), user)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		OK bool  `json:"ok"`
		TV int64 `json:"tv"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.True(t, body.OK)
	require.Equal(t, int64(5), body.TV)
}

func TestGetAuthTokenVersionFromContextAbsent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	_, ok := GetAuthTokenVersionFromContext(c)
	require.False(t, ok)
	c.Set(string(ContextKeyAuthTokenVersion), "5")
	_, ok = GetAuthTokenVersionFromContext(c)
	require.False(t, ok)
}

func TestExternalLoginTicketRouteOmitsAuditBody(t *testing.T) {
	require.Contains(t, auditBodyOmittedRoutes, "POST /api/v1/user/external-login/ticket")
}

// OAuth 启动请求的 redirect 可能是 /external-login?nonce=…；审计 Extra.query 不得保留原始 nonce。
func TestAuditQueryRedactsNonceInsideRedirect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repository := &auditCaptureRepository{}
	auditService := service.NewAuditLogService(repository, nil)
	auditService.Start()

	router := gin.New()
	router.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditService)))
	router.POST("/api/v1/auth/oauth/linuxdo/start", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	nonce := strings.Repeat("Q", 43)
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/oauth/linuxdo/start?redirect=%2Fexternal-login%3Fnonce%3D"+nonce+"&intent=login", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	auditService.Stop()

	repository.mu.Lock()
	logs := append([]*service.AuditLog(nil), repository.logs...)
	repository.mu.Unlock()
	require.Len(t, logs, 1)
	query, _ := logs[0].Extra["query"].(string)
	require.NotEmpty(t, query)
	require.NotContains(t, query, nonce)
	require.Contains(t, query, "external-login")
	require.Contains(t, query, "intent=login")
	raw, err := json.Marshal(logs[0])
	require.NoError(t, err)
	require.NotContains(t, string(raw), nonce)
}
