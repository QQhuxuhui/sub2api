//go:build unit

package handler

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 请求体缓冲观测在处理器层的挂点：外层转发前的 NoteAttempt、成功出口的
// NoteOutcome、改写阶段预算拒绝的 NoteBudgetReject。

type bodyBufferHandlerProbe struct {
	agg *bodyobs.Aggregator
	req *bodyobs.Request
}

// attachBodyBufferProbe 像入口包裹层那样给请求挂上观测对象。
func attachBodyBufferProbe(c *gin.Context) *bodyBufferHandlerProbe {
	agg := bodyobs.NewAggregator(nil, true)
	_, gen := agg.State()
	req := bodyobs.NewRequest(agg, gen)
	c.Request = c.Request.WithContext(bodyobs.WithRequest(c.Request.Context(), req))
	return &bodyBufferHandlerProbe{agg: agg, req: req}
}

func (p *bodyBufferHandlerProbe) settle(t *testing.T, retryCovered bool) bodyobs.Snapshot {
	t.Helper()
	p.req.Settle(bodyobs.Settlement{GroupID: 1, Entrance: "POST /v1/responses", RetryCovered: retryCovered})
	var merged bodyobs.Snapshot
	for _, snap := range p.agg.Seal(true) {
		merged.Totals = append(merged.Totals, snap.Totals...)
		merged.RetryTotal.Add(snap.RetryTotal)
		merged.Wait.Add(snap.Wait)
	}
	return merged
}

func TestBodyBufferResponsesLoopCountsAttemptsAndOutcome(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("换号后成功", func(t *testing.T) {
		upstream := newAstraProCapturedUpstream(upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
		h := newOpenAIResponsesFailoverTestHandler(t, upstream)
		enableFailoverPolicy(t, h, []int64{failoverTestGroupID})
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		probe := attachBodyBufferProbe(c)

		h.Responses(c)

		require.Equal(t, http.StatusOK, rec.Code)
		snap := probe.settle(t, true)
		require.Equal(t, bodyobs.RetryCell{Requests: 1, Succeeded: 1}, snap.RetryTotal)
		// 测试用的上游桩不经过标准传输：两次上游调用都按「没有观察到发送」终结。
		require.Equal(t, int64(2), snap.Wait.CallsWithoutSend)
		require.Zero(t, snap.Wait.Paired+snap.Wait.SendsUnpaired)
	})

	t.Run("换号耗尽仍失败", func(t *testing.T) {
		upstream := newAstraProCapturedUpstream(upstreamJSON(http.StatusBadRequest, encryptedErrorBody), upstreamJSON(http.StatusBadRequest, encryptedErrorBody))
		h := newOpenAIResponsesFailoverTestHandler(t, upstream)
		enableFailoverPolicy(t, h, []int64{failoverTestGroupID})
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		probe := attachBodyBufferProbe(c)

		h.Responses(c)

		require.Equal(t, http.StatusBadRequest, rec.Code)
		snap := probe.settle(t, true)
		require.Equal(t, bodyobs.RetryCell{Requests: 1, Failed: 1}, snap.RetryTotal)
	})

	t.Run("一次成功不进入重试统计", func(t *testing.T) {
		upstream := newAstraProCapturedUpstream(astra200())
		h := newOpenAIResponsesFailoverTestHandler(t, upstream)
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		probe := attachBodyBufferProbe(c)

		h.Responses(c)

		require.Equal(t, http.StatusOK, rec.Code)
		snap := probe.settle(t, true)
		require.Zero(t, snap.RetryTotal.Requests)
		require.Equal(t, int64(1), snap.Wait.CallsWithoutSend)
	})

	// 真实循环：第一次转发失败换号，第二次上游流式正常结束，但向客户端写响应失败。
	// 流式转发会继续把上游读完、照常计费并返回 nil 错误，handler 走到成功出口。
	t.Run("换号后下游写失败不算成功", func(t *testing.T) {
		upstream := newAstraProCapturedUpstream(upstreamJSON(http.StatusBadRequest, encryptedErrorBody), preludeUpstreamStream())
		h := newOpenAIResponsesFailoverTestHandler(t, upstream)
		enableFailoverPolicy(t, h, []int64{failoverTestGroupID})
		c, _ := newAstraProFailoverContext(t, astraProRequestBody)
		probe := attachBodyBufferProbe(c)
		gone := &bodyBufferGoneWriter{ResponseWriter: c.Writer, req: probe.req}
		c.Writer = gone

		h.Responses(c)

		_, accountIDs, _ := upstream.snapshot()
		require.ElementsMatch(t, []int64{1, 2}, accountIDs)
		require.Positive(t, gone.failed, "第二次转发确实尝试过向客户端写")
		snap := probe.settle(t, true)
		require.Equal(t, bodyobs.RetryCell{Requests: 1, Canceled: 1}, snap.RetryTotal)
	})

	t.Run("没有观测对象时处理结果不变", func(t *testing.T) {
		upstream := newAstraProCapturedUpstream(upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
		h := newOpenAIResponsesFailoverTestHandler(t, upstream)
		enableFailoverPolicy(t, h, []int64{failoverTestGroupID})
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)

		h.Responses(c)

		_, accountIDs, _ := upstream.snapshot()
		require.ElementsMatch(t, []int64{1, 2}, accountIDs)
		require.Equal(t, http.StatusOK, rec.Code)
	})
}

func TestBodyBufferImagesLoopCountsAttempts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &openAIImagesFailoverHTTPUpstream{}
	handler := newOpenAIImagesSizeRoutingTestHandler(t, []service.Account{
		newOpenAIImagesSizeRoutingAccount(2, "4K"),
		newOpenAIImagesSizeRoutingAccount(3, "4K"),
	}, upstream)
	rec, c := newBodyBufferImagesContext(3141, `{"model":"gpt-image-1","prompt":"draw a cat","size":"2880x2880"}`)
	probe := attachBodyBufferProbe(c)

	handler.Images(c)

	require.Equal(t, http.StatusBadGateway, rec.Code, "桩上游每次都失败")
	require.Equal(t, []int64{2, 3}, upstream.calls())
	snap := probe.settle(t, true)
	require.Equal(t, bodyobs.RetryCell{Requests: 1, Failed: 1}, snap.RetryTotal)
}

