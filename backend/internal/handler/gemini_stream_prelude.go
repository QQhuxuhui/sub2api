package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/firstbyte"
	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// The early first event of Gemini native streams (streamGenerateContent), the
// Gemini counterpart of openai_stream_prelude.go. It shares the group setting
// (IntentRouterService.OpenAIStreamPreludeDelay) and the records.
//
// The handler arms the writer once an account has been selected and its slot
// taken (geminiStreamPreludeBegin), pauses it between attempts
// (geminiStreamPreludePause), and the moment is a random point in the group's
// range after the request arrived. Before the moment:
//
//   - real output, an error status, or a finished [DONE] event disarms it for
//     good: the request then looks exactly as without the feature;
//   - once the upstream has answered (httptrace GotFirstResponseByte) it is
//     held until the forwarding code declares a status below 400 (or the next
//     upstream request starts), so an upstream error is never overtaken;
//   - it is never inserted in the middle of an SSE event.
//
// At the moment the network gets a 200 text/event-stream response and
// `data: {}`, which a sub2api downstream counts as the first token. From then
// on everything inside sees only what the handler and the forwarding code
// wrote (Status, Size, Written, Header leave the early event out), so failover
// and the ops logger decide as without it, and:
//
//   - an error response (status >= 400) is turned into one in-stream error event;
//   - a bare JSON body (first byte `{` or `[`) is buffered and turned into data events;
//   - anything else goes out byte for byte; a 502 error event is appended at the
//     end when no data came out, or the forwarding failed while the client is
//     still there.
//
// Only the ForwardNative path is covered: an attempt through ForwardGemini
// (antigravity OAuth) gives the early event up while it has not gone out.

const (
	geminiStreamPreludeWriterKey  = "gemini_stream_prelude_writer"
	geminiStreamPreludeErrorMax   = 1 << 20
	geminiStreamPreludeBufferMax  = 32 << 20
	geminiStreamPreludeLineMax    = 1 << 20
	geminiStreamPreludeModelsPath = "/v1beta/models/"
)

var geminiStreamPreludeEvent = []byte("data: {}\n\n")

// geminiStreamPreludeDelay is the group's scope and timing; tests replace it.
var geminiStreamPreludeDelay = func(router *service.IntentRouterService, ctx context.Context, groupID, userID, apiKeyID int64) (service.OpenAIStreamPreludePlan, bool) {
	return router.OpenAIStreamPreludePlanFor(ctx, groupID, userID, apiKeyID)
}

// GeminiStreamPreludeMiddleware installs the dormant writer for Gemini native
// streaming requests. It must be registered before the ops error logger so the
// logger sees the handler's own status and body.
func GeminiStreamPreludeMiddleware(router *service.IntentRouterService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if router == nil || c.Request == nil || c.Request.Method != http.MethodPost || !geminiStreamPreludePath(c.Request.URL.Path) {
			c.Next()
			return
		}
		// A request timed by Server-Timing has a writer that calls back into
		// Header() while it commits; the prelude writer's lock would deadlock.
		if servertiming.Active(c.Request.Context()) {
			c.Next()
			return
		}
		original := c.Writer
		w := &geminiStreamPreludeWriter{ResponseWriter: original, c: c, router: router, fwdSize: -1}
		c.Writer = w
		c.Set(geminiStreamPreludeWriterKey, w)
		defer func() {
			w.finish()
			c.Writer = original
		}()
		c.Next()
	}
}

// geminiStreamPreludePath reports whether the path is a native
// streamGenerateContent call ({model}:streamGenerateContent or
// {model}/streamGenerateContent).
func geminiStreamPreludePath(path string) bool {
	rest, ok := strings.CutPrefix(path, geminiStreamPreludeModelsPath)
	if !ok {
		return false
	}
	_, action, err := parseGeminiModelAction(rest)
	return err == nil && action == "streamGenerateContent"
}

// geminiStreamPreludeRequest is what the handler knows at an attempt.
type geminiStreamPreludeRequest struct {
	apiKey *service.APIKey
	userID int64
	model  string // as in the client's URL
	// eligible: a streaming request without an explicit cache binding, in a
	// gemini group.
	eligible bool
	// viaAntigravity: this attempt goes through ForwardGemini.
	viaAntigravity bool
	// bodyBytes is the request body's size, which pushes the moment back.
	bodyBytes int
}

