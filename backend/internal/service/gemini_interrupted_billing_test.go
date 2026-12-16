//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	interruptText   = `{"candidates":[{"content":{"parts":[{"text":"hello"}]},"index":0}]}`
	interruptStop   = `{"candidates":[{"finishReason":"STOP","index":0}]}`
	interruptError  = `{"error":{"code":502,"message":"upstream returned a failure reply","status":"UNAVAILABLE"}}`
	interruptUsage  = `{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`
	interruptCall   = `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f"}}]},"index":0}]}`
	interruptSecond = `{"candidates":[{"content":{"parts":[{"text":"b"}]},"index":1}]}`
)

func TestGeminiInterruption_Classification(t *testing.T) {
	tests := []struct {
		name     string
		payloads []string
		want     bool
	}{
		{"文字后报错", []string{interruptText, interruptError}, true},
		{"没有报错", []string{interruptText}, false},
		{"正常结束", []string{interruptText, interruptStop}, false},
		{"全部结束后报错", []string{interruptText, interruptStop, interruptError}, false},
		{"报错后恢复文字", []string{interruptText, interruptError, interruptText}, false},
		{"报错后恢复函数调用", []string{interruptText, interruptError, interruptCall}, false},
		{"恢复后再次报错", []string{interruptText, interruptError, interruptText, interruptError}, true},
		{"报错后只有空候选", []string{interruptText, interruptError, `{"candidates":[{"index":0}]}`}, true},
		{"错误与文字同载荷", []string{`{"error":{"code":500},"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"STOP"}]}`}, true},
		{"错误与异常下标同载荷", []string{`{"error":{"code":502},"candidates":[{"index":64,"content":{"parts":[{"text":"hello"}]}}]}`}, false},
		{"已结束后错误载荷带新候选", []string{interruptText, interruptStop, `{"error":{"code":502},"candidates":[{"index":1,"content":{"parts":[{"text":"b"}]}}]}`}, true},
		{"已结束后错误载荷带同一候选", []string{interruptText, interruptStop, `{"error":{"code":502},"candidates":[{"index":0}]}`}, false},
		{"部分候选结束后报错", []string{interruptText, interruptSecond, interruptStop, interruptError}, true},
		{"结束原因未指定", []string{interruptText, `{"candidates":[{"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`, interruptError}, true},
		{"下标缺失按位置", []string{`{"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"},{"content":{"parts":[{"text":"b"}]}}]}`, interruptError}, true},
		{"error 为 null", []string{interruptText, `{"error":null}`}, false},
		{"error 为 false", []string{interruptText, `{"error":false}`}, false},
		{"error 为 0", []string{interruptText, `{"error":0}`}, false},
		{"error 为空串", []string{interruptText, `{"error":""}`}, false},
		{"error 为字符串", []string{interruptText, `{"error":"boom"}`}, false},
		{"错误载荷截断", []string{interruptText, `{"error":{"code":502,"message":"x"}`}, false},
		{"错误载荷畸形", []string{interruptText, `{"error":{"code":502} garbage}`}, false},
		{"有效错误后残缺文字", []string{interruptText, interruptError, strings.TrimSuffix(interruptText, "}")}, true},
		{"有效错误后残缺结束", []string{interruptText, interruptError, strings.TrimSuffix(interruptStop, "}")}, true},
		{"有效错误前残缺结束", []string{interruptText, strings.TrimSuffix(interruptStop, "}"), interruptError}, true},
		{"下标为负", []string{`{"candidates":[{"index":-1,"content":{"parts":[{"text":"a"}]}}]}`, interruptError}, false},
		{"下标非整数", []string{`{"candidates":[{"index":0.5,"content":{"parts":[{"text":"a"}]}}]}`, interruptError}, false},
		{"下标非数字", []string{`{"candidates":[{"index":"0","content":{"parts":[{"text":"a"}]}}]}`, interruptError}, false},
		{"下标 63 合法", []string{`{"candidates":[{"index":63,"content":{"parts":[{"text":"a"}]}}]}`, interruptError}, true},
		{"下标 64 过大", []string{`{"candidates":[{"index":64,"content":{"parts":[{"text":"a"}]}}]}`, interruptError}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &geminiNativeOutputMeter{}
			for _, p := range tt.payloads {
				m.observe([]byte(p))
			}
			require.Equal(t, tt.want, m.interruptedByUpstreamError())
		})
	}
	var nilMeter *geminiNativeOutputMeter
	require.False(t, nilMeter.interruptedByUpstreamError())
}

