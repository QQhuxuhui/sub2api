package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

// Skip reasons written to the gateway.anthropic_cache_fill log line.
const (
	anthropicCacheFillSkipAccountType     = "account_type"
	anthropicCacheFillSkipPassthrough     = "passthrough"
	anthropicCacheFillSkipNoBody          = "no_body"
	anthropicCacheFillSkipTopLevel        = "top_level"
	anthropicCacheFillSkipHasBreakpoint   = "has_message_breakpoint"
	anthropicCacheFillSkipLimit           = "limit"
	anthropicCacheFillSkipIneligibleBlock = "ineligible_last_block"
	anthropicCacheFillSkipRewritten       = "rewritten"
	anthropicCacheFillSkipCooldown        = "cooldown"
	anthropicCacheFillSkipNotReached      = "not_reached"

	anthropicCacheFillRevertKind = "cache_fill_revert"
)

// anthropicCacheFillErrorBodyTimeout bounds the read of a rejected response's
// body; a var so tests can shorten it.
var anthropicCacheFillErrorBodyTimeout = 3 * time.Second

// anthropicCacheFillEligibleBlockTypes are the content block types the
// Messages API accepts cache_control on.
var anthropicCacheFillEligibleBlockTypes = map[string]struct{}{
	"text":          {},
	"image":         {},
	"document":      {},
	"tool_use":      {},
	"tool_result":   {},
	"search_result": {},
}

// anthropicCacheFill follows one Forward call: the decision taken on the
// client's own body, the breakpoint added to the final body, and the one
// revert allowed when the upstream rejects it.
type anthropicCacheFill struct {
	ctx       context.Context
	scope     *AnthropicCacheFillScope
	account   *Account
	requestID string
	model     string

	decided    bool
	skipReason string

	// Shape of the client's last message, checked again on the final body.
	messageCount  int
	lastIsString  bool
	lastBlockLen  int
	lastBlockType string
	existing      int
	target        string

	applied      bool
	attemptStart time.Time
	original     []byte
	reverted     bool
	keywordHit   bool
	resendStatus int
}

// ResolveAnthropicCacheFillGroupID returns the group the scheduler will use
// for this request: a claude_code_only group falls back for other clients
// exactly as in SelectAccountWithLoadAwareness. Nil when it can not resolve.
func (s *GatewayService) ResolveAnthropicCacheFillGroupID(ctx context.Context, groupID *int64) *int64 {
	if s == nil || groupID == nil {
		return nil
	}
	_, resolved, err := s.checkClaudeCodeRestriction(ctx, groupID)
	if err != nil {
		return nil
	}
	return resolved
}

func anthropicCacheFillRequestID(ctx context.Context) string {
	if id, _ := ctx.Value(ctxkey.ClientRequestID).(string); strings.TrimSpace(id) != "" {
		return id
	}
	id, _ := ctx.Value(ctxkey.RequestID).(string)
	return id
}

// beginAnthropicCacheFill decides on the client's body, before any rewrite by
// the gateway. Nil when the request's group did not opt in.
func (s *GatewayService) beginAnthropicCacheFill(ctx context.Context, _ *gin.Context, account *Account) *anthropicCacheFill {
	scope := anthropicCacheFillScopeFromContext(ctx)
	if scope == nil || account == nil {
		return nil
	}
	f := &anthropicCacheFill{
		ctx:       ctx,
		scope:     scope,
		account:   account,
		requestID: anthropicCacheFillRequestID(ctx),
		model:     gjson.GetBytes(scope.ClientBody, "model").String(),
	}
	switch {
	case account.Platform != PlatformAnthropic || account.Type != AccountTypeAPIKey:
		f.skip(anthropicCacheFillSkipAccountType)
	case account.IsAnthropicAPIKeyPassthroughEnabled():
		f.skip(anthropicCacheFillSkipPassthrough)
	case len(scope.ClientBody) == 0:
		f.skip(anthropicCacheFillSkipNoBody)
	default:
		f.inspectClientBody(scope.ClientBody)
	}
	return f
}