func geminiStreamPreludeWriterOf(c *gin.Context) *geminiStreamPreludeWriter {
	if c == nil {
		return nil
	}
	value, ok := c.Get(geminiStreamPreludeWriterKey)
	if !ok {
		return nil
	}
	w, _ := value.(*geminiStreamPreludeWriter)
	return w
}

// geminiStreamPreludeBegin runs before each forwarding attempt, once the
// account's slot is held: it arms the writer the first time (when the request
// is in the group's scope) and resumes it afterwards.
func geminiStreamPreludeBegin(c *gin.Context, req geminiStreamPreludeRequest) {
	w := geminiStreamPreludeWriterOf(c)
	if w == nil || !req.eligible || req.apiKey == nil || req.apiKey.GroupID == nil {
		return
	}
	w.mu.Lock()
	state, given := w.state, w.given || w.done
	w.mu.Unlock()
	switch {
	case given:
		return
	case state == preludeArmed:
		w.resume(req.viaAntigravity)
		return
	case state != preludeDormant:
		return
	}
	if req.viaAntigravity {
		w.giveUp()
		return
	}
	ctx := c.Request.Context()
	groupID := *req.apiKey.GroupID
	plan, ok := geminiStreamPreludeDelay(w.router, ctx, groupID, req.userID, req.apiKey.ID)
	if !ok {
		w.giveUp()
		return
	}
	start := time.Now()
	if tracker := firstbyte.FromContext(ctx); tracker != nil {
		start = tracker.Start()
	}
	w.arm(req, groupID, start.Add(openAIStreamPreludeDelay(plan, req.bodyBytes, mrand.Float64(), mrand.NormFloat64())))
}

// geminiStreamPreludePause runs after each forwarding attempt, before the
// account's slot is released.
func geminiStreamPreludePause(c *gin.Context, result *service.ForwardResult, err error) {
	w := geminiStreamPreludeWriterOf(c)
	if w == nil {
		return
	}
	var failoverErr *service.UpstreamFailoverError
	final := !errors.As(err, &failoverErr)
	failed := err != nil || (result != nil && result.ClientDisconnect)
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.state {
	case preludeArmed:
		w.paused = true
	case preludeActive:
		if !final {
			return
		}
		if failed && w.c.Request.Context().Err() == nil {
			w.forwardFailed = true
		}
		w.deliverLocked()
	}
}

// geminiStreamPreludeDeliver runs when handleGeminiFailoverExhausted has
// written the final error: the client gets it without waiting for cleanup.
func geminiStreamPreludeDeliver(c *gin.Context) {
	w := geminiStreamPreludeWriterOf(c)
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeActive {
		w.deliverLocked()
	}
}

// geminiStreamPreludeTraceContext returns ctx with the hold hooks when the
// writer is armed: the early event waits while an upstream answer is being
// handled.
func geminiStreamPreludeTraceContext(c *gin.Context, ctx context.Context) context.Context {
	w := geminiStreamPreludeWriterOf(c)
	if w == nil {
		return ctx
	}
	w.mu.Lock()
	armed := w.state == preludeArmed
	w.mu.Unlock()
	if !armed {
		return ctx
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:              func(string) { w.traceRequestStart() },
		GotFirstResponseByte: w.traceResponse,
	})
}

type geminiStreamPreludeMode int

const (
	geminiPreludeUndecided geminiStreamPreludeMode = iota
	geminiPreludePass                              // a stream, passed on as it comes
	geminiPreludeBuffer                            // bare JSON, converted at delivery
	geminiPreludeError                             // an error response, converted at delivery
)

// geminiSSELines splits written bytes into lines (CR, LF and CRLF all end a
// line) across writes, and tracks whether the bytes end inside a line or an
// event. It only observes: bytes are forwarded as they are.
type geminiSSELines struct {
	line     []byte
	overflow bool // the open line passed geminiStreamPreludeLineMax; only its head is kept
	skipLF   bool // the last byte was CR: a following LF belongs to it
	midEvent bool // a field line was seen since the last empty line
}

