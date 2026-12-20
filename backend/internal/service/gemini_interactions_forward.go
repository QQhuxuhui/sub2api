package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// 看门狗参数；测试可调小。
var (
	geminiInteractionsWatchdogTick     = time.Second
	geminiInteractionsClientGoneCap    = 10 * time.Minute
	geminiInteractionsDefaultIdleLimit = 300 * time.Second
)

// geminiInteractionsPendingLimit 是流式确认会话前暂存事件的上限。
const geminiInteractionsPendingLimit = 1 << 20

const (
	geminiInteractionsMsgUnknownSent    = "Upstream connection failed after the request was sent; the interaction may or may not have been created"
	geminiInteractionsMsgUnknownStream  = "Upstream stream ended before the interaction was confirmed; it may or may not have been created"
	geminiInteractionsMsgInvalidID      = "Upstream returned an invalid interaction id"
	geminiInteractionsMsgInvalidBody    = "Invalid upstream interaction response"
	geminiInteractionsMsgReadFailed     = "Failed to read upstream interaction response"
	geminiInteractionsMsgTimedOut       = "Upstream request timed out"
	geminiInteractionsMsgStalled        = "Upstream stream stalled"
	geminiInteractionsMsgTooLarge       = "Upstream response too large"
	geminiInteractionsEventCreated      = "interaction.created"
	geminiInteractionsEventCompleted    = "interaction.completed"
	geminiInteractionsWatchdogIdle      = "idle"
	geminiInteractionsWatchdogClientCap = "client_gone_cap"
)

// errGeminiInteractionsResponseWritten 表示转发层已写出终态响应（或客户端已断开），handler 不再写。
var errGeminiInteractionsResponseWritten = errors.New("gemini interactions response already written")

// GeminiInteractionsForwardInput 是一次 Interactions 上游调用的输入。
type GeminiInteractionsForwardInput struct {
	Method        string // http.MethodPost 或 http.MethodGet
	InteractionID string // GET 用
	Body          []byte // POST 用（已映射模型）
	Stream        bool
	OriginalModel string // 计费模型（渠道映射后）
	MappedModel   string // 账号映射后的上游模型
	// OnInteractionID 拿到会话 id 时写绑定；为 nil 表示不需要绑定（GET 或 store=false）。
	OnInteractionID func(ctx context.Context, id string) error
}

// geminiInteractionsUsage 是上游 usage 原值。
type geminiInteractionsUsage struct {
	available bool
	input     int
	cached    int
	output    int
	thought   int
	toolUse   int
	total     int
}

func parseGeminiInteractionsUsage(u gjson.Result) geminiInteractionsUsage {
	if !u.Exists() || !u.IsObject() {
		return geminiInteractionsUsage{}
	}
	return geminiInteractionsUsage{
		available: true,
		input:     int(u.Get("total_input_tokens").Int()),
		cached:    int(u.Get("total_cached_tokens").Int()),
		output:    int(u.Get("total_output_tokens").Int()),
		thought:   int(u.Get("total_thought_tokens").Int()),
		toolUse:   int(u.Get("total_tool_use_tokens").Int()),
		total:     int(u.Get("total_tokens").Int()),
	}
}

// claudeUsage 按计费口径折算：输入扣缓存、输出含思考；工具 token 不计。
func (u geminiInteractionsUsage) claudeUsage() ClaudeUsage {
	return ClaudeUsage{
		InputTokens:          max(u.input-u.cached, 0),
		CacheReadInputTokens: u.cached,
		OutputTokens:         u.output + u.thought,
	}
}

// geminiInteractionsWatchdog 在客户端断开后限制继续读上游的时长，并在流式数据长时间停顿时取消上游。
type geminiInteractionsWatchdog struct {
	cancel    context.CancelFunc
	clientCtx context.Context
	idleLimit time.Duration // 0 表示不检查停顿
	mu        sync.Mutex
	lastData  time.Time
	idleArmed bool // 停顿检查是否已开始（流式从发出请求起，非流式从收到响应头起）
	reason    string
	stop      chan struct{}
	stopOnce  sync.Once
}