func (f *anthropicCacheFill) inspectClientBody(body []byte) {
	if gjson.GetBytes(body, "cache_control").Exists() {
		f.skip(anthropicCacheFillSkipTopLevel)
		return
	}
	messages := gjson.GetBytes(body, "messages")
	if anthropicCacheFillMessageBreakpoints(messages) > 0 {
		f.skip(anthropicCacheFillSkipHasBreakpoint)
		return
	}
	f.existing = anthropicCacheFillTotalBreakpoints(body)
	if f.existing >= maxCacheControlBlocks {
		f.skip(anthropicCacheFillSkipLimit)
		return
	}
	arr := messages.Array()
	if len(arr) == 0 {
		f.skip(anthropicCacheFillSkipIneligibleBlock)
		return
	}
	f.messageCount = len(arr)
	last := arr[len(arr)-1].Get("content")
	idx := len(arr) - 1
	switch {
	case last.Type == gjson.String:
		if strings.TrimSpace(last.String()) == "" {
			f.skip(anthropicCacheFillSkipIneligibleBlock)
			return
		}
		f.lastIsString = true
		f.lastBlockLen = -1
		f.target = fmt.Sprintf("messages.%d.content", idx)
	case last.IsArray():
		blocks := last.Array()
		if len(blocks) == 0 || !anthropicCacheFillBlockEligible(blocks[len(blocks)-1]) {
			f.skip(anthropicCacheFillSkipIneligibleBlock)
			return
		}
		f.lastBlockLen = len(blocks)
		f.lastBlockType = blocks[len(blocks)-1].Get("type").String()
		f.target = fmt.Sprintf("messages.%d.content.%d", idx, len(blocks)-1)
	default:
		f.skip(anthropicCacheFillSkipIneligibleBlock)
	}
}

func anthropicCacheFillBlockEligible(block gjson.Result) bool {
	if !block.IsObject() {
		return false
	}
	blockType := block.Get("type").String()
	if _, ok := anthropicCacheFillEligibleBlockTypes[blockType]; !ok {
		return false
	}
	if blockType == "text" && strings.TrimSpace(block.Get("text").String()) == "" {
		return false
	}
	return true
}

// anthropicCacheFillBlockBreakpoints counts cache_control on content blocks,
// descending into content containers (tool_result, search_result, ...) and
// content-sourced documents. Business data such as tool_use.input is not
// content and is never inspected.
func anthropicCacheFillBlockBreakpoints(blocks gjson.Result) int {
	if !blocks.IsArray() {
		return 0
	}
	n := 0
	blocks.ForEach(func(_, block gjson.Result) bool {
		if !block.IsObject() {
			return true
		}
		if block.Get("cache_control").Exists() {
			n++
		}
		if content := block.Get("content"); content.IsArray() {
			n += anthropicCacheFillBlockBreakpoints(content)
		}
		if block.Get("type").String() == "document" && block.Get("source.type").String() == "content" {
			n += anthropicCacheFillBlockBreakpoints(block.Get("source.content"))
		}
		return true
	})
	return n
}

func anthropicCacheFillMessageBreakpoints(messages gjson.Result) int {
	if !messages.IsArray() {
		return 0
	}
	n := 0
	messages.ForEach(func(_, msg gjson.Result) bool {
		n += anthropicCacheFillBlockBreakpoints(msg.Get("content"))
		return true
	})
	return n
}

func anthropicCacheFillTotalBreakpoints(body []byte) int {
	n := anthropicCacheFillMessageBreakpoints(gjson.GetBytes(body, "messages"))
	n += anthropicCacheFillBlockBreakpoints(gjson.GetBytes(body, "system"))
	gjson.GetBytes(body, "tools").ForEach(func(_, tool gjson.Result) bool {
		if tool.Get("cache_control").Exists() {
			n++
		}
		return true
	})
	return n
}

func (f *anthropicCacheFill) skip(reason string) {
	f.decided = true
	f.skipReason = reason
	f.logDecision()
}

// apply checks the final body still has the shape decided on and, in apply
// mode, adds the breakpoint. It runs once per Forward, after every rewrite.
func (f *anthropicCacheFill) apply(body []byte, reqModel string) ([]byte, bool) {
	if f == nil || f.decided {
		return nil, false
	}
	if reqModel != "" {
		f.model = reqModel
	}
	if reason := f.checkFinalBody(body); reason != "" {
		f.skip(reason)
		return nil, false
	}
	if f.scope.svc.inCooldown(f.account.ID, f.model) {
		f.skip(anthropicCacheFillSkipCooldown)
		return nil, false
	}
	f.decided = true
	if f.scope.Mode != AnthropicCacheFillModeApply {
		f.logDecision()
		return nil, false
	}
	filled, err := f.fill(body)
	if err != nil {
		f.skipReason = anthropicCacheFillSkipRewritten
		f.logDecision()
		return nil, false
	}
	f.original = bytes.Clone(body)
	f.applied = true
	f.logDecision()
	return filled, true
}

