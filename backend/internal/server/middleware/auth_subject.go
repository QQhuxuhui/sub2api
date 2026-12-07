package middleware

import "github.com/gin-gonic/gin"

// AuthSubject is the minimal authenticated identity stored in gin context.
// Decision: {UserID int64, Concurrency int}
type AuthSubject struct {
	UserID      int64
	Concurrency int
}

func GetAuthSubjectFromContext(c *gin.Context) (AuthSubject, bool) {
	value, exists := c.Get(string(ContextKeyUser))
	if !exists {
		return AuthSubject{}, false
	}
	subject, ok := value.(AuthSubject)
	return subject, ok
}

func GetUserRoleFromContext(c *gin.Context) (string, bool) {
	value, exists := c.Get(string(ContextKeyUserRole))
	if !exists {
		return "", false
	}
	role, ok := value.(string)
	return role, ok
}

// GetAuthTokenVersionFromContext 返回 jwtAuth 已核对通过的 JWT token_version。
// 仅在 jwtAuth 认证的请求中存在；API Key / 管理员密钥认证路径返回 false。
func GetAuthTokenVersionFromContext(c *gin.Context) (int64, bool) {
	value, exists := c.Get(string(ContextKeyAuthTokenVersion))
	if !exists {
		return 0, false
	}
	tv, ok := value.(int64)
	return tv, ok
}
