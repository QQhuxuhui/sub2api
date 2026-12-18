package handler

// 文件透传 handler 侧（gptniubi 二开，逻辑见 service/openai_file_passthrough*.go）：
// /v1/files 上传删除入口、/v1/responses 文件号识别与钉号、响应里上游文件号回写。

import (
	"bytes"
	"net/http"
	"sort"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

var openAIFilePassthroughUploadTimeout = 2 * time.Minute // 测试可调短

// handleOpenAIFilePassthroughUpload 在本组启用透传时接管 POST /v1/files；返回 false 走原逻辑。
func (h *OpenAIGatewayHandler) handleOpenAIFilePassthroughUpload(c *gin.Context, apiKey *service.APIKey) bool {
	if h == nil || h.gatewayService == nil || apiKey == nil {
		return false
	}
	capability := openAIResponsesRequiredCapabilityForRequest(false, false, service.PlatformOpenAI)
	// 整体读取截止时间：客户端传一半停住时打断阻塞读取，尽快释放账号槽位（与本站上传同机制）。
	uploadBody, stopDeadline := openaivideo.NewUploadDeadlineReader(c.Writer, c.Request.Body, openAIFilePassthroughUploadTimeout)
	status, body, handled := h.gatewayService.UploadOpenAIFilePassthrough(
		c.Request.Context(), apiKey, capability, uploadBody,
		c.GetHeader("Content-Type"), c.Request.ContentLength, c.GetHeader("User-Agent"),
	)
	stopDeadline()
	if !handled {
		return false
	}
	if status >= 400 {
		// 请求体可能只读了一部分，连接不再复用。
		c.Header("Connection", "close")
		openaivideo.RejectUnread(c)
	}
	c.Data(status, "application/json", body)
	return true
}

// handleOpenAIFilePassthroughDelete 接管本站文件号的 DELETE /v1/files/:file_id；返回 false 走原逻辑。
func (h *OpenAIGatewayHandler) handleOpenAIFilePassthroughDelete(c *gin.Context, apiKey *service.APIKey) bool {
	if h == nil || h.gatewayService == nil || apiKey == nil {
		return false
	}
	status, body, handled := h.gatewayService.DeleteOpenAIFilePassthrough(c.Request.Context(), apiKey, c.Param("file_id"))
	if !handled {
		return false
	}
	c.Data(status, "application/json", body)
	return true
}

// prepareResponsesFilePassthrough 识别请求里的本站文件号：命中时把 forwardBody 里的文件号换成
// 上游号、在请求 ctx 上装钉号、记 instructions 原值、换上文件号回写 writer。
// 返回 (钉号命中, 已写错误响应, 请求结束时调用的收尾函数)。
func (h *OpenAIGatewayHandler) prepareResponsesFilePassthrough(
	c *gin.Context,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	body []byte,
	previousResponseID string,
	forwardBody *[]byte,
) (bool, bool, func()) {
	if h == nil || h.gatewayService == nil || apiKey == nil || !openaivideo.MayContainVideoReference(body) {
		return false, false, nil
	}
	refs := service.OpenAIVideoReferenceFileIDs(body)
	if len(refs) == 0 {
		return false, false, nil
	}
	owner, ownerOK := videoCallerOwner(subject, apiKey)
	store := h.gatewayService.VideoStore()
	localHas := func(id string) bool { return store != nil && store.HasFile(owner, ownerOK, id) }
	ctx := c.Request.Context()
	res := h.gatewayService.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, refs, localHas)
	if res.Status != 0 {
		h.errorResponse(c, res.Status, res.ErrType, res.Message)
		return false, true, nil
	}
	if !res.Pinned {
		return false, false, nil
	}
	if previousResponseID != "" {
		if bound, err := h.gatewayService.LookupPreviousResponseAccountID(ctx, apiKey.GroupID, previousResponseID); err == nil && bound > 0 && bound != res.AccountID {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error",
				"The uploaded video and previous_response_id belong to different sessions; start a new conversation")
			return false, true, nil
		}
	}
	rewritten, err := service.RewriteOpenAIFilePassthroughBody(*forwardBody, res.Swaps)
	if err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Invalid video reference")
		return false, true, nil
	}
	*forwardBody = rewritten
	c.Request = c.Request.WithContext(h.gatewayService.WithOpenAIFilePassthroughPin(ctx, apiKey.GroupID, res.AccountID, res.FP))
	service.MarkOpenAIFilePassthroughInstructions(c, res.AccountID, body)
	reverse := make(map[string]string, len(res.Swaps))
	for ours, upstream := range res.Swaps {
		reverse[upstream] = ours
	}
	w := newOpenAIFileIDSwapWriter(c.Writer, reverse)
	c.Writer = w
	reqLog.Info("openai.file_passthrough_pinned", zap.Int64("account_id", res.AccountID), zap.Int("files", len(res.Swaps)))
	return true, false, w.finish
}

