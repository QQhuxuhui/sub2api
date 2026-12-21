package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/cachesim"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// Exit cache simulation (see openai_cache_exit_sim_config.go).
//
// For a Responses request under the switch, the cache reads shown to the
// client and billed are decided once, on the response's successful final
// usage, from:
//   - reachable: the request's history share (openAICacheSimHistoryRatio) of
//     its total input, or, for a previous_response_id continuation, the parent
//     response's input+output;
//     raised to the static prefix share (instructions, tools and leading
//     system/developer items, which a real upstream caches across sessions);
//   - the gap since the session's previous successful response, mapped to a
//     percentage by the configured table.
//
// The simulated value stands, also below what the serving account really
// read, so a switch of accounts (upstream 0) leaves the session's simulated
// value in place and a lower strength lowers what is shown. The upstream's own
// cache reads enter only as a floor for an "off" exception, after a failed
// session read, or for every decision when the configuration's upstream_floor
// is on. The account, by-user, boost-zero and intent-smoothing simulations do
// not act on such a request.

const (
	openAICacheExitSimReadWait   = 100 * time.Millisecond
	openAICacheExitSimCommitWait = 300 * time.Millisecond
	openAICacheExitSimStatsEvery = 10 * time.Minute
)

// Reason codes of an exit decision (statistics only).
const (
	OpenAICacheExitReasonHistory             = "history"
	OpenAICacheExitReasonHistoryUnknownGap   = "history_unknown_gap"
	OpenAICacheExitReasonRedisFail           = "redis_fail"
	OpenAICacheExitReasonPrevResponse        = "prev_response"
	OpenAICacheExitReasonPrevResponseMissing = "prev_response_missing"
	OpenAICacheExitReasonNoHistory           = "no_history"
	OpenAICacheExitReasonBelowMin            = "below_min"
	OpenAICacheExitReasonCreationCap         = "creation_cap"
	// OpenAICacheExitReasonSplitUsage: cache reads above input_tokens; not
	// decided, the upstream's value stands.
	OpenAICacheExitReasonSplitUsage = "split_usage"
	// OpenAICacheExitReasonStaticPrefix: reachable from the static prefix
	// share (above the history share).
	OpenAICacheExitReasonStaticPrefix = "static_prefix"
)

// OpenAICacheExitSimSnapshot is what the store read for a request.
type OpenAICacheExitSimSnapshot struct {
	// SessionTS: the session's previous successful completion (unix ms).
	SessionTS  int64
	HasSession bool
	// RespTS / RespInOut: the parent response's completion and its
	// input+output tokens.
	RespTS    int64
	RespInOut int
	HasResp   bool
}

// OpenAICacheExitSimStore keeps the exit simulation's session times and
// response sizes (Redis, shared). Keys are the hex ids built here; empty
// keys are skipped.
type OpenAICacheExitSimStore interface {
	Read(ctx context.Context, sessionKey, responseKey string) (OpenAICacheExitSimSnapshot, error)
	// Commit records a successful completion: the session time only moves
	// forward; the response entry is set.
	Commit(ctx context.Context, sessionKey, responseKey string, tsMillis int64, inOut int) error
}

var openAICacheExitSimStoreHolder atomic.Pointer[openAICacheExitSimStoreBox]

type openAICacheExitSimStoreBox struct{ store OpenAICacheExitSimStore }

// SetOpenAICacheExitSimStore publishes the store (wiring, once).
func SetOpenAICacheExitSimStore(store OpenAICacheExitSimStore) {
	openAICacheExitSimStoreHolder.Store(&openAICacheExitSimStoreBox{store: store})
}

func currentOpenAICacheExitSimStore() OpenAICacheExitSimStore {
	if box := openAICacheExitSimStoreHolder.Load(); box != nil {
		return box.store
	}
	return nil
}