func (s *geminiSSELines) lineOpen() bool { return len(s.line) > 0 || s.overflow }

// feed splits p and calls onLine for every complete line (without its end).
func (s *geminiSSELines) feed(p []byte, onLine func(line []byte, overflow bool)) {
	for len(p) > 0 {
		if s.skipLF {
			s.skipLF = false
			if p[0] == '\n' {
				p = p[1:]
				continue
			}
		}
		idx := bytes.IndexAny(p, "\r\n")
		if idx < 0 {
			s.appendLine(p)
			return
		}
		s.appendLine(p[:idx])
		if p[idx] == '\r' {
			s.skipLF = true
		}
		line, overflow := s.line, s.overflow
		s.line, s.overflow = s.line[:0], false
		switch {
		case len(line) == 0 && !overflow:
			s.midEvent = false
		case len(line) > 0 && line[0] == ':':
			// a comment changes nothing
		default:
			s.midEvent = true
		}
		onLine(line, overflow)
		p = p[idx+1:]
	}
}

func (s *geminiSSELines) appendLine(p []byte) {
	if len(p) == 0 {
		return
	}
	if room := geminiStreamPreludeLineMax - len(s.line); room > 0 {
		s.line = append(s.line, p[:min(room, len(p))]...)
		if len(p) > room {
			s.overflow = true
		}
		return
	}
	s.overflow = true
}

// geminiSSEDataPayload returns the trimmed value of a data line.
func geminiSSEDataPayload(line []byte) ([]byte, bool) {
	payload, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return nil, false
	}
	return bytes.TrimSpace(payload), true
}

// geminiSSELineIsReal reports whether a complete line carries upstream
// content: anything but an empty line, a comment, an event/id/retry field, or
// a data line whose value is empty or [DONE].
func geminiSSELineIsReal(line []byte, overflow bool) bool {
	if overflow {
		return len(line) == 0 || line[0] != ':'
	}
	if len(bytes.TrimSpace(line)) == 0 || line[0] == ':' {
		return false
	}
	if payload, ok := geminiSSEDataPayload(line); ok {
		return len(payload) > 0 && string(payload) != "[DONE]"
	}
	for _, field := range []string{"event:", "id:", "retry:"} {
		if bytes.HasPrefix(line, []byte(field)) {
			return false
		}
	}
	return true
}

// geminiPayloadIsError reports whether a data value is a JSON object with a
// top-level error (an object, as Google writes it, or a string, as the
// antigravity stream writes it).
func geminiPayloadIsError(payload []byte) bool {
	if len(payload) == 0 || payload[0] != '{' || !bytes.Contains(payload, []byte(`"error"`)) {
		return false
	}
	if !gjson.ValidBytes(payload) {
		return false // a cut-off error is not one the client can read
	}
	e := gjson.GetBytes(payload, "error")
	return e.Exists() && (e.IsObject() || e.Type == gjson.String)
}

// geminiPayloadStartsWithError reports whether a data value starts as an
// object whose first key is "error".
func geminiPayloadStartsWithError(payload []byte) bool {
	rest, ok := bytes.CutPrefix(bytes.TrimSpace(payload), []byte("{"))
	return ok && bytes.HasPrefix(bytes.TrimLeft(rest, " \t\r\n"), []byte(`"error"`))
}

func geminiIsWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type geminiStreamPreludeWriter struct {
	gin.ResponseWriter
	c      *gin.Context
	router *service.IntentRouterService

	mu     sync.Mutex
	state  openAIStreamPreludeState
	given  bool // the early event was given up for this request
	done   bool // finished: nothing more is written to the network
	req    geminiStreamPreludeRequest
	group  int64
	at     time.Time
	stop   chan struct{}
	closed bool // stop is closed
	// Captured when armed: the handler replaces c.Request later.
	tracker *firstbyte.Tracker
	reqDone <-chan struct{}

	// Armed.
	paused      bool // between attempts
	held        bool // an upstream answered and the forwarding code has not declared a status below 400
	firePending bool // the moment passed while the early event could not go out
	sawDone     bool // the current event has a [DONE] data line
	wroteAny    bool // the forwarding code wrote body bytes while armed
	leadingWS   bool // the first of them was whitespace

	lines geminiSSELines

	// header is the handler's view of the response headers from arming on
	// (see openAIStreamPreludeWriter.header).
	header http.Header

	// Active: what the handler and the forwarding code wrote, as they see it.
	status        int
	fwdSize       int
	mode          geminiStreamPreludeMode
	pre           []byte // whitespace (or a partial BOM) before the first byte that decides the mode
	bomChecked    bool
	buf           []byte // bare JSON
	bufOverflow   bool
	errBuf        []byte
	sawOutput     bool
	sawError      bool
	eventError    bool // the open event has an error data line
	terminal      bool // the gateway wrote an error event
	forwardFailed bool
	delivered     bool
	clientGone    bool

	preludeAt time.Time
	outputAt  time.Time
	writeErr  error
	outcome   string
}

