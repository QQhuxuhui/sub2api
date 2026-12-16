package service

import (
	"context"
	"math"
	"strings"

	"github.com/tidwall/gjson"
)

// geminiInterruptionTracker 判断 Gemini 原生响应是否「写到一半被上游报错中断」，只用于计费免收。
//
// 与 geminiNativeOutputMeter 的 errorSeen / contentSeen / errorOnly（服务于换号）互相独立，口径更严：
// error 必须是对象，且残缺载荷不改变任何状态。状态定长，内存不随流增长。
type geminiInterruptionTracker struct {
	// errorTerminal：出现过上游错误对象，且其后没有再收到有效输出。
	errorTerminal bool
	// indexUnknown：出现过无法归位的候选下标，完成状态不可知。
	indexUnknown bool
	// seen / finished：下标 0~63 的候选是否出现过、是否已给出结束原因。
	seen     uint64
	finished uint64
}

const (
	geminiInterruptionMaxCandidateIndex = 63
	geminiFinishReasonUnspecified       = "FINISH_REASON_UNSPECIFIED"
)

// observe 观察一个载荷。errResult / candidates 是 raw 顶层同名字段，由计量器传入以免重复解析。
// 完整校验只在状态即将改变时执行，绝大多数分块不触发。
func (t *geminiInterruptionTracker) observe(raw []byte, errResult, candidates gjson.Result) {
	next := *t
	next.apply(errResult, candidates)
	if next != *t && gjson.ValidBytes(raw) {
		*t = next
	}
}

func (t *geminiInterruptionTracker) apply(errResult, candidates gjson.Result) {
	// 错误与候选同载荷时按错误处理：候选照常登记并校验下标，但不采信其中的输出与结束原因。
	hasError := errResult.IsObject()
	if hasError {
		t.errorTerminal = true
	}
	if !candidates.IsArray() {
		return
	}
	position := 0
	candidates.ForEach(func(_, cand gjson.Result) bool {
		index := position
		position++
		if !cand.IsObject() {
			return true
		}
		if !hasError && geminiCandidateHasOutput(cand) {
			t.errorTerminal = false
		}
		if v := cand.Get("index"); v.Exists() {
			if v.Type != gjson.Number || v.Num != math.Trunc(v.Num) || v.Num < 0 || v.Num > geminiInterruptionMaxCandidateIndex {
				t.indexUnknown = true
				return true
			}
			index = int(v.Num)
		}
		if index > geminiInterruptionMaxCandidateIndex {
			t.indexUnknown = true
			return true
		}
		bit := uint64(1) << uint(index)
		t.seen |= bit
		if hasError {
			return true
		}
		if reason := strings.TrimSpace(cand.Get("finishReason").String()); reason != "" && reason != geminiFinishReasonUnspecified {
			t.finished |= bit
		}
		return true
	})
}

// completed 报告出现过的候选是否全部写完；下标异常无法判断时返回 true（照常收费）。
func (t *geminiInterruptionTracker) completed() bool {
	if t.indexUnknown {
		return true
	}
	return t.seen != 0 && t.seen == t.finished
}

func (t *geminiInterruptionTracker) interrupted() bool {
	return t.errorTerminal && !t.completed()
}

// geminiCandidateHasOutput 报告单个候选是否带有效输出（非空 text 或任一非文本输出字段）。
func geminiCandidateHasOutput(cand gjson.Result) bool {
	found := false
	cand.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() {
			return true
		}
		if t := part.Get("text"); t.Type == gjson.String && t.Str != "" {
			found = true
			return false
		}
		for _, k := range geminiNativeOutputPartKeys {
			if part.Get(k).Exists() {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// interruptedByUpstreamError 报告响应是否写到一半被上游报错中断。
func (m *geminiNativeOutputMeter) interruptedByUpstreamError() bool {
	return m != nil && m.interruption.interrupted()
}

// resolveInterruptedBillingWaiver 判定本次记账是否因「上游报错中断且没给用量」免收。
// 先看结果再读开关，正常请求不碰设置。
func (s *GatewayService) resolveInterruptedBillingWaiver(ctx context.Context, result *ForwardResult, cost *CostBreakdown) (waivedCost float64, applied bool) {
	if s == nil || result == nil || !result.UpstreamInterrupted {
		return 0, false
	}
	if !s.settingService.IsGeminiInterruptedBillingWaiverEnabled(ctx) {
		return 0, false
	}
	if cost != nil {
		waivedCost = cost.ActualCost
	}
	return waivedCost, true
}
