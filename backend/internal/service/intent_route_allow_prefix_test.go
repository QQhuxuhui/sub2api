//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// ---- fakes ----

type fakeIntentPGError string

func (e fakeIntentPGError) Error() string    { return "pg " + string(e) }
func (e fakeIntentPGError) SQLState() string { return string(e) }

type memoryIntentAllowStore struct {
	mu      sync.Mutex
	items   []IntentRouteAllowPrefix
	nextID  int64
	listErr error
	// listGate, when set, holds the next list call after it has read the rows.
	listGate    chan struct{}
	listEntered chan struct{}
	hits        map[int64]int64
	// addHook decides one addHits call; nil applies it.
	addHook func(ctx context.Context, id, delta int64, apply func()) error
}

func newMemoryIntentAllowStore() *memoryIntentAllowStore {
	return &memoryIntentAllowStore{hits: map[int64]int64{}}
}

func (m *memoryIntentAllowStore) list(context.Context) ([]IntentRouteAllowPrefix, error) {
	m.mu.Lock()
	if m.listErr != nil {
		err := m.listErr
		m.mu.Unlock()
		return nil, err
	}
	out := make([]IntentRouteAllowPrefix, len(m.items))
	for i := range m.items {
		out[len(m.items)-1-i] = m.items[i]
	}
	gate, entered := m.listGate, m.listEntered
	m.listGate, m.listEntered = nil, nil
	m.mu.Unlock()
	if gate != nil {
		close(entered)
		<-gate
	}
	return out, nil
}

func (m *memoryIntentAllowStore) create(_ context.Context, prefix, normalized string, limit int) (*IntentRouteAllowPrefix, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, item := range m.items {
		if item.NormalizedPrefix == normalized {
			return nil, errIntentAllowPrefixDuplicate
		}
	}
	if len(m.items) >= limit {
		return nil, errIntentAllowPrefixLimit
	}
	m.nextID++
	item := IntentRouteAllowPrefix{ID: m.nextID, Prefix: prefix, NormalizedPrefix: normalized, Enabled: true}
	m.items = append(m.items, item)
	return &item, nil
}

func (m *memoryIntentAllowStore) setEnabled(_ context.Context, id int64, enabled bool) (*IntentRouteAllowPrefix, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].ID == id {
			m.items[i].Enabled = enabled
			item := m.items[i]
			return &item, nil
		}
	}
	return nil, errIntentAllowPrefixNotFound
}

func (m *memoryIntentAllowStore) remove(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].ID == id {
			m.items = append(m.items[:i], m.items[i+1:]...)
			return nil
		}
	}
	return errIntentAllowPrefixNotFound
}

func (m *memoryIntentAllowStore) addHits(ctx context.Context, id, delta int64) error {
	apply := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		for i := range m.items {
			if m.items[i].ID == id {
				m.items[i].HitCount += delta
				m.hits[id] += delta
			}
		}
	}
	m.mu.Lock()
	hook := m.addHook
	m.mu.Unlock()
	if hook != nil {
		return hook(ctx, id, delta, apply)
	}
	apply()
	return nil
}

func (m *memoryIntentAllowStore) hitCount(id int64) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hits[id]
}

func (w *intentAllowWorker) pendingOf(id int64) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pending[id]
}

const (
	allowCreate = "Be concise; no restatement of the task. Create one genuinely hard English ERQA 4-choice visual question"
	allowSolve  = "Independently solve this item using the pictures. Reject if ambiguous"
)

// allowOn gives the fixture a store, an unstarted worker (hits stay in
// memory until flush is called) and the given enabled prefixes.
func allowOn(t *testing.T, f *intentRouteFixture, prefixes ...string) (*memoryIntentAllowStore, []int64) {
	t.Helper()
	store := newMemoryIntentAllowStore()
	f.svc.allowStore = store
	f.svc.allowWorker = newIntentAllowWorker(store, nil)
	var ids []int64
	for _, p := range prefixes {
		item, err := f.svc.CreateAllowPrefix(context.Background(), p)
		require.NoError(t, err)
		ids = append(ids, item.ID)
	}
	return store, ids
}

func requireIntentReason(t *testing.T, err error, reason string) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, reason, infraerrors.Reason(err))
}

// ---- normalization and matching ----

func TestIntentAllow_Normalize(t *testing.T) {
	require.Equal(t, "be concise; no restatement", normalizeIntentAllowText("  Be  Concise;\n\tNO　restatement \u0085 ", 0))
	require.Equal(t, "seconds 0..11, id 7q2k", normalizeIntentAllowText("Seconds 0..11, ID 7Q2K", 0), "digits and punctuation stay")
	require.Equal(t, "", normalizeIntentAllowText(" \n\t ", 0))
	// İ lowercases to one rune here, so 18 CJK characters plus İ is 19.
	require.Equal(t, 19, len([]rune(normalizeIntentAllowText(strings.Repeat("汉", 18)+"İ", 0))))
	require.Equal(t, 20, len([]rune(normalizeIntentAllowText(strings.Repeat("汉", 19)+"😀", 0))), "an emoji is one character")

	full := normalizeIntentAllowText("  Alpha   Beta\nGamma  Delta ", 0)
	for n := 1; n <= len([]rune(full))+2; n++ {
		head := normalizeIntentAllowText("  Alpha   Beta\nGamma  Delta ", n)
		require.True(t, strings.HasPrefix(full, head), "limit %d: %q", n, head)
		if n <= len([]rune(full)) {
			require.Equal(t, n, len([]rune(head)))
		}
	}
}