// arm schedules the early event at the given moment (at once when it passed
// and nothing holds it).
func (w *geminiStreamPreludeWriter) arm(req geminiStreamPreludeRequest, groupID int64, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != preludeDormant || w.given || w.done || w.ResponseWriter.Size() > 0 || w.ResponseWriter.Status() >= http.StatusBadRequest {
		return
	}
	w.state = preludeArmed
	w.req = req
	w.group = groupID
	w.at = at
	w.header = w.ResponseWriter.Header().Clone()
	w.stop = make(chan struct{})
	w.tracker = firstbyte.FromContext(w.c.Request.Context())
	w.reqDone = w.c.Request.Context().Done()
	wait := time.Until(at)
	if wait <= 0 {
		w.firePending = true
		w.tryFireLocked()
		return
	}
	go w.timer(wait)
}

func (w *geminiStreamPreludeWriter) timer(wait time.Duration) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-w.stop:
		return
	case <-w.reqDone:
		return
	case <-t.C:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeArmed && !w.done {
		w.firePending = true
		w.tryFireLocked()
	}
}

// resume continues an armed writer for the next attempt.
func (w *geminiStreamPreludeWriter) resume(viaAntigravity bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != preludeArmed || w.done {
		return
	}
	if viaAntigravity {
		w.disarmLocked()
		return
	}
	w.paused = false
	w.held = false
	w.tryFireLocked()
}

// giveUp marks a dormant writer as never arming for this request.
func (w *geminiStreamPreludeWriter) giveUp() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeDormant {
		w.given = true
	}
}

func (w *geminiStreamPreludeWriter) traceRequestStart() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeArmed && !w.done {
		w.held = false
		w.tryFireLocked()
	}
}

func (w *geminiStreamPreludeWriter) traceResponse() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeArmed {
		w.held = true
	}
}

func (w *geminiStreamPreludeWriter) closeStopLocked() {
	if w.stop != nil && !w.closed {
		close(w.stop)
		w.closed = true
	}
}

// disarmLocked gives up the early event for good. Handler goroutine only (it
// reads header).
func (w *geminiStreamPreludeWriter) disarmLocked() {
	w.syncHeaderLocked()
	w.state = preludeDormant
	w.given = true
	w.closeStopLocked()
}

// syncHeaderLocked makes the network's headers the handler's view of them.
// Handler goroutine only.
func (w *geminiStreamPreludeWriter) syncHeaderLocked() {
	real := w.ResponseWriter.Header()
	for k := range real {
		delete(real, k)
	}
	for k, v := range w.header {
		real[k] = v
	}
}

// tryFireLocked sends the early event when it is due and nothing holds it.
// It may run on the timer's or the transport's goroutine, so it judges by the
// network's side only and never reads the handler's header map.
func (w *geminiStreamPreludeWriter) tryFireLocked() {
	if w.state != preludeArmed || w.done || w.paused || w.held || w.lines.midEvent || w.lines.lineOpen() || w.sawDone || w.leadingWS {
		return
	}
	if !w.firePending && time.Now().Before(w.at) {
		return
	}
	if w.c.Request.Context().Err() != nil {
		return
	}
	committed := w.ResponseWriter.Written()
	if w.ResponseWriter.Status() >= http.StatusBadRequest {
		return // the handler's error commits (and disarms) on its own
	}
	if ct := w.ResponseWriter.Header().Get("Content-Type"); committed && ct != "" && !strings.HasPrefix(ct, "text/event-stream") {
		return // not a stream after all
	}
	w.fwdSize = w.ResponseWriter.Size()
	if committed {
		w.status = w.ResponseWriter.Status()
	} else {
		header := w.ResponseWriter.Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-cache")
		header.Set("Connection", "keep-alive")
		header.Set("X-Accel-Buffering", "no")
		header.Del("Content-Length")
		w.ResponseWriter.WriteHeader(http.StatusOK)
	}
	w.state = preludeActive
	w.firePending = false
	w.closeStopLocked()
	w.emit(geminiStreamPreludeEvent)
	w.preludeAt = time.Now()
}

