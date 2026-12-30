//go:build unit

package handler

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// parseSSE reads a stream the way a client does: data lines of an event are
// joined, comments and events without data are skipped.
func parseSSE(t *testing.T, body string) (events []gjson.Result) {
	t.Helper()
	var data []string
	name := ""
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		switch {
		case line == "":
			if len(data) > 0 && data[0] != "[DONE]" {
				raw := strings.Join(data, "\n")
				require.True(t, json.Valid([]byte(raw)), raw)
				event := gjson.Parse(raw)
				if name != "" && event.Get("type").Exists() {
					require.Equal(t, name, event.Get("type").String())
				}
				events = append(events, event)
			}
			data, name = nil, ""
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		}
	}
	require.Empty(t, data, "the stream ends between events")
	return events
}

// requireStandardStream checks what the option promises and returns the id.
func requireStandardStream(t *testing.T, events []gjson.Result) string {
	t.Helper()
	require.GreaterOrEqual(t, len(events), 3)
	types := []string{}
	for i, e := range events {
		require.Equal(t, gjson.Number, e.Get("sequence_number").Type, e.Raw)
		require.EqualValues(t, i, e.Get("sequence_number").Int(), e.Raw)
		types = append(types, e.Get("type").String())
	}
	require.Equal(t, []string{"response.created", "response.in_progress", "response.heartbeat"}, types[:3])
	require.NotContains(t, types[3:], "response.created")
	require.NotContains(t, types[3:], "response.in_progress")
	require.NotContains(t, types[3:], "response.queued")
	require.NotContains(t, types, "keepalive", "not a Responses event type")
	first := events[0].Get("response")
	id := first.Get("id").String()
	require.Regexp(t, `^resp_[0-9a-f]{50}$`, id)
	require.Equal(t, "in_progress", first.Get("status").String())
	require.Equal(t, "gpt-6.1", first.Get("model").String())
	require.Equal(t, "[]", first.Get("output").Raw)
	require.Equal(t, "false", first.Get("store").Raw)
	for _, e := range events {
		if r := e.Get("response"); r.Exists() {
			require.Equal(t, id, r.Get("id").String(), e.Raw)
			require.Equal(t, first.Get("created_at").Int(), r.Get("created_at").Int(), e.Raw)
		}
	}
	return id
}

func standardWriter(t *testing.T, c *gin.Context) *openAIStreamPreludeWriter {
	t.Helper()
	value, ok := c.Get(openAIStreamPreludeWriterKey)
	require.True(t, ok)
	return value.(*openAIStreamPreludeWriter)
}

func armStandard(t *testing.T, c *gin.Context, at time.Time) *openAIStreamPreludeWriter {
	t.Helper()
	w := standardWriter(t, c)
	req := preludeTestRequest(false)
	req.standard = true
	w.arm(req, "", 1, at)
	return w
}

