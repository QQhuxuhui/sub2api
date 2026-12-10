package service

import (
	"context"
	"math"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/cachesim"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// OpenAICacheSimWindow 是账号滚动窗口（衰减计数器）的当前值：Total 为总输入
// （OpenAI 口径，含缓存读），Cached 为展示给客户的缓存读。
type OpenAICacheSimWindow struct {
	Total     float64
	Cached    float64
	UpdatedAt time.Time
}

// Ratio 返回窗口内的展示缓存率（0~1），窗口为空时返回 -1。
func (w OpenAICacheSimWindow) Ratio() float64 {
	if w.Total <= 0 {
		return -1
	}
	return w.Cached / w.Total
}

// OpenAICacheSimWindowStore 存放每个账号的滚动窗口，多实例共享（Redis 实现见 repository）。
type OpenAICacheSimWindowStore interface {
	Add(ctx context.Context, accountID int64, total, cached int, halfLife time.Duration) error
	Peek(ctx context.Context, accountID int64, halfLife time.Duration) (OpenAICacheSimWindow, error)
}

// openAICacheSimStore 是进程级窗口存储句柄：响应改写层由无状态的纯函数构造，
// 拿不到 service 实例，故与 Codex 身份开关一样发布为进程级快照。
var openAICacheSimStore atomic.Pointer[openAICacheSimStoreHolder]

type openAICacheSimStoreHolder struct {
	store OpenAICacheSimWindowStore
}

// SetOpenAICacheSimWindowStore 发布窗口存储（装配期调用一次）。
func SetOpenAICacheSimWindowStore(store OpenAICacheSimWindowStore) {
	openAICacheSimStore.Store(&openAICacheSimStoreHolder{store: store})
}

func currentOpenAICacheSimStore() OpenAICacheSimWindowStore {
	if holder := openAICacheSimStore.Load(); holder != nil {
		return holder.store
	}
	return nil
}

// simulateOpenAICachedTokens 是纯决策函数：给定账号配置、当前窗口、这一笔的原始
// (total, cached) 与一个 [0,1) 随机数，返回模拟后的 cached。
//
// 规则（grill 定稿）：
//   - 上游 cached 为 0 或 prompt 不足 1024 的请求不碰：首轮对话零缓存是真实世界的硬约束。
//   - 目标在 [lo, hi] 内随机取；需要的 cached = 目标×(窗口总量+本笔总量) − 窗口缓存量。
//   - 单笔上限：不超过 prompt 的 cap%；向下取到 128 的倍数；只往上拉不往下压。
func simulateOpenAICachedTokens(cfg OpenAICacheSimConfig, win OpenAICacheSimWindow, rawTotal, rawCached, rawCreation int, rnd float64) int {
	if !cfg.Enabled || rawCached <= 0 || rawTotal < openAICacheSimMinPromptTokens || rawCached >= rawTotal {
		return rawCached
	}
	if rnd < 0 || rnd >= 1 || math.IsNaN(rnd) {
		rnd = 0.5
	}
	target := (cfg.Lo + rnd*(cfg.Hi-cfg.Lo)) / 100
	want := target*(win.Total+float64(rawTotal)) - win.Cached
	// Cached reads and cache creation occupy disjoint input buckets.
	limit := min(float64(rawTotal)*cfg.Cap/100, float64(max(rawTotal-max(rawCreation, 0), 0)))
	if want > limit {
		want = limit
	}
	sim := int(math.Floor(want/openAICacheSimGranularity)) * openAICacheSimGranularity
	if sim <= rawCached {
		return rawCached
	}
	if sim > rawTotal {
		sim = rawTotal
	}
	return sim
}

// openAICacheSimRequest 是一次请求的模拟器：绑定账号配置、请求状态与窗口存储。
type openAICacheSimRequest struct {
	accountID int64
	cfg       OpenAICacheSimConfig
	state     *cachesim.State
	store     OpenAICacheSimWindowStore
	ctx       context.Context
	// smooth is the intent-routing cache smoothing plan (nil when off); the
	// simulator then also runs for accounts without their own simulation.
	smooth *IntentCacheSmoothPlan
	// user is the by-user simulation plan of an active user (nil: account
	// simulation). Its decision replaces the account's and does not stack
	// smoothing; smoothing still records the shown value.
	user        *OpenAICacheSimUserPlan
	userStore   OpenAICacheSimUserStore
	reachable   int
	userCounted bool
	// boostZero: the account lets the by-user simulation lift zero cache
	// reads (see openai_cache_sim_zero_upstream.go).
	boostZero bool
	// sseEventType / bufferedTerminal tell successTerminal what the
	// transport knows about a payload without a type.
	sseFrame         bool
	sseEventType     string
	bufferedTerminal string
	// exit is the exit simulation plan (openai_cache_exit_sim.go); when set,
	// it alone decides and the other simulations do not act.
	exit *OpenAIExitCacheSimPlan
}

// openAICacheSimForRequest 在账号开了模拟且请求 context 带状态时返回模拟器，否则 nil。
func openAICacheSimForRequest(c *gin.Context, account *Account) *openAICacheSimRequest {
	if c == nil || c.Request == nil || account == nil {
		return nil
	}
	if exit := OpenAIExitCacheSimPlanFromContext(c.Request.Context()); exit != nil && account.IsOpenAI() {
		state := cachesim.FromContext(c.Request.Context())
		if state == nil {
			return nil
		}
		return &openAICacheSimRequest{
			accountID: account.ID,
			state:     state,
			ctx:       c.Request.Context(),
			exit:      exit,

			bufferedTerminal: openAICacheSimBufferedTerminalFrom(c),
		}
	}
	cfg := account.OpenAICacheSimulation()
	smooth := IntentCacheSmoothPlanFromContext(c.Request.Context())
	if user := OpenAICacheSimUserPlanFromContext(c.Request.Context()); user != nil && account.IsOpenAI() {
		if user.Kind == OpenAICacheSimUserOff {
			return nil
		}
		state := cachesim.FromContext(c.Request.Context())
		if state == nil {
			return nil
		}
		return &openAICacheSimRequest{
			accountID: account.ID,
			cfg:       cfg,
			state:     state,
			store:     currentOpenAICacheSimStore(),
			ctx:       c.Request.Context(),
			smooth:    smooth,
			user:      user,
			userStore: currentOpenAICacheSimUserStore(),
			boostZero: account.OpenAICacheSimBoostZeroUpstream(),

			bufferedTerminal: openAICacheSimBufferedTerminalFrom(c),
		}
	}
	if !cfg.Enabled && smooth == nil {
		return nil
	}
	state := cachesim.FromContext(c.Request.Context())
	if state == nil {
		return nil
	}
	return &openAICacheSimRequest{
		accountID: account.ID,
		cfg:       cfg,
		state:     state,
		store:     currentOpenAICacheSimStore(),
		ctx:       c.Request.Context(),
		smooth:    smooth,
	}
}

// decide 做出（或复用）这一笔的决策。窗口读取失败时保守地不加码。
// responsesShape reports the usage is in the Responses shape; only then may
// the by-user simulation lift it (the account simulation ignores it).
// zeroOK lets the by-user simulation lift a zero (see openAICacheSimUserUsageGate).
func (r *openAICacheSimRequest) decide(rawTotal, rawCached, rawCreation int, responsesShape, zeroOK bool) int {
	if r == nil {
		return rawCached
	}
	if r.exit != nil {
		return r.decideExit(rawTotal, rawCached, rawCreation)
	}
	if r.user != nil {
		decided := false
		sim := r.state.Decide(rawTotal, rawCached, func(total, cached int) int {
			decided = true
			return r.simulateUserZero(total, cached, rawCreation, responsesShape, zeroOK)
		})
		if decided {
			r.state.SetUserResult(r.reachable, r.userCounted)
		}
		return sim
	}
	return r.state.Decide(rawTotal, rawCached, func(total, cached int) int {
		sim := r.simulateAccount(total, cached, rawCreation)
		if r.smooth != nil {
			// Smoothing: the cache rate the client saw on the previous turn,
			// as if there had been no intent-routing switch. The baseline is
			// committed from the final usage the client gets (commitShown).
			if prevCached, prevTotal, ok := r.smooth.PrevShown(r.accountID); ok {
				sim = max(sim, intentCacheSmoothCandidate(prevCached, prevTotal, total, rawCreation))
			}
		}
		return sim
	})
}

// simulateAccount is the account's own simulation (its switch, its window).
func (r *openAICacheSimRequest) simulateAccount(total, cached, rawCreation int) int {
	if !r.cfg.Enabled || cached <= 0 || total < openAICacheSimMinPromptTokens {
		return cached
	}
	var win OpenAICacheSimWindow
	if r.store != nil {
		ctx := r.ctx
		if ctx == nil || ctx.Err() != nil {
			ctx = context.Background()
		}
		peekCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 300*time.Millisecond)
		defer cancel()
		w, err := r.store.Peek(peekCtx, r.accountID, r.cfg.HalfLife())
		if err != nil {
			logger.L().Warn("openai_cache_sim.window_peek_failed",
				zap.Int64("account_id", r.accountID), zap.Error(err))
			return cached
		}
		win = w
	}
	return simulateOpenAICachedTokens(r.cfg, win, total, cached, rawCreation, rand.Float64())
}