// emit writes gateway-made bytes to the network and flushes them.
func (w *geminiStreamPreludeWriter) emit(b []byte) {
	if w.writeErr != nil || len(b) == 0 {
		return
	}
	_, w.writeErr = w.ResponseWriter.Write(b)
	if w.writeErr == nil {
		w.ResponseWriter.Flush()
	}
}

// ---- gin.ResponseWriter, as seen from inside ----

func (w *geminiStreamPreludeWriter) Header() http.Header {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeDormant {
		return w.ResponseWriter.Header()
	}
	return w.header
}

func (w *geminiStreamPreludeWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.state {
	case preludeArmed:
		w.syncHeaderLocked()
		w.ResponseWriter.WriteHeader(code)
		if code >= http.StatusBadRequest {
			w.disarmLocked()
			return
		}
		w.held = false
		w.tryFireLocked()
	case preludeActive:
		if code > 0 && w.fwdSize < 0 {
			w.status = code
		}
	default:
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *geminiStreamPreludeWriter) WriteHeaderNow() {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.state {
	case preludeArmed:
		w.syncHeaderLocked()
		w.ResponseWriter.WriteHeaderNow()
		if w.ResponseWriter.Status() >= http.StatusBadRequest {
			w.disarmLocked()
			return
		}
		w.held = false
		w.tryFireLocked()
	case preludeActive:
		if w.fwdSize < 0 {
			w.fwdSize = 0
		}
	default:
		w.ResponseWriter.WriteHeaderNow()
	}
}

func (w *geminiStreamPreludeWriter) Status() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != preludeActive {
		return w.ResponseWriter.Status()
	}
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *geminiStreamPreludeWriter) Size() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != preludeActive {
		return w.ResponseWriter.Size()
	}
	return w.fwdSize
}

func (w *geminiStreamPreludeWriter) Written() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != preludeActive {
		return w.ResponseWriter.Written()
	}
	return w.fwdSize >= 0
}

// WriteString does not copy s: ForwardNative writes whole SSE lines, which
// can be tens of MiB for images. Nothing below keeps the bytes (the line
// tracker, pre and the buffers copy what they keep), and the underlying
// writers only read them.
func (w *geminiStreamPreludeWriter) WriteString(s string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == preludeDormant {
		return w.ResponseWriter.WriteString(s)
	}
	p := unsafe.Slice(unsafe.StringData(s), len(s))
	if w.state == preludeArmed {
		return w.writeArmedLocked(p)
	}
	return w.writeActiveLocked(p)
}

func (w *geminiStreamPreludeWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.state {
	case preludeArmed:
		w.syncHeaderLocked()
		w.ResponseWriter.Flush()
		if w.ResponseWriter.Status() < http.StatusBadRequest {
			w.held = false
			w.tryFireLocked()
		}
	case preludeActive:
		if w.mode == geminiPreludePass && !w.done && w.writeErr == nil {
			w.ResponseWriter.Flush()
		}
	default:
		w.ResponseWriter.Flush()
	}
}

func (w *geminiStreamPreludeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.state {
	case preludeDormant:
		return w.ResponseWriter.Write(p)
	case preludeArmed:
		return w.writeArmedLocked(p)
	}
	return w.writeActiveLocked(p)
}