func newGeminiInteractionsWatchdog(clientCtx context.Context, cancel context.CancelFunc, idleLimit time.Duration, armed bool) *geminiInteractionsWatchdog {
	w := &geminiInteractionsWatchdog{cancel: cancel, clientCtx: clientCtx, idleLimit: idleLimit, lastData: time.Now(), idleArmed: armed, stop: make(chan struct{})}
	go w.run()
	return w
}

func (w *geminiInteractionsWatchdog) run() {
	ticker := time.NewTicker(geminiInteractionsWatchdogTick)
	defer ticker.Stop()
	var clientGoneAt time.Time
	for {
		select {
		case <-w.stop:
			return
		case now := <-ticker.C:
			if clientGoneAt.IsZero() && w.clientCtx.Err() != nil && !errors.Is(w.clientCtx.Err(), context.DeadlineExceeded) {
				clientGoneAt = now
			}
			w.mu.Lock()
			last, armed := w.lastData, w.idleArmed
			w.mu.Unlock()
			switch {
			case !clientGoneAt.IsZero() && now.Sub(clientGoneAt) >= geminiInteractionsClientGoneCap:
				w.fire(geminiInteractionsWatchdogClientCap)
				return
			case armed && w.idleLimit > 0 && now.Sub(last) >= w.idleLimit:
				w.fire(geminiInteractionsWatchdogIdle)
				return
			}
		}
	}
}

func (w *geminiInteractionsWatchdog) fire(reason string) {
	w.mu.Lock()
	w.reason = reason
	w.mu.Unlock()
	w.cancel()
}

func (w *geminiInteractionsWatchdog) touch() {
	w.mu.Lock()
	w.lastData = time.Now()
	w.mu.Unlock()
}

// reset 为新一次上游请求重新计时：流式从发出起检查，非流式等到收到响应头再检查。
func (w *geminiInteractionsWatchdog) reset(armed bool) {
	w.mu.Lock()
	w.lastData = time.Now()
	w.idleArmed = armed
	w.mu.Unlock()
}

// arm 开始停顿检查（非流式收到响应头后调用）。
func (w *geminiInteractionsWatchdog) arm() {
	w.mu.Lock()
	w.lastData = time.Now()
	w.idleArmed = true
	w.mu.Unlock()
}

// geminiInteractionsTouchReader 在每次读到数据时刷新看门狗，用于非流式响应体的停顿检查。
type geminiInteractionsTouchReader struct {
	r  io.Reader
	wd *geminiInteractionsWatchdog
}

func (t geminiInteractionsTouchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.wd.touch()
	}
	return n, err
}

func (w *geminiInteractionsWatchdog) firedReason() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reason
}

func (w *geminiInteractionsWatchdog) close() {
	w.stopOnce.Do(func() { close(w.stop) })
}

// geminiInteractionsCall 承载一次调用的共享状态。
type geminiInteractionsCall struct {
	s         *GeminiMessagesCompatService
	c         *gin.Context
	clientCtx context.Context
	upCtx     context.Context
	account   *Account
	in        GeminiInteractionsForwardInput
	wd        *geminiInteractionsWatchdog
	start     time.Time
	requestID string
}

func (call *geminiInteractionsCall) isPost() bool { return call.in.Method != http.MethodGet }

func (call *geminiInteractionsCall) clientGone() bool {
	err := call.clientCtx.Err()
	return err != nil && !errors.Is(err, context.DeadlineExceeded)
}

func (call *geminiInteractionsCall) writeError(status int, message string) {
	if call.clientGone() || call.c.Writer.Written() {
		return
	}
	_ = call.s.writeGoogleError(call.c, status, message)
}

// unknownOutcome 写 5xx 并返回结果未知错误（仅 POST 有副作用）。
func (call *geminiInteractionsCall) unknownOutcome(status int, message, reason string) error {
	call.writeError(status, message)
	ev := OpsUpstreamErrorEvent{
		Platform:    call.account.Platform,
		AccountID:   call.account.ID,
		AccountName: call.account.Name,
		Kind:        "unknown_outcome",
		Message:     reason,
	}
	ev.ProxyID, ev.ProxyName = opsUpstreamProxyAttribution(call.account)
	appendOpsUpstreamError(call.c, ev)
	return &GeminiInteractionUnknownOutcomeError{Reason: reason}
}

