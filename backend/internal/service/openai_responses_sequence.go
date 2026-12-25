package service

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Some relays drop sequence_number from response.output_text.delta while every
// other event keeps it, so the numbers jump over the deltas (5, six deltas, 12).
// Strict Responses clients (grok-build) declare the field required and fail the
// whole turn. The dropped numbers are the ones right after the last number
// seen, so the gateway can put them back.

// responsesSequenceMax is the largest number a JavaScript client reads exactly.
const responsesSequenceMax = 1<<53 - 1

// responsesSequenceFiller restores the numbers of one upstream attempt. It
// follows the order the upstream sent, never changes a number that is there,
// and stops for good once a real number shows the upstream had not reserved
// numbers for its deltas.
type responsesSequenceFiller struct {
	last    int64
	known   bool // last can be counted on from
	stopped bool

	// filledTo is the highest number given out that no real number has passed
	// yet. It outlives a pause, so resuming still notices a conflict.
	filledTo int64
	pending  bool
}

// Observe learns from an event without changing it. It reports whether the
// event is a JSON object that lacks the number.
func (f *responsesSequenceFiller) Observe(payload []byte) (missing bool) {
	if f.stopped {
		return false
	}
	if trimmed := bytes.TrimSpace(payload); len(trimmed) == 0 || string(trimmed) == "[DONE]" {
		return false
	}
	// The payload itself is checked, not the trimmed copy: TrimSpace also
	// drops Unicode spaces that JSON does not allow, and sjson replaces what
	// it cannot read. json.Valid limits the nesting; gjson's check recurses
	// without a limit, and running out of stack would end the whole process.
	if !json.Valid(payload) || !gjson.ParseBytes(payload).IsObject() {
		// A cut-off frame may have used up a number nobody can read.
		f.known = false
		return false
	}
	value := gjson.GetBytes(payload, "sequence_number")
	if value.Type == gjson.Null {
		return true
	}
	n, err := strconv.ParseInt(value.Raw, 10, 64)
	if err != nil || n < 0 || n > responsesSequenceMax {
		f.known = false
		return false
	}
	if f.pending && n <= f.filledTo {
		f.stopped = true
	}
	f.last, f.known, f.pending = n, true, false
	return false
}

// Fill observes raw, the event as the upstream sent it, and for a text delta
// without a number adds the one after the last to payload, the event as
// rewritten so far. Rewrites can turn a broken frame into a valid object, so
// only raw is trusted for the state.
func (f *responsesSequenceFiller) Fill(raw, payload []byte, eventType string) ([]byte, bool) {
	if !f.Observe(raw) || eventType != "response.output_text.delta" || !f.known || f.last >= responsesSequenceMax {
		return payload, false
	}
	filled, err := sjson.SetBytes(payload, "sequence_number", f.last+1)
	if err != nil {
		return payload, false
	}
	f.last++
	f.filledTo, f.pending = f.last, true
	return filled, true
}
