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

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// filledEchoContext 返回一个已对 account 补过点的请求 context（经真实补点函数）。
func filledEchoContext(t *testing.T, s *OpenAIGatewayService, account *Account, body string) *gin.Context {
	t.Helper()
	c := fillInstructionsContext("/v1/responses", 4)
	got := s.fillOpenAIEmptyInstructions(c, account, []byte(body))
	require.Equal(t, ".", gjson.GetBytes(got, "instructions").String())
	return c
}

func TestFillInstructionsEcho_Record(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	enableFillInstructions(t, s, 4)
	account := fillInstructionsAccount()

	for name, tc := range map[string]struct{ body, want string }{
		"missing": {`{"model":"m","input":"hi"}`, `null`},
		"null":    {`{"model":"m","instructions":null,"input":"hi"}`, `null`},
		"empty":   {`{"model":"m","instructions":"","input":"hi"}`, `""`},
		"blank":   {`{"model":"m","instructions":"  \t ","input":"hi"}`, `"  \t "`},
	} {
		t.Run(name, func(t *testing.T) {
			c := filledEchoContext(t, s, account, tc.body)
			require.Equal(t, tc.want, string(openAIFilledInstructionsOriginal(c, account)))
		})
	}

	t.Run("oversized blank is not restored", func(t *testing.T) {
		c := filledEchoContext(t, s, account, `{"instructions":"`+strings.Repeat(" ", openAIFillInstructionsEchoMaxBytes)+`","input":"hi"}`)
		require.Nil(t, openAIFilledInstructionsOriginal(c, account))
		ok := filledEchoContext(t, s, account, `{"instructions":"`+strings.Repeat(" ", openAIFillInstructionsEchoMaxBytes-2)+`","input":"hi"}`)
		require.Len(t, openAIFilledInstructionsOriginal(ok, account), openAIFillInstructionsEchoMaxBytes)
	})

	t.Run("present is not recorded", func(t *testing.T) {
		c := fillInstructionsContext("/v1/responses", 4)
		s.fillOpenAIEmptyInstructions(c, account, []byte(`{"instructions":".","input":"hi"}`))
		require.Nil(t, openAIFilledInstructionsOriginal(c, account))
	})

	t.Run("retry on a non-filling account clears it", func(t *testing.T) {
		c := filledEchoContext(t, s, account, `{"input":"hi"}`)
		oauth := fillInstructionsAccount()
		oauth.ID = 2
		oauth.Type = AccountTypeOAuth
		s.fillOpenAIEmptyInstructions(c, oauth, []byte(`{"input":"hi"}`))
		require.Nil(t, openAIFilledInstructionsOriginal(c, account))
		require.Nil(t, openAIFilledInstructionsOriginal(c, oauth))
	})

	t.Run("other account never restores", func(t *testing.T) {
		c := filledEchoContext(t, s, account, `{"input":"hi"}`)
		passthrough := fillInstructionsAccount()
		passthrough.ID = 9
		passthrough.Extra = map[string]any{"openai_passthrough": true}
		require.Nil(t, openAIFilledInstructionsOriginal(c, passthrough))
		data := []byte(`{"object":"response","model":"m","instructions":"relay own"}`)
		got := newOpenAIResponseModelRewrite(c, passthrough, "m", "m").applyJSON(data)
		require.Equal(t, "relay own", gjson.GetBytes(got, "instructions").String())
	})
}

