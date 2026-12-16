package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const (
	geminiPreludeTestPath  = "/v1beta/models/gemini-x:streamGenerateContent"
	geminiPreludeTestChunk = `data: {"candidates":[{"content":{"parts":[{"text":"hi"}],"role":"model"}}]}` + "\n\n"
)

// geminiPreludeHarness drives the writer the way the handler does.
type geminiPreludeHarness struct {
	t *testing.T
	c *gin.Context
	w *geminiStreamPreludeWriter
}

func (h *geminiPreludeHarness) begin(viaAntigravity bool) {
	groupID := int64(1)
	geminiStreamPreludeBegin(h.c, geminiStreamPreludeRequest{
		apiKey: &service.APIKey{ID: 9, GroupID: &groupID}, userID: 7, model: "gemini-x",
		eligible: true, viaAntigravity: viaAntigravity,
	})
}

func (h *geminiPreludeHarness) pause(err error) {
	geminiStreamPreludePause(h.c, &service.ForwardResult{}, err)
}

func (h *geminiPreludeHarness) failover() {
	geminiStreamPreludePause(h.c, nil, &service.UpstreamFailoverError{StatusCode: http.StatusTooManyRequests})
}

func (h *geminiPreludeHarness) state() openAIStreamPreludeState {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	return h.w.state
}

// sse starts the forwarding code's stream the way ForwardNative does.
func (h *geminiPreludeHarness) sse() {
	h.c.Status(http.StatusOK)
	h.c.Header("Content-Type", "text/event-stream")
}

func (h *geminiPreludeHarness) write(s string) {
	_, _ = h.c.Writer.WriteString(s)
	h.c.Writer.Flush()
}

// serveGeminiPrelude runs handler behind the middleware with the given delay
// (from the request's arrival) and returns the response and the writer.
func serveGeminiPrelude(t *testing.T, delay time.Duration, ctx context.Context, handler func(h *geminiPreludeHarness)) (*httptest.ResponseRecorder, *geminiStreamPreludeWriter) {
	t.Helper()
	original := geminiStreamPreludeDelay
	geminiStreamPreludeDelay = func(*service.IntentRouterService, context.Context, int64, int64, int64) (service.OpenAIStreamPreludePlan, bool) {
		return service.OpenAIStreamPreludePlan{MinDelay: delay, MaxDelay: delay}, true
	}
	t.Cleanup(func() { geminiStreamPreludeDelay = original })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware2.ClientFirstByte())
	r.Use(GeminiStreamPreludeMiddleware(&service.IntentRouterService{}))
	var pw *geminiStreamPreludeWriter
	r.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
		pw = geminiStreamPreludeWriterOf(c)
		require.NotNil(t, pw)
		handler(&geminiPreludeHarness{t: t, c: c, w: pw})
	})
	if ctx == nil {
		ctx = context.Background()
	}
	req := httptest.NewRequest(http.MethodPost, geminiPreludeTestPath, strings.NewReader(`{}`)).WithContext(ctx)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec, pw
}

// geminiSSEEvents parses an SSE body (CR, LF or CRLF line ends) into the data
// value of each dispatched event.
func geminiSSEEvents(body string) []string {
	var events []string
	var data []string
	hasData := false
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"), "\n")
	// The last piece is either empty or a line without its end: never a line.
	lines = lines[:len(lines)-1]
	for _, line := range lines {
		if line == "" {
			if hasData {
				events = append(events, strings.Join(data, "\n"))
			}
			data, hasData = nil, false
			continue
		}
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(value, " "))
			hasData = true
		}
	}
	return events
}

func waitPast(d time.Duration) { time.Sleep(d + 40*time.Millisecond) }

func TestGeminiStreamPrelude_FiresThenPassesStream(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		waitPast(20 * time.Millisecond)
		require.Equal(t, preludeActive, h.state())
		// Hidden from the inside.
		require.False(t, h.c.Writer.Written())
		require.Equal(t, -1, h.c.Writer.Size())
		h.write(geminiPreludeTestChunk)
		h.pause(nil)
	})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "data: {}\n\n"+geminiPreludeTestChunk, rec.Body.String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, w.outcome)
}

func TestGeminiStreamPrelude_RealOutputFirstChangesNothing(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 50*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		h.write(geminiPreludeTestChunk)
		waitPast(50 * time.Millisecond)
		h.pause(nil)
	})
	require.Equal(t, geminiPreludeTestChunk, rec.Body.String())
	require.Empty(t, w.outcome)
}