func serveStandard(t *testing.T, handler func(c *gin.Context)) string {
	t.Helper()
	r := preludeTestEngine("/v1/responses", handler)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`)))
	return rec.Body.String()
}

const standardTricky = `{"type":"response.output_text.delta","item_id":"msg_1","sequence_number":7,"delta":"\"sequence_number\":99 response.id resp_up \"response\":{\"id\":\"resp_up\"} data: {}\nevent: response.created","n":12345678901234567890}`

func standardUpstream() string {
	return `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_up","created_at":5,"status":"in_progress"}}

event: response.in_progress
data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_up","created_at":5}}

data: {"type":"response.queued","sequence_number":2,"response":{"id":"resp_up"}}

: ping

event: response.metadata
data: {"type":"response.metadata","sequence_number":4,"response_id":"resp_up","other_id":"resp_up"}

event: response.output_item.done
data: {"type":"response.output_item.done","item":{"id":"rs_1","encrypted_content":"gAAAA==","call_id":"call_1"}}

event: response.output_text.delta
data: ` + standardTricky + `

event: keepalive
data: {"type":"keepalive"}

event: response.completed
data: {"type":"response.completed","sequence_number":9,"response":{"id":"resp_up","created_at":5,"status":"completed","output":[{"id":"resp_up"}],"usage":{"input_tokens":3}}}

data: [DONE]

`
}

func requireStandardUpstream(t *testing.T, body string) {
	t.Helper()
	events := parseSSE(t, body)
	id := requireStandardStream(t, events)
	require.Len(t, events, 8)
	require.Equal(t, id, events[3].Get("response_id").String())
	require.Equal(t, "resp_up", events[3].Get("other_id").String(), "only the known fields change")
	require.Equal(t, `{"id":"rs_1","encrypted_content":"gAAAA==","call_id":"call_1"}`, events[4].Get("item").Raw)
	require.Equal(t, strings.Replace(standardTricky, `"sequence_number":7`, `"sequence_number":5`, 1), events[5].Raw, "the rest of an event is untouched")
	require.Equal(t, "resp_up", events[7].Get("response.output.0.id").String())
	require.EqualValues(t, 3, events[7].Get("response.usage.input_tokens").Int())
	require.Contains(t, body, ": ping")
	require.True(t, strings.HasSuffix(strings.ReplaceAll(body, "\r", ""), "data: [DONE]\n\n"))
}

func TestStandardOpening_FitsTheUpstreamBehindIt(t *testing.T) {
	for name, stream := range map[string]string{"lf": standardUpstream(), "crlf": strings.ReplaceAll(standardUpstream(), "\n", "\r\n")} {
		for _, size := range []int{1, 2, 3, 7, 64, 1 << 20} {
			body := serveStandard(t, func(c *gin.Context) {
				w := armStandard(t, c, time.Time{})
				c.Header("Content-Type", "text/event-stream")
				for rest := stream; rest != ""; {
					n := min(size, len(rest))
					m, err := c.Writer.WriteString(rest[:n])
					require.NoError(t, err)
					require.Equal(t, n, m)
					rest = rest[n:]
				}
				require.Equal(t, len(stream), c.Writer.Size(), "inside, the upstream's own bytes")
				require.False(t, w.failed)
			})
			t.Log(name, size)
			requireStandardUpstream(t, body)
		}
	}
}

func TestStandardOpening_KeepalivesUntilRealOutput(t *testing.T) {
	old := openAIStreamPreludeHeartbeat
	openAIStreamPreludeHeartbeat = 10 * time.Millisecond
	t.Cleanup(func() { openAIStreamPreludeHeartbeat = old })
	body := serveStandard(t, func(c *gin.Context) {
		w := armStandard(t, c, time.Time{})
		beats := func() int { w.mu.Lock(); defer w.mu.Unlock(); return w.heartbeats }
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.WriteString("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_a\"}}\n\n")
		n := beats()
		require.Eventually(t, func() bool { return beats() > n+1 }, time.Second, time.Millisecond, "a dropped opening is not output")
		_, _ = c.Writer.WriteString("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",")
		n = beats()
		require.Eventually(t, func() bool { return beats() > n }, time.Second, time.Millisecond, "not inside the held-back half")
		_, _ = c.Writer.WriteString("\"delta\":\"x\"}\n\n")
		n = beats()
		time.Sleep(40 * time.Millisecond)
		require.Equal(t, n, beats())
		// Another account took over: neither id nor numbers start again.
		_, _ = c.Writer.WriteString("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_b\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_b\",\"created_at\":1}}\n\n")
	})
	events := parseSSE(t, body)
	requireStandardStream(t, events)
	require.Equal(t, "response.completed", events[len(events)-1].Get("type").String())
	require.Contains(t, body, "event: response.heartbeat\ndata: {\"type\":\"response.heartbeat\",\"sequence_number\":3}\n\n")
}

func TestStandardOpening_Failures(t *testing.T) {
	outcome := ""
	last := func(handler func(c *gin.Context)) gjson.Result {
		events := parseSSE(t, serveStandard(t, func(c *gin.Context) {
			w := armStandard(t, c, time.Time{})
			t.Cleanup(func() { outcome = w.outcome })
			handler(c)
			w.finish()
			outcome = w.outcome
		}))
		requireStandardStream(t, events)
		e := events[len(events)-1]
		require.Equal(t, "response.failed", e.Get("type").String())
		require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, outcome)
		return e
	}
	e := last(func(c *gin.Context) {
		c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "upstream_error", "message": "boom"}})
		require.Equal(t, http.StatusBadGateway, c.Writer.Status())
	})
	require.Equal(t, "boom", e.Get("response.error.message").String())
	require.EqualValues(t, 3, e.Get("sequence_number").Int())
	e = last(func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		require.True(t, writeResponsesFailedSSE(c, "upstream_error", "", "late"))
	})
	require.Equal(t, "late", e.Get("response.error.message").String())
}

func TestStandardOpening_OddEvents(t *testing.T) {
	old := openAIStreamPreludeFrameMax
	openAIStreamPreludeFrameMax = 256
	t.Cleanup(func() { openAIStreamPreludeFrameMax = old })
	big := "event: response.big\ndata: {\"type\":\"response.big\",\"sequence_number\":3,\"x\":\"" + strings.Repeat("y", 1000) + "\"}\n\n"
	body := serveStandard(t, func(c *gin.Context) {
		armStandard(t, c, time.Time{})
		c.Header("Content-Type", "text/event-stream")
		for _, s := range []string{
			"event: a\ndata: {\"type\":\"a\",\ndata:  \"text\":\"l1\\nl2\",\nid: 4\ndata: \"n\":12345678901234567890}\n\n",
			"event: response.in_progress\ndata: {\"response\":{\"id\":\"resp_up\"}}\n\n", // typed by its event line
			big[:300], big[300:],
			"data: not json\n\n",
			"data: {\"type\":\"b\"}\n\n",
			"data: {\"type\":\"c\"}\n", // cut off
		} {
			_, _ = c.Writer.WriteString(s)
		}
	})
	require.Contains(t, body, "event: a\ndata: {\"type\":\"a\",\"text\":\"l1\\nl2\",\"n\":12345678901234567890,\"sequence_number\":3}\nid: 4\n\n")
	require.Contains(t, body, big, "nothing of it is lost")
	require.Contains(t, body, "data: not json\n\ndata: {\"type\":\"b\",\"sequence_number\":4}\n\ndata: {\"type\":\"c\",\"sequence_number\":5}\n")
	require.NotContains(t, body, "resp_up")
}

// A keepalive is one by its event line alone, whatever its data is: it goes out
// as the group's early event and is not taken for output.
func TestStandardOpening_KeepaliveWithOddData(t *testing.T) {
	old := openAIStreamPreludeHeartbeat
	openAIStreamPreludeHeartbeat = 10 * time.Millisecond
	t.Cleanup(func() { openAIStreamPreludeHeartbeat = old })
	for _, data := range []string{"data: ping\n", "data:\n", "data: null\n", "data: {}\n", "data: {\"type\":\"keepalive\"}\n", "",
		"data: null\ndata: ping\n", "data: {}\ndata: ping\ndata: pong\n", "data: 1\ndata: 2\n", "data: ping\ndata: null\n",
		"data: {}\ndata: {}\n", "data: {\"a\":1}\n: note\ndata: {\"b\":2}\n"} {
		for _, size := range []int{1, 7, 1 << 20} {
			frame := "event: keepalive\n" + data + "\n"
			body := serveStandard(t, func(c *gin.Context) {
				w := standardWriter(t, c)
				req := preludeTestRequest(false)
				req.standard = true
				w.arm(req, "response.custom", 1, time.Time{})
				c.Header("Content-Type", "text/event-stream")
				for rest := frame; rest != ""; {
					n := min(size, len(rest))
					_, err := c.Writer.WriteString(rest[:n])
					require.NoError(t, err)
					rest = rest[n:]
				}
				require.Equal(t, len(frame), c.Writer.Size())
				beats := func() int { w.mu.Lock(); defer w.mu.Unlock(); return w.heartbeats }
				w.mu.Lock()
				output := w.output
				w.mu.Unlock()
				require.False(t, output, "%q", data)
				n := beats()
				require.Eventually(t, func() bool { return beats() > n }, time.Second, time.Millisecond, "%q stopped the repeats", data)
				_, _ = c.Writer.WriteString("data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
			})
			require.NotContains(t, body, "keepalive", "%q", data)
			events := parseSSE(t, body)
			for i, e := range events {
				require.EqualValues(t, i, e.Get("sequence_number").Int(), body)
				if i > 1 && i < len(events)-1 {
					require.Equal(t, "response.custom", e.Get("type").String(), body)
				}
			}
			require.Equal(t, "response.completed", events[len(events)-1].Get("type").String())
		}
	}
}

func TestStandardOpening_KeepalivesBeforeTheMoment(t *testing.T) {
	keepalive := []string{"event: keepalive\n", "data: {}\n", "\n"} // typed by its event line only
	real := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_up\"}}\n\n"

	t.Run("real output first", func(t *testing.T) {
		body := serveStandard(t, func(c *gin.Context) {
			w := armStandard(t, c, time.Now().Add(time.Hour))
			c.Header("Content-Type", "text/event-stream")
			for _, s := range append([]string{": ping\n\n"}, keepalive...) {
				n, err := c.Writer.WriteString(s)
				require.NoError(t, err)
				require.Equal(t, len(s), n)
			}
			require.Equal(t, preludeArmed, preludeState(w))
			_, _ = c.Writer.WriteString("data: {\"type\":\"keepalive\"}\n\n" + real)
			require.Equal(t, preludeDormant, preludeState(w))
		})
		require.Equal(t, ": ping\n\n"+real, body, "the upstream's stream as it is, response.created first")
	})
	t.Run("the moment falls inside one", func(t *testing.T) {
		body := serveStandard(t, func(c *gin.Context) {
			w := armStandard(t, c, time.Now().Add(20*time.Millisecond))
			c.Header("Content-Type", "text/event-stream")
			_, _ = c.Writer.WriteString(keepalive[0])
			require.Eventually(t, func() bool { return preludeState(w) == preludeActive }, time.Second, time.Millisecond)
			_, _ = c.Writer.WriteString(keepalive[1])
			_, _ = c.Writer.WriteString(keepalive[2])
			require.False(t, w.output)
			_, _ = c.Writer.WriteString(real + "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_up\",\"created_at\":1}}\n\n")
		})
		events := parseSSE(t, body)
		requireStandardStream(t, events)
		require.Len(t, events, 4)
	})
	t.Run("an error keeps its status", func(t *testing.T) {
		r := preludeTestEngine("/v1/responses", func(c *gin.Context) {
			armStandard(t, c, time.Now().Add(time.Hour))
			c.JSON(http.StatusBadGateway, gin.H{"error": "x"})
		})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`)))
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Equal(t, `{"error":"x"}`, rec.Body.String())
	})
}