func TestGeminiInterruption_ManyIndexesStayBounded(t *testing.T) {
	m := &geminiNativeOutputMeter{}
	for i := 0; i < 5000; i++ {
		m.observe([]byte(fmt.Sprintf(`{"candidates":[{"index":%d,"content":{"parts":[{"text":"a"}]}}]}`, i)))
	}
	m.observe([]byte(interruptError))
	require.Equal(t, ^uint64(0), m.interruption.seen)
	require.True(t, m.interruption.indexUnknown)
	require.False(t, m.interruptedByUpstreamError(), "无法判断时照常收费")
}

// 免收判断不得改变换号依据。
func TestGeminiInterruption_KeepsFailoverClassification(t *testing.T) {
	m := &geminiNativeOutputMeter{}
	m.observe([]byte(`{"error":"plain string"}`))
	require.True(t, m.errorOnly())
	require.False(t, m.interruptedByUpstreamError())
}

func TestGeminiInterruption_ForwardNative(t *testing.T) {
	sse := func(payloads ...string) string {
		var b strings.Builder
		for _, p := range payloads {
			b.WriteString("data: " + p + "\n\n")
		}
		return b.String()
	}
	tests := []struct {
		name          string
		stream        bool
		contentType   string
		body          string
		wantEstimated bool
		want          bool
	}{
		{"流式中断", true, "text/event-stream", sse(interruptText, interruptError), true, true},
		{"流式正常结束", true, "text/event-stream", sse(interruptText, interruptStop), true, false},
		{"流式中断但有用量", true, "text/event-stream", sse(interruptText, interruptUsage, interruptError), false, false},
		{"流式裸断流", true, "text/event-stream", sse(interruptText), true, false},
		{"非流式中断", false, "application/json", `{"error":{"code":502},"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}`, true, true},
		{"非流式正常", false, "application/json", `{"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}]}`, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action := "generateContent"
			if tt.stream {
				action = "streamGenerateContent"
			}
			svc := newGeminiEvidenceTestService(tt.contentType, tt.body)
			c, rec, _ := newGeminiEvidenceTestContext(t, action)
			result, err := svc.ForwardNative(context.Background(), c, geminiEvidenceTestAccount(), "gemini-3.8-flash", action, tt.stream, []byte(geminiEvidenceTestRequestBody))
			require.NoError(t, err)
			require.Equal(t, tt.wantEstimated, result.UsageEstimated)
			require.Equal(t, tt.want, result.UpstreamInterrupted)
			if tt.wantEstimated {
				require.Equal(t, estimateGeminiCountTokens([]byte(geminiEvidenceTestRequestBody)), result.Usage.InputTokens)
				require.Equal(t, 2, result.Usage.OutputTokens)
			}
			require.Equal(t, tt.body, rec.Body.String(), "客户端字节不变")
		})
	}
}

// ---- 开关 ----

type interruptedWaiverSettingRepo struct {
	SettingRepository
	value string
	err   error
	calls atomic.Int64
}

func (r *interruptedWaiverSettingRepo) GetValue(context.Context, string) (string, error) {
	r.calls.Add(1)
	return r.value, r.err
}

func TestGeminiInterruptedBillingWaiverSetting(t *testing.T) {
	ctx := context.Background()

	var nilService *SettingService
	require.False(t, nilService.IsGeminiInterruptedBillingWaiverEnabled(ctx))
	require.False(t, (&SettingService{}).IsGeminiInterruptedBillingWaiverEnabled(ctx))
	require.False(t, (&SettingService{settingRepo: &interruptedWaiverSettingRepo{err: ErrSettingNotFound}}).IsGeminiInterruptedBillingWaiverEnabled(ctx))

	repo := &interruptedWaiverSettingRepo{value: "true"}
	svc := &SettingService{settingRepo: repo}
	require.True(t, svc.IsGeminiInterruptedBillingWaiverEnabled(ctx))
	repo.value = "false"
	require.True(t, svc.IsGeminiInterruptedBillingWaiverEnabled(ctx), "缓存期内不读库")
	require.EqualValues(t, 1, repo.calls.Load())
	svc.geminiInterruptedBillingWaiver.invalidate()
	require.False(t, svc.IsGeminiInterruptedBillingWaiverEnabled(ctx), "失效后立即读到新值")

	// 读库出错：照常收费，且用短缓存尽快重试。
	failing := &SettingService{settingRepo: &interruptedWaiverSettingRepo{value: "true", err: errors.New("db down")}}
	require.False(t, failing.IsGeminiInterruptedBillingWaiverEnabled(ctx))
	entry := failing.geminiInterruptedBillingWaiver.entry.Load()
	require.NotNil(t, entry)
	require.LessOrEqual(t, time.Until(entry.expiresAt), geminiInterruptedBillingWaiverErrorTTL)
}