func TestGeminiStreamPrelude_ErrorFirstKeepsStatus(t *testing.T) {
	rec, _ := serveGeminiPrelude(t, 50*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		googleError(h.c, http.StatusTooManyRequests, "busy")
		waitPast(50 * time.Millisecond)
	})
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "busy", gjson.Get(rec.Body.String(), "error.message").String())
}

func TestGeminiStreamPrelude_DoneEventFirstDisarms(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 30*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		h.write("data: [DONE]\n")
		waitPast(30 * time.Millisecond)
		require.Equal(t, preludeArmed, h.state(), "inside the event")
		h.write("\n")
		require.Equal(t, preludeDormant, h.state())
		h.pause(nil)
	})
	require.Equal(t, "data: [DONE]\n\n", rec.Body.String())
	require.Empty(t, w.outcome)
}

func TestGeminiStreamPrelude_CommentsDoNotDisarm(t *testing.T) {
	rec, _ := serveGeminiPrelude(t, 30*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		h.write(": ping\n")
		h.write("\n")
		h.write("data: \n\n")
		waitPast(30 * time.Millisecond)
		require.Equal(t, preludeActive, h.state())
		h.write(geminiPreludeTestChunk)
		h.pause(nil)
	})
	require.Equal(t, ": ping\n\ndata: \n\ndata: {}\n\n"+geminiPreludeTestChunk, rec.Body.String())
}

func TestGeminiStreamPrelude_LeadingWhitespaceGivesUp(t *testing.T) {
	rec, _ := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		h.write("\n")
		waitPast(20 * time.Millisecond)
		require.Equal(t, preludeArmed, h.state())
		h.write(geminiPreludeTestChunk)
		h.pause(nil)
	})
	require.Equal(t, "\n"+geminiPreludeTestChunk, rec.Body.String())
}

func TestGeminiStreamPrelude_NotInsideAnEvent(t *testing.T) {
	rec, _ := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		h.write("event: x\n")
		waitPast(20 * time.Millisecond)
		require.Equal(t, preludeArmed, h.state())
		h.write("\n")
		require.Equal(t, preludeActive, h.state())
		h.write(geminiPreludeTestChunk)
		h.pause(nil)
	})
	require.Equal(t, "event: x\n\ndata: {}\n\n"+geminiPreludeTestChunk, rec.Body.String())
	require.Equal(t, []string{"{}", strings.TrimSuffix(strings.TrimPrefix(geminiPreludeTestChunk, "data: "), "\n\n")}, geminiSSEEvents(rec.Body.String()))
}

func TestGeminiStreamPrelude_ErrorAfterPreludeBecomesEvent(t *testing.T) {
	cases := []struct {
		name, body, contentType string
		status                  int
		wantCode                int64
		wantMessage, wantStatus string
	}{
		{"google", `{"error":{"code":400,"message":"bad input","status":"INVALID_ARGUMENT"}}`, "application/json", 400, 400, "bad input", "INVALID_ARGUMENT"},
		{"string error", `{"error":"model busy"}`, "application/json", 503, 503, "model busy", "INTERNAL"},
		{"plain text", "upstream exploded", "text/plain", 500, 500, "upstream exploded", "INTERNAL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
				h.begin(false)
				waitPast(10 * time.Millisecond)
				require.Equal(t, preludeActive, h.state())
				h.c.Data(tc.status, tc.contentType, []byte(tc.body))
				require.Equal(t, tc.status, h.c.Writer.Status(), "the inside sees its own status")
				h.pause(errors.New("upstream error written"))
			})
			require.Equal(t, http.StatusOK, rec.Code)
			events := geminiSSEEvents(rec.Body.String())
			require.Len(t, events, 2)
			require.Equal(t, "{}", events[0])
			require.Equal(t, tc.wantCode, gjson.Get(events[1], "error.code").Int())
			require.Equal(t, tc.wantMessage, gjson.Get(events[1], "error.message").String())
			require.Equal(t, tc.wantStatus, gjson.Get(events[1], "error.status").String())
			require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, w.outcome)
		})
	}
}

func TestGeminiStreamPrelude_PausedMomentFiresOnResume(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.failover()
		waitPast(20 * time.Millisecond)
		require.Equal(t, preludeArmed, h.state())
		h.begin(false)
		require.Equal(t, preludeActive, h.state())
		h.sse()
		h.write(geminiPreludeTestChunk)
		h.pause(nil)
	})
	require.Equal(t, "data: {}\n\n"+geminiPreludeTestChunk, rec.Body.String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, w.outcome)
}