func (w *geminiStreamPreludeWriter) writeArmedLocked(p []byte) (int, error) {
	w.syncHeaderLocked()
	if len(p) == 0 {
		return w.ResponseWriter.Write(p)
	}
	if w.ResponseWriter.Status() >= http.StatusBadRequest {
		w.disarmLocked()
		return w.ResponseWriter.Write(p)
	}
	if !w.wroteAny {
		w.wroteAny = true
		w.leadingWS = geminiIsWhitespace(p[0])
	}
	real := false
	w.lines.feed(p, func(line []byte, overflow bool) {
		if geminiSSELineIsReal(line, overflow) {
			real = true
			return
		}
		if payload, ok := geminiSSEDataPayload(line); ok && string(payload) == "[DONE]" {
			w.sawDone = true
		}
		if len(line) == 0 && !overflow && w.sawDone {
			real = true // a finished [DONE] event: the stream is over for the client
		}
	})
	// An open line that is not a comment is content too.
	if w.lines.lineOpen() && (w.lines.overflow || w.lines.line[0] != ':') {
		real = true
	}
	if real {
		w.disarmLocked()
		return w.ResponseWriter.Write(p)
	}
	n, err := w.ResponseWriter.Write(p)
	w.held = false
	w.tryFireLocked()
	return n, err
}

func (w *geminiStreamPreludeWriter) writeActiveLocked(p []byte) (int, error) {
	if w.done || w.delivered {
		return len(p), nil // the result is out; later bytes are dropped
	}
	if len(p) == 0 {
		return 0, nil
	}
	if w.fwdSize < 0 {
		w.fwdSize = 0
	}
	w.fwdSize += len(p)
	if w.mode == geminiPreludeUndecided && w.status >= http.StatusBadRequest {
		w.mode = geminiPreludeError
	}
	switch w.mode {
	case geminiPreludeError:
		if room := geminiStreamPreludeErrorMax - len(w.errBuf); room > 0 {
			w.errBuf = append(w.errBuf, p[:min(room, len(p))]...)
		}
		if len(w.errBuf) >= geminiStreamPreludeErrorMax || gjson.ValidBytes(w.errBuf) {
			w.deliverLocked()
		}
		return len(p), nil
	case geminiPreludeBuffer:
		w.appendBufferLocked(p)
		return len(p), nil
	case geminiPreludePass:
		w.passLocked(p)
	default:
		w.decideLocked(p)
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}

// decideLocked collects the body until its first non-whitespace byte, which
// picks the mode: `{` or `[` is a bare JSON body, anything else a stream.
func (w *geminiStreamPreludeWriter) decideLocked(p []byte) {
	if !w.bomChecked {
		// pre holds the BOM bytes matched so far (at most two).
		matched := len(w.pre)
		rest := utf8BOM[matched:]
		if len(p) < len(rest) && bytes.HasPrefix(rest, p) {
			w.pre = append(w.pre, p...)
			return
		}
		w.bomChecked = true
		if bytes.HasPrefix(p, rest) {
			w.pre = w.pre[:0]
			p = p[len(rest):]
		} else if matched > 0 {
			// Not a BOM after all: those bytes are content and come first.
			partial := w.pre
			w.pre = nil
			w.decideChunkLocked(partial)
			if w.mode != geminiPreludeUndecided {
				w.forwardDecidedLocked(p)
				return
			}
		}
	}
	w.decideChunkLocked(p)
}

// decideChunkLocked looks for the first non-whitespace byte in p. Until it
// comes, pre holds only whitespace; p itself is never copied to find it.
func (w *geminiStreamPreludeWriter) decideChunkLocked(p []byte) {
	idx := -1
	for i, b := range p {
		if !geminiIsWhitespace(b) {
			idx = i
			break
		}
	}
	if idx < 0 {
		if len(w.pre)+len(p) <= geminiStreamPreludeBufferMax {
			w.pre = append(w.pre, p...)
			return
		}
		// Too much whitespace to hold: pass it on as a stream, uncopied.
		w.mode = geminiPreludePass
		pre := w.pre
		w.pre = nil
		w.forwardDecidedLocked(pre)
		w.forwardDecidedLocked(p)
		return
	}
	if p[idx] == '{' || p[idx] == '[' {
		w.mode = geminiPreludeBuffer
	} else {
		w.mode = geminiPreludePass
	}
	pre := w.pre
	w.pre = nil
	w.forwardDecidedLocked(pre)
	w.forwardDecidedLocked(p)
}

func (w *geminiStreamPreludeWriter) forwardDecidedLocked(p []byte) {
	if len(p) == 0 {
		return
	}
	if w.mode == geminiPreludeBuffer {
		w.appendBufferLocked(p)
		return
	}
	w.passLocked(p)
}

func (w *geminiStreamPreludeWriter) appendBufferLocked(p []byte) {
	if w.bufOverflow {
		return
	}
	if len(w.buf)+len(p) > geminiStreamPreludeBufferMax {
		w.bufOverflow = true
		w.buf = nil
		return
	}
	w.buf = append(w.buf, p...)
}

// passLocked forwards stream bytes as they are and notes data and errors.
func (w *geminiStreamPreludeWriter) passLocked(p []byte) {
	w.lines.feed(p, w.observeLine)
	if w.writeErr == nil {
		_, w.writeErr = w.ResponseWriter.Write(p)
	}
}

func (w *geminiStreamPreludeWriter) observeLine(line []byte, overflow bool) {
	if overflow {
		// Only the head of the line is kept: an error is recognized by how
		// its object starts (`{"error"`), as it cannot be parsed whole.
		if payload, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			w.noteOutput()
			if geminiPayloadStartsWithError(payload) {
				w.eventError = true
			}
		}
		return
	}
	if len(line) == 0 {
		// The event is dispatched: an error in it reached the client.
		if w.eventError {
			w.sawError = true
			w.eventError = false
		}
		return
	}
	payload, ok := geminiSSEDataPayload(line)
	if !ok || len(payload) == 0 || string(payload) == "[DONE]" {
		return
	}
	w.noteOutput()
	if geminiPayloadIsError(payload) {
		w.eventError = true
	}
}