// recheckResponsesFilePin 在拿到槽位后复核钉号账号，并把转发对象换成通过利润终检的
// selection.Account。返回 false 时已释放槽位并写出错误。
func (h *OpenAIGatewayHandler) recheckResponsesFilePin(
	c *gin.Context,
	account **service.Account,
	selection *service.AccountSelectionResult,
	release func(),
	forwardModel string,
	capability service.OpenAIEndpointCapability,
	streamStarted bool,
) bool {
	if selection != nil && selection.Account != nil {
		*account = selection.Account
	}
	status, errType, message, ok := h.gatewayService.RecheckOpenAIFilePinAccount(c.Request.Context(), *account, forwardModel, capability)
	if ok {
		return true
	}
	if release != nil {
		release()
	}
	h.handleStreamingAwareError(c, status, errType, message, streamStarted)
	return false
}

// openAIFileIDSwapWriter 把响应里出现的上游文件号整串换回本站文件号，覆盖全部写出路径。
// 末尾恰好是某个上游号前缀的字节暂存到下一次写入（跨块匹配）；Flush 不提交这部分，
// finish 在请求结束时原样写出。Write/WriteString 返回调用方传入的原长度。
type openAIFileIDSwapWriter struct {
	gin.ResponseWriter
	from  [][]byte // 上游号，长度降序（最长匹配优先）
	to    [][]byte
	carry []byte
}

func newOpenAIFileIDSwapWriter(w gin.ResponseWriter, reverse map[string]string) *openAIFileIDSwapWriter {
	keys := make([]string, 0, len(reverse))
	for k := range reverse {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	sw := &openAIFileIDSwapWriter{ResponseWriter: w}
	for _, k := range keys {
		sw.from = append(sw.from, []byte(k))
		sw.to = append(sw.to, []byte(reverse[k]))
	}
	return sw
}

func (w *openAIFileIDSwapWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *openAIFileIDSwapWriter) replace(buf []byte) []byte {
	var out []byte
	i := 0
	for i < len(buf) {
		matched := -1
		for k, from := range w.from {
			if bytes.HasPrefix(buf[i:], from) {
				matched = k
				break
			}
		}
		if matched < 0 {
			if out != nil {
				out = append(out, buf[i])
			}
			i++
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(buf))
			out = append(out, buf[:i]...)
		}
		out = append(out, w.to[matched]...)
		i += len(w.from[matched])
	}
	if out == nil {
		return buf
	}
	return out
}

// heldSuffix 返回 out 末尾可能是某个上游号前缀（不完整）的最长字节数。
func (w *openAIFileIDSwapWriter) heldSuffix(out []byte) int {
	maxLen := 0
	for _, from := range w.from {
		if len(from)-1 > maxLen {
			maxLen = len(from) - 1
		}
	}
	if maxLen > len(out) {
		maxLen = len(out)
	}
	for k := maxLen; k > 0; k-- {
		tail := out[len(out)-k:]
		for _, from := range w.from {
			if len(from) > k && bytes.HasPrefix(from, tail) {
				return k
			}
		}
	}
	return 0
}

func (w *openAIFileIDSwapWriter) emit(p []byte, final bool) error {
	buf := p
	if len(w.carry) > 0 {
		buf = append(append(make([]byte, 0, len(w.carry)+len(p)), w.carry...), p...)
		w.carry = nil
	}
	if len(buf) == 0 {
		return nil
	}
	out := w.replace(buf)
	hold := 0
	if !final {
		hold = w.heldSuffix(out)
	}
	if n := len(out) - hold; n > 0 {
		if _, err := w.ResponseWriter.Write(out[:n]); err != nil {
			return err
		}
	}
	if hold > 0 {
		w.carry = append([]byte(nil), out[len(out)-hold:]...)
	}
	return nil
}

func (w *openAIFileIDSwapWriter) Write(p []byte) (int, error) {
	if err := w.emit(p, false); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *openAIFileIDSwapWriter) WriteString(s string) (int, error) {
	if err := w.emit([]byte(s), false); err != nil {
		return 0, err
	}
	return len(s), nil
}

// finish 写出暂存的尾部字节（请求结束时调用）。
func (w *openAIFileIDSwapWriter) finish() {
	if len(w.carry) == 0 {
		return
	}
	_ = w.emit(nil, true)
	w.ResponseWriter.Flush()
}