// cancelOutcome 处理上游 ctx 被取消/到期：区分网关超时、看门狗停顿与客户端断开后的上限。
func (call *geminiInteractionsCall) cancelOutcome() error {
	status, message := http.StatusGatewayTimeout, geminiInteractionsMsgTimedOut
	switch call.wd.firedReason() {
	case geminiInteractionsWatchdogIdle:
		message = geminiInteractionsMsgStalled
	case geminiInteractionsWatchdogClientCap:
		return errGeminiInteractionsResponseWritten
	}
	if call.isPost() {
		return call.unknownOutcome(status, message, "upstream canceled: "+message)
	}
	call.writeError(status, message)
	return errGeminiInteractionsResponseWritten
}

// upstreamCanceled 判断失败是否源于上游 ctx 被取消或到期（看门狗或网关超时）。
func (call *geminiInteractionsCall) upstreamCanceled(error) bool {
	return call.upCtx.Err() != nil
}

// requestNotDelivered 判断传输错误是否确定发生在请求送达上游之前。
func requestNotDelivered(err error) bool {
	if classifyUpstreamTransportError(err) != upstreamTransportTransient {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	return strings.Contains(err.Error(), "dial tcp")
}

func (call *geminiInteractionsCall) logUsage(stage, interactionID, responseModel string, u geminiInteractionsUsage) {
	logger.L().Info("gemini.interactions.usage",
		zap.Int64("account_id", call.account.ID),
		zap.String("interaction_id", interactionID),
		zap.String("request_id", call.requestID),
		zap.String("model", call.in.OriginalModel),
		zap.String("upstream_model", call.in.MappedModel),
		zap.String("response_model", responseModel),
		zap.String("stage", stage),
		zap.Bool("usage_available", u.available),
		zap.Int("total_input_tokens", u.input),
		zap.Int("total_cached_tokens", u.cached),
		zap.Int("total_output_tokens", u.output),
		zap.Int("total_thought_tokens", u.thought),
		zap.Int("total_tool_use_tokens", u.toolUse),
		zap.Int("total_tokens", u.total),
	)
}

func (call *geminiInteractionsCall) result(u geminiInteractionsUsage, responseModel string, headers http.Header, firstTokenMs *int) *ForwardResult {
	return &ForwardResult{
		RequestID:             call.requestID,
		UpstreamHeaders:       headers,
		Usage:                 u.claudeUsage(),
		Model:                 call.in.OriginalModel,
		UpstreamModel:         call.in.MappedModel,
		UpstreamResponseModel: responseModel,
		Stream:                call.in.Stream,
		Duration:              time.Since(call.start),
		FirstTokenMs:          firstTokenMs,
		ClientDisconnect:      call.clientGone(),
	}
}

// ForwardInteractions 把 Interactions 请求透传到 Gemini API Key 账号的上游。
//
// 返回值约定：
//   - *UpstreamFailoverError：上游明确拒绝，尚未写出，可换号（续接由 handler 转 503）；
//   - *GeminiInteractionBindPersistError：绑定写入失败，尚未写出，handler 写 503；
//   - *GeminiInteractionUnknownOutcomeError：已写出 5xx，结果未知，不得重放；
//   - 其他错误：已写出终态响应或客户端已断开；
//   - 成功：ForwardResult 用于记账（GET 也返回，但 handler 不记账）。
func (s *GeminiMessagesCompatService) ForwardInteractions(ctx context.Context, c *gin.Context, account *Account, in GeminiInteractionsForwardInput) (*ForwardResult, error) {
	if account == nil || account.Type != AccountTypeAPIKey {
		return nil, s.writeGoogleError(c, http.StatusBadRequest, "Interactions API requires a Gemini API Key account")
	}
	apiKey := strings.TrimSpace(account.GetCredential("api_key"))
	if apiKey == "" {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "gemini api_key not configured")
	}
	baseURL, err := s.validateUpstreamBaseURL(account.GetGeminiBaseURL(geminicli.AIStudioBaseURL))
	if err != nil {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, err.Error())
	}
	target := strings.TrimRight(baseURL, "/") + "/v1beta/interactions"
	if in.Method == http.MethodGet {
		target += "/" + url.PathEscape(in.InteractionID)
	} else if in.Stream {
		target += "?alt=sse"
	}

	// 上游请求不随客户端断开而取消（断开后仍要读到最终 usage），但保留网关请求超时。
	base := context.WithoutCancel(ctx)
	var upCtx context.Context
	var cancelUp context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		upCtx, cancelUp = context.WithDeadline(base, deadline)
	} else {
		upCtx, cancelUp = context.WithCancel(base)
	}
	defer cancelUp()
	// 停顿上限：流式从发出请求起检查；非流式要等整轮生成完才有响应头，所以收到响应头后才检查响应体停顿。
	idleLimit := geminiInteractionsDefaultIdleLimit
	if s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		idleLimit = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	wd := newGeminiInteractionsWatchdog(ctx, cancelUp, idleLimit, in.Stream)
	defer wd.close()

	call := &geminiInteractionsCall{s: s, c: c, clientCtx: ctx, upCtx: upCtx, account: account, in: in, wd: wd, start: time.Now()}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	buildReq := func() (*http.Request, error) {
		var body io.Reader
		if in.Method != http.MethodGet {
			body = bytes.NewReader(in.Body)
		}
		req, err := http.NewRequestWithContext(upCtx, in.Method, target, body)
		if err != nil {
			return nil, err
		}
		if in.Method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
		}
		if in.Stream {
			req.Header.Set("Accept", "text/event-stream")
		}
		req.Header.Set("x-goog-api-key", apiKey)
		return req, nil
	}

	var resp *http.Response
	var checkedPolicy *ErrorPolicyResult
	maxAttempts := s.geminiMaxAttemptsPerAccount()
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		checkedPolicy = nil
		if attempt > 1 && call.clientGone() {
			// 客户端已离开：不再发起新的（可能计费的）上游请求。
			return nil, errGeminiInteractionsResponseWritten
		}
		wd.reset(in.Stream)
		req, err := buildReq()
		if err != nil {
			return nil, s.writeGoogleError(c, http.StatusBadGateway, err.Error())
		}
		resp, err = s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
		if err != nil {
			return nil, call.transportError(err)
		}
		// 收到响应头后，任何读体（含错误体）都受停顿检查：按实际读到的字节刷新看门狗。
		wd.arm()
		resp.Body = struct {
			io.Reader
			io.Closer
		}{geminiInteractionsTouchReader{r: resp.Body, wd: wd}, resp.Body}
		if in.Method == http.MethodGet && resp.StatusCode == http.StatusNotFound {
			break
		}
		checked, rebuilt := s.checkErrorPolicyInLoop(upCtx, account, resp, in.MappedModel)
		resp = rebuilt
		checkedPolicy = checked
		if upCtx.Err() != nil {
			_ = resp.Body.Close()
			return nil, call.cancelOutcome()
		}
		if checked != nil && *checked != ErrorPolicyNone {
			break
		}
		if resp.StatusCode >= 400 && s.shouldRetryGeminiUpstreamError(account, resp.StatusCode) {
			respBody := s.readUpstreamErrorBody(resp)
			_ = resp.Body.Close()
			if upCtx.Err() != nil {
				return nil, call.cancelOutcome()
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				s.handleGeminiUpstreamError(upCtx, account, resp.StatusCode, resp.Header, respBody)
			}
			if attempt < maxAttempts {
				call.appendUpstreamEvent(resp, respBody, "retry")
				logger.LegacyPrintf("service.gemini_interactions", "Gemini account %d: interactions upstream status %d, retry %d/%d", account.ID, resp.StatusCode, attempt, maxAttempts)
				wd.reset(false) // 退避期间不计停顿
				if !sleepGeminiInteractionsBackoff(ctx, attempt) {
					// 客户端离开不写；网关超时则上一次是明确错误、未创建会话，写 504。
					call.writeError(http.StatusGatewayTimeout, geminiInteractionsMsgTimedOut)
					return nil, errGeminiInteractionsResponseWritten
				}
				continue
			}
			resp = &http.Response{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(respBody))}
		}
		break
	}
	defer func() { _ = resp.Body.Close() }()

	call.requestID = resp.Header.Get("x-request-id")
	if call.requestID == "" {
		call.requestID = resp.Header.Get("x-goog-request-id")
	}
	if call.requestID != "" {
		c.Header("x-request-id", call.requestID)
	}

	if resp.StatusCode >= 400 {
		return nil, call.errorResponse(resp, checkedPolicy)
	}
	if in.Stream && in.Method != http.MethodGet {
		return call.stream(resp)
	}
	return call.nonStream(resp)
}

