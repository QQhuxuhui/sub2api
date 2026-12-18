package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// The filler a sub2api-based relay (tntapi) sends before the model answers,
// as captured on 2026-10-23.
const openAITaggedPlaceholderEvents = "event: response.created\n" +
	`data: {"response":{"id":"resp_ft_1","output":[],"status":"in_progress"},"type":"response.created","sequence_number":0}` + "\n\n" +
	"event: response.output_item.added\n" +
	`data: {"item":{"content":[],"id":"item_1","role":"assistant","status":"in_progress","type":"message"},"output_index":0,"sequence_number":2,"type":"response.output_item.added","sub2api_placeholder":true}` + "\n\n" +
	"event: response.content_part.added\n" +
	`data: {"content_index":0,"item_id":"item_1","output_index":0,"part":{"annotations":[],"text":"","type":"output_text"},"sequence_number":3,"type":"response.content_part.added","sub2api_placeholder":true}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"content_index":0,"delta":" ","item_id":"item_1","output_index":0,"sequence_number":4,"type":"response.output_text.delta","sub2api_placeholder":true}` + "\n\n" +
	"event: response.output_text.done\n" +
	`data: {"content_index":0,"item_id":"item_1","output_index":0,"sequence_number":5,"text":" ","type":"response.output_text.done","sub2api_placeholder":true}` + "\n\n" +
	"event: response.content_part.done\n" +
	`data: {"content_index":0,"item_id":"item_1","output_index":0,"part":{"annotations":[],"text":" ","type":"output_text"},"sequence_number":6,"type":"response.content_part.done","sub2api_placeholder":true}` + "\n\n" +
	"event: response.output_item.done\n" +
	`data: {"item":{"content":[{"text":" ","type":"output_text"}],"id":"item_1","role":"assistant","status":"completed","type":"message"},"output_index":0,"sequence_number":7,"type":"response.output_item.done","sub2api_placeholder":true}` + "\n\n"

const openAIBusyFailedEvent = "event: response.failed\n" +
	`data: {"response":{"error":{"code":"server_error","message":"The service is busy. Please retry later.","type":"server_error"},"id":"resp_ft_1","output":[{"content":[{"text":" ","type":"output_text"}],"id":"item_1","role":"assistant","status":"completed","type":"message"}],"status":"failed"},"sequence_number":9,"type":"response.failed"}` + "\n\n"