func TestGeminiStreamPrelude_PausedThenErrorKeepsStatus(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.failover()
		waitPast(20 * time.Millisecond)
		googleError(h.c, http.StatusTooManyRequests, "exhausted")
	})
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Empty(t, w.outcome)
}

func TestGeminiStreamPrelude_FinishedForwardThenSlowCleanupSendsNothing(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.pause(nil)
		waitPast(20 * time.Millisecond)
	})
	require.Zero(t, rec.Body.Len())
	require.Empty(t, w.outcome)
}

func TestGeminiStreamPrelude_HeldUntilStatusDeclared(t *testing.T) {
	t.Run("200 releases at once", func(t *testing.T) {
		rec, _ := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			h.w.traceResponse()
			waitPast(20 * time.Millisecond)
			require.Equal(t, preludeArmed, h.state())
			h.c.Status(http.StatusOK)
			require.Equal(t, preludeActive, h.state(), "no need to wait for the body")
			h.c.Header("Content-Type", "text/event-stream")
			h.write(geminiPreludeTestChunk)
			h.pause(nil)
		})
		require.Equal(t, "data: {}\n\n"+geminiPreludeTestChunk, rec.Body.String())
	})
	t.Run("error keeps its status", func(t *testing.T) {
		rec, _ := serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			h.w.traceResponse()
			waitPast(20 * time.Millisecond)
			googleError(h.c, http.StatusBadRequest, "bad")
		})
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
	t.Run("next request releases", func(t *testing.T) {
		_, _ = serveGeminiPrelude(t, 20*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			h.w.traceResponse()
			waitPast(20 * time.Millisecond)
			require.Equal(t, preludeArmed, h.state())
			h.w.traceRequestStart()
			require.Equal(t, preludeActive, h.state())
			h.sse()
			h.write(geminiPreludeTestChunk)
			h.pause(nil)
		})
	})
}

func TestGeminiStreamPrelude_BareJSONBecomesEvents(t *testing.T) {
	run := func(t *testing.T, parts ...string) []string {
		rec, _ := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			waitPast(10 * time.Millisecond)
			h.c.Status(http.StatusOK)
			h.c.Header("Content-Type", "application/json")
			for _, part := range parts {
				h.write(part)
			}
			h.pause(nil)
		})
		events := geminiSSEEvents(rec.Body.String())
		require.Equal(t, "{}", events[0])
		return events[1:]
	}
	t.Run("array", func(t *testing.T) {
		events := run(t, "\xEF\xBB\xBF[{\"candidates\": [1]},\n", "{\"usageMetadata\": {\"totalTokenCount\": 3}}]\n")
		require.Equal(t, []string{`{"candidates":[1]}`, `{"usageMetadata":{"totalTokenCount":3}}`}, events)
	})
	t.Run("object", func(t *testing.T) {
		require.Equal(t, []string{`{"candidates":[2]}`}, run(t, "  {\"candidates\":", " [2]}"))
	})
	t.Run("error object", func(t *testing.T) {
		events := run(t, `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`)
		require.Len(t, events, 1)
		require.Equal(t, "quota", gjson.Get(events[0], "error.message").String())
	})
	t.Run("invalid", func(t *testing.T) {
		events := run(t, "{abc")
		require.Len(t, events, 1)
		require.Equal(t, int64(502), gjson.Get(events[0], "error.code").Int())
	})
	t.Run("empty array", func(t *testing.T) {
		events := run(t, "[]")
		require.Len(t, events, 1)
		require.Equal(t, int64(502), gjson.Get(events[0], "error.code").Int())
	})
}