// commitShown records, for cache smoothing, the final usage the client gets:
// its raw total input and the cache reads it shows.
func (r *openAICacheSimRequest) commitShown(total, shown int) {
	if r == nil || r.smooth == nil || r.state.Excluded() {
		return
	}
	r.smooth.Commit(r.accountID, total, shown)
}

// apply 把一个 usage 的 (total, cached) 映射为模拟值：未决策时先决策。
func (r *openAICacheSimRequest) apply(total, cached, creation int, responsesShape bool) (int, bool) {
	return r.applyZero(total, cached, creation, responsesShape, false)
}

// applyZero is apply with the by-user lift-from-zero permission of this usage.
func (r *openAICacheSimRequest) applyZero(total, cached, creation int, responsesShape, zeroOK bool) (int, bool) {
	if r == nil || total <= 0 || r.state.Excluded() {
		return cached, false
	}
	if !r.state.Decided() {
		sim := r.decide(total, cached, creation, responsesShape, zeroOK)
		return sim, sim != cached
	}
	return r.state.Apply(total, cached)
}

// openAICacheSimUsagePrefixes 是载荷里 usage 对象可能出现的位置，与缓存写入抹除一致。
var openAICacheSimUsagePrefixes = []string{"usage", "response.usage", "message.usage"}