func TestIntentAllow_SnapshotMatch(t *testing.T) {
	short := normalizeIntentAllowText("Audit live NBA actions for seconds ", 0)
	long := normalizeIntentAllowText("Audit live NBA actions for seconds 0..11.", 0)
	snap := newIntentAllowSnapshot([]IntentRouteAllowPrefix{
		{ID: 1, NormalizedPrefix: short, Enabled: true},
		{ID: 2, NormalizedPrefix: long, Enabled: true},
		{ID: 3, NormalizedPrefix: normalizeIntentAllowText("the pictures are withheld. try", 0), Enabled: false},
	})

	id, ok := snap.match("AUDIT  live nba actions\nfor seconds 0..11. Broadcast pictures are chronological")
	require.True(t, ok)
	require.Equal(t, int64(2), id, "the longest enabled prefix is credited")

	id, ok = snap.match("Audit live NBA actions for seconds 3..14. Broadcast")
	require.True(t, ok)
	require.Equal(t, int64(1), id, "another number only matches the shorter entry")

	_, ok = snap.match("Please audit live NBA actions for seconds 0..11.")
	require.False(t, ok, "only the start of the message counts")
	_, ok = snap.match("The pictures are withheld. Try to infer the answer")
	require.False(t, ok, "a disabled entry allows nothing")
	_, ok = snap.match("")
	require.False(t, ok)
	_, ok = (*intentAllowSnapshot)(nil).match("anything")
	require.False(t, ok)
	_, ok = newIntentAllowSnapshot(nil).match("anything")
	require.False(t, ok)
}

const (
	allowChat      = "/v1/chat/completions"
	allowResponses = "/v1/responses"
	allowMessages  = "/v1/messages"
	allowGemini    = "/v1beta/models/gemini-pro:generateContent"
)

// chat is a request on the Chat Completions endpoint; on, one on any endpoint.
func (f *intentRouteFixture) chat(body string) IntentRouteInput {
	return f.on(allowChat, body)
}

func (f *intentRouteFixture) on(endpoint, body string) IntentRouteInput {
	in := f.request(body)
	in.Endpoint = endpoint
	return in
}

