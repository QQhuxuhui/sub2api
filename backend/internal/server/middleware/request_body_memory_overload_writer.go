package middleware

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/gin-gonic/gin"
)

// writeRequestBodyMemoryOverload 按入口协议输出请求体预算耗尽的 503。
//
// Google、Anthropic 协议沿用各自的通用写入器；OpenAI 协议的通用写入器固定写
// invalid_request_error / model_not_found，客户端会把它当成不可重试的请求错误，
// 所以这里单独输出 service_unavailable，与 handler 在改写阶段的输出同形。
func writeRequestBodyMemoryOverload(c *gin.Context, message string) {
	path := ""
	if c.Request != nil {
		// 调用点先行给出的原因（handoff、patch）不会被覆盖。
		bodyobs.NoteBudgetReject(c.Request.Context(), bodyobs.RejectIngress)
	}
	if c.Request != nil && c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	switch {
	case strings.HasPrefix(path, "/v1beta") || strings.HasPrefix(path, "/antigravity/v1beta"):
		GoogleErrorWriter(c, http.StatusServiceUnavailable, message)
	case strings.Contains(path, "/messages"):
		AnthropicErrorWriter(c, http.StatusServiceUnavailable, message)
	default:
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": gin.H{
				"message": message,
				"type":    "service_unavailable",
			},
		})
	}
}
