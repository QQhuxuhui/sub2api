package handler

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/firstbyte"
)

// The standard opening of a Responses stream. An early event that comes before
// response.created, or without a sequence_number, breaks clients that hold the
// stream to the protocol: openai-python's responses.stream() raises on it. With
// this option the gateway opens the stream itself — response.created and
// response.in_progress, then the early event — and fits the upstream's stream
// behind it: its own lifecycle openings are dropped, every event is numbered on
// from ours, and the response keeps the id and creation time it was opened
// with. Nothing else of an event is touched, except that a keepalive, the
// upstream's or ours, goes out as another early event: "keepalive" is not a
// Responses event type, and strict checkers of the stream reject it.
//
// The client therefore sees another response id than the upstream's, so the
// option is only used for responses that cannot be continued (store false).
// Everything inside the prelude writer still sees the upstream's id.

// openAIStreamPreludeFrameMax bounds the memory one event may take; a larger
// one goes through as it is. Tests lower it.
var openAIStreamPreludeFrameMax = 32 << 20

// openAIResponsesStateless reports whether the client said it will not continue
// the response by its id. The upstream may read a repeated field differently, so
// such a request does not qualify.
func openAIResponsesStateless(body []byte, previousResponseID string) bool {
	if previousResponseID != "" || len(body) == 0 {
		return false
	}
	stores, stateless := 0, true
	// Read-only view of the body: parsing does not keep it.
	gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body))).ForEach(func(key, value gjson.Result) bool {
		switch key.String() {
		case "store":
			stores++
			stateless = stateless && value.Type == gjson.False
		case "previous_response_id":
			stateless = stateless && value.String() == ""
		}
		return stateless
	})
	return stateless && stores == 1
}

// openAIStreamPreludeStandard is the state of one client stream. The writer's
// lock guards it.
type openAIStreamPreludeStandard struct {
	id         string
	early      string // the early event's type; keepalives go out as it too
	createdAt  int64
	next       int    // the next event's sequence_number
	upstreamID string // the last id an upstream gave the response

	frame     []byte // the event being received, without its closing blank line
	lineStart int    // where the current line starts in frame
	lineOpen  bool   // the current line has content
	keepalive bool   // frame is a keepalive event, kept as openAIStreamKeepalive*
	dropLine  bool   // the rest of the current line belongs to that keepalive
	skipping  bool   // the current event is a keepalive begun before the opening: drop it
	passing   bool   // passing the current event up to its blank line
}

func (s *openAIStreamPreludeStandard) take() int {
	n := s.next
	s.next++
	return n
}

func (s *openAIStreamPreludeStandard) event(eventType string) []byte {
	return []byte("event: " + eventType + "\ndata: {\"type\":\"" + eventType + "\",\"sequence_number\":" + strconv.Itoa(s.take()) + "}\n\n")
}

// opening is response.created, response.in_progress and the early event.
func (s *openAIStreamPreludeStandard) opening(model, event string) []byte {
	s.early = event
	s.id = "resp_" + openAIStreamPreludeRandomHex(25)
	s.createdAt = time.Now().Unix()
	if s.skipping {
		// Stands for the part already dropped, so that feed sees whose rest follows.
		s.frame = append(s.frame, openAIStreamKeepaliveHead...)
		s.lineStart, s.keepalive = len(s.frame), true
	}
	var out []byte
	for _, eventType := range []string{"response.created", "response.in_progress"} {
		payload, _ := json.Marshal(struct {
			Type           string `json:"type"`
			SequenceNumber int    `json:"sequence_number"`
			Response       any    `json:"response"`
		}{eventType, s.take(), struct {
			ID        string `json:"id"`
			Object    string `json:"object"`
			CreatedAt int64  `json:"created_at"`
			Status    string `json:"status"`
			Model     string `json:"model"`
			Output    []any  `json:"output"`
			Store     bool   `json:"store"`
		}{ID: s.id, Object: "response", CreatedAt: s.createdAt, Status: "in_progress", Model: model, Output: []any{}}})
		out = append(out, "event: "+eventType+"\ndata: "...)
		out = append(out, payload...)
		out = append(out, "\n\n"...)
	}
	return append(out, s.event(event)...)
}

// dropKeepalives takes the upstream's keepalive events (written line by line
// before its first output) out of what is written before the opening, which has
// to be the first event. Comments stay. From the first other line on, p is
// returned as it is.
func (s *openAIStreamPreludeStandard) dropKeepalives(p []byte) []byte {
	var out []byte
	for rest := p; len(rest) > 0; {
		line := rest
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			line = rest[:i+1]
		}
		content := bytes.TrimRight(line, "\r\n")
		if s.skipping && startsOpenAIStreamEvent(content) {
			s.skipping = false
		}
		switch {
		case s.skipping:
			if len(content) == 0 {
				s.skipping = false
			}
		case len(content) == 0 || content[0] == ':':
			out = append(out, line...)
		case firstbyte.IsSSEHeartbeatOnly(content):
			s.skipping = true
		default:
			return append(out, rest...)
		}
		rest = rest[len(line):]
	}
	return out
}