func TestGeminiInterruptedBillingWaiverSetting_SaveInvalidatesCache(t *testing.T) {
	repo := &interruptedWaiverSettingRepo{value: "false"}
	svc := &SettingService{settingRepo: repo}
	require.False(t, svc.IsGeminiInterruptedBillingWaiverEnabled(context.Background()))
	repo.value = "true"
	svc.refreshCachedSettings(&SystemSettings{GeminiInterruptedBillingWaiverEnabled: true})
	require.True(t, svc.IsGeminiInterruptedBillingWaiverEnabled(context.Background()))
}

// ---- 计费 ----

func TestGatewayRecordUsage_GeminiInterruptedWaiver(t *testing.T) {
	enabled := func() *SettingService {
		return &SettingService{settingRepo: &interruptedWaiverSettingRepo{value: "true"}}
	}
	imagePrice := 0.19
	observed := 0

	tests := []struct {
		name            string
		settings        *SettingService
		interrupted     bool
		subscription    bool
		perImage        bool
		emptyRule       bool
		wantInterrupted bool
		wantEmpty       bool
	}{
		{name: "开关开且中断", settings: enabled(), interrupted: true, wantInterrupted: true},
		{name: "订阅用户同样免收", settings: enabled(), interrupted: true, subscription: true, wantInterrupted: true},
		{name: "按次计费同样免收", settings: enabled(), interrupted: true, perImage: true, wantInterrupted: true},
		{name: "空返回免单优先", settings: enabled(), interrupted: true, perImage: true, emptyRule: true, wantEmpty: true},
		{name: "未中断照常收费", settings: enabled()},
		{name: "开关关闭照常收费", settings: &SettingService{settingRepo: &interruptedWaiverSettingRepo{value: "false"}}, interrupted: true},
		{name: "没有设置服务照常收费", interrupted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &usageBillingWaiverRepo{}
			svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
			svc.settingService = tt.settings
			if tt.emptyRule {
				svc.emptyResponseBillingResolver = newUserEmptyResponseBillingResolver(&stubEmptyResponseBillingRepo{rules: []EmptyResponseBillingRule{{ID: 78, Enabled: true}}}, "test")
			}
			groupID := int64(901)
			group := &Group{ID: groupID, RateMultiplier: 1, ImagePrice2K: &imagePrice}
			result := &ForwardResult{
				RequestID:           "interrupted",
				Model:               "claude-sonnet-4",
				Usage:               ClaudeUsage{InputTokens: 1000, OutputTokens: 500},
				UsageEstimated:      true,
				UpstreamInterrupted: tt.interrupted,
				Duration:            time.Second,
			}
			if tt.perImage {
				result.Model = "gemini-image"
				result.ImageCount = 1
				result.ImageOutputsObserved = &observed
				result.ImageSize = ImageBillingSize2K
			}
			input := &RecordUsageInput{
				Result:  result,
				APIKey:  &APIKey{ID: 801, GroupID: &groupID, Group: group},
				User:    &User{ID: 601},
				Account: &Account{ID: 701},
			}
			if tt.subscription {
				group.SubscriptionType = SubscriptionTypeSubscription
				input.Subscription = &UserSubscription{ID: 55}
			}

			require.NoError(t, svc.RecordUsage(context.Background(), input))

			log := usageRepo.lastLog
			require.NotNil(t, log)
			require.NotNil(t, billingRepo.cmd)
			require.Equal(t, 1000, log.InputTokens, "估算 token 保留")
			require.Equal(t, 500, log.OutputTokens)
			require.True(t, log.UsageEstimated)
			require.Equal(t, tt.wantInterrupted, log.InterruptedBillingWaived)
			require.Equal(t, tt.wantEmpty, log.EmptyResponseBillingWaived)
			charged := billingRepo.cmd.BalanceCost + billingRepo.cmd.SubscriptionCost
			if tt.wantInterrupted || tt.wantEmpty {
				require.Zero(t, log.ActualCost)
				require.Zero(t, log.TotalCost)
				require.Zero(t, charged)
			} else {
				require.Positive(t, log.ActualCost)
				require.Positive(t, charged)
			}
			if tt.wantInterrupted {
				require.Positive(t, log.InterruptedWaivedCost)
			} else {
				require.Zero(t, log.InterruptedWaivedCost)
			}
		})
	}
}