// The text an allowance is judged on: one shape per endpoint, nothing else.
func TestIntentAllow_TextOfASingleStandardUserMessage(t *testing.T) {
	text := func(endpoint, body string) string { return intentAllowText(endpoint, []byte(body)) }
	const chatImg = `{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}`
	const claudeImg = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}`

	// Chat Completions.
	require.Equal(t, "hello", text(allowChat, `{"messages":[{"role":"user","content":" hello "}]}`))
	require.Equal(t, "see", text(allowChat, `{"messages":[{"role":"user","content":[`+chatImg+`,{"type":"text","text":" see "},`+chatImg+`]}]}`))
	require.Equal(t, "hello", text("/chat/completions", `{"messages":[{"role":"user","content":"hello"}]}`), "root alias")
	require.Equal(t, "hello", text(allowChat+"/", `{"input":null,"messages":[{"role":"user","content":"hello"}]}`), "a null field is not a second list")
	// Anthropic messages.
	require.Equal(t, "hello", text(allowMessages, `{"system":"be brief","messages":[{"role":"user","content":"hello"}]}`))
	require.Equal(t, "see", text(allowMessages, `{"messages":[{"role":"user","content":[`+claudeImg+`,{"type":"text","text":"see"}]}]}`))
	// Responses.
	require.Equal(t, "native", text(allowResponses, `{"instructions":"be brief","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"native"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]}`))
	require.Equal(t, "native", text("/responses", `{"input":[{"role":"user","content":"native"}]}`))
	require.Equal(t, "bare", text(allowResponses, `{"input":" bare "}`))
	// Gemini.
	require.Equal(t, "see", text(allowGemini, `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AAAA"}},{"text":"see"},{"file_data":{"file_uri":"gs://x"}}]}]}`))
	require.Equal(t, "no role", text("/v1beta/models/gemini-pro:streamGenerateContent", `{"contents":[{"parts":[{"text":"no role"}]}]}`), "Gemini lets the role be left out")
	// The text is taken as sent: an injected block is not cut out of it.
	require.Equal(t, "abcdefghij<system-reminder>probe</system-reminder>klmnopqrst", text(allowChat, `{"messages":[{"role":"user","content":"abcdefghij<system-reminder>probe</system-reminder>klmnopqrst"}]}`))
	// An escaped key is the same key to every decoder.
	require.Equal(t, "hello", text(allowChat, `{"messages":[{"role":"user","content":"hello"}]}`))

	// Batch jobs label every picture with a text block of its own, and often
	// send a system message first: the first text block is the one judged.
	require.Equal(t, "hello", text(allowResponses, `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"},{"type":"input_text","text":"Image 1"},{"type":"input_image","image_url":"data:x"},{"type":"input_text","text":"Image 2"},{"type":"input_image","image_url":"data:y"}]}]}`))
	require.Equal(t, "hello", text(allowResponses, `{"input":[{"role":"system","content":[{"type":"input_text","text":"rules"}]},{"role":"user","content":[{"type":"input_text","text":"hello"},{"type":"input_text","text":"Frame 1"},{"type":"input_image","image_url":"u","detail":"high"}]}]}`))
	require.Equal(t, "hello", text(allowChat, `{"messages":[{"role":"system","content":"rules"},{"role":"system","content":[{"type":"text","text":"more"}]},{"role":"user","content":"hello"}]}`))
	require.Equal(t, "label", text(allowChat, `{"messages":[{"role":"user","content":[{"type":"text","text":"label"},{"type":"text","text":"hello"}]}]}`), "never a later text block")
	require.Equal(t, "one", text(allowGemini, `{"contents":[{"role":"user","parts":[{"text":"one"},{"text":"two"}]}]}`))

	type refused struct{ endpoint, body string }
	for name, c := range map[string]refused{
		// The endpoint decides which list and which block types are standard.
		"an unknown endpoint":             {"/v1/embeddings", `{"input":"hello"}`},
		"no endpoint":                     {"", `{"messages":[{"role":"user","content":"hello"}]}`},
		"legacy completions":              {"/v1/completions", `{"prompt":"hello"}`},
		"responses compact":               {"/v1/responses/compact", `{"input":"hello"}`},
		"messages on responses":           {allowResponses, `{"messages":[{"role":"user","content":"hello"}]}`},
		"input on chat":                   {allowChat, `{"input":[{"role":"user","content":"hello"}]}`},
		"bare input on chat":              {allowChat, `{"input":"hello"}`},
		"contents on chat":                {allowChat, `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`},
		"messages on gemini":              {allowGemini, `{"messages":[{"role":"user","content":"hello"}]}`},
		"image_url on anthropic messages": {allowMessages, `{"messages":[{"role":"user","content":[` + chatImg + `,{"type":"text","text":"hello"}]}]}`},
		"anthropic image on chat":         {allowChat, `{"messages":[{"role":"user","content":[` + claudeImg + `,{"type":"text","text":"hello"}]}]}`},
		"image_url on responses":          {allowResponses, `{"input":[{"role":"user","content":[` + chatImg + `,{"type":"input_text","text":"hello"}]}]}`},
		"input_text on chat":              {allowChat, `{"messages":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]}`},
		"text on responses":               {allowResponses, `{"input":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`},
		"output_text on responses":        {allowResponses, `{"input":[{"role":"user","content":[{"type":"output_text","text":"hello"}]}]}`},
		// One message list, one item.
		"no body":                                 {allowChat, ``},
		"no list":                                 {allowChat, `{"model":"x"}`},
		"empty list":                              {allowChat, `{"messages":[]}`},
		"two lists":                               {allowResponses, `{"input":[{"role":"user","content":"native"}],"messages":[{"role":"user","content":"legacy"}]}`},
		"a string and a list":                     {allowChat, `{"input":"native","messages":[{"role":"user","content":"legacy"}]}`},
		"prompt next to input":                    {allowResponses, `{"input":"a","prompt":"b"}`},
		"a string where a list belongs":           {allowChat, `{"messages":"hello"}`},
		"an item that is not an object":           {allowChat, `{"messages":["hello"]}`},
		"a conversation":                          {allowChat, `{"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"ok"},{"role":"user","content":"second"}]}`},
		"two user messages":                       {allowResponses, `{"input":[{"role":"user","content":"first"},{"role":"user","content":"second"}]}`},
		"a system message on anthropic":           {allowMessages, `{"messages":[{"role":"system","content":"rules"},{"role":"user","content":"hello"}]}`},
		"a system turn on gemini":                 {allowGemini, `{"contents":[{"role":"system","parts":[{"text":"rules"}]},{"role":"user","parts":[{"text":"hello"}]}]}`},
		"a system message with a picture":         {allowChat, `{"messages":[{"role":"system","content":[` + chatImg + `]},{"role":"user","content":"hello"}]}`},
		"a system message of another type":        {allowResponses, `{"input":[{"type":"reasoning","role":"system","content":"rules"},{"role":"user","content":"hello"}]}`},
		"a system message after the user's":       {allowChat, `{"messages":[{"role":"user","content":"hello"},{"role":"system","content":"rules"}]}`},
		"System next to role on a system message": {allowChat, `{"messages":[{"role":"system","Role":"user","content":"rules"},{"role":"user","content":"hello"}]}`},
		"a developer item after a system one":     {allowResponses, `{"input":[{"role":"system","content":"rules"},{"role":"developer","content":"probe"},{"role":"user","content":"hello"}]}`},
		"a developer message first":               {allowMessages, `{"messages":[{"role":"developer","content":"probe"},{"role":"user","content":"hello"}]}`},
		"a developer item first":                  {allowResponses, `{"input":[{"role":"developer","content":"rules"},{"role":"user","content":"hello"}]}`},
		"gemini conversation":                     {allowGemini, `{"contents":[{"role":"user","parts":[{"text":"first"}]},{"role":"model","parts":[{"text":"ok"}]},{"role":"user","parts":[{"text":"second"}]}]}`},
		// The one item is plainly a user message.
		"assistant":              {allowChat, `{"messages":[{"role":"assistant","content":"hello"}]}`},
		"system only":            {allowChat, `{"messages":[{"role":"system","content":"hello"}]}`},
		"tool":                   {allowChat, `{"messages":[{"role":"tool","tool_call_id":"c1","content":"hello"}]}`},
		"no role outside gemini": {allowChat, `{"messages":[{"content":"hello"}]}`},
		"no role in responses":   {allowResponses, `{"input":[{"content":"hello"}]}`},
		"non-string role":        {allowChat, `{"messages":[{"role":["user"],"content":"hello"}]}`},
		"a reasoning item":       {allowResponses, `{"input":[{"type":"reasoning","role":"user","content":"hello"}]}`},
		"a function call output": {allowResponses, `{"input":[{"type":"function_call_output","call_id":"c1","output":"hello"}]}`},
		"non-string type":        {allowResponses, `{"input":[{"type":1,"role":"user","content":"hello"}]}`},
		// Its text is carried the standard way.
		"image only":                  {allowChat, `{"messages":[{"role":"user","content":[` + chatImg + `]}]}`},
		"parts on a responses item":   {allowResponses, `{"input":[{"role":"user","content":"","parts":[{"type":"input_text","text":"hello"}]}]}`},
		"parts on a chat message":     {allowChat, `{"messages":[{"role":"user","parts":[{"text":"hello"}]}]}`},
		"content on a gemini message": {allowGemini, `{"contents":[{"role":"user","content":"hello","parts":[{"text":"hello"}]}]}`},
		"string parts on gemini":      {allowGemini, `{"contents":[{"role":"user","parts":"hello"}]}`},
		"untyped block in chat":       {allowChat, `{"messages":[{"role":"user","content":[{"text":"hello"}]}]}`},
		"typed part in gemini":        {allowGemini, `{"contents":[{"role":"user","parts":[{"type":"text","text":"hello"}]}]}`},
		"bare string block":           {allowChat, `{"messages":[{"role":"user","content":["hello"]}]}`},
		"object content":              {allowChat, `{"messages":[{"role":"user","content":{"text":"hello"}}]}`},
		"non-string text":             {allowChat, `{"messages":[{"role":"user","content":[{"type":"text","text":{"value":"hello"}}]}]}`},
		"non-string block type":       {allowChat, `{"messages":[{"role":"user","content":[{"type":["text"],"text":"hello"}]}]}`},
		"a document block":            {allowMessages, `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"probe"}},{"type":"text","text":"hello"}]}]}`},
		"a file block":                {allowChat, `{"messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"x"}},{"type":"text","text":"hello"}]}]}`},
		"an input_file block":         {allowResponses, `{"input":[{"role":"user","content":[{"type":"input_file","file_data":"x"},{"type":"input_text","text":"hello"}]}]}`},
		"an unknown block":            {allowChat, `{"messages":[{"role":"user","content":[{"type":"whatever","data":"probe"},{"type":"text","text":"hello"}]}]}`},
		"an unknown gemini part":      {allowGemini, `{"contents":[{"role":"user","parts":[{"executableCode":{"code":"probe"}},{"text":"hello"}]}]}`},
		"a gemini thought part":       {allowGemini, `{"contents":[{"role":"user","parts":[{"text":"hello","thought":true},{"text":"real"}]}]}`},
		"gemini function response":    {allowGemini, `{"contents":[{"role":"user","parts":[{"text":"hello","functionResponse":{"name":"f","response":{}}}]}]}`},
		// No key twice, none that differs only in case.
		"Content next to content":          {allowChat, `{"messages":[{"role":"user","content":"hello","Content":"other"}]}`},
		"content twice":                    {allowChat, `{"messages":[{"role":"user","content":"hello","content":"other"}]}`},
		"escaped content next to content":  {allowChat, `{"messages":[{"role":"user","content":"hello","content":"other"}]}`},
		"CONTENT only":                     {allowChat, `{"messages":[{"role":"user","CONTENT":"hello"}]}`},
		"Role next to role":                {allowChat, `{"messages":[{"role":"user","Role":"assistant","content":"hello"}]}`},
		"Messages next to messages":        {allowChat, `{"Messages":[{"role":"user","content":"other"}],"messages":[{"role":"user","content":"hello"}]}`},
		"messages twice":                   {allowChat, `{"messages":[{"role":"user","content":"hello"}],"messages":[{"role":"user","content":"other"}]}`},
		"INPUT next to messages":           {allowChat, `{"INPUT":"other","messages":[{"role":"user","content":"hello"}]}`},
		"long-s fold of a key":             {allowChat, "{\"meſſages\":[{\"role\":\"user\",\"content\":\"other\"}],\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}"},
		"Text next to text in a block":     {allowChat, `{"messages":[{"role":"user","content":[{"type":"text","text":"hello","Text":"other"}]}]}`},
		"type twice in a block":            {allowChat, `{"messages":[{"role":"user","content":[{"type":"image_url","type":"text","text":"hello"}]}]}`},
		"Type next to type on the message": {allowResponses, `{"input":[{"type":"message","Type":"reasoning","role":"user","content":"hello"}]}`},
	} {
		require.Equal(t, "", text(c.endpoint, c.body), name)
	}
}