// applyJSON 改写 JSON 文档里所有 usage 对象的缓存读字段。
// anthropicShape 为 true 时 usage 是 Anthropic 口径（input_tokens 与 cache_read_input_tokens 互斥），
// 加码要从 input_tokens 扣到 cache_read_input_tokens；否则是 OpenAI 口径（cached 是 input 的子集），
// 只改 cached_tokens，总量不动。
func (r *openAICacheSimRequest) applyJSON(data []byte, anthropicShape bool) []byte {
	if r == nil {
		return data
	}
	observeOpenAICacheSimState(r.state, data)
	if r.state.Excluded() {
		return data
	}
	updated := data
	// Only smoothing decides on a usage without a cache-read field, and only on
	// a final one: a streamed intermediate usage must not fix the decision.
	// The final usage is also what the smoothing baseline records: the
	// response's own usage when the payload carries one (conversions output
	// that one), otherwise the first usage found.
	final := r.smooth != nil && openAICacheSimTerminalPayload(data)
	commitPrefix := ""
	if final {
		if gjson.GetBytes(data, "response.usage").IsObject() {
			commitPrefix = "response.usage"
		}
	}
	// By-user requests decide only on a successful final usage
	// (openai_cache_sim_zero_upstream.go).
	success := (r.user != nil || r.exit != nil) && r.successTerminal(data)
	if success && !r.state.Decided() && openAICacheSimFrameHasReadConflict(data) {
		success = false
	}
	committed := false
	for _, prefix := range openAICacheSimUsagePrefixes {
		usage := gjson.GetBytes(updated, prefix)
		if !usage.IsObject() {
			continue
		}
		commit := final && !committed && (commitPrefix == "" || commitPrefix == prefix)
		updated = r.applyUsageAtWith(updated, prefix, usage, anthropicShape, final, commit, success)
		committed = committed || commit
	}
	if success {
		r.commitExitFrom(updated)
	}
	return updated
}

// openAICacheSimTerminalPayload reports whether a payload carries the final
// usage of a response: a terminal Responses event, a complete non-streaming
// Responses or Chat body, the usage chunk that ends a Chat stream, or a
// complete or closing Anthropic message.
func openAICacheSimTerminalPayload(data []byte) bool {
	root := gjson.ParseBytes(data)
	switch root.Get("type").String() {
	case "response.completed", "response.incomplete", "response.failed", "response.done", "message", "message_delta":
		return true
	case "":
		switch root.Get("object").String() {
		case "response", "chat.completion":
			return true
		case "chat.completion.chunk":
			return root.Get("usage").IsObject()
		}
	}
	return false
}