// sleepGeminiInteractionsBackoff 与 sleepGeminiBackoff 同样的退避时长，但客户端断开时立即返回 false。
func sleepGeminiInteractionsBackoff(ctx context.Context, attempt int) bool {
	delay := geminiRetryBaseDelay * time.Duration(1<<uint(attempt-1))
	if delay > geminiRetryMaxDelay {
		delay = geminiRetryMaxDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (call *geminiInteractionsCall) appendUpstreamEvent(resp *http.Response, respBody []byte, kind string) {
	s := call.s
	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(respBody), maxBytes)
	}
	reqID := resp.Header.Get("x-request-id")
	if reqID == "" {
		reqID = resp.Header.Get("x-goog-request-id")
	}
	appendOpsUpstreamError(call.c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(call.account),
		ProxyName:          opsUpstreamProxyName(call.account),
		Platform:           call.account.Platform,
		AccountID:          call.account.ID,
		AccountName:        call.account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  reqID,
		Kind:               kind,
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
}

// transportError 处理没有拿到 HTTP 状态码的上游失败。
func (call *geminiInteractionsCall) transportError(err error) error {
	if call.upstreamCanceled(err) {
		return call.cancelOutcome()
	}
	if requestNotDelivered(err) || !call.isPost() {
		// 请求确定未送达（或 GET 无副作用）：交现有处理，返回换号错误。
		failover := call.s.handleUpstreamTransportError(call.upCtx, call.c, call.account, err)
		var failoverErr *UpstreamFailoverError
		if errors.As(failover, &failoverErr) {
			return failoverErr
		}
		call.writeError(http.StatusBadGateway, "Upstream request failed")
		return errGeminiInteractionsResponseWritten
	}
	safeErr := sanitizeUpstreamErrorMessage(err.Error())
	setOpsUpstreamError(call.c, 0, safeErr, "")
	return call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgUnknownSent, "transport error after request sent: "+safeErr)
}

