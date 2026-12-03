package handler

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// openAIFailoverTrack accumulates what one /v1/responses request did with the
// group's failover policy. Only the request's goroutine touches it.
type openAIFailoverTrack struct {
	outcome      service.OpenAIFailoverOutcome
	slotSwitches int
	recovered    bool
}

func (t *openAIFailoverTrack) addAccount(accountID int64) {
	if !slices.Contains(t.outcome.Accounts, accountID) {
		t.outcome.Accounts = append(t.outcome.Accounts, accountID)
	}
}

// recordRuleHit keeps the first rule of the request: that is what the page
// measures a rule by.
func (t *openAIFailoverTrack) recordRuleHit(failoverErr *service.UpstreamFailoverError, accountID int64) {
	if t.outcome.RuleID == "" {
		t.outcome.RuleID = failoverErr.FailoverRuleID
		t.outcome.StatusCode = failoverErr.StatusCode
	}
	t.outcome.RuleSwitches++
	t.addAccount(accountID)
}

func (t *openAIFailoverTrack) recordSlotSwitch(accountID int64) int {
	t.slotSwitches++
	t.addAccount(accountID)
	return t.slotSwitches
}

// prepareOpenAIFailoverPolicy attaches the group's policy to the request and
// repairs the body. The encrypted-arguments filter is not part of the group
// switch: an account marked as unsupported must never see such a request.
func (h *OpenAIGatewayHandler) prepareOpenAIFailoverPolicy(
	c *gin.Context,
	apiKey *service.APIKey,
	userID int64,
	forwardBody *[]byte,
	reqLog *zap.Logger,
) (*service.OpenAIFailoverPolicy, *openAIFailoverTrack) {
	track := &openAIFailoverTrack{}
	track.outcome.UserID = userID
	track.outcome.APIKeyID = apiKey.ID
	if apiKey.GroupID != nil {
		track.outcome.GroupID = *apiKey.GroupID
	}
	ctx := c.Request.Context()
	if service.OpenAIRequestDeclaresEncryptedArgs(*forwardBody) {
		ctx = service.WithOpenAIEncryptedArgsRequired(ctx)
	}
	policy := h.failoverPolicy.PolicyForGroup(ctx, apiKey.GroupID)
	if policy != nil {
		ctx = service.WithOpenAIFailoverPolicy(ctx, policy)
		rewritten, count := service.RewriteOpenAIPlaintextEncryptedContent(*forwardBody)
		if count > 0 {
			*forwardBody = rewritten
			track.outcome.Rewrites = count
			reqLog.Info("openai.plaintext_encrypted_content_rewritten", zap.Int("items", count))
		}
	}
	c.Request = c.Request.WithContext(ctx)
	return policy, track
}

func (h *OpenAIGatewayHandler) finishOpenAIFailoverTrack(track *openAIFailoverTrack) {
	track.outcome.SlotSwitches = track.slotSwitches
	if track.outcome.RuleID == "" && track.slotSwitches == 0 && track.outcome.Rewrites == 0 {
		return
	}
	track.outcome.Recovered = track.recovered
	h.failoverPolicy.RecordOutcome(track.outcome)
}

func openAISlotBusyErrorFrom(c *gin.Context) *openAISlotBusyError {
	if value, ok := c.Get(openAISlotBusyErrorKey); ok {
		if busy, ok := value.(openAISlotBusyError); ok {
			return &busy
		}
	}
	return &openAISlotBusyError{
		status:  http.StatusTooManyRequests,
		errType: "rate_limit_error",
		code:    gatewayConcurrencyLimitCode,
		message: "Concurrency limit exceeded for account, please retry later",
	}
}

// writeOpenAIRuleFailoverExhausted returns the last upstream's real error: the
// rule moved the request, it did not change what the error means.
func (h *OpenAIGatewayHandler) writeOpenAIRuleFailoverExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError, streamStarted bool) {
	if failoverErr.OpenAIStreamDisconnect {
		h.writeOpenAIRuleStreamDisconnectExhausted(c, failoverErr, streamStarted)
		return
	}
	status := failoverErr.StatusCode
	message := service.SanitizeUpstreamErrorMessage(service.ExtractUpstreamErrorMessage(failoverErr.ResponseBody))
	service.SetOpsUpstreamError(c, status, message, "")
	if !streamStarted {
		service.WriteOpenAIUpstreamClientError(c, status, failoverErr.ResponseBody, message)
		return
	}
	// 流已开始（例如首输出前已直发上游 keepalive）时同样带上上游的错误码：客户端靠
	// invalid_encrypted_content 这类码决定是否丢弃失效密文后重试，换成通用码就失去了恢复信号。
	errType, code := openAIRuleFailoverErrorTypeAndCode(failoverErr.ResponseBody)
	h.handleStreamingAwareErrorWithCode(c, status, errType, code, message, streamStarted, false)
}

// openAIRuleFailoverErrorTypeAndCode 从规则换号携带的错误体里取 type/code 写回已开始的流。
// 错误体来自多条上游路径（原生、透传、影子账号），脱敏口径不一，凭据也可能长得像错误码
// （如小写十六进制 API Key），所以只放行已知的 OpenAI 错误类型与错误码：写回 code 的目的
// 只是把客户端认识的恢复信号（如 invalid_encrypted_content）传下去。其余一律不带，type 沿用
// 原来的 invalid_request_error。
func openAIRuleFailoverErrorTypeAndCode(body []byte) (string, string) {
	known := func(path string, allowed map[string]struct{}) string {
		value := gjson.GetBytes(body, path)
		if value.Type != gjson.String {
			return ""
		}
		text := strings.TrimSpace(value.Str)
		if _, ok := allowed[text]; !ok {
			return ""
		}
		return text
	}
	errType := known("error.type", openAIRuleFailoverKnownErrorTypes)
	if errType == "" {
		errType = "invalid_request_error"
	}
	return errType, known("error.code", openAIRuleFailoverKnownErrorCodes)
}

var openAIRuleFailoverKnownErrorTypes = map[string]struct{}{
	"invalid_request_error":    {},
	"content_policy_violation": {},
	"rate_limit_error":         {},
	"server_error":             {},
	"api_error":                {},
}

var openAIRuleFailoverKnownErrorCodes = map[string]struct{}{
	"invalid_encrypted_content":   {},
	"thinking_signature_invalid":  {},
	"context_length_exceeded":     {},
	"content_policy_violation":    {},
	"invalid_prompt":              {},
	"invalid_request":             {},
	"invalid_parameter":           {},
	"invalid_type":                {},
	"invalid_function_parameters": {},
	"model_not_found":             {},
	"previous_response_not_found": {},
	"rate_limit_exceeded":         {},
	"server_is_overloaded":        {},
	"server_error":                {},
	"request_timeout":             {},
}
