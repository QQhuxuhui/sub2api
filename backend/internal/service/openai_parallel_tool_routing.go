package service

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
)

// 账号级「不支持并行工具调用」软排除（gptniubi 二开）。
//
// 部分上游回 parallel_tool_calls=true，但每轮只给 1 个工具调用，下游「单轮多工具并行」
// 检测因此失败。账号打上 extra.openai_no_parallel_tool_calls 后，对「多工具请求」
// （≥2 个工具、未显式关闭并行、非 Codex 客户端，由 handler 识别后写入 ctx）调度时先排除
// 这些账号；排除后选不到号才退回到含它们的正常选号（软排除）。
//
// 挂点：
//   - 否决：isAccountRequestCompatibleReason（高级调度）与
//     openAICompatibleAccountEligibilityFailureReasonBeforeProfit（旧版调度）。
//   - 两轮：selectAccountWithScheduler 内意图路由、普通选号、代理隔离解除重试三处调用。
//   - 续链豁免：previous_response_id 绑定账号（调度器两处、服务层一处、意图路由一处）。

// AccountExtraOpenAINoParallelToolCalls 是账号「不支持并行工具调用」开关。
const AccountExtraOpenAINoParallelToolCalls = "openai_no_parallel_tool_calls"

const openAIParallelToolUnsupportedReason = "parallel_tool_calls_unsupported"

// OpenAINoParallelToolCalls 报告账号是否标记为不支持并行工具调用。
// 仅 OpenAI 平台账号生效；字段缺省或不是布尔 true 视为关闭。
func (a *Account) OpenAINoParallelToolCalls() bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra[AccountExtraOpenAINoParallelToolCalls].(bool)
	return ok && enabled
}

// OpenAIParallelToolRequestFormat 是识别多工具请求时的请求体格式。
type OpenAIParallelToolRequestFormat int

const (
	OpenAIParallelToolFormatResponses OpenAIParallelToolRequestFormat = iota
	OpenAIParallelToolFormatChatCompletions
	OpenAIParallelToolFormatAnthropicMessages
)

// OpenAIRequestNeedsParallelTools 报告请求是否声明了 ≥2 个工具且未显式关闭并行工具调用。
// 非法 JSON 或 tools 不是数组时按不需要处理。只读解析不复制请求体（parseRawJSONView），
// 工具计数到 2 即停；body 在调用期间不得被修改。
func OpenAIRequestNeedsParallelTools(format OpenAIParallelToolRequestFormat, body []byte) bool {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return false
	}
	root := parseRawJSONView(body)
	if !root.IsObject() {
		return false
	}

	switch format {
	case OpenAIParallelToolFormatAnthropicMessages:
		if disabled := root.Get("tool_choice.disable_parallel_tool_use"); disabled.Type == gjson.True {
			return false
		}
	default:
		if parallel := root.Get("parallel_tool_calls"); parallel.Type == gjson.False {
			return false
		}
	}

	tools := root.Get("tools")
	if tools.Exists() && !tools.IsArray() {
		return false
	}
	count := countOpenAIParallelToolsUpTo(tools, 0)
	if format == OpenAIParallelToolFormatResponses && count < 2 {
		// input 缺省或为字符串时附加工具计 0。先用 input.# 判断是否为数组：该路径遇到字符串
		// 直接跳过、不解码，避免为含转义的长文本 input 分配与正文同量级的内存。
		if root.Get("input.#").Exists() {
			input := root.Get("input")
			input.ForEach(func(_, item gjson.Result) bool {
				if item.Get("type").String() == "additional_tools" {
					if extra := item.Get("tools"); extra.IsArray() {
						count = countOpenAIParallelToolsUpTo(extra, count)
					}
				}
				return count < 2
			})
		}
	}
	return count >= 2
}

// countOpenAIParallelToolsUpTo 从 count 起累加数组元素数，到 2 即停。
func countOpenAIParallelToolsUpTo(tools gjson.Result, count int) int {
	if count >= 2 || !tools.IsArray() {
		return count
	}
	tools.ForEach(func(_, _ gjson.Result) bool {
		count++
		return count < 2
	})
	return count
}

type openAIParallelToolRoutingCtxKey struct{}

type openAIParallelToolPassCtxKey struct{}

type openAIParallelToolBoundCtxKey struct{}

// WithOpenAIParallelToolRouting 标记请求为多工具请求，选号时软排除不支持并行工具调用的账号。
func WithOpenAIParallelToolRouting(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIParallelToolRoutingCtxKey{}, true)
}

func openAIParallelToolRoutingRequested(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	marked, _ := ctx.Value(openAIParallelToolRoutingCtxKey{}).(bool)
	return marked
}