// fillMissing lets smoothing decide on a final usage without a cache-read
// field; commit records the usage as the smoothing baseline.
func (r *openAICacheSimRequest) applyUsageAt(data []byte, prefix string, usage gjson.Result, anthropicShape, fillMissing, commit bool) []byte {
	return r.applyUsageAtWith(data, prefix, usage, anthropicShape, fillMissing, commit, false)
}

// applyUsageAtWith is applyUsageAt; success reports the payload carries a
// successful final usage, which by-user requests need to decide on.
func (r *openAICacheSimRequest) applyUsageAtWith(data []byte, prefix string, usage gjson.Result, anthropicShape, fillMissing, commit, success bool) []byte {
	setInt := func(doc []byte, path string, v int) []byte {
		if next, err := sjson.SetBytes(doc, path, v); err == nil {
			return next
		}
		return doc
	}
	if anthropicShape {
		input := usage.Get("input_tokens")
		cacheRead := usage.Get("cache_read_input_tokens")
		if !input.Exists() || (!cacheRead.Exists() && !fillMissing) || r.exitUsageGate(success) {
			return data
		}
		creation := int(usage.Get("cache_creation_input_tokens").Int())
		total := int(input.Int()) + int(cacheRead.Int()) + creation
		sim, changed := r.apply(total, int(cacheRead.Int()), creation, false)
		if commit {
			r.commitShown(total, sim)
		}
		if !changed {
			return data
		}
		delta := sim - int(cacheRead.Int())
		data = setInt(data, prefix+".cache_read_input_tokens", sim)
		return setInt(data, prefix+".input_tokens", max(int(input.Int())-delta, 0))
	}

	// OpenAI 口径：总量字段 + 缓存读字段（子集）。
	totalField := ""
	for _, f := range []string{"input_tokens", "prompt_tokens"} {
		if usage.Get(f).Exists() {
			totalField = f
			break
		}
	}
	if totalField == "" {
		return data
	}
	total := int(usage.Get(totalField).Int())
	cachedField := ""
	for _, f := range []string{
		"input_tokens_details.cached_tokens",
		"prompt_tokens_details.cached_tokens",
		"cache_read_input_tokens",
		"cache_read_tokens",
		"cached_tokens",
	} {
		if usage.Get(f).Exists() {
			cachedField = f
			break
		}
	}
	// A by-user lift from zero may also fill in a missing cache-read field,
	// on a successful final usage only.
	zeroFill := success && r.user != nil && r.boostZero
	// An exit decision always writes the field of a successful final usage,
	// even 0 (openai_cache_exit_sim.go).
	exitFill := success && r.exit != nil
	missing := cachedField == ""
	if cachedField == "" {
		if !fillMissing && !zeroFill && !exitFill {
			return data
		}
		// The cached count lives under the total's details object.
		if totalField == "prompt_tokens" {
			cachedField = "prompt_tokens_details.cached_tokens"
		} else {
			cachedField = "input_tokens_details.cached_tokens"
		}
	}
	cached := int(usage.Get(cachedField).Int())
	responsesShape := totalField == "input_tokens" && !usage.Get("prompt_tokens").Exists() && !usage.Get("cache_read_input_tokens").Exists()
	sim, changed := cached, false
	if hold, zeroOK := r.openAICacheSimUserUsageGate(usage, cached, success); !hold && !r.exitUsageGate(success) {
		sim, changed = r.applyZero(total, cached, openAICacheCreationTokensFromUsage(usage), responsesShape, zeroOK)
	}
	if commit {
		r.commitShown(total, sim)
	}
	if !changed && !(missing && exitFill && r.state.Decided() && !r.state.Excluded()) {
		return data
	}
	return setInt(data, prefix+"."+cachedField, sim)
}

// applyResponsesUsage 改写 typed Responses usage（复制后修改，不动计费快照）。
// terminal reports the usage is a response's final one; only then may
// smoothing decide on a usage without details (see applyJSON).
func (r *openAICacheSimRequest) applyResponsesUsage(usage *apicompat.ResponsesUsage, terminal bool) *apicompat.ResponsesUsage {
	if r == nil || usage == nil || r.exit != nil || (usage.InputTokensDetails == nil && (r.smooth == nil || !terminal)) {
		return usage
	}
	cached := 0
	if usage.InputTokensDetails != nil {
		cached = usage.InputTokensDetails.CachedTokens
	}
	sim, changed := r.apply(usage.InputTokens, cached, usage.CacheCreationInputTokens, true)
	if terminal {
		r.commitShown(usage.InputTokens, sim)
	}
	if !changed {
		return usage
	}
	result := *usage
	var details apicompat.ResponsesInputTokensDetails
	if usage.InputTokensDetails != nil {
		details = *usage.InputTokensDetails
	}
	details.CachedTokens = sim
	result.InputTokensDetails = &details
	return &result
}