func TestOpenAIStreamEventIsPlaceholder(t *testing.T) {
	for _, tc := range []struct {
		name, eventType, data string
		want                  bool
	}{
		{"tagged event", "response.output_item.added", `{"item":{"type":"message","content":[]},"sub2api_placeholder":true}`, true},
		{"space delta", "response.output_text.delta", `{"delta":" "}`, true},
		{"newline and zero-width delta", "response.output_text.delta", `{"delta":"\n​"}`, true},
		{"blank text done", "response.output_text.done", `{"text":"  "}`, true},
		{"blank content part", "response.content_part.done", `{"part":{"type":"output_text","text":" "}}`, true},
		{"blank message item", "response.output_item.done", `{"item":{"type":"message","content":[{"type":"output_text","text":" "}]}}`, true},
		{"type taken from the payload", "", `{"type":"response.output_text.delta","delta":" "}`, true},
		{"real delta", "response.output_text.delta", `{"delta":"Hi"}`, false},
		{"delta starting with space", "response.output_text.delta", `{"delta":" Hi"}`, false},
		{"real message item", "response.output_item.done", `{"item":{"type":"message","content":[{"type":"output_text","text":"Hi"}]}}`, false},
		{"function call item", "response.output_item.added", `{"item":{"type":"function_call","arguments":""}}`, false},
		{"blank function arguments", "response.function_call_arguments.delta", `{"delta":" "}`, false},
		{"terminal event", "response.completed", `{"response":{"output":[]}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, openAIStreamEventIsPlaceholder(tc.data, tc.eventType))
		})
	}
}

func newPlaceholderStreamTest(t *testing.T, body string) (*OpenAIGatewayService, *gin.Context, *httptest.ResponseRecorder, *http.Response) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"X-Request-Id": []string{"rid-placeholder"}},
	}
	return svc, c, rec, resp
}

func TestOpenAIStreamingPlaceholderThenBusyFailsOver(t *testing.T) {
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAITaggedPlaceholderEvents+openAIBusyFailedEvent)

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "tntapi"}, time.Now(), "model", "model")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr, "a failure after filler alone can still go to another account")
	require.Contains(t, string(failoverErr.ResponseBody), "The service is busy")
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String(), "the filler is dropped with the failed attempt")
}

func TestOpenAIStreamingUntaggedBlankFillerThenBusyFailsOver(t *testing.T) {
	filler := strings.ReplaceAll(openAITaggedPlaceholderEvents, `,"sub2api_placeholder":true`, "")
	filler = strings.ReplaceAll(filler, `" "`, `"\n"`)
	svc, c, rec, resp := newPlaceholderStreamTest(t, filler+openAIBusyFailedEvent)

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "relay"}, time.Now(), "model", "model")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Empty(t, rec.Body.String())
}

func TestOpenAIStreamingPlaceholderIsForwardedWithTheRealOutput(t *testing.T) {
	answer := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_2","output_index":1,"content_index":0,"delta":"Hi"}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_ft_1","status":"completed","usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}` + "\n\n"
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAITaggedPlaceholderEvents+answer)

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "tntapi"}, time.Now(), "model", "model")

	require.NoError(t, err)
	body := rec.Body.String()
	require.Contains(t, body, `"sub2api_placeholder":true`, "the filler still reaches the client, in order, ahead of the answer")
	require.Less(t, strings.Index(body, `"delta":" "`), strings.Index(body, `"delta":"Hi"`))
	require.NotNil(t, result.firstTokenMs)
}

func TestOpenAIStreamingPassthroughPlaceholderThenBusyFailsOver(t *testing.T) {
	_, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(openAITaggedPlaceholderEvents+openAIBusyFailedEvent)), -1)

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Empty(t, recorder.Body.String())
	require.Empty(t, writer.flushBodyLengths)
}

// Seen on 2026-10-24: ideagates sends response.queued and CPA sends
// response.metadata seconds before failing.
func TestOpenAIStreamingStatusEventsThenFailureFailOver(t *testing.T) {
	for _, status := range []string{
		"event: response.queued\n" + `data: {"type":"response.queued","response":{"id":"resp_q","status":"queued"}}` + "\n\n",
		"event: response.metadata\n" + `data: {"type":"response.metadata","response_id":"resp_m","metadata":{"openai_chatgpt_moderation_metadata":{}}}` + "\n\n",
	} {
		svc, c, rec, resp := newPlaceholderStreamTest(t, status+openAIBusyFailedEvent)

		_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 115, Platform: PlatformOpenAI, Name: "relay"}, time.Now(), "model", "model")

		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr, status)
		require.Empty(t, rec.Body.String())
	}
}

// Seen on 2026-10-31: CPA sends keepalive while it waits for capacity and fails
// with overloaded about 20 seconds later, nothing having been produced yet.
const (
	openAIUpstreamKeepaliveEvent = "event: keepalive\n" + `data: {"type":"keepalive","sequence_number":2}` + "\n\n"
	openAIOverloadedFailedEvent  = "event: response.failed\n" +
		`data: {"type":"response.failed","sequence_number":3,"response":{"id":"resp_k","status":"failed","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}}` + "\n\n"
	openAICreatedEvent = "event: response.created\n" + `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_k","status":"in_progress"}}` + "\n\n"
)

