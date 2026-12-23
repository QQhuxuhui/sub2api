package handler

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// openAIStickyMagnetContextForChatBody：Chat Completions 入口兼容 Responses
// 形状请求体，且会原样保留 previous_response_id，但调度时传入的是空 ID；
// 带非空 previous_response_id 的请求整轮选号都不回流。
func openAIStickyMagnetContextForChatBody(ctx context.Context, body []byte) context.Context {
	if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) == "" {
		return ctx
	}
	return service.WithOpenAIStickyMagnetDisabled(ctx)
}

// OpenAI 优先回流（dev 二开）的账号成败采样：只在三条文本主路径
// （Responses / ChatCompletions / Messages）已有调度上报旁各加一行调用。

const openAIStickyMagnetFailedAccountsKey = "openai_sticky_magnet_failed_accounts"

// recordOpenAIStickyMagnetSuccess 记一次真实上游成功。
func (h *OpenAIGatewayHandler) recordOpenAIStickyMagnetSuccess(c *gin.Context, groupID *int64, account *service.Account, result *service.OpenAIForwardResult) {
	if h == nil || h.gatewayService == nil || c == nil || c.Request == nil || result == nil || !result.SucceededForScheduling() {
		return
	}
	h.gatewayService.RecordOpenAIStickyMagnetOutcome(c.Request.Context(), groupID, account, true)
}

// recordOpenAIStickyMagnetFailure 记一次与账号有关的上游失败；客户端已断开
// 不记，同一请求对同一账号只记一条（同号重试不重复）。
func (h *OpenAIGatewayHandler) recordOpenAIStickyMagnetFailure(c *gin.Context, groupID *int64, account *service.Account, failoverErr *service.UpstreamFailoverError) {
	if h == nil || h.gatewayService == nil || c == nil || c.Request == nil || account == nil {
		return
	}
	if c.Request.Context().Err() != nil || !service.OpenAIStickyMagnetFailureCountable(failoverErr) {
		return
	}
	recorded, _ := c.Get(openAIStickyMagnetFailedAccountsKey)
	seen, _ := recorded.(map[int64]struct{})
	if seen == nil {
		seen = make(map[int64]struct{})
		c.Set(openAIStickyMagnetFailedAccountsKey, seen)
	}
	if _, dup := seen[account.ID]; dup {
		return
	}
	seen[account.ID] = struct{}{}
	h.gatewayService.RecordOpenAIStickyMagnetOutcome(c.Request.Context(), groupID, account, false)
}