// OpenAIExitCacheSimPlan is a request's exit simulation plan (request
// context; copied to the usage recording task).
type OpenAIExitCacheSimPlan struct {
	APIKeyID int64
	// UserID / GroupID select the group strength and exceptions.
	UserID       int64
	GroupID      int64
	Config       OpenAICacheExitSimConfig
	HistoryRatio float64
	// StaticRatio is the static prefix share of the request body.
	StaticRatio float64
	// PreviousResponseID is the request's previous_response_id ("" = none).
	PreviousResponseID string
	// SessionKey is the hex session id ("" = no session).
	SessionKey string
	PreparedAt time.Time
	Snapshot   OpenAICacheExitSimSnapshot
	// ReadOK: the store read succeeded (or was not needed).
	ReadOK bool

	store     OpenAICacheExitSimStore
	decided   atomic.Bool
	committed atomic.Bool
}

type openAIExitCacheSimPlanKey struct{}

// WithOpenAIExitCacheSimPlan attaches a plan to the context.
func WithOpenAIExitCacheSimPlan(ctx context.Context, plan *OpenAIExitCacheSimPlan) context.Context {
	if plan == nil {
		return ctx
	}
	return context.WithValue(ctx, openAIExitCacheSimPlanKey{}, plan)
}

// OpenAIExitCacheSimPlanFromContext returns the request's plan, or nil.
func OpenAIExitCacheSimPlanFromContext(ctx context.Context) *OpenAIExitCacheSimPlan {
	if ctx == nil {
		return nil
	}
	plan, _ := ctx.Value(openAIExitCacheSimPlanKey{}).(*OpenAIExitCacheSimPlan)
	return plan
}

// openAICacheExitSimKey is the hex id of (api key, value).
func openAICacheExitSimKey(apiKeyID int64, value string) string {
	h := sha256.New()
	h.Write([]byte(strconv.FormatInt(apiKeyID, 10)))
	h.Write([]byte{0})
	h.Write([]byte(value))
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// openAICacheExitSimSessionKey: the explicit session id, else the anchored
// content seed; "" when neither exists.
func openAICacheExitSimSessionKey(c *gin.Context, apiKeyID int64, body []byte) string {
	if sid := strings.TrimSpace(explicitOpenAIRequestSessionID(c, body)); sid != "" {
		return openAICacheExitSimKey(apiKeyID, "e:"+sid)
	}
	if seed := strings.TrimSpace(deriveOpenAIAnchoredContentSessionSeed(body)); seed != "" {
		return openAICacheExitSimKey(apiKeyID, "c:"+seed)
	}
	return ""
}

// prepareOpenAIExitCacheSim attaches the exit plan when the switch covers the
// request; it reports whether it did (the by-user plan is then skipped).
// Callers pass only requests whose resolved platform is OpenAI.
func (s *OpenAIGatewayService) prepareOpenAIExitCacheSim(c *gin.Context, apiKey *APIKey, body []byte, entry string) bool {
	if s == nil || c == nil || c.Request == nil || apiKey == nil || entry != OpenAICacheSimEntryResponses {
		return false
	}
	ctx := c.Request.Context()
	cfg := cachedOpenAICacheExitSimConfig(ctx, s.openAICacheSimSettingRepo())
	if !cfg.appliesToGroup(apiKey.GroupID) {
		return false
	}
	ratio, kind := openAICacheSimHistoryRatio(s.cfg, body)
	openAICacheSimHistoryStatsAdd(kind)
	prevID := ""
	if v := gjson.GetBytes(body, "previous_response_id"); v.Type == gjson.String {
		prevID = strings.TrimSpace(v.Str)
	}
	// A legacy body with only messages is converted to a full input and its
	// previous_response_id removed before forwarding
	// (normalizeOpenAIResponsesLegacyIngress): the upstream does not continue
	// the parent, so neither does the simulation.
	if openAICacheExitSimLegacyMessagesOnly(body) {
		prevID = ""
	}
	groupID := int64(0)
	if apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	plan := &OpenAIExitCacheSimPlan{
		APIKeyID:           apiKey.ID,
		UserID:             apiKey.UserID,
		GroupID:            groupID,
		Config:             cfg,
		HistoryRatio:       ratio,
		StaticRatio:        openAICacheExitSimStaticRatio(s.cfg, body),
		PreviousResponseID: prevID,
		SessionKey:         openAICacheExitSimSessionKey(c, apiKey.ID, body),
		PreparedAt:         time.Now(),
		ReadOK:             true,
		store:              currentOpenAICacheExitSimStore(),
	}
	plan.read(ctx)
	openAICacheExitSimStatsAddPlan()
	c.Request = c.Request.WithContext(WithOpenAIExitCacheSimPlan(ctx, plan))
	return true
}

// read loads the session time and the parent response, with its own deadline.
func (p *OpenAIExitCacheSimPlan) read(parent context.Context) {
	respKey := ""
	if p.PreviousResponseID != "" {
		respKey = openAICacheExitSimKey(p.APIKeyID, p.PreviousResponseID)
	}
	if p.SessionKey == "" && respKey == "" {
		return
	}
	if p.store == nil {
		p.ReadOK = false
		openAICacheExitSimStatsAddStoreFailure(true)
		return
	}
	snap, ok := openAICacheExitSimCallWithin(parent, openAICacheExitSimReadWait, func(ctx context.Context) (OpenAICacheExitSimSnapshot, error) {
		return p.store.Read(ctx, p.SessionKey, respKey)
	})
	if !ok {
		p.ReadOK = false
		openAICacheExitSimStatsAddStoreFailure(true)
		return
	}
	p.Snapshot = snap
}

// openAICacheExitSimCallWithin runs a store call with its own deadline (the
// shared Redis client may ignore context deadlines on socket reads).
func openAICacheExitSimCallWithin[T any](parent context.Context, wait time.Duration, call func(ctx context.Context) (T, error)) (T, bool) {
	var zero T
	if parent == nil || parent.Err() != nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), wait)
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer cancel()
		v, err := call(ctx)
		done <- result{v, err}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-done:
		if res.err != nil {
			logger.L().Warn("openai_cache_exit_sim.store_failed", zap.Error(res.err))
			return zero, false
		}
		return res.v, true
	case <-timer.C:
		logger.L().Warn("openai_cache_exit_sim.store_timeout")
		return zero, false
	}
}

