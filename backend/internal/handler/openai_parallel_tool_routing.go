package handler

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// markOpenAIParallelToolRouting 在多工具请求上标记并行工具软排除（gptniubi 二开，见
// service/openai_parallel_tool_routing.go）：仅 OpenAI 平台、非 Codex 官方客户端、声明 ≥2 个工具
// 且未显式关闭并行时返回带标记的 ctx，否则原样返回。须在选号循环之前调用，使 failover 重选号复用。
func markOpenAIParallelToolRouting(c *gin.Context, ctx context.Context, platform string, format service.OpenAIParallelToolRequestFormat, body []byte) context.Context {
	if c == nil || platform != service.PlatformOpenAI {
		return ctx
	}
	if openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) {
		return ctx
	}
	if !service.OpenAIRequestNeedsParallelTools(format, body) {
		return ctx
	}
	return service.WithOpenAIParallelToolRouting(ctx)
}