func (f *anthropicCacheFill) checkFinalBody(body []byte) string {
	messages := gjson.GetBytes(body, "messages")
	arr := messages.Array()
	if len(arr) != f.messageCount {
		return anthropicCacheFillSkipRewritten
	}
	last := arr[len(arr)-1].Get("content")
	if f.lastIsString {
		if last.Type != gjson.String || strings.TrimSpace(last.String()) == "" {
			return anthropicCacheFillSkipRewritten
		}
	} else {
		blocks := last.Array()
		if !last.IsArray() || len(blocks) != f.lastBlockLen {
			return anthropicCacheFillSkipRewritten
		}
		lastBlock := blocks[len(blocks)-1]
		if lastBlock.Get("type").String() != f.lastBlockType || !anthropicCacheFillBlockEligible(lastBlock) {
			return anthropicCacheFillSkipRewritten
		}
	}
	if anthropicCacheFillMessageBreakpoints(messages) > 0 {
		return anthropicCacheFillSkipHasBreakpoint
	}
	f.existing = anthropicCacheFillTotalBreakpoints(body)
	if f.existing >= maxCacheControlBlocks {
		return anthropicCacheFillSkipLimit
	}
	return ""
}

func (f *anthropicCacheFill) fill(body []byte) ([]byte, error) {
	src := bytes.Clone(body)
	if f.lastIsString {
		text, err := json.Marshal(gjson.GetBytes(body, f.target).String())
		if err != nil {
			return nil, err
		}
		raw := `[{"type":"text","text":` + string(text) + `,"cache_control":{"type":"ephemeral"}}]`
		return sjson.SetRawBytes(src, f.target, []byte(raw))
	}
	return sjson.SetRawBytes(src, f.target+".cache_control", []byte(`{"type":"ephemeral"}`))
}

// Original is the body without the added breakpoint.
func (f *anthropicCacheFill) Original() []byte {
	if f == nil {
		return nil
	}
	return f.original
}

// markAttempt records when Forward sends an attempt, so a revert can give the
// retry budget back the whole rejected attempt, header wait included.
func (f *anthropicCacheFill) markAttempt() {
	if f == nil || !f.applied || f.reverted {
		return
	}
	f.attemptStart = time.Now()
}

func (f *anthropicCacheFill) shouldRevert(resp *http.Response) bool {
	if f == nil || !f.applied || f.reverted || resp == nil {
		return false
	}
	return resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity
}

// anthropicCacheFillResend carries what Forward's retry loop uses to build
// and send one attempt.
type anthropicCacheFillResend struct {
	token      string
	tokenType  string
	model      string
	stream     bool
	mimic      bool
	proxyURL   string
	tlsProfile *tlsfingerprint.Profile
}

// revertAnthropicCacheFill consumes the rejected response and sends the
// request once more on the same account without the added breakpoint. The
// send is outside Forward's attempt count; the returned duration covers the
// rejected attempt (from its send) plus the revert, so Forward can keep both
// out of its retry time budget.
func (s *GatewayService) revertAnthropicCacheFill(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, f *anthropicCacheFill, rs anthropicCacheFillResend) (*http.Response, []byte, time.Duration, error) {
	start := f.attemptStart
	if start.IsZero() {
		start = time.Now()
	}
	status := resp.StatusCode
	upstreamRequestID := resp.Header.Get("x-request-id")
	respBody, readErr := s.readAnthropicCacheFillErrorBody(ctx, resp)
	f.reverted = true
	f.keywordHit = readErr == nil && bytes.Contains(bytes.ToLower(respBody), []byte("cache_control"))

	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: status,
		UpstreamRequestID:  upstreamRequestID,
		Kind:               anthropicCacheFillRevertKind,
		Message:            anthropicCacheFillRevertKind,
	})
	logger.FromContext(ctx).Warn("gateway.anthropic_cache_fill_revert",
		zap.String("request_id", f.requestID),
		zap.Int64("account_id", account.ID),
		zap.String("model", f.model),
		zap.Int("status", status),
		zap.Bool("keyword_hit", f.keywordHit),
	)

	if err := ctx.Err(); err != nil {
		return nil, nil, time.Since(start), err
	}
	reqCtx, release := detachStreamUpstreamContext(ctx, rs.stream)
	req, wireBody, err := s.buildUpstreamRequest(reqCtx, c, account, f.original, rs.token, rs.tokenType, rs.model, rs.stream, rs.mimic)
	release()
	if err != nil {
		return nil, nil, time.Since(start), err
	}
	newResp, err := s.httpUpstream.DoWithTLS(req, rs.proxyURL, account.ID, account.Concurrency, rs.tlsProfile)
	if err != nil {
		if newResp != nil && newResp.Body != nil {
			_ = newResp.Body.Close()
		}
		return nil, nil, time.Since(start), s.handleUpstreamTransportError(ctx, c, account, err, OpsUpstreamErrorEvent{
			UpstreamURL: safeUpstreamURL(req.URL.String()),
		})
	}
	f.resendStatus = newResp.StatusCode
	return newResp, wireBody, time.Since(start), nil
}