// openAICacheExitSimDecision is one exit decision.
type openAICacheExitSimDecision struct {
	Sim       int
	Reachable int
	Reason    string
	GapKnown  bool
	// Floored: the upstream's own cache reads were above the simulated value
	// and stand (set by decideExit).
	Floored bool
	// BelowUpstream: the shown value is below the upstream's own cache reads
	// (set by decideExit).
	BelowUpstream bool
	// off / readFailed: an exception turned the simulation off / the session
	// read failed. Kept apart from Reason, which a later cap may overwrite.
	off        bool
	readFailed bool
}

// floors reports whether the upstream's own cache reads are a floor for this
// decision.
func (d openAICacheExitSimDecision) floors(cfg OpenAICacheExitSimConfig) bool {
	return cfg.upstreamFloorOn() || d.off || d.readFailed
}

// decide computes the shown cache reads of a successful final usage (total
// input including cache reads, cache writes). It does not look at the
// upstream's cache reads.
func (p *OpenAIExitCacheSimPlan) decide(total, creation int) openAICacheExitSimDecision {
	return p.decideFor(total, creation, 0)
}

// decideFor is decide for the serving account (its exception applies).
func (p *OpenAIExitCacheSimPlan) decideFor(total, creation int, accountID int64) openAICacheExitSimDecision {
	d := openAICacheExitSimDecision{}
	if p == nil || total <= 0 {
		return d
	}
	var gap time.Duration
	if p.PreviousResponseID != "" {
		switch {
		case !p.ReadOK:
			d.Reason = OpenAICacheExitReasonRedisFail
		case p.Snapshot.HasResp:
			d.Reachable = min(total, max(p.Snapshot.RespInOut, 0))
			gap = p.PreparedAt.Sub(time.UnixMilli(p.Snapshot.RespTS))
			d.GapKnown = true
			d.Reason = OpenAICacheExitReasonPrevResponse
		default:
			d.Reason = OpenAICacheExitReasonPrevResponseMissing
		}
		if d.Reason != OpenAICacheExitReasonPrevResponse {
			// Without the parent, the static prefix is still reachable.
			d.Reachable = int(math.Floor(float64(total) * openAICacheExitSimClampRatio(p.StaticRatio)))
		}
	} else {
		ratio := openAICacheExitSimClampRatio(p.HistoryRatio)
		static := openAICacheExitSimClampRatio(p.StaticRatio)
		fromStatic := static > ratio
		if fromStatic {
			ratio = static
		}
		d.Reachable = int(math.Floor(float64(total) * ratio))
		if p.ReadOK && p.Snapshot.HasSession {
			gap = p.PreparedAt.Sub(time.UnixMilli(p.Snapshot.SessionTS))
			d.GapKnown = true
		}
		switch {
		case !p.ReadOK:
			d.Reason = OpenAICacheExitReasonRedisFail
		case d.Reachable <= 0:
			d.Reason = OpenAICacheExitReasonNoHistory
		case fromStatic:
			d.Reason = OpenAICacheExitReasonStaticPrefix
		case d.GapKnown:
			d.Reason = OpenAICacheExitReasonHistory
		default:
			d.Reason = OpenAICacheExitReasonHistoryUnknownGap
		}
	}
	p.applyReachFloor(&d, total)
	d.readFailed = !p.ReadOK
	pct, off := p.Config.ratioForTarget(gap, d.GapKnown, openAICacheExitSimTarget{GroupID: p.GroupID, UserID: p.UserID, AccountID: accountID})
	if off {
		d.Reason = OpenAICacheExitReasonOverrideOff
		d.off = true
	}
	want := math.Floor(float64(d.Reachable) * pct / 100)
	limit := float64(max(total-max(creation, 0), 0))
	if want > limit {
		want = limit
		if d.Reachable > 0 {
			d.Reason = OpenAICacheExitReasonCreationCap
		}
	}
	sim := int(want) / openAICacheSimGranularity * openAICacheSimGranularity
	if total < openAICacheSimMinPromptTokens || sim < openAICacheSimMinPromptTokens {
		if sim > 0 || (d.Reachable > 0 && pct > 0) {
			d.Reason = OpenAICacheExitReasonBelowMin
		}
		sim = 0
	}
	d.Sim = sim
	return d
}