func TestGeminiStreamPrelude_EndOfStream(t *testing.T) {
	run := func(t *testing.T, err error, parts ...string) (string, string) {
		rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			h.sse()
			waitPast(10 * time.Millisecond)
			for _, part := range parts {
				h.write(part)
			}
			h.pause(err)
		})
		return rec.Body.String(), w.outcome
	}
	errorEvent := func(t *testing.T, event string) {
		t.Helper()
		require.Equal(t, int64(502), gjson.Get(event, "error.code").Int())
	}
	t.Run("nothing", func(t *testing.T) {
		body, outcome := run(t, nil)
		events := geminiSSEEvents(body)
		require.Len(t, events, 2)
		errorEvent(t, events[1])
		require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, outcome)
	})
	t.Run("only keepalives", func(t *testing.T) {
		body, _ := run(t, nil, ": ping\n\n", "data: \n\n")
		events := geminiSSEEvents(body)
		require.Len(t, events, 3)
		errorEvent(t, events[2])
	})
	t.Run("output then normal end", func(t *testing.T) {
		body, outcome := run(t, nil, geminiPreludeTestChunk)
		require.Equal(t, "data: {}\n\n"+geminiPreludeTestChunk, body)
		require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, outcome)
	})
	t.Run("output then read failure", func(t *testing.T) {
		body, outcome := run(t, errors.New("unexpected EOF"), geminiPreludeTestChunk)
		events := geminiSSEEvents(body)
		require.Len(t, events, 3)
		errorEvent(t, events[2])
		require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, outcome)
	})
	t.Run("upstream error event then failure", func(t *testing.T) {
		body, outcome := run(t, errors.New("x"), "event: error\ndata: {\"error\":\"boom\"}\n\n")
		require.Equal(t, "data: {}\n\nevent: error\ndata: {\"error\":\"boom\"}\n\n", body)
		require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, outcome)
	})
	t.Run("half a line then failure", func(t *testing.T) {
		body, _ := run(t, errors.New("x"), geminiPreludeTestChunk, `data: {"cand`)
		events := geminiSSEEvents(body)
		require.Len(t, events, 4)
		errorEvent(t, events[3])
	})
	t.Run("line ended by CR then failure", func(t *testing.T) {
		body, _ := run(t, errors.New("x"), "data: {\"a\":1}\r")
		events := geminiSSEEvents(body)
		require.Equal(t, []string{"{}", `{"a":1}`}, events[:2])
		require.Len(t, events, 3)
		errorEvent(t, events[2])
	})
}

func TestGeminiStreamPrelude_ClientGoneWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, ctx, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		waitPast(10 * time.Millisecond)
		cancel()
		h.pause(errors.New("canceled"))
	})
	require.Equal(t, "data: {}\n\n", rec.Body.String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeClientGone, w.outcome)
}

func TestGeminiStreamPrelude_ForwardGemini(t *testing.T) {
	t.Run("before the moment gives up", func(t *testing.T) {
		rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			h.failover()
			h.begin(true)
			waitPast(10 * time.Millisecond)
			h.begin(false)
			require.Equal(t, preludeDormant, h.state())
			h.sse()
			h.write(geminiPreludeTestChunk)
		})
		require.Equal(t, geminiPreludeTestChunk, rec.Body.String())
		require.Empty(t, w.outcome)
	})
	t.Run("first attempt never arms", func(t *testing.T) {
		_, _ = serveGeminiPrelude(t, 0, nil, func(h *geminiPreludeHarness) {
			h.begin(true)
			h.begin(false)
			require.Equal(t, preludeDormant, h.state())
		})
	})
	t.Run("after the prelude passes through", func(t *testing.T) {
		rec, _ := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			waitPast(10 * time.Millisecond)
			h.failover()
			h.begin(true)
			require.Equal(t, preludeActive, h.state())
			h.sse()
			h.write("data: \n")
			h.write(geminiPreludeTestChunk)
			h.pause(nil)
		})
		require.Equal(t, "data: {}\n\ndata: \n"+geminiPreludeTestChunk, rec.Body.String())
	})
}

func TestGeminiStreamPrelude_ScopeAndEligibility(t *testing.T) {
	original := geminiStreamPreludeDelay
	t.Cleanup(func() { geminiStreamPreludeDelay = original })
	_, _ = serveGeminiPrelude(t, 0, nil, func(h *geminiPreludeHarness) {
		groupID := int64(1)
		geminiStreamPreludeBegin(h.c, geminiStreamPreludeRequest{apiKey: &service.APIKey{ID: 9, GroupID: &groupID}})
		require.Equal(t, preludeDormant, h.state())
		require.False(t, h.w.given, "not eligible leaves it untouched")
		geminiStreamPreludeDelay = func(*service.IntentRouterService, context.Context, int64, int64, int64) (service.OpenAIStreamPreludePlan, bool) {
			return service.OpenAIStreamPreludePlan{}, false
		}
		h.begin(false)
		require.True(t, h.w.given)
	})
}

