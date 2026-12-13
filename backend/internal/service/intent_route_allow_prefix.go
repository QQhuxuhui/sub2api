package service

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/tidwall/gjson"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Allow prefixes are the opposite of every other intent-routing input: a
// request whose latest user message starts with one is NOT routed, whatever
// keywords, judged templates or Jev would say. They exist for batch jobs whose
// messages share a fixed opening instruction but differ after it, which Jev
// scores as probes and the full-text template judgement can never match.
//
// They are global (every group with a router), entered by an admin, and
// compared after lowercasing and collapsing whitespace only: digits and
// punctuation must match exactly, so an entry never allows more than it says.

const (
	intentAllowPrefixMinRunes = 20
	intentAllowPrefixMaxRunes = 512
	intentAllowPrefixLimit    = 200

	intentAllowFlushEvery  = 5 * time.Second
	intentAllowReloadEvery = 15 * time.Second
	intentAllowOpTimeout   = 5 * time.Second

	intentAllowPrefixLockID = 742319830262
)

// IntentRouteAllowPrefix is one entry as the admin sees it.
type IntentRouteAllowPrefix struct {
	ID               int64     `json:"id"`
	Prefix           string    `json:"prefix"`
	NormalizedPrefix string    `json:"normalized_prefix"`
	Enabled          bool      `json:"enabled"`
	HitCount         int64     `json:"hit_count"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

var (
	errIntentAllowPrefixDuplicate = errors.New("intent allow prefix: duplicate")
	errIntentAllowPrefixLimit     = errors.New("intent allow prefix: limit reached")
	errIntentAllowPrefixNotFound  = errors.New("intent allow prefix: not found")
)

// ---- normalization and matching ----

// normalizeIntentAllowText lowercases rune by rune, trims, and collapses each
// run of whitespace into one space. With maxRunes > 0 it stops once that many
// runes are written, so only the head of a long message is walked; that head
// is always a prefix of the unlimited result.
func normalizeIntentAllowText(text string, maxRunes int) string {
	var b strings.Builder
	if maxRunes > 0 && maxRunes < len(text) {
		b.Grow(maxRunes)
	} else {
		b.Grow(len(text))
	}
	written, pendingSpace := 0, false
	for _, r := range text {
		if unicode.IsSpace(r) {
			pendingSpace = written > 0
			continue
		}
		if pendingSpace {
			pendingSpace = false
			b.WriteByte(' ')
			written++
			if maxRunes > 0 && written >= maxRunes {
				break
			}
		}
		b.WriteRune(unicode.ToLower(r))
		written++
		if maxRunes > 0 && written >= maxRunes {
			break
		}
	}
	return b.String()
}

type intentAllowEntry struct {
	id         int64
	normalized string
}

// intentAllowSnapshot holds the enabled entries, longest first, so the most
// specific of several nested prefixes is the one credited with the hit.
type intentAllowSnapshot struct {
	entries  []intentAllowEntry
	maxRunes int
}

func newIntentAllowSnapshot(items []IntentRouteAllowPrefix) *intentAllowSnapshot {
	snap := &intentAllowSnapshot{}
	for _, item := range items {
		if !item.Enabled || item.NormalizedPrefix == "" {
			continue
		}
		snap.entries = append(snap.entries, intentAllowEntry{id: item.ID, normalized: item.NormalizedPrefix})
		if n := utf8.RuneCountInString(item.NormalizedPrefix); n > snap.maxRunes {
			snap.maxRunes = n
		}
	}
	sort.SliceStable(snap.entries, func(i, j int) bool {
		a, b := snap.entries[i], snap.entries[j]
		if len(a.normalized) != len(b.normalized) {
			return len(a.normalized) > len(b.normalized)
		}
		return a.id < b.id
	})
	return snap
}

func (s *intentAllowSnapshot) match(text string) (int64, bool) {
	if s == nil || len(s.entries) == 0 || text == "" {
		return 0, false
	}
	head := normalizeIntentAllowText(text, s.maxRunes)
	if head == "" {
		return 0, false
	}
	for _, entry := range s.entries {
		if strings.HasPrefix(head, entry.normalized) {
			return entry.id, true
		}
	}
	return 0, false
}

// intentAllowProtocol is how one kind of endpoint carries a user message: the
// body field holding the message list, the type of its text blocks, and the
// type of its image blocks ("" where blocks are untyped, as in Gemini).
type intentAllowProtocol struct {
	list  string
	text  string
	image string
}

// intentAllowProtocolOf names the protocol of an inbound path, or reports
// false for a path whose requests are never allowed.
func intentAllowProtocolOf(endpoint string) (intentAllowProtocol, bool) {
	path := strings.TrimRight(endpoint, "/")
	switch {
	case strings.HasSuffix(path, "/chat/completions"):
		return intentAllowProtocol{list: "messages", text: "text", image: "image_url"}, true
	case strings.HasSuffix(path, "/responses"):
		return intentAllowProtocol{list: "input", text: "input_text", image: "input_image"}, true
	case strings.HasSuffix(path, "/messages"):
		return intentAllowProtocol{list: "messages", text: "text", image: "image"}, true
	case strings.HasSuffix(path, ":generateContent"), strings.HasSuffix(path, ":streamGenerateContent"):
		return intentAllowProtocol{list: "contents"}, true
	}
	return intentAllowProtocol{}, false
}

// intentAllowText is the text an allowance may be judged on, or "" when the
// request gets none.
//
// A request is only ever allowed on text the model is certain to receive as
// the start of its one user message. The readers the keywords and Jev use are
// deliberately generous about where text may be; this one is the opposite. It
// reads the body itself, accepts the one standard shape of the endpoint the
// request came in on, and treats everything else as "not allowed" (keywords
// and Jev then judge it as before):
//   - a known endpoint, and the body field that endpoint keeps its messages
//     in. No other message field may be present next to it;
//   - a list that ends with the one user message. Ahead of it only plain
//     system messages may stand (see intentAllowSystemItem). A conversation
//     gets no allowance, and neither does a request with developer items in
//     the list: converters on the way upstream drop, lift out, merge and
//     re-role items - some turn a developer item into a user message - and
//     what the newest user message starts with can no longer be told from here;
//   - the endpoint's own way of carrying text (see intentAllowMessageText):
//     a string, or blocks that are only text and images of the endpoint's own
//     types. The first text block is the one judged: a prefix never limited
//     what follows it, so further text blocks (the labels batch jobs put
//     before each picture) change nothing;
//   - no key twice, and no key that differs from a standard one only in case,
//     in any object read here: decoders further on (encoding/json matches
//     field names case-insensitively, and the last one wins) would see another
//     value than this reader does;
//   - the text as it was sent. Injected blocks are not stripped the way they
//     are for keywords: removing a block from the middle could join two halves
//     into a prefix the message never started with.
//
// The returned string may share memory with the body; callers must not keep it.
func intentAllowText(endpoint string, body []byte) string {
	protocol, ok := intentAllowProtocolOf(endpoint)
	if !ok || len(body) == 0 {
		return ""
	}
	root := gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
	top, ok := intentAllowFields(root, "messages", "contents", "input", "prompt")
	if !ok {
		return ""
	}
	for name, value := range top {
		if name != protocol.list && value.Type != gjson.Null {
			return ""
		}
	}
	list := top[protocol.list]
	if list.Type == gjson.String {
		// Responses takes a bare string for input.
		if protocol.list == "input" {
			return strings.TrimSpace(list.String())
		}
		return ""
	}
	if !list.IsArray() {
		return ""
	}
	items := list.Array()
	if len(items) == 0 {
		return ""
	}
	for _, item := range items[:len(items)-1] {
		if !intentAllowSystemItem(item, protocol) {
			return ""
		}
	}
	message, ok := intentAllowFields(items[len(items)-1], "role", "type", "content", "parts")
	if !ok {
		return ""
	}
	if itemType := message["type"]; itemType.Exists() && (itemType.Type != gjson.String || (itemType.Str != "" && itemType.Str != "message")) {
		return ""
	}
	// Only Gemini lets the role be left out.
	if role := message["role"]; role.Exists() {
		if role.Type != gjson.String || role.Str != "user" {
			return ""
		}
	} else if protocol.list != "contents" {
		return ""
	}
	return intentAllowMessageText(message, protocol)
}

// intentAllowSystemItem reports whether a list item ahead of the user's
// message is a plain system message: role "system" on an OpenAI endpoint, with
// a string or nothing but text blocks of the endpoint's own type. Batch jobs
// routinely send one. Developer items stay out - some converters turn them
// into user messages - and so do Anthropic and Gemini, which keep system text
// outside the list.
func intentAllowSystemItem(item gjson.Result, protocol intentAllowProtocol) bool {
	if protocol.list == "contents" || protocol.image == "image" {
		return false
	}
	fields, ok := intentAllowFields(item, "role", "type", "content", "parts")
	if !ok || fields["parts"].Exists() {
		return false
	}
	if role := fields["role"]; role.Type != gjson.String || role.Str != "system" {
		return false
	}
	if itemType := fields["type"]; itemType.Exists() && (itemType.Type != gjson.String || (itemType.Str != "" && itemType.Str != "message")) {
		return false
	}
	content := fields["content"]
	if content.Type == gjson.String {
		return true
	}
	if !content.IsArray() {
		return false
	}
	for _, block := range content.Array() {
		parts, ok := intentAllowFields(block, "type", "text")
		if !ok {
			return false
		}
		if kind := parts["type"]; kind.Type != gjson.String || kind.Str != protocol.text {
			return false
		}
		if parts["text"].Type != gjson.String {
			return false
		}
	}
	return true
}

// intentAllowFields reads the named fields of a JSON object in one pass. It
// reports false when the value is not an object, when a named field appears
// twice, or when a key matches a named field only under case folding.
func intentAllowFields(object gjson.Result, names ...string) (map[string]gjson.Result, bool) {
	if !object.IsObject() {
		return nil, false
	}
	fields := make(map[string]gjson.Result, len(names))
	ok := true
	object.ForEach(func(key, value gjson.Result) bool {
		k := key.String()
		for _, name := range names {
			if k == name {
				if _, dup := fields[name]; dup {
					ok = false
				}
				fields[name] = value
			} else if strings.EqualFold(k, name) {
				ok = false
			}
		}
		return ok
	})
	return fields, ok
}

// intentAllowMessageText reads a user message's text the one way its
// protocol carries it, and returns "" for anything else:
//   - Chat Completions and Anthropic messages: "content", a string or blocks;
//   - Responses: "content", a string or blocks;
//   - Gemini: "parts".
//
// Every block must be a text block or an image of the protocol's type (for
// Gemini, a part with text, or with inline or file data and no text); the
// first text block is returned. The other protocol's field next to it, a bare
// string among the blocks, or a block of any other kind - which some converter
// may turn into text, or drop - all mean the message is not in its standard
// form.
func intentAllowMessageText(message map[string]gjson.Result, protocol intentAllowProtocol) string {
	field, other := "content", "parts"
	if protocol.list == "contents" {
		field, other = "parts", "content"
	}
	if message[other].Exists() {
		return ""
	}
	content := message[field]
	if content.Type == gjson.String {
		if protocol.list == "contents" {
			return ""
		}
		return strings.TrimSpace(content.String())
	}
	if !content.IsArray() {
		return ""
	}
	text, found := "", false
	for _, block := range content.Array() {
		fields, ok := intentAllowFields(block, "type", "text", "thought", "functionCall", "functionResponse", "inlineData", "inline_data", "fileData", "file_data")
		if !ok {
			return ""
		}
		kind := ""
		if blockType := fields["type"]; blockType.Exists() {
			if blockType.Type != gjson.String {
				return ""
			}
			kind = blockType.Str
		}
		blockText := fields["text"]
		if protocol.list == "contents" {
			if kind != "" || fields["thought"].Exists() || fields["functionCall"].Exists() || fields["functionResponse"].Exists() {
				return ""
			}
			if !blockText.Exists() {
				if fields["inlineData"].Exists() || fields["inline_data"].Exists() || fields["fileData"].Exists() || fields["file_data"].Exists() {
					continue
				}
				return ""
			}
		} else if kind != protocol.text {
			if kind != protocol.image {
				return ""
			}
			continue
		}
		if blockText.Type != gjson.String {
			return ""
		}
		if !found {
			text, found = strings.TrimSpace(blockText.String()), true
		}
	}
	return text
}

// ---- storage ----

type intentAllowPrefixStore interface {
	list(ctx context.Context) ([]IntentRouteAllowPrefix, error)
	create(ctx context.Context, prefix, normalized string, limit int) (*IntentRouteAllowPrefix, error)
	setEnabled(ctx context.Context, id int64, enabled bool) (*IntentRouteAllowPrefix, error)
	remove(ctx context.Context, id int64) error
	addHits(ctx context.Context, id, delta int64) error
}

// intentAllowTx runs fn inside one transaction.
type intentAllowTx func(ctx context.Context, fn func(db intentRouteHitDB) error) error

type pgIntentAllowPrefixStore struct {
	db intentRouteHitDB
	tx intentAllowTx
}

func newEntIntentAllowPrefixStore(client *dbent.Client) *pgIntentAllowPrefixStore {
	return &pgIntentAllowPrefixStore{db: client, tx: func(ctx context.Context, fn func(db intentRouteHitDB) error) error {
		tx, err := client.Tx(ctx)
		if err != nil {
			return err
		}
		if err := fn(tx.Client()); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}}
}

const intentAllowPrefixColumns = `id, prefix, normalized_prefix, enabled, hit_count, created_at, updated_at`

type intentAllowPrefixScanner interface{ Scan(dest ...any) error }

func scanIntentAllowPrefix(row intentAllowPrefixScanner) (*IntentRouteAllowPrefix, error) {
	var p IntentRouteAllowPrefix
	if err := row.Scan(&p.ID, &p.Prefix, &p.NormalizedPrefix, &p.Enabled, &p.HitCount, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

// queryOneIntentAllowPrefix returns nil without an error when no row came back.
func queryOneIntentAllowPrefix(ctx context.Context, db intentRouteHitDB, query string, args ...any) (*IntentRouteAllowPrefix, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return nil, rows.Err()
	}
	item, err := scanIntentAllowPrefix(rows)
	if err != nil {
		return nil, err
	}
	return item, rows.Err()
}

func (p *pgIntentAllowPrefixStore) list(ctx context.Context) ([]IntentRouteAllowPrefix, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT `+intentAllowPrefixColumns+` FROM intent_route_allow_prefixes ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := []IntentRouteAllowPrefix{}
	for rows.Next() {
		item, err := scanIntentAllowPrefix(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	return items, rows.Err()
}

// create serializes on an advisory lock so two admins cannot both take the
// last free slot: the count below is read after the lock is held.
func (p *pgIntentAllowPrefixStore) create(ctx context.Context, prefix, normalized string, limit int) (*IntentRouteAllowPrefix, error) {
	var created *IntentRouteAllowPrefix
	err := p.tx(ctx, func(db intentRouteHitDB) error {
		if _, err := db.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(intentAllowPrefixLockID)); err != nil {
			return err
		}
		count, err := queryIntentAllowCount(ctx, db)
		if err != nil {
			return err
		}
		item, err := queryOneIntentAllowPrefix(ctx, db,
			`INSERT INTO intent_route_allow_prefixes (prefix, normalized_prefix) SELECT $1::text, $2::text WHERE $3::bigint < $4::bigint
ON CONFLICT (normalized_prefix) DO NOTHING RETURNING `+intentAllowPrefixColumns, prefix, normalized, count, int64(limit))
		if err != nil {
			return err
		}
		if item == nil {
			// Nothing inserted: either the text exists already or the table is full.
			exists, err := queryIntentAllowExists(ctx, db, normalized)
			if err != nil {
				return err
			}
			if exists {
				return errIntentAllowPrefixDuplicate
			}
			return errIntentAllowPrefixLimit
		}
		created = item
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func queryIntentAllowCount(ctx context.Context, db intentRouteHitDB) (int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT COUNT(*) FROM intent_route_allow_prefixes`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var count int64
	if rows.Next() {
		if err := rows.Scan(&count); err != nil {
			return 0, err
		}
	}
	return count, rows.Err()
}