// errorResponse 处理上游错误状态码：GET 404 原样；错误策略；换号判定；其余经错误透传规则写出。
func (call *geminiInteractionsCall) errorResponse(resp *http.Response, checkedPolicy *ErrorPolicyResult) error {
	s, c, account := call.s, call.c, call.account
	if call.in.Method == http.MethodGet && resp.StatusCode == http.StatusNotFound {
		// 资源不存在原样透传：完整读取才回 404；超限/读失败 502，超时 504。
		respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, func(c *gin.Context) {
			call.writeError(http.StatusBadGateway, geminiInteractionsMsgTooLarge)
		})
		if err != nil {
			if call.upstreamCanceled(err) {
				return call.cancelOutcome()
			}
			if !errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
				call.writeError(http.StatusBadGateway, geminiInteractionsMsgReadFailed)
			}
			return errGeminiInteractionsResponseWritten
		}
		contentType := resp.Header.Get("Content-Type")
		if contentType == "" {
			contentType = "application/json"
		}
		c.Data(http.StatusNotFound, contentType, respBody)
		return errGeminiInteractionsResponseWritten
	}
	respBody := s.readUpstreamErrorBody(resp)
	if call.upCtx.Err() != nil {
		return call.cancelOutcome()
	}
	if s.rateLimitService != nil {
		policy := s.finalErrorPolicy(call.upCtx, account, resp.StatusCode, respBody, call.in.MappedModel, checkedPolicy)
		switch policy {
		case ErrorPolicySkipped:
			if failoverErr := s.skippedErrorPolicyFailoverError(c, account, resp.StatusCode, respBody, call.requestID); failoverErr != nil {
				return failoverErr
			}
			if account.IsCustomErrorCodesEnabled() {
				_ = s.writeGeminiCustomCodeSkippedError(c, account, resp.StatusCode, call.requestID, respBody, func() {
					_ = s.writeGoogleError(c, http.StatusInternalServerError, geminiCustomCodeSkippedClientMessage)
				})
				return errGeminiInteractionsResponseWritten
			}
			_ = s.writeGeminiNativeUpstreamError(c, account, resp, respBody, call.requestID, false)
			return errGeminiInteractionsResponseWritten
		case ErrorPolicyMatched, ErrorPolicyTempUnscheduled:
			if policy == ErrorPolicyMatched {
				s.handleGeminiUpstreamError(call.upCtx, account, resp.StatusCode, resp.Header, respBody)
			}
			call.appendUpstreamEvent(resp, respBody, "failover")
			return &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody}
		}
	}
	s.handleGeminiUpstreamError(call.upCtx, account, resp.StatusCode, resp.Header, respBody)
	if resp.StatusCode == http.StatusBadRequest && isGoogleProjectConfigError(strings.ToLower(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))) {
		call.appendUpstreamEvent(resp, respBody, "failover")
		return &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody, RetryableOnSameAccount: true}
	}
	if s.shouldFailoverGeminiUpstreamError(resp.StatusCode) {
		call.appendUpstreamEvent(resp, respBody, "failover")
		return &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody}
	}
	_ = s.writeGeminiNativeUpstreamError(c, account, resp, respBody, call.requestID, false)
	return errGeminiInteractionsResponseWritten
}