func TestGeminiStreamPreludePath(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1beta/models/gemini-x:streamGenerateContent":      true,
		"/v1beta/models/gemini-x/streamGenerateContent":      true,
		"/v1beta/models/gemini-x:generateContent":            false,
		"/v1beta/models/gemini-x:countTokens":                false,
		"/v1beta/cachedContents":                             false,
		"/antigravity/v1beta/models/x:streamGenerateContent": false,
	} {
		require.Equal(t, want, geminiStreamPreludePath(path), path)
	}
}

func TestGeminiStreamPrelude_MiddlewareSkips(t *testing.T) {
	gin.SetMode(gin.TestMode)
	serve := func(method string, ctx context.Context) bool {
		r := gin.New()
		r.Use(GeminiStreamPreludeMiddleware(&service.IntentRouterService{}))
		installed := false
		r.Handle(method, "/v1beta/models/*modelAction", func(c *gin.Context) {
			installed = geminiStreamPreludeWriterOf(c) != nil
		})
		req := httptest.NewRequest(method, geminiPreludeTestPath, nil).WithContext(ctx)
		r.ServeHTTP(httptest.NewRecorder(), req)
		return installed
	}
	require.True(t, serve(http.MethodPost, context.Background()))
	require.False(t, serve(http.MethodGet, context.Background()))
	timed := servertiming.WithCollector(context.Background(), servertiming.New(time.Now()))
	require.False(t, serve(http.MethodPost, timed), "Server-Timing requests keep their writer")
}

func TestGeminiStreamPrelude_LeadingBlankLinesScannedOnce(t *testing.T) {
	start := time.Now()
	rec, _ := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		waitPast(10 * time.Millisecond)
		h.c.Status(http.StatusOK)
		h.c.Header("Content-Type", "application/json")
		for i := 0; i < 200000; i++ {
			h.write("\n")
		}
		h.write(`{"candidates":[3]}`)
		h.pause(nil)
	})
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, []string{"{}", `{"candidates":[3]}`}, geminiSSEEvents(rec.Body.String()))
}

func TestGeminiStreamPrelude_LargeArrayStreamsElements(t *testing.T) {
	array := "[" + strings.Repeat("{},", 99999) + "{}]"
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		waitPast(10 * time.Millisecond)
		h.c.Status(http.StatusOK)
		h.c.Header("Content-Type", "application/json")
		h.write(array)
		h.pause(nil)
	})
	require.Len(t, geminiSSEEvents(rec.Body.String()), 100001)
	require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, w.outcome)
}

func TestGeminiStreamPrelude_UnterminatedErrorEventIsDispatched(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		waitPast(10 * time.Millisecond)
		h.write("data: {\"error\":\"busy\"}\n")
		h.pause(errors.New("unexpected EOF"))
	})
	events := geminiSSEEvents(rec.Body.String())
	require.Equal(t, []string{"{}", `{"error":"busy"}`}, events)
	require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, w.outcome)
}

func TestGeminiStreamPrelude_ClientGoneDuringConversion(t *testing.T) {
	_, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		waitPast(10 * time.Millisecond)
		h.w.mu.Lock()
		h.w.writeErr = errors.New("broken pipe")
		h.w.mu.Unlock()
		h.c.Status(http.StatusOK)
		h.write(`[{"candidates":[1]},{"candidates":[2]}]`)
		h.pause(nil)
	})
	require.Equal(t, service.OpenAIStreamPreludeOutcomeClientGone, w.outcome)
	require.False(t, w.sawOutput)
}

func TestGeminiStreamPrelude_ModeDecisionAcrossBOMAndWhitespace(t *testing.T) {
	run := func(t *testing.T, parts ...string) string {
		rec, _ := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
			h.begin(false)
			h.sse()
			waitPast(10 * time.Millisecond)
			for _, part := range parts {
				h.write(part)
			}
			h.pause(nil)
		})
		return strings.TrimPrefix(rec.Body.String(), "data: {}\n\n")
	}
	// A BOM split across writes is dropped; the stream passes byte for byte.
	require.Equal(t, "\n"+geminiPreludeTestChunk, run(t, "\xEF", "\xBB", "\xBF\n", geminiPreludeTestChunk))
	// Bytes that only start like a BOM are content.
	require.True(t, strings.HasPrefix(run(t, "\xEF", "x\n\n"), "\xEFx\n\n"))
	// Whitespace before an SSE line is passed on in order.
	require.Equal(t, "\n\n"+geminiPreludeTestChunk, run(t, "\n", "\n", geminiPreludeTestChunk))
}