func TestOpenAIStreamKeepaliveIsNotOutput(t *testing.T) {
	const keepalive = `{"type":"keepalive","sequence_number":2}`
	require.True(t, openAIStreamEventIsMetadata("keepalive"))
	require.False(t, openAIStreamDataStartsClientOutput(keepalive, "keepalive"))
	require.False(t, openAIStreamDataStartsSemanticTTFT(keepalive, "keepalive"))
	require.False(t, openAIStreamDataStartsSemanticTTFT(keepalive, ""), "the type may only be in the data")
	require.False(t, openAIStreamDataStartsVisibleOutput(keepalive, "keepalive"))
}

func TestOpenAIStreamingKeepaliveThenOverloadFailsOver(t *testing.T) {
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAICreatedEvent+openAIUpstreamKeepaliveEvent+openAIOverloadedFailedEvent)

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 116, Platform: PlatformOpenAI, Name: "cpa"}, time.Now(), "model", "model")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	// 上游 v0.2.25（c1c9d195b）起原生路径首输出前的 keepalive 直发客户端（Codex 只认解析出的
	// SSE 事件续命），但不提交本次尝试：生命周期事件和失败事件都不外泄，仍可换号。
	body := rec.Body.String()
	require.Contains(t, body, `"type":"keepalive"`)
	require.NotContains(t, body, "response.created")
	require.NotContains(t, body, "overloaded")
}

func TestOpenAIStreamingPassthroughKeepaliveThenOverloadFailsOver(t *testing.T) {
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAICreatedEvent+openAIUpstreamKeepaliveEvent+openAIOverloadedFailedEvent)

	_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, &Account{ID: 117, Platform: PlatformOpenAI, Name: "cpa"}, time.Now(), "model", "model")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Empty(t, rec.Body.String())
}