// What is kept of a keepalive event while it is received: that it is one, and
// whether it has data. So it needs no memory, whatever the upstream puts in it.
const (
	openAIStreamKeepaliveHead = "event: keepalive\n"
	openAIStreamKeepaliveData = "data: {}\n"
)

// openAIStreamPreludeSniffMax is how much of a line over the limit is read to
// tell what it is.
const openAIStreamPreludeSniffMax = 64 << 10

// startsOpenAIStreamEvent reports whether a line, or the beginning of one,
// cannot belong to the keepalive event before it. An upstream may break off
// inside a keepalive, which the service writes line by line; the next account's
// stream then follows without a blank line between them and must not be taken
// for its rest.
func startsOpenAIStreamEvent(line []byte) bool {
	if bytes.HasPrefix(line, []byte("event:")) {
		return true
	}
	value, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return false
	}
	value = bytes.TrimSpace(value)
	if !bytes.HasPrefix(value, []byte("{")) {
		return bytes.Equal(value, []byte("[DONE]"))
	}
	if eventType := gjson.GetBytes(value, "type").String(); eventType != "" {
		return eventType != "keepalive"
	}
	return gjson.GetBytes(value, "error").Exists()
}

// endLine judges the line just completed. A keepalive that broke off is
// forgotten when the line starts another event.
func (s *openAIStreamPreludeStandard) endLine() {
	line := s.frame[s.lineStart:]
	switch {
	case s.lineStart == 0:
		s.keepalive = firstbyte.IsSSEHeartbeatOnly(line)
	case s.keepalive && startsOpenAIStreamEvent(line):
		s.frame = s.frame[:copy(s.frame, line)]
		s.lineStart, s.skipping = 0, false
		line = s.frame
		s.keepalive = firstbyte.IsSSEHeartbeatOnly(line)
	}
	if s.keepalive {
		s.keepKeepalive(bytes.HasPrefix(line, []byte("data:")))
	}
	s.lineStart = len(s.frame)
}

// keepKeepalive reduces the frame, a keepalive, to what is kept of one.
func (s *openAIStreamPreludeStandard) keepKeepalive(data bool) {
	data = data || s.lineStart > len(openAIStreamKeepaliveHead)
	s.keepalive = true
	s.frame = append(s.frame[:0], openAIStreamKeepaliveHead...)
	if data {
		s.frame = append(s.frame, openAIStreamKeepaliveData...)
	}
	s.lineStart = len(s.frame)
}

// overLimitKeepalive reports whether the current line, which part takes over
// the limit, belongs to a keepalive.
func (s *openAIStreamPreludeStandard) overLimitKeepalive(part []byte) bool {
	line := s.frame[s.lineStart:]
	if len(line) < openAIStreamPreludeSniffMax {
		more := part[:min(len(part), openAIStreamPreludeSniffMax-len(line))]
		line = append(append(make([]byte, 0, len(line)+len(more)), line...), more...)
	} else {
		line = line[:openAIStreamPreludeSniffMax]
	}
	if s.keepalive {
		return !startsOpenAIStreamEvent(line)
	}
	value, isData := bytes.CutPrefix(line, []byte("data:"))
	return s.lineStart == 0 && isData && gjson.GetBytes(value, "type").String() == "keepalive"
}

// feed takes what the handler wrote and emits what the client gets for it:
// whole events only, so a repeated keepalive never lands inside one. real
// reports whether that includes anything but keepalives. What is emitted is only
// valid during the call. An event over the limit is emitted piece by piece
// without being gathered first.
func (s *openAIStreamPreludeStandard) feed(p []byte, emit func([]byte)) (real bool) {
	for len(p) > 0 {
		part, ended := p, false
		if i := bytes.IndexByte(p, '\n'); i >= 0 {
			part, ended = p[:i+1], true
		}
		p = p[len(part):]
		if len(bytes.TrimRight(part, "\r\n")) > 0 {
			s.lineOpen = true
		}
		frameEnd := ended && !s.lineOpen
		if ended {
			s.lineOpen = false
		}
		switch {
		case s.passing:
			emit(part)
			s.passing = !frameEnd
		case s.dropLine:
			s.dropLine = !ended
		case ended && len(s.frame) == 0 && part[0] == ':':
			emit(part) // a comment between events goes out at once
		case len(s.frame)+len(part) > openAIStreamPreludeFrameMax:
			slog.Warn("openai_stream_prelude.frame_too_large", "buffered", len(s.frame), "bytes", len(part))
			if s.overLimitKeepalive(part) {
				s.keepKeepalive(true)
				s.dropLine = !ended
				continue
			}
			rest := s.frame
			if s.keepalive { // one that broke off before this event
				rest = s.frame[s.lineStart:]
			}
			if len(rest) > 0 {
				emit(rest)
			}
			emit(part)
			real = true
			s.resetFrame()
			s.frame, s.passing = nil, !frameEnd
		default:
			s.frame = append(s.frame, part...)
			if ended && s.lineStart == 0 && s.frame[0] == ':' {
				emit(s.frame) // the same comment, written in pieces
				s.resetFrame()
				continue
			}
			if ended && !frameEnd {
				s.endLine()
			}
			if !frameEnd {
				continue
			}
			if !s.skipping {
				rewritten, isReal := s.rewrite(s.frame)
				if len(rewritten) > 0 {
					emit(rewritten)
				}
				real = real || isReal
			}
			s.resetFrame()
		}
	}
	return real
}