func (w *geminiStreamPreludeWriter) noteOutput() {
	if !w.sawOutput {
		w.sawOutput = true
		w.outputAt = time.Now()
	}
}

// deliverLocked puts out the final result once: the error event, the
// converted bare JSON, or the 502 a stream without data or with a failed read
// ends with.
func (w *geminiStreamPreludeWriter) deliverLocked() {
	if w.delivered || w.state != preludeActive {
		return
	}
	w.delivered = true
	if w.c.Request.Context().Err() != nil {
		w.clientGone = true
		return
	}
	switch {
	case w.mode == geminiPreludeError || w.status >= http.StatusBadRequest:
		status := w.status
		if status < http.StatusBadRequest {
			status = http.StatusBadGateway
		}
		w.emitErrorLocked(geminiStreamPreludeErrorEvent(w.errBuf, status))
	case w.mode == geminiPreludeBuffer:
		w.convertBufferLocked()
	default:
		if w.eventError {
			w.closeEventLocked() // dispatches the upstream error
		}
	}
	if !w.terminal && !w.sawError && !w.clientGone && (w.forwardFailed || !w.sawOutput) {
		w.emitErrorLocked(geminiStreamPreludeErrorEvent(nil, http.StatusBadGateway))
	}
	if w.writeErr == nil {
		w.ResponseWriter.Flush()
	}
	// A connection that fails on the last flush shows up only as a canceled
	// request.
	if w.writeErr != nil || w.c.Request.Context().Err() != nil {
		w.clientGone = true
	}
}

// emitErrorLocked writes an error event as an event of its own.
func (w *geminiStreamPreludeWriter) emitErrorLocked(event []byte) {
	w.closeEventLocked()
	w.emit(event)
	w.terminal = true
}

// closeEventLocked ends an open line and event on the network. A line just
// ended by CR takes the next LF as its own end, hence the loop.
func (w *geminiStreamPreludeWriter) closeEventLocked() {
	for i := 0; i < 3 && (w.lines.lineOpen() || w.lines.midEvent); i++ {
		w.emit([]byte("\n"))
		w.lines.feed([]byte("\n"), w.observeLine)
	}
}

