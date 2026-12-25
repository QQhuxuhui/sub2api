package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const seqTestDelta = `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`

// seqTestFill runs the events through one filler and returns the number each
// one leaves with ("" when it has none), checking that nothing else changed.
func seqTestFill(t *testing.T, f *responsesSequenceFiller, events ...string) []string {
	t.Helper()
	var got []string
	for _, event := range events {
		eventType := gjson.Get(event, "type").String()
		out, changed := f.Fill([]byte(event), []byte(event), eventType)
		if !changed {
			require.Equal(t, event, string(out))
		} else {
			require.Equal(t, "response.output_text.delta", eventType)
			require.True(t, gjson.ValidBytes(out))
			require.Equal(t, gjson.Get(event, "delta").String(), gjson.GetBytes(out, "delta").String())
		}
		got = append(got, gjson.GetBytes(out, "sequence_number").Raw)
	}
	return got
}

func seqTestEvent(eventType, number string) string {
	return `{"type":"` + eventType + `","sequence_number":` + number + `}`
}

func TestResponsesSequenceFiller(t *testing.T) {
	added := func(n string) string { return seqTestEvent("response.content_part.added", n) }
	done := func(n string) string { return seqTestEvent("response.output_text.done", n) }
	nullDelta := `{"type":"response.output_text.delta","sequence_number":null,"delta":"hi"}`
	numbered := `{"type":"response.output_text.delta","sequence_number":6,"delta":"hi"}`

	for name, tc := range map[string]struct{ events, want []string }{
		"fills the reserved numbers": {
			[]string{added("5"), seqTestDelta, seqTestDelta, done("8"), seqTestDelta},
			[]string{"5", "6", "7", "8", "9"},
		},
		"null counts as absent":       {[]string{added("5"), nullDelta}, []string{"5", "6"}},
		"complete stream is verbatim": {[]string{added("5"), numbered, done("7")}, []string{"5", "6", "7"}},
		"never numbered":              {[]string{`{"type":"response.created"}`, seqTestDelta}, []string{"", ""}},
		"other events are left alone and take no number": {
			[]string{added("5"), `{"type":"codex.rate_limits"}`, `{"type":"response.heartbeat"}`, `{"type":"response.function_call_arguments.delta","delta":"{"}`, seqTestDelta},
			[]string{"5", "", "", "", "6"},
		},
		"follows a jump and a step back": {
			[]string{added("5"), added("9"), seqTestDelta, added("12"), added("3"), seqTestDelta},
			[]string{"5", "9", "10", "12", "3", "4"},
		},
		"stops when the numbers were not reserved": {
			[]string{added("5"), seqTestDelta, seqTestDelta, done("6"), seqTestDelta, done("20"), seqTestDelta},
			[]string{"5", "6", "7", "6", "", "20", ""},
		},
		"a pause does not hide a conflict": {
			[]string{added("5"), seqTestDelta, done(`"x"`), done("5"), seqTestDelta},
			[]string{"5", "6", `"x"`, "5", ""},
		},
		"largest number": {
			[]string{added("9007199254740990"), seqTestDelta, seqTestDelta},
			[]string{"9007199254740990", "9007199254740991", ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, seqTestFill(t, &responsesSequenceFiller{}, tc.events...))
		})
	}
}

func TestResponsesSequenceFiller_PausesOnUnreadableNumber(t *testing.T) {
	for _, number := range []string{`"6"`, "6.0", "6e0", "-1", "9007199254740992", "99999999999999999999", "{}", "true"} {
		t.Run(number, func(t *testing.T) {
			got := seqTestFill(t, &responsesSequenceFiller{},
				seqTestEvent("response.in_progress", "5"), seqTestEvent("response.metadata", number), seqTestDelta,
				seqTestEvent("response.metadata", "8"), seqTestDelta)
			require.Equal(t, []string{"5", number, "", "8", "9"}, got)
		})
	}
	for _, frame := range []string{
		`{"type":"response.metadata","sequence_number":1`,
		`{"type":"response.metadata","sequence_number":6,"x":`,
		`{"type":"response.output_text.delta","delta":"h`,
		`[1]`,
		"null",
		"\u00a0" + seqTestDelta,
		seqTestDelta + "x",
		`{"type":"response.metadata","x":` + strings.Repeat("[", 20000) + strings.Repeat("]", 20000) + "}",
	} {
		t.Run(frame[:min(len(frame), 60)], func(t *testing.T) {
			f := &responsesSequenceFiller{}
			seqTestFill(t, f, seqTestEvent("response.in_progress", "5"))
			out, changed := f.Fill([]byte(frame), []byte(frame), "response.output_text.delta")
			require.False(t, changed)
			require.Equal(t, frame, string(out))
			require.Equal(t, []string{"", "8", "9"}, seqTestFill(t, f, seqTestDelta, seqTestEvent("response.metadata", "8"), seqTestDelta))
		})
	}
	f := &responsesSequenceFiller{}
	seqTestFill(t, f, seqTestEvent("response.in_progress", "5"))
	f.Observe([]byte("[DONE]"))
	f.Observe([]byte(" "))
	require.Equal(t, []string{"6"}, seqTestFill(t, f, seqTestDelta))
}