// The whole Responses handler, with a failover: the second account's stream
// goes on behind the opening.
func TestStandardOpening_FailoverThroughTheHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(astra403(), preludeUpstreamStream())
	h := newOpenAIResponsesFailoverTestHandler(t, upstream)
	c, rec := newAstraProFailoverContext(t, preludeStreamRequestBody)
	w := &openAIStreamPreludeWriter{ResponseWriter: c.Writer, c: c, router: &service.IntentRouterService{}, fwdSize: -1}
	c.Writer = w
	apiKey := c.MustGet("api_key").(*service.APIKey)
	w.arm(openAIStreamPreludeRequest{apiKey: apiKey, userID: 100, model: "gpt-6.1", standard: true}, "", *apiKey.GroupID, time.Time{})

	h.Responses(c)
	w.finish()

	_, accountIDs, _ := upstream.snapshot()
	require.ElementsMatch(t, []int64{1, 2}, accountIDs)
	events := parseSSE(t, rec.Body.String())
	require.Equal(t, "ok", events[3].Get("delta").String())
	last := events[len(events)-1]
	require.Equal(t, "response.completed", last.Get("type").String())
	require.Equal(t, events[0].Get("response.id").String(), last.Get("response.id").String())
	require.NotContains(t, rec.Body.String(), "resp_1")
}