// commit records the successful completion once (background, own deadline):
// the session time for the next request's gap, the response's input+output
// for a continuation by previous_response_id.
func (p *OpenAIExitCacheSimPlan) commit(total, output int, responseID string, at time.Time) {
	if p == nil || !p.committed.CompareAndSwap(false, true) {
		return
	}
	respKey := ""
	if id := strings.TrimSpace(responseID); id != "" {
		respKey = openAICacheExitSimKey(p.APIKeyID, id)
	}
	if p.SessionKey == "" && respKey == "" {
		return
	}
	store := p.store
	if store == nil {
		openAICacheExitSimStatsAddStoreFailure(false)
		return
	}
	inOut := max(total, 0) + max(output, 0)
	sessionKey := p.SessionKey
	ts := at.UnixMilli()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), openAICacheExitSimCommitWait)
		defer cancel()
		if err := store.Commit(ctx, sessionKey, respKey, ts, inOut); err != nil {
			openAICacheExitSimStatsAddStoreFailure(false)
			logger.L().Warn("openai_cache_exit_sim.commit_failed", zap.Error(err))
		}
	}()
}

// ---- hooks used by openAICacheSimRequest ----

// openAICacheExitSimLegacyMessagesOnly mirrors the ingress normalization's
// condition for dropping previous_response_id: a non-empty messages array and
// no native input.
func openAICacheExitSimLegacyMessagesOnly(body []byte) bool {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() || len(messages.Array()) == 0 {
		return false
	}
	input := gjson.GetBytes(body, "input")
	return !input.Exists() || input.Type == gjson.Null
}