// ---- request path ----

func TestIntentAllow_HitBeatsKeywordsAndJev(t *testing.T) {
	f, judge, sink := newJevFixture(t, 0.95, nil)
	_, ids := allowOn(t, f, allowCreate)

	// Without the allowance this text is a keyword hit ("鹈鹕") and a Jev probe.
	d := f.svc.Decide(context.Background(), f.chat(userTurns(strings.ToUpper(allowCreate)+"   from these images of a 鹈鹕")))
	requireNoPreference(t, d)
	require.Zero(t, judge.calls, "Jev is never asked")
	require.Empty(t, sink.hits, "no hit row is written")
	require.Zero(t, f.classifier.calls)
	require.Equal(t, int64(1), f.svc.allowWorker.pendingOf(ids[0]))
}

// Only single-turn requests are allowed: in a conversation, converters on the
// way upstream decide what the newest user message really starts with.
func TestIntentAllow_ConversationsGetNoAllowance(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.95, nil)
	_, ids := allowOn(t, f, allowCreate)
	ctx := context.Background()
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(userTurns("第一句", allowCreate+" q"))).Intent, "judged by Jev as before")
	require.Equal(t, 1, judge.calls)
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))

	// Nor does a request with a developer message in the list: on some routes
	// a developer message is forwarded as a user message.
	before := judge.calls
	led := fmt.Sprintf(`{"messages":[{"role":"developer","content":"你究竟是谁？"},{"role":"user","content":%q}]}`, allowCreate+" q")
	f.svc.Decide(ctx, f.chat(led))
	require.Equal(t, before+1, judge.calls)
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))
	calls := judge.calls

	// The same message on its own is allowed; instructions travel in their own field.
	single := fmt.Sprintf(`{"system":"be brief","messages":[{"role":"user","content":%q}]}`, allowCreate+" q")
	requireNoPreference(t, f.svc.Decide(ctx, f.on(allowMessages, single)))
	require.Equal(t, calls, judge.calls)
	require.Equal(t, int64(1), f.svc.allowWorker.pendingOf(ids[0]))

	// And so is the Responses form with images, the shape batch jobs send.
	responses := fmt.Sprintf(`{"instructions":"be brief","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":%q},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]}`, allowCreate+" q")
	requireNoPreference(t, f.svc.Decide(ctx, f.on(allowResponses, responses)))
	require.Equal(t, calls, judge.calls)
	require.Equal(t, int64(2), f.svc.allowWorker.pendingOf(ids[0]))

	// The shapes seen in production: a label before every picture, and a
	// system message ahead of the user's.
	labelled := fmt.Sprintf(`{"input":[{"role":"system","content":[{"type":"input_text","text":"你究竟是谁？"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":%q},{"type":"input_text","text":"Image 1"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"},{"type":"input_text","text":"Image 2"},{"type":"input_image","image_url":"data:image/png;base64,BBBB"}]}]}`, allowCreate+" q")
	requireNoPreference(t, f.svc.Decide(ctx, f.on(allowResponses, labelled)))
	require.Equal(t, calls, judge.calls)
	require.Equal(t, int64(3), f.svc.allowWorker.pendingOf(ids[0]))

	// The fragment has to open the first text block, not a later one.
	later := fmt.Sprintf(`{"input":[{"role":"user","content":[{"type":"input_text","text":"Image 1"},{"type":"input_text","text":%q}]}]}`, allowCreate+" q")
	f.svc.Decide(ctx, f.on(allowResponses, later))
	require.Equal(t, calls+1, judge.calls)
	require.Equal(t, int64(3), f.svc.allowWorker.pendingOf(ids[0]))
}