func TestOpenAIResponsesStateless(t *testing.T) {
	require.True(t, openAIResponsesStateless([]byte(`{"input":"x","store":false}`), ""))
	require.True(t, openAIResponsesStateless([]byte(`{"previous_response_id":null,"store":false,"input":[]}`), ""))
	require.False(t, openAIResponsesStateless([]byte(`{"store":false}`), "resp_1"))
	for _, body := range []string{`{}`, `{"store":true}`, `{"store":null}`, `{"store":"false"}`, `{"store":0}`, `{"metadata":{"store":false}}`,
		`{"store":false,"store":true}`, `{"store":true,"store":false}`, `{"store":false,"store":false}`,
		`{"store":false,"previous_response_id":null,"previous_response_id":"resp_1"}`, `[]`, ``} {
		require.False(t, openAIResponsesStateless([]byte(body), ""), body)
	}
}

// An upstream that breaks off inside a keepalive event, then another account.
func TestStandardOpening_BrokenKeepaliveBeforeAnotherAccount(t *testing.T) {
	delta := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"kept\"}\n\n"
	for name, next := range map[string]string{"data only": delta, "with event": "event: response.output_text.delta\n" + delta} {
		for _, broken := range []string{"event: keepalive\n", "event: keepalive\ndata: {}\n", "data: {\"type\":\"keepalive\"}\n"} {
			for _, stage := range []string{"before", "between", "after"} {
				body := serveStandard(t, func(c *gin.Context) {
					at := time.Time{}
					switch stage {
					case "before":
						at = time.Now().Add(time.Hour)
					case "between":
						at = time.Now().Add(10 * time.Millisecond)
					}
					w := armStandard(t, c, at)
					c.Header("Content-Type", "text/event-stream")
					for _, line := range strings.SplitAfter(broken, "\n") {
						_, _ = c.Writer.WriteString(line)
					}
					if stage == "between" {
						require.Eventually(t, func() bool { return preludeState(w) == preludeActive }, time.Second, time.Millisecond)
					}
					_, _ = c.Writer.WriteString(next)
				})
				if stage == "before" {
					require.Equal(t, next, body, "%s %q", name, broken)
					continue
				}
				require.NotContains(t, body, "event: keepalive\nevent:")
				events := parseSSE(t, body)
				requireStandardStream(t, events)
				require.Len(t, events, 4, "%s %q %s", name, broken, stage)
				require.Equal(t, "kept", events[3].Get("delta").String())
			}
		}
	}
}