func (call *geminiInteractionsCall) copyResponseHeaders(resp *http.Response) {
	if call.s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(call.c.Writer.Header(), resp.Header, call.s.responseHeaderFilter)
	}
}

// bind 校验 id 并写绑定。返回非 nil 时尚未写出任何内容。
func (call *geminiInteractionsCall) bind(id string, u geminiInteractionsUsage, responseModel string, stage string) error {
	if call.in.OnInteractionID == nil {
		return nil
	}
	if !ValidGeminiInteractionID(id) {
		call.logUsage("invalid_id", id, responseModel, u)
		return call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgInvalidID, "invalid upstream interaction id")
	}
	if err := call.in.OnInteractionID(call.upCtx, id); err != nil {
		call.logUsage(stage, id, responseModel, u)
		return &GeminiInteractionBindPersistError{InteractionID: id, Err: err}
	}
	if call.upCtx.Err() != nil {
		// 绑定写完时网关已超时（或看门狗已取消）：响应不会送达，按结果未知处理，不计费。
		call.logUsage("bind_after_deadline", id, responseModel, u)
		return call.cancelOutcome()
	}
	return nil
}

func (call *geminiInteractionsCall) nonStream(resp *http.Response) (*ForwardResult, error) {
	c := call.c
	body, err := ReadUpstreamResponseBody(resp.Body, call.s.cfg, c, func(c *gin.Context) {
		if !call.clientGone() {
			_ = call.s.writeGoogleError(c, http.StatusBadGateway, geminiInteractionsMsgTooLarge)
		}
	})
	if err != nil {
		if call.upstreamCanceled(err) {
			return nil, call.cancelOutcome()
		}
		tooLarge := errors.Is(err, ErrUpstreamResponseBodyTooLarge)
		if call.isPost() {
			if tooLarge {
				return nil, call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgTooLarge, "upstream response too large")
			}
			return nil, call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgReadFailed, "read upstream body: "+sanitizeUpstreamErrorMessage(err.Error()))
		}
		if !tooLarge {
			call.writeError(http.StatusBadGateway, geminiInteractionsMsgReadFailed)
		}
		return nil, errGeminiInteractionsResponseWritten
	}
	_ = resp.Body.Close()
	resp.Body = http.NoBody

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	if !call.isPost() {
		call.copyResponseHeaders(resp)
		c.Data(resp.StatusCode, contentType, body)
		return call.result(geminiInteractionsUsage{}, gjson.GetBytes(body, "model").String(), resp.Header, nil), nil
	}
	if !gjson.ValidBytes(body) {
		return nil, call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgInvalidBody, "upstream body is not valid json")
	}
	parsed := gjson.ParseBytes(body)
	id := parsed.Get("id").String()
	responseModel := parsed.Get("model").String()
	usage := parseGeminiInteractionsUsage(parsed.Get("usage"))
	if err := call.bind(id, usage, responseModel, "bind_failed"); err != nil {
		return nil, err
	}
	if !call.clientGone() {
		call.copyResponseHeaders(resp)
		c.Data(resp.StatusCode, contentType, body)
	}
	if !usage.available {
		logger.L().Warn("gemini.interactions.usage_missing", zap.Int64("account_id", call.account.ID), zap.String("interaction_id", id))
	}
	call.logUsage("completed", id, responseModel, usage)
	return call.result(usage, responseModel, resp.Header, nil), nil
}

