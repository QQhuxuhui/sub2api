package handler

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// 本文件是请求体落盘在 Responses 处理器一侧的全部逻辑：把处理器手里的原文交给
// 请求级落盘对象保管、需要时取回、以及读回失败时的本地故障响应。状态与规则都在
// service 包的 openai_body_spill.go；这里只负责处理器自己的变量与 gin 上下文。

const (
	// 预先算好的 cyber 会话封禁数据，供原文已不在内存时记录使用。
	openAIBodySpillCyberBlockKey = "openai_body_spill_cyber_block"
	// 本次请求以本地读回故障结束：ops 记录不应归到任何上游账号。
	openAIBodySpillLocalFaultKey = "openai_body_spill_local_fault"
)

// takeBytes 取走 *p 并把它置空，使调用方的变量不再引用这段内存。
func takeBytes(p *[]byte) []byte {
	b := *p
	*p = nil
	return b
}

// beginResponsesBodySpill 判断这次请求是否成为落盘候选。不是候选时返回 nil，其
// 所有方法都是空操作。
func (h *OpenAIGatewayHandler) beginResponsesBodySpill(c *gin.Context, apiKey *service.APIKey, userID int64, body, sessionHashBody, forwardBody []byte) *service.OpenAIBodySpill {
	control := h.gatewayService.RequestBodySpill()
	if control == nil || apiKey == nil || apiKey.GroupID == nil {
		return nil
	}
	var ingress []byte
	if preread, ok := c.Request.Body.(*pkghttputil.PrereadBody); ok {
		ingress = preread.Bytes()
	}
	return control.Begin(service.OpenAIBodySpillInput{
		Context:     c.Request.Context(),
		GroupID:     *apiKey.GroupID,
		UserID:      userID,
		Body:        body,
		SessionBody: sessionHashBody,
		ForwardBody: forwardBody,
		IngressBody: ingress,
	})
}

// restoreResponsesBodySpill 在每次尝试之前把原文交还处理器的三份正文；原文已不在
// 内存时先从磁盘读回。返回 false 表示请求已经结束（本地故障已写出响应，或客户端
// 已取消），调用方应直接 return。
func (h *OpenAIGatewayHandler) restoreResponsesBodySpill(c *gin.Context, spill *service.OpenAIBodySpill, streamStarted bool, body, sessionHashBody, forwardBody *[]byte) bool {
	if !spill.Active() {
		return true
	}
	result, ok := spill.Restore(c.Request.Context())
	if !ok {
		if !result.Canceled {
			h.handleResponsesSpillReadFault(c, streamStarted)
		}
		return false
	}
	*body, *sessionHashBody, *forwardBody = result.Body, result.Body, result.Body
	// 未接入落盘的转发分支仍可能读入站请求体：原文在内存时让它保持可读。
	if preread, isPreread := c.Request.Body.(*pkghttputil.PrereadBody); !isPreread || !sameByteSlice(preread.Bytes(), result.Body) {
		c.Request.Body = pkghttputil.NewPrereadBody(result.Body)
	}
	return true
}

// parkResponsesBodySpill 在调用 Forward 之前让处理器交出它对原文的全部引用，并
// 返回带着尝试对象的 ctx。之后原文只由落盘对象持有：发出的改写副本就绪且写盘
// 成功后，它就可以离开内存。
func (h *OpenAIGatewayHandler) parkResponsesBodySpill(c *gin.Context, spill *service.OpenAIBodySpill, apiKeyID int64, body, sessionHashBody, forwardBody *[]byte, shortener *openAICallIDShortener) context.Context {
	ctx := c.Request.Context()
	if !spill.Active() {
		return ctx
	}
	hashBody, cyberBody := *body, *sessionHashBody
	ctx = spill.Park(ctx,
		func() string { return service.HashUsageRequestPayload(hashBody) },
		func() service.CyberSessionBlock { return buildCyberSessionBlock(apiKeyID, c, cyberBody) },
	)
	if block, ok := spill.CyberBlock(); ok {
		c.Set(openAIBodySpillCyberBlockKey, block)
	}
	*body, *sessionHashBody, *forwardBody = nil, nil, nil
	// call_id 缩短的缓存指向原文；清掉它，下一次尝试重新计算。
	shortener.src, shortener.out, shortener.cached = nil, nil, false
	if preread, ok := c.Request.Body.(*pkghttputil.PrereadBody); ok {
		preread.Release()
	}
	c.Request.Body = http.NoBody
	return ctx
}

// cyberSessionBlockFor 返回 cyber 会话封禁数据：落盘请求用释放原文之前预先算好
// 的那份，其余请求照旧由正文现算。
func cyberSessionBlockFor(c *gin.Context, apiKeyID int64, body []byte) service.CyberSessionBlock {
	if c != nil {
		if value, ok := c.Get(openAIBodySpillCyberBlockKey); ok {
			if block, ok := value.(service.CyberSessionBlock); ok {
				return block
			}
		}
	}
	return buildCyberSessionBlock(apiKeyID, c, body)
}

// handleResponsesSpillReadFault 在原文读不回来时结束请求。这是本地故障：不换号、
// 不处罚任何账号；尚未向客户端写出内容时返回可重试的 503，已写出时走流内错误。
func (h *OpenAIGatewayHandler) handleResponsesSpillReadFault(c *gin.Context, streamStarted bool) {
	// 先标记，再写响应：ops 记录在响应写出时组装。
	c.Set(openAIBodySpillLocalFaultKey, true)
	// 访问日志从请求 ctx 取账号：这次失败不属于上一个被选中的账号。
	c.Set(opsAccountIDKey, int64(0))
	if c.Request != nil {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.AccountID, int64(0)))
	}
	// Stop compact heartbeats before inspecting or writing the response headers.
	if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		streamStarted = true
	}
	streamStarted = streamStarted || c.Writer.Written()
	if !c.Writer.Written() {
		c.Header("Retry-After", "1")
	}
	h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "service_unavailable",
		"Request body could not be restored for another attempt; retry later", streamStarted)
	c.Abort()
}

// suppressOpsUpstreamAttributionForLocalSpillFault 让本地读回故障的 ops 记录不带
// 任何上游归因：上一个账号此前的真实失败是另一回事，这条记录说的是本机读不回
// 请求体。在记录组装完成、入队之前调用。
func suppressOpsUpstreamAttributionForLocalSpillFault(c *gin.Context, entry *service.OpsInsertErrorLogInput) {
	if c == nil || entry == nil || !c.GetBool(openAIBodySpillLocalFaultKey) {
		return
	}
	entry.AccountID = nil
	entry.UpstreamEndpoint = ""
	entry.UpstreamModel = ""
	entry.UpstreamStatusCode = nil
	entry.UpstreamErrorMessage = nil
	entry.UpstreamErrorDetail = nil
	entry.UpstreamErrors = nil
	entry.ErrorPhase = "internal"
	entry.ErrorOwner = "platform"
	entry.ErrorSource = "gateway"
}