func (s *openAIStreamPreludeStandard) resetFrame() {
	s.frame = s.frame[:0]
	if cap(s.frame) > openAIStreamPreludeLineBufferMax {
		s.frame = nil
	}
	s.lineStart, s.skipping, s.keepalive = 0, false, false
}

// flush returns what is left of an event the stream ended in.
func (s *openAIStreamPreludeStandard) flush() (out []byte, real bool) {
	if len(s.frame) > s.lineStart {
		s.endLine()
	}
	if len(s.frame) == 0 || s.keepalive {
		return nil, false
	}
	out, real = s.rewrite(s.frame)
	s.frame = nil
	return out, real
}

// rewrite fits one event behind the opening: nil when the client already has
// it, the event as it is when it carries no JSON object.
func (s *openAIStreamPreludeStandard) rewrite(frame []byte) (out []byte, real bool) {
	var payload []byte
	eventType, dataLines := "", 0
	lines := bytes.SplitAfter(frame, []byte("\n"))
	for _, line := range lines {
		content := bytes.TrimRight(line, "\r\n")
		if value, ok := bytes.CutPrefix(content, []byte("event:")); ok {
			eventType = strings.TrimSpace(string(value))
		} else if value, ok := bytes.CutPrefix(content, []byte("data:")); ok {
			if dataLines++; dataLines == 1 {
				payload = bytes.TrimPrefix(value, []byte(" "))
				continue
			}
			if dataLines == 2 {
				payload = append(make([]byte, 0, len(frame)), payload...) // not in frame's memory
			}
			payload = append(append(payload, '\n'), bytes.TrimPrefix(value, []byte(" "))...)
		}
	}
	if dataLines == 0 {
		if eventType == "keepalive" {
			return nil, false // no event to a client without data
		}
		return frame, false
	}
	if trimmed := bytes.TrimSpace(payload); len(trimmed) == 0 || trimmed[0] != '{' || !gjson.ValidBytes(payload) {
		if eventType == "keepalive" {
			return s.event(s.early), false
		}
		return frame, true
	}
	if dataLines > 1 {
		var compact bytes.Buffer
		if json.Compact(&compact, payload) != nil {
			return frame, true
		}
		payload = compact.Bytes()
	}
	if t := strings.TrimSpace(gjson.GetBytes(payload, "type").String()); t != "" {
		eventType = t
	}
	response := gjson.GetBytes(payload, "response")
	upstreamID := response.Get("id").String()
	if upstreamID != "" {
		s.upstreamID = upstreamID
	}
	switch eventType {
	case "response.created", "response.in_progress", "response.queued":
		return nil, false
	case "keepalive":
		return s.event(s.early), false
	}

	var err error
	set := func(path string, value any) {
		if err == nil {
			payload, err = sjson.SetBytes(payload, path, value)
		}
	}
	if response.IsObject() {
		set("response.id", s.id)
		set("response.created_at", s.createdAt)
	}
	if id := gjson.GetBytes(payload, "response_id").String(); id != "" && id == s.upstreamID {
		set("response_id", s.id)
	}
	set("sequence_number", s.next)
	if err != nil {
		slog.Warn("openai_stream_prelude.rewrite_failed", "event", eventType, "error", err)
		return frame, true
	}
	s.next++

	out = make([]byte, 0, len(frame)+64)
	written := false
	for _, line := range lines {
		if !bytes.HasPrefix(line, []byte("data:")) {
			out = append(out, line...)
			continue
		}
		if written {
			continue
		}
		written = true
		out = append(out, "data: "...)
		out = append(out, payload...)
		out = append(out, line[len(bytes.TrimRight(line, "\r\n")):]...)
	}
	return out, true
}

// writeStandard passes the handler's output on through the rewriter.
func (w *openAIStreamPreludeWriter) writeStandard(p []byte) {
	w.standardOutput(w.std.feed(p, w.emitStandard))
}

// finishStandard passes on what is left of an event the stream ended in.
func (w *openAIStreamPreludeWriter) finishStandard() {
	out, real := w.std.flush()
	w.standardOutput(real)
	w.emitStandard(out)
}

func (w *openAIStreamPreludeWriter) standardOutput(real bool) {
	if real && !w.output {
		w.output = true
		w.outputAt = time.Now()
	}
}

func (w *openAIStreamPreludeWriter) emitStandard(out []byte) {
	if len(out) > 0 && w.writeErr == nil {
		_, w.writeErr = w.ResponseWriter.Write(out)
	}
}