func TestStandardOpening_FillsMissingResponseFields(t *testing.T) {
	body := serveStandard(t, func(c *gin.Context) {
		armStandard(t, c, time.Time{})
		c.Header("Content-Type", "text/event-stream")
		for _, response := range []string{`{"status":"failed"}`, `{"id":"","created_at":null}`, `{"id":null}`} {
			_, _ = c.Writer.WriteString("data: {\"type\":\"response.failed\",\"response\":" + response + "}\n\n")
		}
	})
	events := parseSSE(t, body)
	requireStandardStream(t, events)
	require.Len(t, events, 6)
}

func TestStandardOpening_ManyDataLinesStayLinear(t *testing.T) {
	var frame strings.Builder
	frame.WriteString("data: {\"type\":\"x\",\"a\":[\n")
	for i := 0; i < 4000; i++ {
		frame.WriteString("data: \"" + strings.Repeat("y", 1000) + "\",\n")
	}
	frame.WriteString("data: 1]}\n\n")
	raw := []byte(frame.String())
	result := testing.Benchmark(func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s := &openAIStreamPreludeStandard{}
			out, _ := feedStandard(s, raw)
			require.Greater(b, len(out), 4_000_000)
		}
	})
	require.Less(t, result.AllocedBytesPerOp(), int64(20*len(raw)))
}

