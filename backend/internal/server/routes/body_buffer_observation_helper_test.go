//go:build unit

package routes

import (
	"reflect"

	"github.com/gin-gonic/gin"
)

func reflectFuncPointer(fn gin.HandlerFunc) uintptr { return reflect.ValueOf(fn).Pointer() }

// expectedBodyBufferRetryRoutes 是 RegisterGatewayRoutes 注册的路由里参与重试统计
// 的全部 POST 路由模板（已排序）。
var expectedBodyBufferRetryRoutes = []string{
	"/backend-api/codex/responses",
	"/backend-api/codex/responses/*subpath",
	"/chat/completions",
	"/images/edits",
	"/images/generations",
	"/responses",
	"/responses/*subpath",
	"/v1/chat/completions",
	"/v1/images/edits",
	"/v1/images/generations",
	"/v1/messages",
	"/v1/responses",
	"/v1/responses/*subpath",
}