// convertBufferLocked turns a bare JSON body into data events: one per array
// element, or one for an object. Anything else is a 502.
func (w *geminiStreamPreludeWriter) convertBufferLocked() {
	body := bytes.TrimSpace(w.buf)
	if w.bufOverflow || len(body) == 0 || !json.Valid(body) {
		w.emitErrorLocked(geminiStreamPreludeErrorEvent(nil, http.StatusBadGateway))
		return
	}
	// Elements are walked in place (no decoded copy of the array) and stop
	// once the client is gone.
	var compact bytes.Buffer
	emitElement := func(raw string) bool {
		compact.Reset()
		if err := json.Compact(&compact, []byte(raw)); err != nil || compact.Len() == 0 {
			return w.writeErr == nil
		}
		event := make([]byte, 0, compact.Len()+8)
		event = append(event, "data: "...)
		event = append(event, compact.Bytes()...)
		event = append(event, '\n', '\n')
		// Written without a flush each: deliverLocked flushes once at the end.
		if w.writeErr == nil {
			_, w.writeErr = w.ResponseWriter.Write(event)
		}
		if w.writeErr != nil || w.c.Request.Context().Err() != nil {
			w.clientGone = true
			return false
		}
		// A complete event of its own: judged whole, whatever its size.
		w.noteOutput()
		if geminiPayloadIsError(compact.Bytes()) {
			w.sawError = true
		}
		return true
	}
	parsed := gjson.ParseBytes(body)
	if !parsed.IsArray() {
		emitElement(parsed.Raw)
		return
	}
	parsed.ForEach(func(_, element gjson.Result) bool {
		return emitElement(element.Raw)
	})
}

// geminiStreamPreludeErrorEvent is the in-stream form of an error response:
// `data: {"error":{"code","message","status"}}`.
func geminiStreamPreludeErrorEvent(body []byte, status int) []byte {
	code := int(gjson.GetBytes(body, "error.code").Int())
	if code < 400 || code > 599 {
		code = status
	}
	googleStatus := strings.TrimSpace(gjson.GetBytes(body, "error.status").String())
	if googleStatus == "" {
		googleStatus = googleapi.HTTPStatusToGoogleStatus(code)
	}
	message := strings.TrimSpace(gjson.GetBytes(body, "error.message").String())
	if message == "" {
		if e := gjson.GetBytes(body, "error"); e.Type == gjson.String {
			message = strings.TrimSpace(e.String())
		}
	}
	if message == "" {
		message = strings.TrimSpace(gjson.GetBytes(body, "message").String())
	}
	if message == "" && len(body) > 0 && !gjson.ValidBytes(body) {
		message = strings.TrimSpace(strings.ToValidUTF8(string(body[:min(len(body), 500)]), ""))
	}
	if message == "" {
		message = "Upstream request failed"
	}
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{"code": code, "message": message, "status": googleStatus},
	})
	return append(append([]byte("data: "), payload...), '\n', '\n')
}

// finish runs when the handler has returned.
func (w *geminiStreamPreludeWriter) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return
	}
	switch w.state {
	case preludeArmed:
		w.disarmLocked()
		w.done = true
		return
	case preludeDormant:
		w.done = true
		return
	}
	w.closeStopLocked()
	w.deliverLocked()
	w.done = true

	_, markedStreamError := service.GetOpsStreamError(w.c)
	outcome := service.OpenAIStreamPreludeOutcomeOK
	switch {
	case w.clientGone || w.writeErr != nil:
		outcome = service.OpenAIStreamPreludeOutcomeClientGone
	case w.terminal || w.sawError || w.forwardFailed || markedStreamError:
		outcome = service.OpenAIStreamPreludeOutcomeFailed
	}
	w.outcome = outcome

	start := w.preludeAt
	if w.tracker != nil {
		start = w.tracker.Start()
	}
	rec := service.OpenAIStreamPreludeRecord{
		Time:      w.preludeAt,
		GroupID:   w.group,
		UserID:    w.req.userID,
		APIKeyID:  w.req.apiKey.ID,
		Endpoint:  w.c.Request.URL.Path,
		Model:     w.req.model,
		PreludeMs: w.preludeAt.Sub(start).Milliseconds(),
		Outcome:   outcome,
	}
	if w.sawOutput {
		ms := w.outputAt.Sub(start).Milliseconds()
		rec.OutputMs = &ms
	}
	w.router.RecordOpenAIStreamPrelude(rec)
}
