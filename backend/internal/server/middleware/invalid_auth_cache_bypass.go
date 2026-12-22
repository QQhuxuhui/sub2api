package middleware

import (
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// gptniubi：无效密钥按 IP 封禁期间，放行已知有效的密钥（见 service/invalid_auth_abuse_cache_bypass.go）。

const invalidAuthCacheBypassContextKey = "invalid_auth_cache_bypass"

type invalidAuthCacheBypassService interface {
	CheckInvalidAuthAbuse(string) (time.Duration, bool)
	IsKnownValidAPIKeyLocal(string) bool
	RecordInvalidAuthCacheBypass()
}

func isNilInvalidAuthService(svc invalidAuthCacheBypassService) bool {
	if svc == nil {
		return true
	}
	v := reflect.ValueOf(svc)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

// rejectInvalidAuthAbuseUnlessCached 替代 rejectInvalidAuthAbuse：IP 未封禁时行为不变；
// 封禁中若请求携带的密钥在本进程内已知有效则放行（不设 Retry-After、不标拒绝原因），否则照旧拒绝。
// 返回 true 表示调用方应输出 429 并结束。
func rejectInvalidAuthAbuseUnlessCached(c *gin.Context, svc invalidAuthCacheBypassService, extract func(*gin.Context) string) bool {
	if c == nil || isNilInvalidAuthService(svc) {
		return false
	}
	retry, blocked := svc.CheckInvalidAuthAbuse(invalidAuthClientKey(c))
	if !blocked {
		return false
	}
	if extract != nil && !apiKeyHeadersTooLarge(c) {
		if key := extract(c); key != "" && svc.IsKnownValidAPIKeyLocal(key) {
			svc.RecordInvalidAuthCacheBypass()
			c.Set(invalidAuthCacheBypassContextKey, retry)
			return false
		}
	}
	markInvalidAuthBlocked(c, retry)
	return true
}

// extractAPIKeyFromHeaders 复刻 api_key_auth.go 内联的请求头取密钥顺序（不读 query）：
// Authorization Bearer（去空格）→ x-api-key 原值 → x-goog-api-key 原值。
func extractAPIKeyFromHeaders(c *gin.Context) string {
	if c == nil {
		return ""
	}
	var key string
	if authHeader := c.GetHeader("Authorization"); authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			key = strings.TrimSpace(parts[1])
		}
	}
	if key == "" {
		key = c.GetHeader("x-api-key")
	}
	if key == "" {
		key = c.GetHeader("x-goog-api-key")
	}
	return key
}

func invalidAuthCacheBypassRetry(c *gin.Context) (time.Duration, bool) {
	if c == nil {
		return 0, false
	}
	v, ok := c.Get(invalidAuthCacheBypassContextKey)
	if !ok {
		return 0, false
	}
	retry, ok := v.(time.Duration)
	return retry, ok
}

func rememberValidAPIKeyForBypass(svc *service.APIKeyService, key string) {
	if svc == nil {
		return
	}
	svc.RememberValidAPIKey(key)
}

func forgetValidAPIKeyForBypass(svc *service.APIKeyService, key string) {
	if svc == nil {
		return
	}
	svc.ForgetValidAPIKey(key)
}

// abortIfBypassedKeyNotFound 在 GetByKey 返回 ErrAPIKeyNotFound 时调用：总是移除指纹；
// 若本请求是封禁期放行的，则改回封禁 429（由 abort 输出该入口的 429 响应），撤销放行计数，返回 true。
func abortIfBypassedKeyNotFound(c *gin.Context, svc *service.APIKeyService, key string, abort func(*gin.Context)) bool {
	forgetValidAPIKeyForBypass(svc, key)
	retry, bypassed := invalidAuthCacheBypassRetry(c)
	if !bypassed {
		return false
	}
	c.Set(invalidAuthCacheBypassContextKey, nil) // gin 1.9 无 Delete；置 nil 使标记失效
	if svc != nil {
		svc.UndoInvalidAuthCacheBypass()
	}
	markInvalidAuthBlocked(c, retry)
	abort(c)
	return true
}

func abortInvalidAuthRateLimited(c *gin.Context) {
	AbortWithError(c, http.StatusTooManyRequests, "INVALID_AUTH_RATE_LIMITED", "Too many invalid authentication attempts; retry later")
}

func abortInvalidAuthRateLimitedGoogle(c *gin.Context) {
	abortWithGoogleError(c, http.StatusTooManyRequests, "Too many invalid authentication attempts; retry later")
}

func appendInvalidAuthCacheBypassField(c *gin.Context, fields []zap.Field) []zap.Field {
	if _, ok := invalidAuthCacheBypassRetry(c); ok {
		fields = append(fields, zap.Bool(invalidAuthCacheBypassContextKey, true))
	}
	return fields
}