func TestStandardOpening_LongFirstLineIsJudgedOnce(t *testing.T) {
	raw := []byte("data: {\"type\":\"x\",\"b\":\"" + strings.Repeat("y", 1<<20) + "\",\"a\":[\n" + strings.Repeat("data: 1,\n", 4000) + "data: 1]}\n\n")
	start := time.Now()
	out, real := feedStandard(&openAIStreamPreludeStandard{}, raw)
	require.True(t, real)
	require.Greater(t, len(out), 1<<20)
	require.Less(t, time.Since(start), 2*time.Second)
}

const standardKeepaliveBytesKey = "openai_stream_keepalive_bytes" // the service's

// Dropped keepalives must not hide later output from the failover decision.
func TestStandardOpening_DroppedKeepalivesStayAccountedFor(t *testing.T) {
	for name, at := range map[string]time.Duration{"disarmed": time.Hour, "active": 30 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			serveStandard(t, func(c *gin.Context) {
				w := armStandard(t, c, time.Now().Add(at))
				c.Header("Content-Type", "text/event-stream")
				before := service.OpenAICompactKeepaliveAdjustedWrittenSize(c)
				kept := 0
				for i := 0; i < 5; i++ {
					for _, line := range []string{"event: keepalive\n", "data: {\"type\":\"keepalive\"}\n", "\n"} {
						n, _ := c.Writer.WriteString(line)
						kept += n
						c.Set(standardKeepaliveBytesKey, kept)
						require.Equal(t, before, service.OpenAICompactKeepaliveAdjustedWrittenSize(c))
					}
				}
				if name == "active" {
					require.Eventually(t, func() bool { return preludeState(w) == preludeActive }, time.Second, time.Millisecond)
					require.Equal(t, before, service.OpenAICompactKeepaliveAdjustedWrittenSize(c), "the opening is not output")
				}
				require.True(t, openAIForwardMayFailover(c, before, &service.UpstreamFailoverError{}))
				short := "data: {\"type\":\"x\"}\n\n"
				_, _ = c.Writer.WriteString(short)
				require.Equal(t, len(short), service.OpenAICompactKeepaliveAdjustedWrittenSize(c))
				require.False(t, openAIForwardMayFailover(c, before, &service.UpstreamFailoverError{}))
			})
		})
	}
}

// The service's own keepalive path: the first account sends keepalives and
// breaks off, the second one answers.
func TestStandardOpening_KeepalivesThenFailoverThroughTheHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	first := preludeUpstreamStream()
	first.Body = io.NopCloser(strings.NewReader(strings.Repeat("event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n", 5) + "event: keepalive\n"))
	upstream := newAstraProCapturedUpstream(first, preludeUpstreamStream())
	h := newOpenAIResponsesFailoverTestHandler(t, upstream)
	c, rec := newAstraProFailoverContext(t, preludeStreamRequestBody)
	w := &openAIStreamPreludeWriter{ResponseWriter: c.Writer, c: c, router: &service.IntentRouterService{}, fwdSize: -1}
	c.Writer = w
	apiKey := c.MustGet("api_key").(*service.APIKey)
	w.arm(openAIStreamPreludeRequest{apiKey: apiKey, userID: 100, model: "gpt-6.1", standard: true}, "", *apiKey.GroupID, time.Now().Add(time.Hour))

	h.Responses(c)
	w.finish()

	_, accountIDs, _ := upstream.snapshot()
	t.Log(accountIDs, c.GetInt(standardKeepaliveBytesKey), w.dropped, rec.Body.String())
	require.Positive(t, c.GetInt(standardKeepaliveBytesKey), "through the service's keepalive path")
	require.Equal(t, c.GetInt(standardKeepaliveBytesKey), w.dropped)
	require.Len(t, accountIDs, 2)
	require.True(t, strings.HasPrefix(rec.Body.String(), "event: response.created\n"), rec.Body.String())
	require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.completed\n"))
}