// applyChatUsage 改写 typed Chat Completions usage。
// A Chat usage only ever comes final (the complete body or the stream's last
// chunk), so smoothing may decide on one without details.
func (r *openAICacheSimRequest) applyChatUsage(usage *apicompat.ChatUsage) *apicompat.ChatUsage {
	if r == nil || usage == nil || r.exit != nil || (usage.PromptTokensDetails == nil && r.smooth == nil) {
		return usage
	}
	cached, creation := 0, 0
	if d := usage.PromptTokensDetails; d != nil {
		cached, creation = d.CachedTokens, max(d.CacheCreationTokens, d.CacheWriteTokens)
	}
	sim, changed := r.apply(usage.PromptTokens, cached, creation, false)
	r.commitShown(usage.PromptTokens, sim)
	if !changed {
		return usage
	}
	result := *usage
	var details apicompat.ChatTokenDetails
	if usage.PromptTokensDetails != nil {
		details = *usage.PromptTokensDetails
	}
	details.CachedTokens = sim
	result.PromptTokensDetails = &details
	return &result
}

// openAICacheSimRecord 是落库时解析出的模拟结果。
type openAICacheSimRecord struct {
	// Active 为 true 表示这一笔参与了模拟（账号开了开关且是文本请求）。
	Active    bool
	RawTotal  int
	RawCached int
	SimCached int
	cfg       OpenAICacheSimConfig
	// Reachable is the by-user simulation's reachable cache reads (nil: not
	// a by-user request).
	Reachable *int
}

// Changed 报告模拟是否真的改了数字。
func (rec openAICacheSimRecord) Changed() bool {
	return rec.Active && rec.SimCached != rec.RawCached
}

// openAICacheSimEligibleResult 判断这笔用量是否属于「文本对话」：生图、视频、音频、
// 搜索、embeddings 一律不参与模拟，也不计入窗口。
func openAICacheSimEligibleResult(result *OpenAIForwardResult, inboundEndpoint string) bool {
	return openAICacheSimEligibleResultWith(result, inboundEndpoint, false)
}

// openAICacheSimEligibleResultWith is openAICacheSimEligibleResult; allowSearch
// keeps search requests in, as the response rewrite does
// (openAICacheSimExcludedOutput only excludes image generation). Cache
// smoothing uses it so the client's and the billed numbers agree.
func openAICacheSimEligibleResultWith(result *OpenAIForwardResult, inboundEndpoint string, allowSearch bool) bool {
	if result == nil {
		return false
	}
	if result.ImageCount > 0 || result.VideoCount > 0 || result.AudioUsage != nil {
		return false
	}
	if !allowSearch && (result.SearchCount > 0 || result.WebSearchCalls > 0) {
		return false
	}
	// WS 一条连接多轮对话，共用一个 request context，与「每请求一次决策」的模型不匹配；
	// 所有 WS 改写路径显式关闭模拟，这里同样排除，两边一致。
	if result.OpenAIWSMode {
		return false
	}
	if result.Usage.ImageOutputTokens > 0 || result.Usage.ImageInputTokens > 0 {
		return false
	}
	if isOpenAIEmbeddingsEndpoint(inboundEndpoint) {
		return false
	}
	return true
}

func isOpenAIEmbeddingsEndpoint(endpoint string) bool {
	return len(endpoint) >= len("embeddings") && containsFold(endpoint, "embeddings")
}