// sseEvent 是一个完整的 SSE 事件。
type geminiInteractionsSSEEvent struct {
	raw       []byte
	eventType string
	data      gjson.Result
}

func parseGeminiInteractionsSSEEvent(raw []byte) geminiInteractionsSSEEvent {
	ev := geminiInteractionsSSEEvent{raw: raw}
	var dataParts [][]byte
	var eventName string
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		switch {
		case bytes.HasPrefix(line, []byte("data:")):
			dataParts = append(dataParts, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" ")))
		case bytes.HasPrefix(line, []byte("event:")):
			eventName = strings.TrimSpace(string(bytes.TrimPrefix(line, []byte("event:"))))
		}
	}
	if len(dataParts) > 0 {
		data := bytes.Join(dataParts, []byte("\n"))
		if gjson.ValidBytes(data) {
			ev.data = gjson.ParseBytes(data)
		}
	}
	ev.eventType = ev.data.Get("event_type").String()
	if ev.eventType == "" {
		ev.eventType = eventName
	}
	return ev
}

// isError 只认明确的错误事件：event_type/event 为 error，或带非空的 error 对象/字符串（null、false、{} 不算）。
func (ev geminiInteractionsSSEEvent) isError() bool {
	if ev.eventType == "error" {
		return true
	}
	e := ev.data.Get("error")
	switch {
	case e.IsObject():
		return len(e.Map()) > 0
	case e.Type == gjson.String:
		return strings.TrimSpace(e.Str) != ""
	default:
		return false
	}
}

func isBlankSSELine(line []byte) bool {
	return len(bytes.TrimRight(line, "\r\n")) == 0
}