func TestFillInstructionsEcho_Rewriter(t *testing.T) {
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	enableFillInstructions(t, s, 4)
	account := fillInstructionsAccount()
	c := filledEchoContext(t, s, account, `{"model":"m","input":"hi"}`)
	r := newOpenAIResponseModelRewrite(c, account, "m", "m")

	t.Run("sse events", func(t *testing.T) {
		for _, typ := range []string{"response.created", "response.in_progress", "response.completed"} {
			line := `data: {"type":"` + typ + `","response":{"id":"r","model":"m","instructions":"."}}`
			got := r.applySSELine(line)
			require.Equal(t, "null", gjson.Get(strings.TrimPrefix(got, "data: "), "response.instructions").Raw, typ)
		}
	})

	t.Run("sse body multi line", func(t *testing.T) {
		body := "event: response.created\n" +
			`data: {"type":"response.created","response":{"instructions":"."}}` + "\n\n" +
			`data: {"type":"response.output_text.delta","delta":"hi"}` + "\n\n" +
			`data: {"type":"response.completed","response":{"instructions":"."}}` + "\n\ndata: [DONE]\n"
		got := r.applySSEBody(body)
		require.NotContains(t, got, `"instructions":"."`)
		require.Equal(t, 2, strings.Count(got, `"instructions":null`))
		require.Contains(t, got, `"delta":"hi"`)
		require.Contains(t, got, "data: [DONE]")
	})

	t.Run("json shapes", func(t *testing.T) {
		for name, data := range map[string]string{
			"object":        `{"object":"response","model":"m","instructions":"."}`,
			"no object":     `{"id":"r","instructions":"."}`,
			"data":          `{"data":{"instructions":".","usage":{"input_tokens":3}}}`,
			"data.response": `{"data":{"response":{"instructions":".","usage":{"input_tokens":3}}}}`,
		} {
			got := r.applyJSON([]byte(data))
			require.NotContains(t, string(got), `"instructions":"."`, name)
			require.Contains(t, string(got), `"instructions":null`, name)
		}
		got := r.applyJSON([]byte(`{"data":{"response":{"instructions":".","usage":{"input_tokens":3}}}}`))
		require.Equal(t, int64(3), gjson.GetBytes(got, "data.response.usage.input_tokens").Int())
	})

	t.Run("absent field is not added", func(t *testing.T) {
		data := `{"object":"response","model":"m","output":[]}`
		require.Equal(t, data, string(r.applyJSON([]byte(data))))
	})

	t.Run("broken json line untouched", func(t *testing.T) {
		line := `data: {"response":{"instructions":"."}}tail`
		require.Equal(t, line, r.applySSELine(line))
	})

	t.Run("empty string original", func(t *testing.T) {
		c := filledEchoContext(t, s, account, `{"instructions":"","input":"hi"}`)
		got := newOpenAIResponseModelRewrite(c, account, "m", "m").applyJSON([]byte(`{"instructions":"."}`))
		require.Equal(t, `""`, gjson.GetBytes(got, "instructions").Raw)
	})

	t.Run("non forced rewriter still restores", func(t *testing.T) {
		other := fillInstructionsAccount()
		other.Platform = PlatformAnthropic
		c.Set(openAIFillInstructionsEchoKey, &openAIFilledInstructionsRecord{accountID: other.ID, raw: []byte("null")})
		r := newOpenAIResponseModelRewrite(c, other, "", "")
		require.False(t, r.force)
		got := r.applySSELine(`data: {"type":"response.created","response":{"instructions":"."}}`)
		require.Contains(t, got, `"instructions":null`)
	})
}

func TestFillInstructionsEcho_NoRecordIsByteIdentical(t *testing.T) {
	c := fillInstructionsContext("/v1/responses", 4)
	account := fillInstructionsAccount()
	r := newOpenAIResponseModelRewrite(c, account, "m", "m")
	require.Nil(t, r.clientInstructions)
	line := `data: {"type":"response.created","response":{"instructions":".","model":"m"}}`
	require.Equal(t, line, r.applySSELine(line))
	data := `{"object":"response","model":"m","instructions":"."}`
	require.Equal(t, data, string(r.applyJSON([]byte(data))))
}

// 端到端：补点发往上游的仍是 "."，三个 HTTP 出口回给客户端的都是原值。
func TestFillInstructionsEcho_Handlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	resetOpenAIFillInstructionsForTest(t)
	s := newFillInstructionsService(&fillInstructionsRepo{})
	s.cfg.Gateway.MaxLineSize = defaultMaxLineSize
	enableFillInstructions(t, s, 4)
	account := fillInstructionsAccount()

	newCtx := func(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		groupID := int64(4)
		c.Set("api_key", &APIKey{ID: 1, GroupID: &groupID})
		req, err := s.buildUpstreamRequest(context.Background(), c, account, []byte(`{"model":"m","input":"hi"}`), "sk-test", true, "", false)
		require.NoError(t, err)
		sent, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, ".", gjson.GetBytes(sent, "instructions").String())
		return c, rec
	}

	t.Run("non streaming json", func(t *testing.T) {
		c, rec := newCtx(t)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"id":"r","object":"response","model":"m","instructions":".","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`))}
		_, err := s.handleNonStreamingResponse(context.Background(), resp, c, account, "m", "m")
		require.NoError(t, err)
		require.Equal(t, "null", gjson.Get(rec.Body.String(), "instructions").Raw)
	})

	t.Run("sse to json without object", func(t *testing.T) {
		c, rec := newCtx(t)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}}
		body := []byte(strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"r","instructions":"."}}`,
			`data: {"type":"response.completed","response":{"id":"r","model":"m","instructions":".","usage":{"input_tokens":3,"output_tokens":1}}}`,
			`data: [DONE]`,
		}, "\n"))
		_, err := s.handleSSEToJSON(resp, c, account, body, "m", "m")
		require.NoError(t, err)
		require.Equal(t, "null", gjson.Get(rec.Body.String(), "instructions").Raw)
	})

	t.Run("streaming", func(t *testing.T) {
		c, rec := newCtx(t)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"m\",\"instructions\":\".\"}}\n\n" +
					"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
					"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"m\",\"instructions\":\".\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n"))}
		// 流式出口会读其他网关设置，测试桩只实现补点开关，这里用不带设置服务的实例。
		streamer := &OpenAIGatewayService{cfg: s.cfg}
		_, err := streamer.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "m", "m")
		require.NoError(t, err)
		out := rec.Body.String()
		require.NotContains(t, out, `"instructions":"."`)
		require.Equal(t, 2, strings.Count(out, `"instructions":null`))
		require.Contains(t, out, `"delta":"hi"`)
	})
}