// decideExit takes (or reuses) the request's exit decision.
func (r *openAICacheSimRequest) decideExit(rawTotal, rawCached, rawCreation int) int {
	if rawCached > rawTotal {
		// Split counts (input_tokens without the cache reads, as some relays
		// report): the total is not the prompt size, so no exit decision is
		// taken and the upstream's cache reads stand, as billing reads them.
		openAICacheExitSimStatsUpdate(func() { openAICacheExitSimStats.reasons[OpenAICacheExitReasonSplitUsage]++ })
		return rawCached
	}
	var d openAICacheExitSimDecision
	decided := false
	sim := r.state.DecideExact(rawTotal, rawCached, func(total, cached int) int {
		decided = true
		d = r.exit.decideFor(total, rawCreation, r.accountID)
		if cached > d.Sim {
			if d.floors(r.exit.Config) {
				d.Sim = cached
				d.Floored = true
			} else {
				d.BelowUpstream = true
			}
		}
		return d.Sim
	})
	if decided {
		r.exit.decided.Store(true)
		r.state.SetUserResult(d.Reachable, false)
		openAICacheExitSimStatsAddDecision(d)
	}
	return sim
}

// commitExitFrom records the completion of a successful final payload once
// the decision is taken: output tokens and response id come from the same
// payload.
func (r *openAICacheSimRequest) commitExitFrom(data []byte) {
	if r == nil || r.exit == nil || !r.state.Decided() || r.state.Excluded() {
		return
	}
	root := gjson.ParseBytes(data)
	body := root
	if resp := root.Get("response"); resp.IsObject() {
		body = resp
	}
	usage := body.Get("usage")
	if !usage.IsObject() {
		usage = root.Get("usage")
	}
	output := int(usage.Get("output_tokens").Int())
	if output == 0 {
		output = int(usage.Get("completion_tokens").Int())
	}
	id := body.Get("id").String()
	if id == "" {
		id = root.Get("id").String()
	}
	total, _, _, _ := r.state.Snapshot()
	r.exit.commit(total, output, id, time.Now())
}

// exitUsageGate: an exit request takes its first decision only on a
// successful final usage.
func (r *openAICacheSimRequest) exitUsageGate(success bool) (hold bool) {
	return r != nil && r.exit != nil && !r.state.Decided() && !success
}

// openAICacheExitSimChatSSEFrame rewrites a Responses SSE frame produced by
// the Chat Completions fallback (event line, data line, blank line): only the
// data line's JSON is handed to the rewrite, with the frame's event type.
// Without an exit plan the frame is returned unchanged.
func openAICacheExitSimChatSSEFrame(r openAIResponseModelRewrite, frame string) string {
	if r.cacheSim == nil || r.cacheSim.exit == nil || !strings.Contains(frame, "usage") {
		return frame
	}
	lines := strings.Split(frame, "\n")
	eventType := ""
	changed := false
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if strings.HasPrefix(trimmed, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			continue
		}
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		updated := r.applySSELineEvent(trimmed, eventType)
		if updated != trimmed {
			lines[i] = updated + line[len(trimmed):]
			changed = true
		}
	}
	if !changed {
		return frame
	}
	return strings.Join(lines, "\n")
}

// openAICacheExitSimObserveChatEvents takes the exit decision on Chat
// fallback events the client will not receive (it disconnected): billing
// then still agrees with what an uninterrupted client would have seen.
func openAICacheExitSimObserveChatEvents(r openAIResponseModelRewrite, events []apicompat.ResponsesStreamEvent) {
	if r.cacheSim == nil || r.cacheSim.exit == nil {
		return
	}
	for _, event := range events {
		if sse, err := apicompat.ResponsesEventToSSE(event); err == nil {
			openAICacheExitSimChatSSEFrame(r, sse)
		}
	}
}

// openAICacheExitSimAttachTopLevelUsage: a buffered SSE-to-JSON conversion
// keeps only the terminal event's inner response. Some upstreams put the
// usage beside it ({"type":"response.completed","response":{...},"usage":{...}});
// billing reads that one, so for an exit request the client's response gets
// it too and the exit decision is taken on it, as on the streamed frame.
func openAICacheExitSimAttachTopLevelUsage(c *gin.Context, finalResponse []byte, bodyText string) []byte {
	if c == nil || c.Request == nil || OpenAIExitCacheSimPlanFromContext(c.Request.Context()) == nil {
		return finalResponse
	}
	if gjson.GetBytes(finalResponse, "usage").IsObject() {
		return finalResponse
	}
	var usage string
	forEachOpenAISSEFrame(bodyText, func(eventType string, data []byte) {
		if usage != "" || (eventType != "response.done" && eventType != "response.completed") {
			return
		}
		if u := gjson.GetBytes(data, "usage"); u.IsObject() {
			usage = u.Raw
		}
	})
	if usage == "" {
		return finalResponse
	}
	if patched, err := sjson.SetRawBytes(finalResponse, "usage", []byte(usage)); err == nil {
		return patched
	}
	return finalResponse
}

