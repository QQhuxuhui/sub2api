//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func refusalSSE(content, stopDetails string, outputTokens string) string {
	start := `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":4,"cache_creation_input_tokens":23927,"cache_read_input_tokens":0,"output_tokens":1}}}

`
	return start + content + `event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"refusal","stop_sequence":null,"stop_details":` + stopDetails + `},"usage":{"output_tokens":` + outputTokens + `}}

event: message_stop
data: {"type":"message_stop"}

`
}

const refusalPartialContent = `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

`

const refusalGeneralHarms = `{"type":"refusal","category":"general_harms","explanation":null}`

// refusalUsageReaders 覆盖每条会产生 Claude 用量的响应路径。
func refusalUsageReaders(t *testing.T) map[string]func(body string) ClaudeUsage {
	gin.SetMode(gin.TestMode)
	setup := func(body string) (*GatewayService, *http.Response, *gin.Context, *Account) {
		svc := newMinimalGatewayService()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
		return svc, resp, c, &Account{ID: 1, Platform: PlatformAnthropic}
	}
	const m = "claude-sonnet-5-5"
	return map[string]func(string) ClaudeUsage{
		"native stream": func(body string) ClaudeUsage {
			svc, resp, c, acc := setup(body)
			r, err := svc.handleStreamingResponse(context.Background(), resp, c, acc, time.Now(), m, m, false)
			require.NoError(t, err)
			return *r.usage
		},
		"passthrough stream": func(body string) ClaudeUsage {
			svc, resp, c, acc := setup(body)
			r, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, acc, time.Now(), m)
			require.NoError(t, err)
			return *r.usage
		},
		"chat stream": func(body string) ClaudeUsage {
			svc, resp, c, _ := setup(body)
			r, err := svc.handleCCStreamingFromAnthropic(resp, c, m, m, nil, time.Now())
			require.NoError(t, err)
			return r.Usage
		},
		"chat buffered": func(body string) ClaudeUsage {
			svc, resp, c, _ := setup(body)
			r, err := svc.handleCCBufferedFromAnthropic(resp, c, m, m, nil, time.Now())
			require.NoError(t, err)
			return r.Usage
		},
		"responses stream": func(body string) ClaudeUsage {
			svc, resp, c, _ := setup(body)
			r, err := svc.handleResponsesStreamingResponse(resp, c, m, m, nil, time.Now(), apicompat.ResponsesClientToolMapping{})
			require.NoError(t, err)
			return r.Usage
		},
		"responses buffered": func(body string) ClaudeUsage {
			svc, resp, c, _ := setup(body)
			r, err := svc.handleResponsesBufferedStreamingResponse(resp, c, m, m, nil, time.Now(), apicompat.ResponsesClientToolMapping{})
			require.NoError(t, err)
			return r.Usage
		},
	}
}

func TestRefusalBilling_StreamPaths(t *testing.T) {
	for name, read := range refusalUsageReaders(t) {
		t.Run(name, func(t *testing.T) {
			usage := read(refusalSSE("", refusalGeneralHarms, "0"))
			require.True(t, usage.refusal.unbilled)
			require.Equal(t, "general_harms", usage.refusal.category)
			require.Equal(t, 23927, usage.CacheCreationInputTokens, "token 数仍需保留")

			require.False(t, read(refusalSSE("", `{"type":"refusal","category":"bio"}`, "0")).refusal.unbilled, "bio 照常计费")
			require.False(t, read(refusalSSE(refusalPartialContent, refusalGeneralHarms, "2")).refusal.unbilled, "中途拒答照常计费")
		})
	}
}