func TestBodyBufferPatchRejectIsMarked(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &OpenAIGatewayHandler{}
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	probe := attachBodyBufferProbe(c)

	require.False(t, h.handleForwardRequestBodyMemoryOverload(c, nil, false))
	require.True(t, h.handleForwardRequestBodyMemoryOverload(c, pkghttputilErrBudget(), false))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	snap := probe.settle(t, true)
	require.Len(t, snap.Totals, 1)
	require.Equal(t, int64(1), snap.Totals[0].RejectPatch)
	require.Zero(t, snap.Totals[0].RejectIngress)
}

// 七个外层转发循环的挂点数量与位置。循环本身的端到端行为由上面两个真实循环
// 的用例覆盖；其余循环没有现成的端到端搭建，用源码结构守住挂点不被合并冲突
// 悄悄删掉或挪位。
func TestBodyBufferHookPlacement(t *testing.T) {
	const attempt = "bodyobs.NoteAttempt(c.Request.Context())"
	const outcome = "bodyobs.NoteOutcome(c.Request.Context(), result != nil && result.ClientDisconnect)"
	cases := []struct {
		file     string
		attempts int
		outcomes int
		// 每一对 (before, after) 断言 before 紧挨着出现在 after 的上一行。
		adjacent [][2]string
	}{
		{"openai_gateway_handler.go", 2, 2, [][2]string{
			// v0.2.30 合并后：NoteAttempt 之后先以 park 后的 ctx 叠加池平台/video lease 再 Forward。
			{attempt, "// forwardCtx 以 park 返回的 ctx（携带落盘尝试对象）为底"},
			{attempt, "// 池请求的 attempt 局部 ctx 携带选中平台：forward 内渠道定价作用域与"},
			{outcome, `reqLog.Debug("openai.request_completed",`},
			{outcome, `reqLog.Debug("openai_messages.request_completed",`},
		}},
		{"openai_chat_completions.go", 1, 1, [][2]string{
			{attempt, "// 池请求的 attempt 局部 ctx 携带选中平台：forward 内渠道定价作用域与"},
			{outcome, `reqLog.Debug("openai_chat_completions.request_completed",`},
		}},
		{"openai_images.go", 1, 1, [][2]string{
			{attempt, "return h.gatewayService.ForwardImages("},
			{outcome, `reqLog.Debug("openai.images.request_completed",`},
		}},
		{"grok_media.go", 1, 1, [][2]string{
			{attempt, "result, err := func() (*service.OpenAIForwardResult, error) {"},
			{outcome, `reqLog.Debug("grok_media.request_completed",`},
		}},
		// v0.2.30 合并：池委派分支（openAIGatewayService.Forward）也记一次尝试。
		{"gateway_handler_responses.go", 3, 1, [][2]string{
			{attempt, "result, err = h.antigravityGatewayService.ForwardAsResponses("},
			{attempt, "openAIResult, delegateErr := h.openAIGatewayService.Forward(attemptCtx, c, account, forwardBody)"},
			{attempt, "result, err = h.gatewayService.ForwardAsResponses("},
		}},
		{"gateway_handler_chat_completions.go", 4, 1, [][2]string{
			{attempt, "result, err = h.geminiCompatService.ForwardAsChatCompletions("},
			{attempt, "result, err = h.antigravityGatewayService.ForwardAsChatCompletions("},
			{attempt, "result, err = h.gatewayService.ForwardAsChatCompletions("},
		}},
	}
	for _, tc := range cases {
		raw, err := os.ReadFile(tc.file)
		require.NoError(t, err)
		src := string(raw)
		require.Equal(t, tc.attempts, strings.Count(src, attempt), "%s NoteAttempt", tc.file)
		require.Equal(t, tc.outcomes, strings.Count(src, outcome), "%s NoteOutcome", tc.file)
		lines := strings.Split(src, "\n")
		for _, pair := range tc.adjacent {
			found := false
			for i := 1; i < len(lines); i++ {
				if strings.Contains(lines[i], pair[1]) && strings.TrimSpace(lines[i-1]) == pair[0] {
					found = true
					break
				}
			}
			require.True(t, found, "%s: %q 应紧挨在 %q 之前", tc.file, pair[0], pair[1])
		}
	}
}