// seqTestStream is the shape xiong sends: only the text deltas lack a number.
func seqTestStream(id string) []string {
	return []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"` + id + `","object":"response","created_at":1,"status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
		seqTestDelta,
		strings.Replace(seqTestDelta, "hi", " there", 1),
		`{"type":"response.output_text.done","sequence_number":5,"item_id":"msg_1","output_index":0,"content_index":0,"text":"hi there"}`,
		`{"type":"response.completed","sequence_number":6,"response":{"id":"` + id + `","object":"response","created_at":1,"status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi there","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
	}
}

func seqTestResponse(payloads ...string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + strings.Join(payloads, "\n\ndata: ") + "\n\n")),
	}
}

func requireSeqTestStream(t *testing.T, want, got []string) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		require.Equal(t, strconv.Itoa(i), gjson.Get(got[i], "sequence_number").Raw, got[i])
		if gjson.Get(want[i], "sequence_number").Exists() {
			require.Equal(t, want[i], got[i], "numbered events stay as they are")
		} else {
			require.Equal(t, gjson.Get(want[i], "delta").String(), gjson.Get(got[i], "delta").String())
		}
	}
}

func seqTestForward(t *testing.T, svc *OpenAIGatewayService, c *gin.Context, resp *http.Response) (*openaiStreamingResult, error) {
	t.Helper()
	return svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, time.Now(), "model", "model")
}

func TestHandleStreamingResponse_FillsDeltaSequenceNumbers(t *testing.T) {
	for name, timeout := range map[string]int{"plain": 0, "first output staged": 5} {
		t.Run(name, func(t *testing.T) {
			c, rec := newKeepaliveForwardContext()
			result, err := seqTestForward(t, newKeepaliveForwardService(timeout), c, seqTestResponse(seqTestStream("resp_1")...))
			require.NoError(t, err)
			require.Equal(t, 3, result.usage.InputTokens)
			require.Equal(t, 2, result.usage.OutputTokens)
			requireSeqTestStream(t, seqTestStream("resp_1"), sseDataPayloads(rec.Body.String()))
		})
	}
}

// A keepalive that goes straight to the client still used up its number.
func TestHandleStreamingResponse_DirectKeepaliveTakesItsNumber(t *testing.T) {
	for _, tc := range []struct{ keepalive, want string }{
		{`{"type":"keepalive","sequence_number":2}`, "3"},
		{`{"type":"keepalive"}`, "2"},
	} {
		c, rec := newKeepaliveForwardContext()
		stream := seqTestStream("resp_1")
		_, err := seqTestForward(t, newKeepaliveForwardService(5), c, seqTestResponse(stream[0], stream[1], tc.keepalive, seqTestDelta,
			`{"type":"response.completed","sequence_number":9,"response":{"id":"resp_1","usage":{"input_tokens":1,"output_tokens":1}}}`))
		require.NoError(t, err)
		payloads := sseDataPayloads(rec.Body.String())
		require.Len(t, payloads, 5)
		require.Equal(t, tc.keepalive, payloads[0], "forwarded verbatim, ahead of the staged events")
		require.Equal(t, tc.want, gjson.Get(payloads[3], "sequence_number").Raw)
	}
}

// The account a request fails over to starts from its own numbers.
func TestHandleStreamingResponse_FailoverRestartsSequence(t *testing.T) {
	svc := newKeepaliveForwardService(1)
	c, rec := newKeepaliveForwardContext()
	_, err := seqTestForward(t, svc, c, stalledKeepaliveResponse("data: {\"type\":\"keepalive\",\"sequence_number\":40}\n\n"))
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)

	_, err = seqTestForward(t, svc, c, seqTestResponse(seqTestStream("resp_2")...))
	require.NoError(t, err)
	payloads := sseDataPayloads(rec.Body.String())
	require.Equal(t, "40", gjson.Get(payloads[0], "sequence_number").Raw)
	requireSeqTestStream(t, seqTestStream("resp_2"), payloads[1:])
}

// One JSON object over several data lines is not supported: it passes as it is.
func TestHandleStreamingResponse_MultiLineDataIsNotFilled(t *testing.T) {
	c, rec := newKeepaliveForwardContext()
	split := `{"type":"response.output_text.delta",` + "\ndata: " + `"delta":"hi"}`
	stream := seqTestStream("resp_1")
	_, err := seqTestForward(t, newKeepaliveForwardService(0), c, seqTestResponse(stream[0], split, seqTestDelta, stream[6]))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "data: "+split+"\n")
	require.Contains(t, rec.Body.String(), "data: "+seqTestDelta+"\n")
}

// The added bytes count toward the first-output stage; past its limit the
// request fails over like any other stream that is too large to hold.
func TestHandleStreamingResponse_FilledDeltaCountsTowardStageLimit(t *testing.T) {
	stream := seqTestStream("resp_1")
	frame := func(payload string) int { return len("data: " + payload + "\n\n") }
	pad := `{"type":"response.metadata","sequence_number":3,"pad":""}`
	// Exactly fills the stage when the delta stays unnumbered.
	room := openAIFirstOutputStageMaxBytes - frame(stream[0]) - frame(pad) - frame(seqTestDelta)
	for name, tc := range map[string]struct {
		pad      int
		failover bool
	}{"fits": {room - 100, false}, "over by the number": {room, true}} {
		t.Run(name, func(t *testing.T) {
			svc := newKeepaliveForwardService(30)
			svc.cfg.Gateway.MaxLineSize = 16 << 20
			c, _ := newKeepaliveForwardContext()
			_, err := seqTestForward(t, svc, c, seqTestResponse(stream[0],
				strings.Replace(pad, `"pad":""`, `"pad":"`+strings.Repeat("x", tc.pad)+`"`, 1), seqTestDelta, stream[6]))
			if !tc.failover {
				require.NoError(t, err)
				return
			}
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.True(t, failoverErr.SafeToFailoverAfterWrite)
		})
	}
}

// A frame JSON does not allow reaches the client as it came, text included,
// and pauses filling until the next real number.
func TestHandleStreamingResponse_BrokenFramePausesSequence(t *testing.T) {
	stream := seqTestStream("resp_1")
	broken := "\u00a0" + seqTestDelta
	c, rec := newKeepaliveForwardContext()
	resp := seqTestResponse(stream[0])
	resp.Body = io.NopCloser(strings.NewReader("data: " + stream[0] + "\n\nevent: response.output_text.delta\ndata: " + broken +
		"\n\ndata: " + seqTestDelta + "\n\ndata: " + stream[2] + "\n\ndata: " + seqTestDelta + "\n\ndata: " + stream[6] + "\n\n"))
	_, err := seqTestForward(t, newKeepaliveForwardService(0), c, resp)
	require.NoError(t, err)
	payloads := sseDataPayloads(rec.Body.String())
	require.Len(t, payloads, 6)
	require.Equal(t, broken, payloads[1])
	require.Equal(t, seqTestDelta, payloads[2])
	require.Equal(t, "3", gjson.Get(payloads[4], "sequence_number").Raw)
}

// The bridge adds the type from the event line, which turns these frames into
// valid objects. Neither they nor a number in them may be counted on.
func TestProxyOpenAIWSHTTPBridgeTurn_BrokenFramePausesSequence(t *testing.T) {
	stream := seqTestStream("resp_ws")
	for _, broken := range []string{"null", `{"sequence_number":7}x`} {
		t.Run(broken, func(t *testing.T) {
			events := seqTestBridge(t, stream[0], "BROKEN"+broken, seqTestDelta, stream[2], seqTestDelta, stream[6])
			require.Len(t, events, 6)
			require.False(t, gjson.Get(events[2], "sequence_number").Exists(), events[2])
			require.Equal(t, "3", gjson.Get(events[4], "sequence_number").Raw)
		})
	}
}

func seqTestBridge(t *testing.T, payloads ...string) []string {
	t.Helper()
	resp := seqTestResponse()
	body := strings.ReplaceAll("data: "+strings.Join(payloads, "\n\ndata: ")+"\n\n", "data: BROKEN", "event: response.metadata\ndata: ")
	resp.Body = io.NopCloser(strings.NewReader(body))
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
		httpUpstream: &httpUpstreamRecorder{resp: resp},
	}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1}
	payload := []byte(`{"type":"response.create","model":"gpt-6.2-sol","stream":true,"input":"hi"}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	var events []string
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "key", payload, len(payload),
		"gpt-6.2-sol", "", "", "", "", 1, nil,
		func(message []byte) error { events = append(events, string(message)); return nil })
	require.NoError(t, err)
	require.Equal(t, 2, result.Usage.OutputTokens)
	return events
}

func TestProxyOpenAIWSHTTPBridgeTurn_FillsDeltaSequenceNumbers(t *testing.T) {
	stream := seqTestStream("resp_ws")
	requireSeqTestStream(t, stream, seqTestBridge(t, stream...))
}

func BenchmarkResponsesSequenceFiller(b *testing.B) {
	big := `{"type":"response.completed","sequence_number":9,"response":{"instructions":"` + strings.Repeat("x", 100<<10) + `"}}`
	for name, event := range map[string]string{
		"numbered_delta": strings.Replace(seqTestDelta, `"item_id"`, `"sequence_number":6,"item_id"`, 1), "missing_delta": seqTestDelta, "completed_100KB": big,
	} {
		b.Run(name, func(b *testing.B) {
			f := responsesSequenceFiller{known: true}
			payload, eventType := []byte(event), gjson.Get(event, "type").String()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				f.pending = false
				f.Fill(payload, payload, eventType)
			}
		})
	}
}