func (call *geminiInteractionsCall) stream(resp *http.Response) (*ForwardResult, error) {
	c := call.c
	flusher, _ := c.Writer.(http.Flusher)
	reader := newBoundedSSELineReader(resp.Body, call.s.cfg)

	var (
		pending       [][]byte
		pendingSize   int
		sawError      bool
		errorData     []byte
		committed     bool
		completed     bool
		boundID       string
		usage         geminiInteractionsUsage
		responseModel string
		firstTokenMs  *int
		writeFailed   bool
		truncatedTail bool
		eventBuf      bytes.Buffer
	)

	write := func(b []byte) {
		if writeFailed || call.clientGone() {
			return
		}
		if _, err := c.Writer.Write(b); err != nil {
			writeFailed = true
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}

	commit := func() {
		call.copyResponseHeaders(resp)
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		contentType := resp.Header.Get("Content-Type")
		if contentType == "" {
			contentType = "text/event-stream; charset=utf-8"
		}
		c.Header("Content-Type", contentType)
		if !call.clientGone() {
			c.Status(resp.StatusCode)
		}
		ms := int(time.Since(call.start).Milliseconds())
		firstTokenMs = &ms
		committed = true
		for _, p := range pending {
			write(p)
		}
		pending = nil
	}

	// handle 返回非 nil 表示提交前失败、需要立即结束。
	handle := func(raw []byte) error {
		ev := parseGeminiInteractionsSSEEvent(raw)
		if !committed {
			if ev.eventType == geminiInteractionsEventCreated || ev.eventType == geminiInteractionsEventCompleted {
				id := ev.data.Get("interaction.id").String()
				if ev.eventType == geminiInteractionsEventCompleted {
					usage = parseGeminiInteractionsUsage(ev.data.Get("interaction.usage"))
					responseModel = ev.data.Get("interaction.model").String()
					completed = true
				}
				stage := "created_bind_failed"
				if completed {
					stage = "bind_failed"
				}
				if err := call.bind(id, usage, responseModel, stage); err != nil {
					return err
				}
				boundID = id
				commit()
				write(raw)
				return nil
			}
			if ev.isError() {
				sawError = true
				errorData = append([]byte(nil), raw...)
			}
			pendingSize += len(raw)
			if pendingSize > geminiInteractionsPendingLimit {
				return call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgUnknownStream, "stream pending buffer exceeded")
			}
			pending = append(pending, raw)
			return nil
		}
		if ev.eventType == geminiInteractionsEventCompleted {
			completed = true
			usage = parseGeminiInteractionsUsage(ev.data.Get("interaction.usage"))
			responseModel = ev.data.Get("interaction.model").String()
			if id := ev.data.Get("interaction.id").String(); id != "" && boundID != "" && id != boundID {
				logger.L().Warn("gemini.interactions.id_mismatch", zap.Int64("account_id", call.account.ID), zap.String("created_id", boundID), zap.String("completed_id", id))
			}
		}
		write(raw)
		return nil
	}

	var readErr error
	for {
		line, err := reader.ReadLine()
		if len(line) > 0 {
			call.wd.touch()
			eventBuf.Write(line)
			if isBlankSSELine(line) {
				raw := append([]byte(nil), eventBuf.Bytes()...)
				eventBuf.Reset()
				if len(bytes.TrimSpace(raw)) == 0 {
					if committed {
						write(raw)
					}
				} else if herr := handle(raw); herr != nil {
					return nil, herr
				}
			}
		}
		if err != nil {
			if eventBuf.Len() > 0 && len(bytes.TrimSpace(eventBuf.Bytes())) > 0 {
				// 没有结束分隔符的残缺事件：不解析、不据此判定创建或拒绝（结果未知）；已提交时原样透传。
				truncatedTail = true
				if committed {
					write(append([]byte(nil), eventBuf.Bytes()...))
				}
				eventBuf.Reset()
			}
			if err != io.EOF {
				readErr = err
			}
			break
		}
	}

	if !committed {
		switch {
		case readErr != nil && call.upstreamCanceled(readErr):
			return nil, call.cancelOutcome()
		case readErr == nil && sawError && !truncatedTail:
			// 上游明确拒绝且未创建会话：可换号。
			return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: errorData}
		default:
			reason := "stream ended before interaction confirmed"
			if readErr != nil {
				reason += ": " + sanitizeUpstreamErrorMessage(readErr.Error())
			}
			return nil, call.unknownOutcome(http.StatusBadGateway, geminiInteractionsMsgUnknownStream, reason)
		}
	}

	stage := "completed"
	if !completed {
		stage = "stream_incomplete"
		fields := []zap.Field{zap.Int64("account_id", call.account.ID), zap.String("interaction_id", boundID)}
		if readErr != nil {
			fields = append(fields, zap.String("error", sanitizeUpstreamErrorMessage(readErr.Error())))
		}
		logger.L().Warn("gemini.interactions.stream_incomplete", fields...)
	} else if !usage.available {
		logger.L().Warn("gemini.interactions.usage_missing", zap.Int64("account_id", call.account.ID), zap.String("interaction_id", boundID))
	}
	call.logUsage(stage, boundID, responseModel, usage)
	result := call.result(usage, responseModel, resp.Header, firstTokenMs)
	result.ClientDisconnect = result.ClientDisconnect || writeFailed
	return result, nil
}