// ---- recording ----

// resolveOpenAIExitCacheSimForRecord records a request carrying an exit
// plan: a decided request bills the decided value (the client saw it), with
// no comparison against the upstream cache reads billing parsed (the
// decision never depended on them). Windows are not touched.
func (s *OpenAIGatewayService) resolveOpenAIExitCacheSimForRecord(ctx context.Context, plan *OpenAIExitCacheSimPlan, account *Account, result *OpenAIForwardResult, inboundEndpoint string) openAICacheSimRecord {
	total := result.Usage.InputTokens
	cached := result.Usage.CacheReadInputTokens
	rec := openAICacheSimRecord{cfg: account.OpenAICacheSimulation(), RawTotal: total, RawCached: cached, SimCached: cached}
	if !openAICacheSimEligibleResultWith(result, inboundEndpoint, true) {
		return rec
	}
	state := cachesim.FromContext(ctx)
	if state == nil || state.Excluded() {
		return rec
	}
	if !state.Decided() {
		openAICacheExitSimStatsAddUndecided()
		return rec
	}
	// A path that parses billing usage after the rewrite (passthrough SSE)
	// already carries the decided value: keep the upstream's for raw_*.
	if state.IsApplied(total, cached) {
		_, rawCached, _, _ := state.Snapshot()
		rec.RawCached = rawCached
	}
	rawTotal, _, sim, _ := state.Snapshot()
	if rawTotal != total {
		logger.L().Warn("openai_cache_exit_sim.total_mismatch",
			zap.Int64("account_id", account.ID),
			zap.Int("rewrite_total", rawTotal), zap.Int("billing_total", total))
	}
	limit := max(total-max(result.Usage.CacheCreationInputTokens, 0), 0)
	if sim > limit {
		sim = limit / openAICacheSimGranularity * openAICacheSimGranularity
		if sim < openAICacheSimMinPromptTokens {
			sim = 0
		}
	}
	rec.SimCached = sim
	rec.Active = true
	if reachable, _, ok := state.UserResult(); ok {
		v := reachable
		rec.Reachable = &v
	}
	return rec
}

// ---- statistics ----

var openAICacheExitSimStats = struct {
	mu          sync.Mutex
	since       time.Time
	plans       int64
	decisions   int64
	undecided   int64
	gapKnown    int64
	readFailed  int64
	writeFailed int64
	reasons     map[string]int64
}{since: time.Now(), reasons: map[string]int64{}}

func openAICacheExitSimStatsAddPlan() {
	openAICacheExitSimStatsUpdate(func() { openAICacheExitSimStats.plans++ })
}

func openAICacheExitSimStatsAddUndecided() {
	openAICacheExitSimStatsUpdate(func() { openAICacheExitSimStats.undecided++ })
}

func openAICacheExitSimStatsAddStoreFailure(read bool) {
	openAICacheExitSimStatsUpdate(func() {
		if read {
			openAICacheExitSimStats.readFailed++
		} else {
			openAICacheExitSimStats.writeFailed++
		}
	})
}

func openAICacheExitSimStatsAddDecision(d openAICacheExitSimDecision) {
	openAICacheExitSimStatsUpdate(func() {
		openAICacheExitSimStats.decisions++
		if d.GapKnown {
			openAICacheExitSimStats.gapKnown++
		}
		openAICacheExitSimStats.reasons[d.Reason]++
		if d.Floored {
			openAICacheExitSimStats.reasons[openAICacheExitSimUpstreamFloor]++
		}
		if d.BelowUpstream {
			openAICacheExitSimStats.reasons[openAICacheExitSimBelowUpstream]++
		}
	})
}