// Every way a keepalive can break off, before every way the next account can
// start, up to two breaks in a row, around every moment of the opening.
func TestStandardOpening_BrokenKeepalivesInEveryOrder(t *testing.T) {
	broken := []string{"", "event: keepalive\n", "event: keepalive\ndata: {}\n", "event: keepalive\ndata: {\"type\":\"keepalive\"}\n", "data: {\"type\":\"keepalive\"}\n"}
	starts := []string{"", ": ping\n\n", "event: keepalive\ndata: {}\n\n", "data: {\"type\":\"keepalive\"}\n\n"}
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"kept\"}\n\n"
	for _, a := range broken {
		for _, b := range broken {
			for _, start := range starts {
				pieces := []string{a, b, start, delta}
				for fireAfter := 0; fireAfter < len(pieces); fireAfter++ {
					s := &openAIStreamPreludeStandard{}
					var out []byte
					for i, piece := range pieces {
						if i == fireAfter {
							out = append(out, s.opening("gpt-6.1", "response.heartbeat")...)
						}
						for _, line := range strings.SplitAfter(piece, "\n") {
							if i < fireAfter {
								out = append(out, s.dropKeepalives([]byte(line))...)
								continue
							}
							got, real := feedStandard(s, []byte(line))
							require.Equal(t, piece == delta && len(got) > 0, real, "%q fired after %d", pieces, fireAfter)
							out = append(out, got...)
						}
					}
					name := fmt.Sprintf("%q fired after %d: %s", pieces, fireAfter, out)
					events := parseSSE(t, string(out))
					kept := 0
					for i, e := range events {
						require.EqualValues(t, i, e.Get("sequence_number").Int(), name)
						require.NotEqual(t, "keepalive", e.Get("type").String(), name)
						if e.Get("delta").String() == "kept" {
							kept++
						}
					}
					require.Equal(t, 1, kept, name)
					require.Equal(t, "response.created", events[0].Get("type").String(), name)
				}
			}
		}
	}
}

func feedStandard(s *openAIStreamPreludeStandard, p []byte) (out []byte, real bool) {
	real = s.feed(p, func(b []byte) { out = append(out, b...) })
	return out, real
}

// An event over the limit costs no more memory than the limit, however it is
// written, and the next event is numbered again.
func TestStandardOpening_HugeEventIsNotGathered(t *testing.T) {
	old := openAIStreamPreludeFrameMax
	openAIStreamPreludeFrameMax = 1 << 20
	t.Cleanup(func() { openAIStreamPreludeFrameMax = old })
	huge := []byte("event: x\ndata: {\"type\":\"x\",\"b\":\"" + strings.Repeat("y", 64<<20) + "\"}\n\n")
	for _, size := range []int{len(huge), 100_000} {
		s := &openAIStreamPreludeStandard{next: 3}
		sent := 0
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for i := 0; i < 3; i++ {
			for rest := huge; len(rest) > 0; {
				n := min(size, len(rest))
				s.feed(rest[:n], func(b []byte) { sent += len(b) })
				rest = rest[n:]
			}
		}
		runtime.ReadMemStats(&after)
		require.Equal(t, 3*len(huge), sent)
		require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(24<<20), size)
		out, _ := feedStandard(s, []byte("data: {\"type\":\"y\"}\n\n"))
		require.Equal(t, "data: {\"type\":\"y\",\"sequence_number\":3}\n\n", string(out))
	}
}