func TestGeminiStreamPrelude_CutOffErrorStillGets502(t *testing.T) {
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		waitPast(10 * time.Millisecond)
		h.write("data: {\"error\":\"busy\",\n")
		h.pause(errors.New("unexpected EOF"))
	})
	events := geminiSSEEvents(rec.Body.String())
	require.Len(t, events, 3)
	require.Equal(t, int64(502), gjson.Get(events[2], "error.code").Int())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, w.outcome)
}

func TestGeminiStreamPrelude_LargeBareJSONErrorIsFailed(t *testing.T) {
	big := `{"error":{"code":500,"message":"` + strings.Repeat("x", 2<<20) + `"}}`
	_, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		waitPast(10 * time.Millisecond)
		h.c.Status(http.StatusOK)
		h.write(big)
		h.pause(nil)
	})
	require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, w.outcome)
}

// cancelOnWriteWriter cancels the request at the first write after the early
// event: the client goes away while converted events are being written.
type cancelOnWriteWriter struct {
	gin.ResponseWriter
	cancel context.CancelFunc
	writes int
}

func (w *cancelOnWriteWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.writes++
	if w.writes == 2 {
		w.cancel()
	}
	return n, err
}

func TestGeminiStreamPrelude_CancelDuringConversion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, ctx, func(h *geminiPreludeHarness) {
		h.w.mu.Lock()
		h.w.ResponseWriter = &cancelOnWriteWriter{ResponseWriter: h.w.ResponseWriter, cancel: cancel}
		h.w.mu.Unlock()
		h.begin(false)
		waitPast(10 * time.Millisecond)
		h.c.Status(http.StatusOK)
		h.write(`[{"candidates":[1]},{"candidates":[2]}]`)
		h.pause(nil)
	})
	require.Equal(t, service.OpenAIStreamPreludeOutcomeClientGone, w.outcome)
	require.NotContains(t, rec.Body.String(), `"candidates":[2]`)
}

func TestGeminiStreamPrelude_LargeCompleteErrorEventNoExtra502(t *testing.T) {
	big := `data: {"error":{"code":429,"message":"quota","details":"` + strings.Repeat("x", 2<<20) + `"}}` + "\n\n"
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		waitPast(10 * time.Millisecond)
		h.write(big)
		h.pause(errors.New("unexpected EOF"))
	})
	events := geminiSSEEvents(rec.Body.String())
	require.Len(t, events, 2)
	require.Equal(t, "quota", gjson.Get(events[1], "error.message").String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeFailed, w.outcome)
}

// cancelOnFlushWriter cancels the request at the given flush.
type cancelOnFlushWriter struct {
	gin.ResponseWriter
	cancel  context.CancelFunc
	at      int
	flushes int
}

func (w *cancelOnFlushWriter) Flush() {
	w.ResponseWriter.Flush()
	w.flushes++
	if w.flushes == w.at {
		w.cancel()
	}
}

func TestGeminiStreamPrelude_CancelOnFinalFlush(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, w := serveGeminiPrelude(t, 10*time.Millisecond, ctx, func(h *geminiPreludeHarness) {
		h.w.mu.Lock()
		h.w.ResponseWriter = &cancelOnFlushWriter{ResponseWriter: h.w.ResponseWriter, cancel: cancel, at: 2}
		h.w.mu.Unlock()
		h.begin(false)
		waitPast(10 * time.Millisecond)
		h.c.Status(http.StatusOK)
		_, _ = h.c.Writer.WriteString(`{"candidates":[1]}`)
		h.pause(nil)
	})
	require.Equal(t, service.OpenAIStreamPreludeOutcomeClientGone, w.outcome)
}

func TestGeminiStreamPrelude_HugeWhitespacePassesThrough(t *testing.T) {
	blank := strings.Repeat(" ", geminiStreamPreludeBufferMax+1) + "\n"
	rec, w := serveGeminiPrelude(t, 10*time.Millisecond, nil, func(h *geminiPreludeHarness) {
		h.begin(false)
		h.sse()
		waitPast(10 * time.Millisecond)
		h.write(blank)
		h.write("\n" + geminiPreludeTestChunk)
		h.pause(nil)
	})
	require.Equal(t, "data: {}\n\n"+blank+"\n"+geminiPreludeTestChunk, rec.Body.String())
	require.Equal(t, service.OpenAIStreamPreludeOutcomeOK, w.outcome)
}