func queryIntentAllowExists(ctx context.Context, db intentRouteHitDB, normalized string) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT 1 FROM intent_route_allow_prefixes WHERE normalized_prefix = $1`, normalized)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	exists := rows.Next()
	return exists, rows.Err()
}

func (p *pgIntentAllowPrefixStore) setEnabled(ctx context.Context, id int64, enabled bool) (*IntentRouteAllowPrefix, error) {
	item, err := queryOneIntentAllowPrefix(ctx, p.db,
		`UPDATE intent_route_allow_prefixes SET enabled = $2, updated_at = NOW() WHERE id = $1 RETURNING `+intentAllowPrefixColumns, id, enabled)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, errIntentAllowPrefixNotFound
	}
	return item, nil
}

func (p *pgIntentAllowPrefixStore) remove(ctx context.Context, id int64) error {
	item, err := queryOneIntentAllowPrefix(ctx, p.db, `DELETE FROM intent_route_allow_prefixes WHERE id = $1 RETURNING `+intentAllowPrefixColumns, id)
	if err != nil {
		return err
	}
	if item == nil {
		return errIntentAllowPrefixNotFound
	}
	return nil
}

// addHits adds to the stored count; an entry deleted meanwhile updates nothing.
func (p *pgIntentAllowPrefixStore) addHits(ctx context.Context, id, delta int64) error {
	_, err := p.db.ExecContext(ctx, `UPDATE intent_route_allow_prefixes SET hit_count = hit_count + $2 WHERE id = $1`, id, delta)
	return err
}

// ---- background worker: hit counts and the periodic snapshot reload ----

// intentAllowWorker counts hits in memory and adds them to the table every few
// seconds, and reloads the snapshot on its own clock so an idle instance still
// follows a change made elsewhere. One goroutine does both, plus the final
// flush on Stop, so a flush in flight is always finished before the last one.
type intentAllowWorker struct {
	store       intentAllowPrefixStore
	reload      func(ctx context.Context) error
	flushEvery  time.Duration
	reloadEvery time.Duration
	opTimeout   time.Duration

	mu      sync.Mutex
	pending map[int64]int64
	started bool
	stopped bool
	stop    chan struct{}
	done    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	lastErr error
}

func newIntentAllowWorker(store intentAllowPrefixStore, reload func(ctx context.Context) error) *intentAllowWorker {
	ctx, cancel := context.WithCancel(context.Background())
	return &intentAllowWorker{
		store: store, reload: reload,
		flushEvery: intentAllowFlushEvery, reloadEvery: intentAllowReloadEvery, opTimeout: intentAllowOpTimeout,
		pending: make(map[int64]int64), stop: make(chan struct{}), done: make(chan struct{}), ctx: ctx, cancel: cancel,
	}
}

func (w *intentAllowWorker) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.stopped {
		return
	}
	w.started = true
	go w.run()
}

// add counts one hit; after Stop nothing more is admitted.
func (w *intentAllowWorker) add(id int64) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if !w.stopped {
		w.pending[id]++
	}
	w.mu.Unlock()
}

func (w *intentAllowWorker) run() {
	defer close(w.done)
	w.reloadOnce()
	flush := time.NewTicker(w.flushEvery)
	defer flush.Stop()
	reload := time.NewTicker(w.reloadEvery)
	defer reload.Stop()
	for {
		select {
		case <-w.stop:
			err := w.flush()
			w.mu.Lock()
			w.lastErr = err
			w.mu.Unlock()
			return
		case <-flush.C:
			_ = w.flush()
		case <-reload.C:
			w.reloadOnce()
		}
	}
}

func (w *intentAllowWorker) reloadOnce() {
	if w.reload == nil {
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, w.opTimeout)
	defer cancel()
	_ = w.reload(ctx)
}

// flush writes what was counted since the last one. An increment that
// certainly did not commit (not sent yet, or refused with a retryable
// SQLSTATE) goes back for the next round; one whose outcome is unknown is
// dropped, so a count can fall short but is never added twice.
func (w *intentAllowWorker) flush() error {
	w.mu.Lock()
	batch := w.pending
	w.pending = make(map[int64]int64)
	w.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(batch))
	for id := range batch {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	ctx, cancel := context.WithTimeout(w.ctx, w.opTimeout)
	defer cancel()
	var firstErr error
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			// Out of time: the rest was never sent.
			w.requeue(batch, ids[i:])
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		err := w.store.addHits(ctx, id, batch[id])
		if err == nil {
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
		if retryableIntentHitError(err) {
			w.requeue(batch, ids[i:i+1])
			continue
		}
		slog.Warn("intent_route.allow_prefix_hits_dropped", "prefix_id", id, "hits", batch[id], "error", err)
	}
	return firstErr
}

func (w *intentAllowWorker) requeue(batch map[int64]int64, ids []int64) {
	w.mu.Lock()
	for _, id := range ids {
		w.pending[id] += batch[id]
	}
	w.mu.Unlock()
}

// Stop refuses further hits, lets the goroutine finish what it is doing and
// write the last batch, and reports that write's error.
func (w *intentAllowWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if !w.stopped {
		w.stopped = true
		close(w.stop)
		if !w.started {
			close(w.done)
		}
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		w.cancel()
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.lastErr
	case <-ctx.Done():
		w.cancel()
		return ctx.Err()
	}
}

// ---- service: snapshot and request path ----

// reloadAllowPrefixes is the one way a snapshot is published: at start, on the
// worker's clock, and after an admin change. The lock spans query and publish,
// so a query that started earlier can never overwrite a newer result.
func (s *IntentRouterService) reloadAllowPrefixes(ctx context.Context) error {
	if s == nil || s.allowStore == nil {
		return nil
	}
	s.allowMu.Lock()
	defer s.allowMu.Unlock()
	items, err := s.allowStore.list(ctx)
	if err != nil {
		slog.Warn("intent_route.allow_prefix_load_failed", "error", err)
		return err
	}
	s.allowPrefixes.Store(newIntentAllowSnapshot(items))
	return nil
}

// allowPrefixHit reports whether the request's newest user message starts
// with an enabled allow prefix, and counts the hit.
func (s *IntentRouterService) allowPrefixHit(in IntentRouteInput, view intentRequestView) bool {
	snap := s.allowPrefixes.Load()
	if snap == nil || len(snap.entries) == 0 {
		return false
	}
	id, ok := snap.match(intentAllowText(in.Endpoint, view.body))
	if !ok {
		return false
	}
	s.allowWorker.add(id)
	return true
}

// testAllowPrefix answers the admin test from the stored entries, not this
// instance's snapshot, and counts nothing.
func (s *IntentRouterService) testAllowPrefix(ctx context.Context, text string) (int64, bool, error) {
	if s.allowStore == nil {
		return 0, false, nil
	}
	items, err := s.allowStore.list(ctx)
	if err != nil {
		return 0, false, infraerrors.ServiceUnavailable("INTENT_ALLOW_PREFIX_UNAVAILABLE", "allow prefixes could not be loaded")
	}
	id, ok := newIntentAllowSnapshot(items).match(text)
	return id, ok, nil
}

// ---- admin ----

func (s *IntentRouterService) intentAllowStoreOrErr() (intentAllowPrefixStore, error) {
	if s == nil || s.allowStore == nil {
		return nil, infraerrors.ServiceUnavailable("INTENT_ALLOW_PREFIX_UNAVAILABLE", "allow prefixes need the database")
	}
	return s.allowStore, nil
}

// IntentAllowPrefixLimit is the most entries that may exist, disabled included.
func (s *IntentRouterService) IntentAllowPrefixLimit() int { return intentAllowPrefixLimit }

// ListAllowPrefixes returns every entry, newest first.
func (s *IntentRouterService) ListAllowPrefixes(ctx context.Context) ([]IntentRouteAllowPrefix, error) {
	store, err := s.intentAllowStoreOrErr()
	if err != nil {
		return nil, err
	}
	return store.list(ctx)
}

// applyAllowPrefixes makes a committed change live on this instance before
// the admin is told it succeeded.
func (s *IntentRouterService) applyAllowPrefixes(ctx context.Context) error {
	loadCtx, cancel := context.WithTimeout(ctx, intentAllowOpTimeout)
	defer cancel()
	if err := s.reloadAllowPrefixes(loadCtx); err != nil {
		return infraerrors.ServiceUnavailable("INTENT_ALLOW_PREFIX_SAVED_NOT_APPLIED", "saved, but not in effect yet; it will be once the next reload succeeds")
	}
	return nil
}

// CreateAllowPrefix adds an entry, enabled.
func (s *IntentRouterService) CreateAllowPrefix(ctx context.Context, prefix string) (*IntentRouteAllowPrefix, error) {
	store, err := s.intentAllowStoreOrErr()
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(prefix, "\x00", ""), ""))
	if utf8.RuneCountInString(prefix) > intentAllowPrefixMaxRunes {
		return nil, infraerrors.BadRequest("INTENT_ALLOW_PREFIX_TOO_LONG", "the prefix is longer than 512 characters")
	}
	normalized := normalizeIntentAllowText(prefix, 0)
	if utf8.RuneCountInString(normalized) < intentAllowPrefixMinRunes {
		return nil, infraerrors.BadRequest("INTENT_ALLOW_PREFIX_TOO_SHORT", "the prefix needs at least 20 characters")
	}
	item, err := store.create(ctx, prefix, normalized, intentAllowPrefixLimit)
	switch {
	case errors.Is(err, errIntentAllowPrefixDuplicate):
		return nil, infraerrors.Conflict("INTENT_ALLOW_PREFIX_DUPLICATE", "this prefix already exists")
	case errors.Is(err, errIntentAllowPrefixLimit):
		return nil, infraerrors.BadRequest("INTENT_ALLOW_PREFIX_LIMIT", "no more than 200 prefixes")
	case err != nil:
		return nil, err
	}
	if err := s.applyAllowPrefixes(ctx); err != nil {
		return nil, err
	}
	return item, nil
}

// SetAllowPrefixEnabled switches an entry on or off.
func (s *IntentRouterService) SetAllowPrefixEnabled(ctx context.Context, id int64, enabled bool) (*IntentRouteAllowPrefix, error) {
	store, err := s.intentAllowStoreOrErr()
	if err != nil {
		return nil, err
	}
	item, err := store.setEnabled(ctx, id, enabled)
	if errors.Is(err, errIntentAllowPrefixNotFound) {
		return nil, infraerrors.NotFound("INTENT_ALLOW_PREFIX_NOT_FOUND", "prefix not found")
	}
	if err != nil {
		return nil, err
	}
	if err := s.applyAllowPrefixes(ctx); err != nil {
		return nil, err
	}
	return item, nil
}

// DeleteAllowPrefix removes an entry.
func (s *IntentRouterService) DeleteAllowPrefix(ctx context.Context, id int64) error {
	store, err := s.intentAllowStoreOrErr()
	if err != nil {
		return err
	}
	err = store.remove(ctx, id)
	if errors.Is(err, errIntentAllowPrefixNotFound) {
		return infraerrors.NotFound("INTENT_ALLOW_PREFIX_NOT_FOUND", "prefix not found")
	}
	if err != nil {
		return err
	}
	return s.applyAllowPrefixes(ctx)
}
