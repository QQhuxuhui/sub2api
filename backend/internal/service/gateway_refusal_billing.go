package service

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Claude 安全分类器在输出前拒答时，usage 仍会报告 token，但官方按类别决定是否计费：
// cyber / cryptanalysis / general_harms 与 null 类别不计费，其余类别及中途拒答照常计费。
// https://platform.claude.com/docs/en/build-with-claude/refusals-and-fallback/pricing

// anthropicRefusalObservation 随 ClaudeUsage 从响应解析带到记账处。
type anthropicRefusalObservation struct {
	contentSeen bool // 流里已出现过内容增量，即模型产生过输出
	unbilled    bool // 输出前拒答，且属于官方不计费的类别
	category    string
}

// message_start 的 output_tokens 常为占位值 1，不代表真有输出。
const anthropicRefusalPlaceholderOutputTokens = 1

// observeAnthropicRefusalEvent 观察一个 Anthropic SSE 事件的 data。
func observeAnthropicRefusalEvent(data string, usage *ClaudeUsage) {
	if usage == nil || data == "" {
		return
	}
	switch gjson.Get(data, "type").String() {
	case "content_block_delta":
		usage.refusal.contentSeen = true
	case "message_delta":
		fields := gjson.GetMany(data, "delta.stop_reason", "delta.stop_details", "usage.output_tokens")
		usage.refusal.evaluate(fields[0], fields[1], fields[2])
	}
}

// observeAnthropicRefusalBody 观察一个非流式 Anthropic 响应体。
func observeAnthropicRefusalBody(body []byte, usage *ClaudeUsage) {
	if usage == nil {
		return
	}
	fields := gjson.GetManyBytes(body, "stop_reason", "stop_details", "usage.output_tokens", "content")
	if fields[0].String() != "refusal" {
		return
	}
	for _, block := range fields[3].Array() {
		if block.Get("type").String() != "text" || block.Get("text").String() != "" {
			usage.refusal.contentSeen = true
			break
		}
	}
	usage.refusal.evaluate(fields[0], fields[1], fields[2])
}

func (o *anthropicRefusalObservation) evaluate(stopReason, stopDetails, outputTokens gjson.Result) {
	if stopReason.String() != "refusal" {
		return
	}
	o.category = stopDetails.Get("category").String()
	o.unbilled = !o.contentSeen &&
		outputTokens.Int() <= anthropicRefusalPlaceholderOutputTokens &&
		isUnbilledAnthropicRefusal(stopDetails)
}

// isUnbilledAnthropicRefusal 只认明确给出的 stop_details：整个字段缺失时无法区分类别，照常计费。
func isUnbilledAnthropicRefusal(stopDetails gjson.Result) bool {
	if !stopDetails.IsObject() {
		return false
	}
	switch stopDetails.Get("category").String() {
	case "", "cyber", "cryptanalysis", "general_harms":
		return true
	default:
		return false
	}
}

// waiveUnbilledRefusalCost 把官方不计费的拒答记为 $0；token 数照常保留在用量记录里。
func waiveUnbilledRefusalCost(result *ForwardResult, apiKey *APIKey, account *Account, cost *CostBreakdown) *CostBreakdown {
	if result == nil || cost == nil || !result.Usage.refusal.unbilled {
		return cost
	}
	fields := []zap.Field{
		zap.String("component", "service.gateway"),
		zap.String("model", result.Model),
		zap.String("request_id", result.RequestID),
		zap.String("category", result.Usage.refusal.category),
		zap.Float64("waived_cost", cost.ActualCost),
	}
	if apiKey != nil {
		fields = append(fields, zap.Int64("api_key_id", apiKey.ID))
	}
	if account != nil {
		fields = append(fields, zap.Int64("account_id", account.ID))
	}
	logger.L().With(fields...).Info("billing.unbilled_refusal_waived")
	return &CostBreakdown{BillingMode: cost.BillingMode}
}