// A keepalive over the limit is answered with one early event, whatever way it
// is written, and is neither output nor in the way of the next event.
func TestStandardOpening_HugeKeepalive(t *testing.T) {
	old := openAIStreamPreludeFrameMax
	openAIStreamPreludeFrameMax = 256
	t.Cleanup(func() { openAIStreamPreludeFrameMax = old })
	pad := strings.Repeat("x", 300)
	const next = "data: {\"type\":\"y\"}\n\n"
	const want = "event: response.custom\ndata: {\"type\":\"response.custom\",\"sequence_number\":3}\n\n"
	const wantNext = "data: {\"type\":\"y\",\"sequence_number\":4}\n\n"
	for _, frame := range []string{
		"event: keepalive\ndata: " + pad + "\n\n",
		"event: keepalive\ndata: {}\ndata: " + pad + "\n\n",
		"event: keepalive\ndata: " + pad + "\ndata: more\n\n",
		"event: keepalive\ndata: " + strings.Repeat("x", 256-len("event: keepalive\ndata: \n")) + "\n\n",
		"data: {\"type\":\"keepalive\",\"pad\":\"" + pad + "\"}\n\n",
	} {
		for cut := 0; cut < len(frame); cut++ {
			s := &openAIStreamPreludeStandard{}
			s.opening("gpt-6.1", "response.custom")
			var out []byte
			for _, piece := range []string{frame[:cut], frame[cut:]} {
				got, real := feedStandard(s, []byte(piece))
				require.False(t, real, frame)
				out = append(out, got...)
			}
			require.Equal(t, want, string(out), "%q cut at %d", frame, cut)
			got, real := feedStandard(s, []byte(next))
			require.True(t, real)
			require.Equal(t, wantNext, string(got))
		}
	}
	// Broken off before a huge event of the next account: that one is kept.
	for _, broken := range []string{"event: keepalive\n", "event: keepalive\ndata: {}\n"} {
		huge := "data: {\"type\":\"z\",\"pad\":\"" + pad + "\"}\n\n"
		for cut := 0; cut <= len(broken)+len("data: {\"type\":\"z\""); cut++ {
			s := &openAIStreamPreludeStandard{}
			s.opening("gpt-6.1", "response.custom")
			all := broken + huge
			out, _ := feedStandard(s, []byte(all[:cut]))
			got, real := feedStandard(s, []byte(all[cut:]))
			require.True(t, real)
			require.Equal(t, huge, string(append(out, got...)), "%q cut at %d", broken, cut)
		}
	}
	// The huge one broke off, then the next account.
	for _, start := range []string{next, "event: y\n" + next, "data: {\"error\":{}}\n\n", "data: [DONE]\n\n"} {
		for _, broken := range []string{"event: keepalive\ndata: " + pad + "\n", "data: {\"type\":\"keepalive\",\"pad\":\"" + pad + "\"}\n"} {
			for cut := 0; cut < len(broken+start); cut++ {
				s := &openAIStreamPreludeStandard{}
				s.opening("gpt-6.1", "response.custom")
				out, a := feedStandard(s, []byte((broken + start)[:cut]))
				got, b := feedStandard(s, []byte((broken + start)[cut:]))
				require.True(t, a || b)
				plain := &openAIStreamPreludeStandard{}
				plain.opening("gpt-6.1", "response.custom")
				want, _ := feedStandard(plain, []byte(start))
				require.Equal(t, string(want), string(append(out, got...)), "%q cut at %d", start, cut)
			}
		}
	}
	// Begun before the opening, it was dropped already: no event for the rest.
	s := &openAIStreamPreludeStandard{}
	require.Empty(t, s.dropKeepalives([]byte("event: keepalive\n")))
	s.opening("gpt-6.1", "response.custom")
	got, real := feedStandard(s, []byte("data: "+pad+"\n\n"))
	require.False(t, real)
	require.Empty(t, string(got))
}