// openAIParallelToolPass 是一轮选号的否决状态。
type openAIParallelToolPass struct {
	// disabled 为 true 的轮次不否决（软排除的退回轮）。
	disabled bool
	// excluded 是本轮实际否决的次数（同一账号被多次检查会重复计数）。
	excluded atomic.Int64
}

// withOpenAIParallelToolBoundAccount 记录 accountID 为 previous_response_id 续链绑定账号，
// 并行工具否决不约束它（换号续链可能导致上游 400）。
func withOpenAIParallelToolBoundAccount(ctx context.Context, accountID int64) context.Context {
	if ctx == nil || accountID <= 0 {
		return ctx
	}
	prev, _ := ctx.Value(openAIParallelToolBoundCtxKey{}).([]int64)
	if slices.Contains(prev, accountID) {
		return ctx
	}
	ids := make([]int64, len(prev), len(prev)+1)
	copy(ids, prev)
	return context.WithValue(ctx, openAIParallelToolBoundCtxKey{}, append(ids, accountID))
}

func isOpenAIParallelToolBoundAccount(ctx context.Context, account *Account) bool {
	if ctx == nil || account == nil {
		return false
	}
	ids, _ := ctx.Value(openAIParallelToolBoundCtxKey{}).([]int64)
	return slices.Contains(ids, account.ID)
}

// openAIParallelToolVetoReason 判定账号是否被当前轮次的并行工具约束排除。
func openAIParallelToolVetoReason(ctx context.Context, account *Account) (bool, string) {
	if ctx == nil || account == nil {
		return false, ""
	}
	pass, _ := ctx.Value(openAIParallelToolPassCtxKey{}).(*openAIParallelToolPass)
	if pass == nil || pass.disabled || !account.OpenAINoParallelToolCalls() {
		return false, ""
	}
	if isOpenAIParallelToolBoundAccount(ctx, account) {
		return false, ""
	}
	pass.excluded.Add(1)
	return true, openAIParallelToolUnsupportedReason
}

func isOpenAIParallelToolNoAccountError(err error) bool {
	return errors.Is(err, ErrNoAvailableAccounts) || errors.Is(err, ErrNoAvailableCompactAccounts)
}

type openAIParallelToolSelectFunc func(context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error)

// selectWithOpenAIParallelToolPasses 对多工具请求做两轮选号：第一轮否决不支持并行工具调用的账号；
// 第一轮确有否决且返回「没有可用账号」类错误时，第二轮解除本项否决重选。未标记的请求只调一次 fn。
func selectWithOpenAIParallelToolPasses(ctx context.Context, groupID *int64, requestedModel string, fn openAIParallelToolSelectFunc) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	selection, decision, _, err := selectWithOpenAIParallelToolPassesRouted(ctx, groupID, requestedModel,
		func(passCtx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, bool, error) {
			selection, decision, err := fn(passCtx)
			return selection, decision, true, err
		})
	return selection, decision, err
}

type openAIParallelToolRoutedSelectFunc func(context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, bool, error)

// selectWithOpenAIParallelToolPassesRouted 同 selectWithOpenAIParallelToolPasses，供返回 ok 的
// 意图路由使用：未命中规则（ok=false 且无错误）时不做第二轮。
func selectWithOpenAIParallelToolPassesRouted(ctx context.Context, groupID *int64, requestedModel string, fn openAIParallelToolRoutedSelectFunc) (*AccountSelectionResult, OpenAIAccountScheduleDecision, bool, error) {
	if !openAIParallelToolRoutingRequested(ctx) {
		return fn(ctx)
	}
	start := time.Now()
	first := &openAIParallelToolPass{}
	selection, decision, ok, err := fn(context.WithValue(ctx, openAIParallelToolPassCtxKey{}, first))
	excluded := first.excluded.Load()
	if excluded == 0 {
		return selection, decision, ok, err
	}
	fallback := err != nil && isOpenAIParallelToolNoAccountError(err)
	if fallback {
		selection, decision, ok, err = fn(context.WithValue(ctx, openAIParallelToolPassCtxKey{}, &openAIParallelToolPass{disabled: true}))
	}
	logOpenAIParallelToolRouting(groupID, requestedModel, excluded, fallback, selection, err, time.Since(start))
	return selection, decision, ok, err
}

func logOpenAIParallelToolRouting(groupID *int64, requestedModel string, excluded int64, fallback bool, selection *AccountSelectionResult, err error, elapsed time.Duration) {
	selectedAccountID := int64(0)
	if selection != nil && selection.Account != nil {
		selectedAccountID = selection.Account.ID
	}
	attrs := []any{
		"group_id", derefGroupID(groupID),
		"requested_model", requestedModel,
		"parallel_tool_calls_excluded_count", excluded,
		"parallel_tool_calls_fallback", fallback,
		"selected_account_id", selectedAccountID,
		"latency_ms", elapsed.Milliseconds(),
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	slog.Debug("openai_parallel_tool_routing", attrs...)
}