// readAnthropicCacheFillErrorBody reads the rejected response's body for the
// keyword check only, within a short limit: an upstream that sends the error
// headers and then stalls must not hold the revert. On timeout or client
// cancel the body is closed to unblock the read and the check counts as a miss.
func (s *GatewayService) readAnthropicCacheFillErrorBody(ctx context.Context, resp *http.Response) ([]byte, error) {
	type readResult struct {
		body []byte
		err  error
	}
	done := make(chan readResult, 1)
	go func() {
		body, err := s.readUpstreamErrorBody(resp)
		done <- readResult{body, err}
	}()
	timer := time.NewTimer(anthropicCacheFillErrorBodyTimeout)
	defer timer.Stop()
	select {
	case r := <-done:
		_ = resp.Body.Close()
		return r.body, r.err
	case <-timer.C:
	case <-ctx.Done():
	}
	_ = resp.Body.Close()
	<-done
	return nil, errAnthropicCacheFillErrorBodyTimeout
}

var errAnthropicCacheFillErrorBodyTimeout = errors.New("cache fill: error body read stopped")

// finish runs when Forward returns. The account/model pair is remembered only
// when the upstream named cache_control, the resend itself was accepted, and
// the request completed with real output.
func (f *anthropicCacheFill) finish(result **ForwardResult, err *error) {
	if f == nil {
		return
	}
	if !f.decided {
		f.skip(anthropicCacheFillSkipNotReached)
	}
	var res *ForwardResult
	if result != nil {
		res = *result
	}
	success := err != nil && *err == nil && res != nil
	if f.reverted && f.keywordHit && f.resendStatus > 0 && f.resendStatus < 400 &&
		success && !res.ClientDisconnect && res.Usage.OutputTokens > 0 {
		if f.scope.svc.markCooldown(f.account.ID, f.model) {
			logger.FromContext(f.ctx).Warn("gateway.anthropic_cache_fill_cooldown",
				zap.String("request_id", f.requestID),
				zap.Int64("account_id", f.account.ID),
				zap.String("model", f.model),
			)
		}
	}
	if f.skipReason != "" && f.skipReason != anthropicCacheFillSkipNotReached && !f.applied {
		return
	}
	logger.FromContext(f.ctx).Info("gateway.anthropic_cache_fill_done",
		zap.String("request_id", f.requestID),
		zap.Int64("account_id", f.account.ID),
		zap.String("mode", f.scope.Mode),
		zap.Bool("final_applied", f.applied && !f.reverted),
		zap.Bool("reverted", f.reverted),
		zap.Bool("success", success),
		zap.Bool("force_cache_billing", IsForceCacheBilling(f.ctx)),
	)
}

func (f *anthropicCacheFill) logDecision() {
	wouldInject := f.skipReason == ""
	logger.FromContext(f.ctx).Info("gateway.anthropic_cache_fill",
		zap.String("mode", f.scope.Mode),
		zap.Bool("would_inject", wouldInject),
		zap.Bool("applied", f.applied),
		zap.String("request_id", f.requestID),
		zap.Int64("group_id", f.scope.GroupID),
		zap.Int64("user_id", f.scope.UserID),
		zap.Int64("api_key_id", f.scope.APIKeyID),
		zap.Int64("account_id", f.account.ID),
		zap.String("model", f.model),
		zap.Int("existing_breakpoints", f.existing),
		zap.String("target", f.target),
		zap.String("skip_reason", f.skipReason),
	)
}