func TestRefusalBilling_Classification(t *testing.T) {
	cases := []struct {
		name, content, details, output string
		unbilled                       bool
	}{
		{"cyber", "", `{"type":"refusal","category":"cyber"}`, "0", true},
		{"cryptanalysis", "", `{"type":"refusal","category":"cryptanalysis"}`, "0", true},
		{"null category", "", `{"type":"refusal","category":null}`, "0", true},
		{"placeholder output kept by relay", "", refusalGeneralHarms, "1", true},
		{"frontier_llm", "", `{"type":"refusal","category":"frontier_llm"}`, "0", false},
		{"reasoning_extraction", "", `{"type":"refusal","category":"reasoning_extraction"}`, "0", false},
		{"unknown category", "", `{"type":"refusal","category":"future"}`, "0", false},
		{"stop_details missing", "", `null`, "0", false},
		{"output without content events", "", refusalGeneralHarms, "25", false},
		{"content but no output count", refusalPartialContent, refusalGeneralHarms, "0", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usage := &ClaudeUsage{}
			for _, line := range strings.Split(refusalSSE(tc.content, tc.details, tc.output), "\n") {
				if data, ok := extractAnthropicSSEDataLine(line); ok {
					parseSSEUsagePassthrough(data, usage)
				}
			}
			require.Equal(t, tc.unbilled, usage.refusal.unbilled)
		})
	}
	usage := &ClaudeUsage{}
	parseSSEUsagePassthrough(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_details":null},"usage":{"output_tokens":0}}`, usage)
	require.False(t, usage.refusal.unbilled, "正常结束不受影响")
}

func TestRefusalBilling_NonStreaming(t *testing.T) {
	body := func(content, category, output string) string {
		return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":` + content +
			`,"stop_reason":"refusal","stop_details":{"type":"refusal","category":` + category + `},"usage":{"input_tokens":412,"output_tokens":` + output + `}}`
	}
	gin.SetMode(gin.TestMode)
	native := func(b string) ClaudeUsage {
		svc := newMinimalGatewayService()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(b))}
		usage, err := svc.handleNonStreamingResponse(context.Background(), resp, c, &Account{ID: 1, Platform: PlatformAnthropic}, "claude-sonnet-5-5", "claude-sonnet-5-5")
		require.NoError(t, err)
		return *usage
	}
	for name, read := range map[string]func(string) ClaudeUsage{
		"native":      native,
		"passthrough": func(b string) ClaudeUsage { return *parseClaudeUsageFromResponseBody([]byte(b)) },
	} {
		t.Run(name, func(t *testing.T) {
			require.True(t, read(body(`[]`, `"cyber"`, "0")).refusal.unbilled)
			require.True(t, read(body(`[{"type":"text","text":""}]`, `null`, "0")).refusal.unbilled)
			require.False(t, read(body(`[]`, `"bio"`, "0")).refusal.unbilled)
			require.False(t, read(body(`[{"type":"text","text":"hi"}]`, `"cyber"`, "1")).refusal.unbilled)
			require.False(t, read(body(`[{"type":"thinking","thinking":"","signature":"x"}]`, `"cyber"`, "0")).refusal.unbilled)
		})
	}
}

func TestRefusalBilling_RecordUsage(t *testing.T) {
	record := func(unbilled bool) (*UsageLog, *openAIRecordUsageBillingRepoStub) {
		usageRepo := &openAIRecordUsageBestEffortLogRepoStub{}
		billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
		svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
		usage := ClaudeUsage{InputTokens: 4, OutputTokens: 1, CacheCreationInputTokens: 23927}
		usage.refusal.unbilled = unbilled
		require.NoError(t, svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result:  &ForwardResult{RequestID: "refusal", Usage: usage, Model: "claude-sonnet-4", Duration: time.Second},
			APIKey:  &APIKey{ID: 1, Quota: 100},
			User:    &User{ID: 2},
			Account: &Account{ID: 3},
		}))
		require.NotNil(t, usageRepo.lastLog)
		require.NotNil(t, billingRepo.lastCmd)
		return usageRepo.lastLog, billingRepo
	}
	billed, billedRepo := record(false)
	require.Positive(t, billed.ActualCost)
	require.Positive(t, billedRepo.lastCmd.BalanceCost)

	waived, waivedRepo := record(true)
	require.Zero(t, waived.ActualCost)
	require.Zero(t, waived.TotalCost)
	require.Zero(t, waived.CacheCreationCost)
	require.Equal(t, 23927, waived.CacheCreationTokens)
	require.Zero(t, waivedRepo.lastCmd.BalanceCost)
	require.Zero(t, waivedRepo.lastCmd.APIKeyQuotaCost)
	require.Zero(t, waivedRepo.lastCmd.AccountQuotaCost)
}