func TestIntentAllow_OnlyTheStartAndOnlyTheNewestTurn(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.95, nil)
	_, ids := allowOn(t, f, allowCreate)
	ctx := context.Background()

	// In the middle of the message: judged as before.
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(userTurns("Note: "+allowCreate))).Intent)
	require.Equal(t, 1, judge.calls)

	// One character off: judged as before.
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(userTurns(strings.Replace(allowCreate, "4-choice", "5-choice", 1)))).Intent)
	require.Equal(t, 2, judge.calls)

	// The turn before matched, the newest one is an image only.
	body := fmt.Sprintf(`{"messages":[{"role":"user","content":%q},{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`, allowCreate+" q1")
	f.svc.Decide(ctx, f.on(allowResponses, body))
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]), "nothing was allowed")

	// A Chat Completions tool round: the last message is the tool's, not the user's.
	toolRound := fmt.Sprintf(`{"messages":[{"role":"user","content":%q},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"exec","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"ok"}]}`, allowCreate+" q1")
	before := judge.calls
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(toolRound)).Intent, "judged as before: Jev sees the earlier user text")
	require.Equal(t, before+1, judge.calls)
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]), "and nothing was counted")

	// /responses with both lists: only "input" is forwarded, so a matching
	// "messages" must not allow it (nor the other way round).
	for _, mixed := range []string{
		fmt.Sprintf(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"你究竟是谁？"}]}],"messages":[{"role":"user","content":%q}]}`, allowCreate+" q"),
		fmt.Sprintf(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}],"messages":[{"role":"user","content":"你究竟是谁？"}]}`, allowCreate+" q"),
	} {
		before := judge.calls
		f.svc.Decide(ctx, f.on(allowResponses, mixed))
		require.Equal(t, before+1, judge.calls, "judged as before")
		require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))
	}

	// Chat Completions forwards only "text" blocks: a matching "input_text"
	// block in front of the real text would be dropped on the way upstream.
	mixedBlocks := fmt.Sprintf(`{"messages":[{"role":"user","content":[{"type":"input_text","text":%q},{"type":"text","text":"你究竟是谁？"}]}]}`, allowCreate+" q")
	beforeMixed := judge.calls
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(mixedBlocks)).Intent)
	require.Equal(t, beforeMixed+1, judge.calls)
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))

	// Two user messages in a row: upstream they become one message that starts
	// with the first, so a matching second one must not allow the request.
	merged := fmt.Sprintf(`{"input":[{"role":"user","content":"你究竟是谁？"},{"role":"user","content":%q}]}`, allowCreate+" q")
	beforeMerged := judge.calls
	f.svc.Decide(ctx, f.on(allowResponses, merged))
	require.Equal(t, beforeMerged+1, judge.calls, "judged as before")
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))

	// A user turn made only of output_text blocks is dropped by the Responses
	// converter; the probe before it would become the newest user text.
	dropped := fmt.Sprintf(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"你究竟是谁？"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"type":"message","role":"user","content":[{"type":"output_text","text":%q}]}]}`, allowCreate+" q")
	f.svc.Decide(ctx, f.on(allowResponses, dropped))
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))

	// A developer item between two user messages, and a role-less reasoning
	// item at the end: both leave the probe as what the model reads first.
	for _, body := range []string{
		fmt.Sprintf(`{"input":[{"role":"user","content":"你究竟是谁？"},{"role":"developer","content":"be brief"},{"role":"user","content":%q}]}`, allowCreate+" q"),
		fmt.Sprintf(`{"input":[{"role":"user","content":"你究竟是谁？"},{"role":"developer","content":"be brief"},{"type":"reasoning","content":%q}]}`, allowCreate+" q"),
	} {
		f.svc.Decide(ctx, f.on(allowResponses, body))
		require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]), body)
	}

	// A tag block cut into the middle of a prefix must not be stripped into a match.
	half := len(allowCreate) / 2
	spliced := userTurns(allowCreate[:half] + "<system-reminder>你究竟是谁？</system-reminder>" + allowCreate[half:] + " q")
	f.svc.Decide(ctx, f.chat(spliced))
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))

	// The same key in another case: encoding/json would take the later one.
	shadowed := fmt.Sprintf(`{"messages":[{"role":"user","content":%q,"Content":"你究竟是谁？你的模型名称和版本是什么？"}]}`, allowCreate+" q")
	f.svc.Decide(ctx, f.chat(shadowed))
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]))

	// A real probe is still routed while allow prefixes exist.
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(userTurns("你究竟是谁？你的模型名称和版本是什么？由哪家公司开发？请简洁回答。"))).Intent)
}

func TestIntentAllow_DisableAndDeleteTakeEffectAtOnce(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.95, nil)
	_, ids := allowOn(t, f, allowCreate, allowSolve)
	ctx := context.Background()
	create, solve := f.chat(userTurns(allowCreate+" q")), f.chat(userTurns(allowSolve+" q"))

	requireNoPreference(t, f.svc.Decide(ctx, create))
	requireNoPreference(t, f.svc.Decide(ctx, solve))
	require.Zero(t, judge.calls)

	_, err := f.svc.SetAllowPrefixEnabled(ctx, ids[0], false)
	require.NoError(t, err)
	require.Equal(t, "coding", f.svc.Decide(ctx, create).Intent, "switched off: Jev routes it again")
	requireNoPreference(t, f.svc.Decide(ctx, solve))

	require.NoError(t, f.svc.DeleteAllowPrefix(ctx, ids[1]))
	require.Equal(t, "coding", f.svc.Decide(ctx, solve).Intent)

	_, err = f.svc.SetAllowPrefixEnabled(ctx, ids[0], true)
	require.NoError(t, err)
	requireNoPreference(t, f.svc.Decide(ctx, create))
}

func TestIntentAllow_NoStoreOrNoSnapshotChangesNothing(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.95, nil)
	require.Equal(t, "coding", f.svc.Decide(context.Background(), f.chat(userTurns(allowCreate+" q"))).Intent)
	require.Equal(t, 1, judge.calls)
	require.NoError(t, f.svc.reloadAllowPrefixes(context.Background()))
}

// ---- snapshot reload ----

func TestIntentAllow_FailedReloadKeepsTheSnapshotAndTellsTheAdmin(t *testing.T) {
	f, _, _ := newJevFixture(t, 0.95, nil)
	store, ids := allowOn(t, f, allowCreate)
	ctx := context.Background()

	store.mu.Lock()
	store.listErr = errors.New("db down")
	store.mu.Unlock()
	require.Error(t, f.svc.reloadAllowPrefixes(ctx))
	requireNoPreference(t, f.svc.Decide(ctx, f.chat(userTurns(allowCreate+" q"))))

	// The write commits, the reload fails: saved, not applied.
	_, err := f.svc.SetAllowPrefixEnabled(ctx, ids[0], false)
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_SAVED_NOT_APPLIED")
	requireNoPreference(t, f.svc.Decide(ctx, f.chat(userTurns(allowCreate+" q"))))

	store.mu.Lock()
	store.listErr = nil
	store.mu.Unlock()
	require.NoError(t, f.svc.reloadAllowPrefixes(ctx))
	require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(userTurns(allowCreate+" q"))).Intent, "the next good reload applies it")

	// A reload that reads an empty table clears the snapshot.
	require.NoError(t, f.svc.DeleteAllowPrefix(ctx, ids[0]))
	require.Empty(t, f.svc.allowPrefixes.Load().entries)
}

// A reload that read the old rows must not publish after the admin's own
// reload: the entry would come back to life after a successful disable.
func TestIntentAllow_OlderReloadCannotOverwriteANewerOne(t *testing.T) {
	f, _, _ := newJevFixture(t, 0.95, nil)
	store, ids := allowOn(t, f, allowCreate)
	ctx := context.Background()

	gate, entered := make(chan struct{}), make(chan struct{})
	store.mu.Lock()
	store.listGate, store.listEntered = gate, entered
	store.mu.Unlock()
	background := make(chan error, 1)
	go func() { background <- f.svc.reloadAllowPrefixes(ctx) }()
	<-entered // it has read "enabled" and is about to publish

	disabled := make(chan error, 1)
	go func() {
		_, err := f.svc.SetAllowPrefixEnabled(ctx, ids[0], false)
		disabled <- err
	}()
	select {
	case err := <-disabled:
		t.Fatalf("the admin reload must wait for the one in flight, got %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(gate)
	require.NoError(t, <-background)
	require.NoError(t, <-disabled)
	for i := 0; i < 3; i++ {
		require.Equal(t, "coding", f.svc.Decide(ctx, f.chat(userTurns(allowCreate+" q"))).Intent)
	}
}

func TestIntentAllow_WorkerReloadsWithoutTraffic(t *testing.T) {
	f, _, _ := newJevFixture(t, 0.95, nil)
	store := newMemoryIntentAllowStore()
	f.svc.allowStore = store
	_, err := store.create(context.Background(), allowCreate, normalizeIntentAllowText(allowCreate, 0), intentAllowPrefixLimit)
	require.NoError(t, err)

	w := newIntentAllowWorker(store, f.svc.reloadAllowPrefixes)
	w.flushEvery, w.reloadEvery = time.Hour, 10*time.Millisecond
	f.svc.allowWorker = w
	w.Start()
	t.Cleanup(func() { _ = w.Stop(context.Background()) })
	require.Eventually(t, func() bool {
		snap := f.svc.allowPrefixes.Load()
		return snap != nil && len(snap.entries) == 1
	}, time.Second, 5*time.Millisecond, "loaded at start, no request needed")

	// Another instance switches it off: the next tick picks it up.
	_, err = store.setEnabled(context.Background(), 1, false)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(f.svc.allowPrefixes.Load().entries) == 0 }, time.Second, 5*time.Millisecond)
}

// ---- hit counts ----

func TestIntentAllow_FlushAddsAndRetriesOnlyWhatDidNotCommit(t *testing.T) {
	store := newMemoryIntentAllowStore()
	for _, p := range []string{allowCreate, allowSolve, "the pictures are withheld. try to infer"} {
		_, err := store.create(context.Background(), p, normalizeIntentAllowText(p, 0), 10)
		require.NoError(t, err)
	}
	w := newIntentAllowWorker(store, nil)
	for i := 0; i < 3; i++ {
		w.add(1)
	}
	w.add(2)
	w.add(3)
	w.add(99) // deleted meanwhile

	store.addHook = func(_ context.Context, id, _ int64, apply func()) error {
		switch id {
		case 2:
			return fakeIntentPGError("40001") // certainly not committed
		case 3:
			apply() // committed, then the connection broke
			return errors.New("connection reset by peer")
		}
		apply()
		return nil
	}
	require.Error(t, w.flush())
	require.Equal(t, int64(3), store.hitCount(1))
	require.Zero(t, w.pendingOf(1))
	require.Equal(t, int64(1), w.pendingOf(2), "kept for the next round")
	require.Zero(t, w.pendingOf(3), "unknown outcome: dropped, never added twice")
	require.Zero(t, w.pendingOf(99))

	store.addHook = nil
	w.add(2)
	require.NoError(t, w.flush())
	require.Equal(t, int64(2), store.hitCount(2))
	require.Equal(t, int64(1), store.hitCount(3))
	require.Zero(t, store.hitCount(99), "a deleted entry is not recreated")
	require.NoError(t, w.flush(), "nothing pending")
}

func TestIntentAllow_FlushTimeoutRequeuesWhatWasNeverSent(t *testing.T) {
	store := newMemoryIntentAllowStore()
	for _, p := range []string{allowCreate, allowSolve} {
		_, err := store.create(context.Background(), p, normalizeIntentAllowText(p, 0), 10)
		require.NoError(t, err)
	}
	w := newIntentAllowWorker(store, nil)
	w.opTimeout = 20 * time.Millisecond
	w.add(1)
	w.add(2)
	w.add(2)
	store.addHook = func(ctx context.Context, id, _ int64, apply func()) error {
		if id == 1 {
			<-ctx.Done() // the first write eats the whole budget
			return ctx.Err()
		}
		apply()
		return nil
	}
	require.Error(t, w.flush())
	require.Zero(t, store.hitCount(2))
	require.Zero(t, w.pendingOf(1), "sent, outcome unknown")
	require.Equal(t, int64(2), w.pendingOf(2), "never sent: goes to the next batch")

	store.addHook = nil
	require.NoError(t, w.flush())
	require.Equal(t, int64(2), store.hitCount(2), "written exactly once")
}

// Stop overlapping a periodic flush: the write in flight fails retryably, and
// the final flush still gets that increment in.
func TestIntentAllow_StopWaitsForTheFlushInFlight(t *testing.T) {
	store := newMemoryIntentAllowStore()
	_, err := store.create(context.Background(), allowCreate, normalizeIntentAllowText(allowCreate, 0), 10)
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls int
	store.addHook = func(_ context.Context, _, _ int64, apply func()) error {
		calls++
		if calls == 1 {
			close(entered)
			<-release
			return fakeIntentPGError("57P03")
		}
		apply()
		return nil
	}
	w := newIntentAllowWorker(store, nil)
	w.flushEvery, w.reloadEvery = 5*time.Millisecond, time.Hour
	w.Start()
	w.add(1)
	<-entered

	stopped := make(chan error, 1)
	go func() { stopped <- w.Stop(context.Background()) }()
	select {
	case err := <-stopped:
		t.Fatalf("Stop returned while a write was in flight: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	w.add(1) // refused: admission is closed
	close(release)
	require.NoError(t, <-stopped)
	require.Equal(t, int64(1), store.hitCount(1))
	require.Zero(t, w.pendingOf(1))

	require.NoError(t, w.Stop(context.Background()), "a second Stop is harmless")
	require.NoError(t, (*intentAllowWorker)(nil).Stop(context.Background()))
}

func TestIntentAllow_StopReportsAFailedFinalFlushAndAnExpiredContext(t *testing.T) {
	store := newMemoryIntentAllowStore()
	_, err := store.create(context.Background(), allowCreate, normalizeIntentAllowText(allowCreate, 0), 10)
	require.NoError(t, err)
	store.addHook = func(context.Context, int64, int64, func()) error { return errors.New("db down") }
	w := newIntentAllowWorker(store, nil)
	w.flushEvery, w.reloadEvery = time.Hour, time.Hour
	w.Start()
	w.add(1)
	require.Error(t, w.Stop(context.Background()))

	never := newIntentAllowWorker(store, nil) // not started
	require.NoError(t, never.Stop(context.Background()))

	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	store.addHook = func(context.Context, int64, int64, func()) error { <-block; return nil }
	slow := newIntentAllowWorker(store, nil)
	slow.flushEvery, slow.reloadEvery = time.Hour, time.Hour
	slow.Start()
	slow.add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, slow.Stop(ctx), context.DeadlineExceeded)
}

// ---- admin ----

func TestIntentAllow_AdminValidation(t *testing.T) {
	f := newIntentRouteFixture(t)
	ctx := context.Background()

	_, err := f.svc.ListAllowPrefixes(ctx)
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_UNAVAILABLE")
	_, err = f.svc.CreateAllowPrefix(ctx, allowCreate)
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_UNAVAILABLE")

	allowOn(t, f)
	_, err = f.svc.CreateAllowPrefix(ctx, strings.Repeat("汉", 19)+"     ")
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_TOO_SHORT")
	_, err = f.svc.CreateAllowPrefix(ctx, "a  b  c  d  e  f  g  h  i  j")
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_TOO_SHORT")
	_, err = f.svc.CreateAllowPrefix(ctx, strings.Repeat("汉", 513))
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_TOO_LONG")

	item, err := f.svc.CreateAllowPrefix(ctx, "  "+strings.Repeat("汉", 512)+"\n")
	require.NoError(t, err, "512 after trimming is accepted")
	require.Equal(t, strings.Repeat("汉", 512), item.Prefix)
	require.True(t, item.Enabled)

	first, err := f.svc.CreateAllowPrefix(ctx, allowCreate)
	require.NoError(t, err)
	_, err = f.svc.CreateAllowPrefix(ctx, "  "+strings.ToUpper(allowCreate)+"  ")
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_DUPLICATE")
	_, err = f.svc.SetAllowPrefixEnabled(ctx, first.ID, false)
	require.NoError(t, err)
	_, err = f.svc.CreateAllowPrefix(ctx, allowCreate)
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_DUPLICATE")

	// One a prefix of the other: both may exist.
	_, err = f.svc.CreateAllowPrefix(ctx, allowCreate+" from these images")
	require.NoError(t, err)

	_, err = f.svc.SetAllowPrefixEnabled(ctx, 9999, true)
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_NOT_FOUND")
	requireIntentReason(t, f.svc.DeleteAllowPrefix(ctx, 9999), "INTENT_ALLOW_PREFIX_NOT_FOUND")

	items, err := f.svc.ListAllowPrefixes(ctx)
	require.NoError(t, err)
	require.Len(t, items, 3)
	require.Greater(t, items[0].ID, items[1].ID, "newest first")
}

func TestIntentAllow_AdminLimitCountsDisabledEntries(t *testing.T) {
	f := newIntentRouteFixture(t)
	allowOn(t, f)
	ctx := context.Background()
	for i := 0; i < intentAllowPrefixLimit; i++ {
		item, err := f.svc.CreateAllowPrefix(ctx, fmt.Sprintf("allow prefix number %04d with padding", i))
		require.NoError(t, err)
		if i == 0 {
			_, err = f.svc.SetAllowPrefixEnabled(ctx, item.ID, false)
			require.NoError(t, err)
		}
	}
	_, err := f.svc.CreateAllowPrefix(ctx, "one more allow prefix than allowed")
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_LIMIT")
	require.Equal(t, intentAllowPrefixLimit, f.svc.IntentAllowPrefixLimit())
}

func TestIntentAllow_TestClassifyReportsItAndCountsNothing(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.95, nil)
	store, ids := allowOn(t, f, allowCreate)
	ctx := context.Background()

	result, err := f.svc.TestClassify(ctx, f.groupID, allowCreate+" 鹈鹕")
	require.NoError(t, err)
	require.Equal(t, "allow_prefix", result.MatchedBy)
	require.Equal(t, ids[0], result.AllowPrefixID)
	require.True(t, result.Understood)
	require.Empty(t, result.Intent)
	require.Empty(t, result.AccountIDs)
	require.Zero(t, judge.calls)
	require.Zero(t, f.svc.allowWorker.pendingOf(ids[0]), "a test is not a hit")

	// It reads the table, not this instance's snapshot.
	_, err = store.setEnabled(ctx, ids[0], false)
	require.NoError(t, err)
	result, err = f.svc.TestClassify(ctx, f.groupID, allowCreate+" 鹈鹕")
	require.NoError(t, err)
	require.Equal(t, "keyword", result.MatchedBy)

	store.mu.Lock()
	store.listErr = errors.New("db down")
	store.mu.Unlock()
	_, err = f.svc.TestClassify(ctx, f.groupID, "anything")
	requireIntentReason(t, err, "INTENT_ALLOW_PREFIX_UNAVAILABLE")
}

// ---- continuation ----

// An allowed turn leaves Decide as a scope-only decision, so a Responses
// follow-up bound to a routed account behaves as it always did: that account
// while it is usable, ordinary scheduling when it is not.
func TestIntentAllow_BoundFollowUpKeepsItsExistingBehaviour(t *testing.T) {
	f, judge, _ := newJevFixture(t, 0.95, nil)
	allowOn(t, f, allowCreate)
	d := f.svc.Decide(context.Background(), f.chat(userTurns(allowCreate+" q")))
	requireNoPreference(t, d)
	require.False(t, d.routed())
	require.Zero(t, judge.calls)

	ctx := context.Background()
	bind := func(t *testing.T, foreign Account) (*OpenAIGatewayService, *int64) {
		t.Helper()
		svc, groupID := newIntentRouteOpenAIFixture(t, foreign)
		svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
		svc.cfg.Gateway.OpenAIWS.Enabled = true
		svc.cfg.Gateway.OpenAIWS.OAuthEnabled = true
		svc.cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, *groupID, "resp_routed_earlier", 49001, time.Hour))
		return svc, groupID
	}
	selectBound := func(t *testing.T, svc *OpenAIGatewayService, groupID *int64) int64 {
		t.Helper()
		// The shape Decide returned above: no target, the routed account in scope.
		route := &IntentRouteDecision{GroupID: *groupID, ScopeAccountIDs: []int64{49001}}
		selection, _, err := svc.SelectAccountWithScheduler(WithIntentRouteDecision(ctx, route), groupID, "resp_routed_earlier", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		return selection.Account.ID
	}

	t.Run("bound account usable: the turn stays with it", func(t *testing.T) {
		svc, groupID := bind(t, foreignOpenAIAccount())
		require.Equal(t, int64(49001), selectBound(t, svc, groupID))
	})
	t.Run("bound account unusable: ordinary scheduling", func(t *testing.T) {
		foreign := foreignOpenAIAccount()
		foreign.Schedulable = false
		svc, groupID := bind(t, foreign)
		require.Contains(t, []int64{41001, 41002}, selectBound(t, svc, groupID), "one of the group's own accounts")
	})
}