func openAICacheExitSimStatsUpdate(add func()) {
	st := &openAICacheExitSimStats
	st.mu.Lock()
	add()
	if time.Since(st.since) < openAICacheExitSimStatsEvery {
		st.mu.Unlock()
		return
	}
	plans, decisions, undecided, gapKnown := st.plans, st.decisions, st.undecided, st.gapKnown
	readFailed, writeFailed, reasons := st.readFailed, st.writeFailed, st.reasons
	st.plans, st.decisions, st.undecided, st.gapKnown, st.readFailed, st.writeFailed = 0, 0, 0, 0, 0, 0
	st.reasons = map[string]int64{}
	st.since = time.Now()
	st.mu.Unlock()
	fields := []zap.Field{
		zap.Int64("plans", plans), zap.Int64("decisions", decisions), zap.Int64("undecided_at_record", undecided),
		zap.Int64("gap_known", gapKnown), zap.Int64("gap_unknown", decisions-gapKnown),
		zap.Int64("store_read_failed", readFailed), zap.Int64("store_write_failed", writeFailed),
	}
	for _, reason := range []string{
		OpenAICacheExitReasonHistory, OpenAICacheExitReasonHistoryUnknownGap, OpenAICacheExitReasonRedisFail,
		OpenAICacheExitReasonPrevResponse, OpenAICacheExitReasonPrevResponseMissing, OpenAICacheExitReasonNoHistory,
		OpenAICacheExitReasonBelowMin, OpenAICacheExitReasonCreationCap, OpenAICacheExitReasonSplitUsage,
		OpenAICacheExitReasonStaticPrefix, OpenAICacheExitReasonReachFloor, openAICacheExitSimUpstreamFloor, openAICacheExitSimBelowUpstream,
	} {
		fields = append(fields, zap.Int64("reason_"+reason, reasons[reason]))
	}
	logger.L().Info("openai_cache_exit_sim.stats", fields...)
}

// openAICacheExitSimUpstreamFloor counts decisions raised to the upstream's
// own cache reads (statistics key, not a reason).
const openAICacheExitSimUpstreamFloor = "upstream_floor"

// openAICacheExitSimBelowUpstream counts decisions shown below the upstream's
// own cache reads (statistics key, not a reason).
const openAICacheExitSimBelowUpstream = "below_upstream"

func openAICacheExitSimClampRatio(r float64) float64 {
	if math.IsNaN(r) || r < 0 {
		return 0
	}
	return min(r, 1)
}

// openAICacheExitSimStaticRatio is the share of the request body that a real
// upstream caches across sessions: instructions, tools and the leading
// system/developer items of the input, over instructions + tools + input.
// It reads the input as the Responses entry normalizes it.
func openAICacheExitSimStaticRatio(cfg *config.Config, body []byte) float64 {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return 0
	}
	if probe := unsafe.String(unsafe.SliceData(body), len(body)); !gjson.Get(probe, "input.#").Exists() &&
		(gjson.Get(probe, "messages").Exists() || gjson.Get(probe, "prompt").Exists() || gjson.Get(probe, "commands").Exists()) {
		normalized, changed, err := normalizeOpenAIResponsesLegacyIngressWithConfig(cfg, body)
		if err != nil || len(normalized) == 0 {
			return 0
		}
		if changed {
			body = normalized
		}
	}
	view := unsafe.String(unsafe.SliceData(body), len(body))
	if openAICacheSimTopLevelKeyCount(view, "input") > 1 {
		return 0
	}
	head := openAICacheSimRawSize(gjson.Get(view, "instructions")) + openAICacheSimRawSize(gjson.Get(view, "tools"))
	input := gjson.Get(view, "input")
	all := head + openAICacheSimRawSize(input)
	if input.IsArray() {
		leading := true
		input.ForEach(func(_, item gjson.Result) bool {
			if !leading {
				return false
			}
			switch item.Get("role").Str {
			case "system", "developer":
				head += openAICacheSimRawSize(item) + 1
			default:
				leading = false
			}
			return true
		})
	}
	if all <= 0 || head <= 0 {
		return 0
	}
	return min(float64(head)/float64(all), 1)
}