func TestOpenAIStreamingKeepaliveIsForwardedWithTheRealOutput(t *testing.T) {
	const delta = "event: response.output_text.delta\n" + `data: {"type":"response.output_text.delta","sequence_number":3,"delta":"hello"}` + "\n\n"
	const completed = "event: response.completed\n" + `data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_k","status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"

	for name, forward := range map[string]func(*OpenAIGatewayService, *http.Response, *gin.Context) error{
		"native": func(svc *OpenAIGatewayService, resp *http.Response, c *gin.Context) error {
			_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 118, Platform: PlatformOpenAI, Name: "cpa"}, time.Now(), "model", "model")
			return err
		},
		"passthrough": func(svc *OpenAIGatewayService, resp *http.Response, c *gin.Context) error {
			_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, &Account{ID: 118, Platform: PlatformOpenAI, Name: "cpa"}, time.Now(), "model", "model")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, c, rec, resp := newPlaceholderStreamTest(t, openAICreatedEvent+openAIUpstreamKeepaliveEvent+delta+completed)

			require.NoError(t, forward(svc, resp, c))

			body := rec.Body.String()
			created, keepalive, output := strings.Index(body, "response.created"), strings.Index(body, `"type":"keepalive"`), strings.Index(body, "hello")
			require.GreaterOrEqual(t, created, 0)
			require.GreaterOrEqual(t, keepalive, 0)
			if name == "native" {
				// 原生路径 keepalive 首输出前直发，排在暂存的 response.created 之前（上游 c1c9d195b）。
				require.Less(t, keepalive, created)
				require.Greater(t, output, created)
				return
			}
			require.Greater(t, keepalive, created, "the frame keeps its place")
			require.Greater(t, output, keepalive)
		})
	}
}

func TestOpenAIStreamingOverloadAfterRealOutputStaysDelivered(t *testing.T) {
	const delta = "event: response.output_text.delta\n" + `data: {"type":"response.output_text.delta","sequence_number":1,"delta":"hello"}` + "\n\n"
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAICreatedEvent+delta+openAIUpstreamKeepaliveEvent+openAIOverloadedFailedEvent)

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 119, Platform: PlatformOpenAI, Name: "cpa"}, time.Now(), "model", "model")

	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "the stream cannot be replayed once output went out")
	require.Contains(t, rec.Body.String(), "hello")
}

// #9224 + 占位暂存（spec 设计 3 第 7 条 / T5）：只有占位/空白填充、以空白
// response.completed 收尾、尚未向客户端提交的流是空响应，判空换号且不提交；
// 只有出现真实输出（或终态带可见产物）的流才正常提交。
const (
	openAIBlankCompletedEvent = "event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":8,"response":{"id":"resp_ft_1","status":"completed","output":[{"content":[{"text":" ","type":"output_text"}],"id":"item_1","role":"assistant","status":"completed","type":"message"}],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}` + "\n\n"
	openAIBlankCompletedNoOutputEvent = "event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":8,"response":{"id":"resp_ft_1","status":"completed","output":[]}}` + "\n\n"
)

func TestOpenAIStreamingPlaceholderThenBlankCompletedFailsOverUncommitted(t *testing.T) {
	untagged := strings.ReplaceAll(openAITaggedPlaceholderEvents, `,"sub2api_placeholder":true`, "")
	untagged = strings.ReplaceAll(untagged, `" "`, `"\n"`)
	for name, stream := range map[string]string{
		"tagged filler, blank message output":  openAITaggedPlaceholderEvents + openAIBlankCompletedEvent,
		"tagged filler, empty output no usage": openAITaggedPlaceholderEvents + openAIBlankCompletedNoOutputEvent,
		"untagged blank filler, blank output":  untagged + openAIBlankCompletedEvent,
		"created only, blank terminal":         openAICreatedEvent + openAIBlankCompletedEvent,
	} {
		t.Run(name, func(t *testing.T) {
			svc, c, rec, resp := newPlaceholderStreamTest(t, stream)

			_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "tntapi"}, time.Now(), "model", "model")

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr, "a filler-only stream ending blank is an empty response and goes to another account")
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.False(t, c.Writer.Written(), "nothing is committed to the client")
			require.Empty(t, rec.Body.String(), "neither the filler nor the blank terminal leaks")
		})
	}
}

func TestOpenAIStreamingPassthroughPlaceholderThenBlankCompletedFailsOver(t *testing.T) {
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAITaggedPlaceholderEvents+openAIBlankCompletedEvent)

	_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "tntapi"}, time.Now(), "model", "model")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Empty(t, rec.Body.String())
}

func TestOpenAIStreamingPlaceholderThenRealOutputCommitsDespiteBlankTerminal(t *testing.T) {
	// 真实 delta 出现后，即使终态本身看起来是空的（output 为空、无 usage），也已有
	// 语义输出，不能再判空换号：占位随真实输出按序提交。
	const answer = "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_2","output_index":1,"content_index":0,"delta":"Hi"}` + "\n\n" +
		openAIBlankCompletedNoOutputEvent
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAITaggedPlaceholderEvents+answer)

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "tntapi"}, time.Now(), "model", "model")

	require.NoError(t, err)
	body := rec.Body.String()
	filler, output, done := strings.Index(body, `"delta":" "`), strings.Index(body, `"delta":"Hi"`), strings.Index(body, "response.completed")
	require.GreaterOrEqual(t, filler, 0, "staged filler is released with the real output")
	require.Greater(t, output, filler)
	require.Greater(t, done, output)
	require.NotNil(t, result.firstTokenMs)
}

func TestOpenAIStreamingPlaceholderThenVisibleTerminalCommits(t *testing.T) {
	// 没有 delta、只在终态里带可见文本：不是空响应，照常提交而不是换号。
	const completed = "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_ft_1","status":"completed","output":[{"content":[{"text":"final answer","type":"output_text"}],"id":"msg_2","role":"assistant","status":"completed","type":"message"}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}` + "\n\n"
	svc, c, rec, resp := newPlaceholderStreamTest(t, openAITaggedPlaceholderEvents+completed)

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 98, Platform: PlatformOpenAI, Name: "tntapi"}, time.Now(), "model", "model")

	require.NoError(t, err)
	body := rec.Body.String()
	require.Contains(t, body, `"sub2api_placeholder":true`)
	require.Contains(t, body, "final answer")
}