func containsFold(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if 'A' <= a && a <= 'Z' {
				a += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// resolveOpenAICacheSimForRecord 在 RecordUsage 里解析模拟结果：优先沿用改写层已做的
// 决策；改写层没见过 usage（极少数路径）时在这里决策，并把窗口推进一步。
//
// apiKey (may be nil) identifies the downstream user: requests of a user under
// the by-user simulation take its path, and the user's current-hour totals
// also count what the account simulation recorded for them.
func (s *OpenAIGatewayService) resolveOpenAICacheSimForRecord(ctx context.Context, account *Account, apiKey *APIKey, result *OpenAIForwardResult, inboundEndpoint string) openAICacheSimRecord {
	if account != nil && result != nil && account.IsOpenAI() {
		if exit := OpenAIExitCacheSimPlanFromContext(ctx); exit != nil {
			return s.resolveOpenAIExitCacheSimForRecord(ctx, exit, account, result, inboundEndpoint)
		}
		if plan := OpenAICacheSimUserPlanFromContext(ctx); plan != nil {
			return s.resolveOpenAICacheSimUserForRecord(ctx, plan, account, result, inboundEndpoint)
		}
	}
	rec := s.resolveOpenAICacheSimAccountForRecord(ctx, account, result, inboundEndpoint)
	if account != nil && result != nil && apiKey != nil && account.IsOpenAI() {
		if mode := resolveOpenAICacheSimUserMode(ctx, s.openAICacheSimSettingRepo(), apiKey.UserID); mode.Active {
			// Compatibility entries and non-text requests of an active user:
			// the dashboard counts them, so the user's hour does too.
			countOpenAICacheSimUser(ctx, apiKey.UserID, mode.Config, rec.RawTotal, rec.SimCached, true)
		}
	}
	return rec
}

// resolveOpenAICacheSimAccountForRecord is the account simulation's recording
// (unchanged behaviour).
func (s *OpenAIGatewayService) resolveOpenAICacheSimAccountForRecord(ctx context.Context, account *Account, result *OpenAIForwardResult, inboundEndpoint string) openAICacheSimRecord {
	rec := openAICacheSimRecord{}
	if account == nil || result == nil {
		return rec
	}
	cfg := account.OpenAICacheSimulation()
	rec.cfg = cfg
	total := result.Usage.InputTokens
	cached := result.Usage.CacheReadInputTokens
	rec.RawTotal, rec.RawCached, rec.SimCached = total, cached, cached
	smoothing := IntentCacheSmoothPlanFromContext(ctx) != nil
	if (!cfg.Enabled && !smoothing) || !openAICacheSimEligibleResultWith(result, inboundEndpoint, smoothing) {
		return rec
	}
	state := cachesim.FromContext(ctx)
	if state == nil {
		logger.L().Debug("openai_cache_sim.state_missing", zap.Int64("account_id", account.ID))
		return rec
	}
	if state.Excluded() {
		return rec
	}
	store := s.openAICacheSimStore()
	rec.Active = true
	switch {
	case state.IsApplied(total, cached):
		// 若调用方在解析前已改写，沿用共享状态里的原始值。
		rawTotal, rawCached, simCached, _ := state.Snapshot()
		rec.RawTotal, rec.RawCached, rec.SimCached = rawTotal, rawCached, simCached
	case !state.Decided():
		// 改写层没看到过 usage（客户端拿到的是原样），落库也不改，只把原始值计入窗口。
		logger.L().Debug("openai_cache_sim.undecided_at_record", zap.Int64("account_id", account.ID))
		rec.Active = false
	default:
		simCached, ok := state.Apply(total, cached)
		if !ok {
			rawTotal, rawCached, _, _ := state.Snapshot()
			if rawTotal != total || rawCached != cached {
				// 改写层看到的 usage 与最终计费 usage 不一致：客户端拿到的是原样，这里也不改。
				logger.L().Warn("openai_cache_sim.usage_mismatch",
					zap.Int64("account_id", account.ID),
					zap.Int("rewrite_total", rawTotal), zap.Int("rewrite_cached", rawCached),
					zap.Int("billing_total", total), zap.Int("billing_cached", cached))
				rec.Active = false
				return rec
			}
		}
		rec.SimCached = simCached
	}
	// Only an account with its own simulation keeps a window; it counts the
	// final (also smoothed) number the client saw.
	if store != nil && cfg.Enabled {
		addCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
		defer cancel()
		if err := store.Add(addCtx, account.ID, rec.RawTotal, rec.SimCached, cfg.HalfLife()); err != nil {
			logger.L().Warn("openai_cache_sim.window_add_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}
	}
	return rec
}

func (s *OpenAIGatewayService) openAICacheSimStore() OpenAICacheSimWindowStore {
	if s != nil && s.cacheSimStore != nil {
		return s.cacheSimStore
	}
	return currentOpenAICacheSimStore()
}

// SetOpenAICacheSimWindowStore 注入窗口存储（装配期）。同时发布进程级快照供改写层使用。
func (s *OpenAIGatewayService) SetOpenAICacheSimWindowStore(store OpenAICacheSimWindowStore) {
	if s == nil {
		return
	}
	s.cacheSimStore = store
	SetOpenAICacheSimWindowStore(store)
}
