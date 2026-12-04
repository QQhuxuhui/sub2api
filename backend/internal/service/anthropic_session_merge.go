package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// Decisions on a request. Everything but candidate is a skip reason.
const (
	anthropicSessionMergeCandidate = "candidate"

	anthropicSessionMergeSkipInactive       = "inactive_at_entry"
	anthropicSessionMergeSkipTooLarge       = "body_too_large"
	anthropicSessionMergeSkipUAFiltered     = "ua_filtered"
	anthropicSessionMergeSkipClaudeCLI      = "claude_cli"
	anthropicSessionMergeSkipSessionHeader  = "session_header"
	anthropicSessionMergeSkipCCProxied      = "claude_code_proxied"
	anthropicSessionMergeSkipMetadataCase   = "metadata_case"
	anthropicSessionMergeSkipDuplicateKey   = "duplicate_key"
	anthropicSessionMergeSkipMetadataType   = "metadata_type"
	anthropicSessionMergeSkipUserIDType     = "user_id_type"
	anthropicSessionMergeSkipHasSession     = "has_session"
	anthropicSessionMergeSkipUnknownUserID  = "unknown_user_id"
	anthropicSessionMergeSkipNoFirstUser    = "no_first_user"
	anthropicSessionMergeMaxBodyBytes       = 1 << 20
	anthropicSessionMergeClaudeCLIUAPrefix  = "claude-cli/"
	anthropicSessionMergeSessionSeedPrefix  = "anon-merge|"
	anthropicSessionMergeDeviceSeedPrefix   = "anon-merge-device|"
	anthropicSessionMergeSessionIDLogPrefix = 8
)

// anthropicSessionMergeAfterDecideHook lets tests publish a setting between
// a decision and its registration. Nil in production.
var anthropicSessionMergeAfterDecideHook func()

var anthropicSessionMergeHexUserID = regexp.MustCompile(`^[0-9a-fA-F]{8,128}$`)

// AnthropicSessionMergeRequest is the per-request state frozen at entry and
// shared by every group the request goes through.
type AnthropicSessionMergeRequest struct {
	svc      *AnthropicSessionMergeService
	arrival  time.Time
	tooLarge bool
	ua       string
	uaLower  string
	header   http.Header
	body     []byte
	model    string

	evalOnce    sync.Once
	decision    string
	systemCanon string
	bucketHash  uint64

	mu              sync.Mutex
	disabled        bool
	forwardOK       bool
	first           *AnthropicSessionMergeScope
	inflightCounted bool
	disabledCounted bool
}

type anthropicSessionMergeInjection struct {
	preHash string
	postLen int
	postSum [32]byte
}

// AnthropicSessionMergeScope is the decision for one request in one group.
type AnthropicSessionMergeScope struct {
	GroupID  int64
	APIKeyID int64
	Mode     string
	UserID   string // synthetic metadata.user_id

	req           *AnthropicSessionMergeRequest
	decision      string
	windowMinutes int
	buckets       int
	windowIndex   int64
	bucket        int
	sessionID     string
	seedKey       uint64
	sessionKey    uint64

	outboundOnce atomic.Bool
	appliedOnce  atomic.Bool

	mu              sync.Mutex
	forwardInjected bool
	last            *anthropicSessionMergeInjection
}

type anthropicSessionMergeRequestKey struct{}
type anthropicSessionMergeScopeKey struct{}

// WithAnthropicSessionMergeRequest stores the request state; nil means the
// feature was off everywhere when the request arrived.
func WithAnthropicSessionMergeRequest(ctx context.Context, req *AnthropicSessionMergeRequest) context.Context {
	return context.WithValue(ctx, anthropicSessionMergeRequestKey{}, req)
}

func anthropicSessionMergeRequestFromContext(ctx context.Context) *AnthropicSessionMergeRequest {
	if ctx == nil {
		return nil
	}
	req, _ := ctx.Value(anthropicSessionMergeRequestKey{}).(*AnthropicSessionMergeRequest)
	return req
}

// WithAnthropicSessionMergeScope stores the scope; nil turns the feature off
// for this request, overriding a scope set for an earlier group.
func WithAnthropicSessionMergeScope(ctx context.Context, scope *AnthropicSessionMergeScope) context.Context {
	return context.WithValue(ctx, anthropicSessionMergeScopeKey{}, scope)
}

func anthropicSessionMergeScopeFromContext(ctx context.Context) *AnthropicSessionMergeScope {
	if ctx == nil {
		return nil
	}
	scope, _ := ctx.Value(anthropicSessionMergeScopeKey{}).(*AnthropicSessionMergeScope)
	return scope
}

// Capture freezes what the decision needs, before the body can be rewritten
// and before any wait. rawLen is the length of the body as read from the
// client. Nil when no group has the feature on: such a request stays skipped
// for its whole life even if a group is turned on while it waits.
func (s *AnthropicSessionMergeService) Capture(c *gin.Context, body []byte, rawLen int, now time.Time) *AnthropicSessionMergeRequest {
	if s == nil || c == nil || c.Request == nil {
		return nil
	}
	snapshot := s.currentSnapshot(c.Request.Context())
	if snapshot == nil || !snapshot.anyEnabled {
		return nil
	}
	req := &AnthropicSessionMergeRequest{svc: s, arrival: now}
	if rawLen > anthropicSessionMergeMaxBodyBytes || len(body) > anthropicSessionMergeMaxBodyBytes {
		req.tooLarge = true
		return req
	}
	req.ua = c.Request.Header.Get("User-Agent")
	req.uaLower = strings.ToLower(strings.TrimSpace(req.ua))
	req.header = c.Request.Header
	req.body = body
	req.model = gjson.GetBytes(body, "model").String()
	return req
}

// ScopeFor decides for the group the scheduler will use. Nil when the group
// does not have the feature on for this subject, or the request is skipped.
func (s *AnthropicSessionMergeService) ScopeFor(ctx context.Context, groupID *int64, userID, apiKeyID int64, resolveGroup func(context.Context, *int64) *int64) *AnthropicSessionMergeScope {
	if s == nil || groupID == nil {
		return nil
	}
	snapshot := s.currentSnapshot(ctx)
	if snapshot == nil || !snapshot.anyEnabled {
		return nil
	}
	if resolveGroup != nil {
		groupID = resolveGroup(ctx, groupID)
		if groupID == nil {
			return nil
		}
	}
	req := anthropicSessionMergeRequestFromContext(ctx)
	var scope *AnthropicSessionMergeScope
	for attempt := 0; ; attempt++ {
		scope = s.decide(snapshot, *groupID, userID, apiKeyID, req)
		if scope == nil {
			return nil
		}
		if scope.decision != anthropicSessionMergeCandidate || scope.Mode != AnthropicSessionMergeModeApply {
			break
		}
		if anthropicSessionMergeAfterDecideHook != nil {
			anthropicSessionMergeAfterDecideHook()
		}
		// An apply scope is registered as in flight under the lock that
		// publishes snapshots, and only if the snapshot it was decided on is
		// still current: once stats show a new config id with nothing in
		// flight, no request can still start injecting under the old one.
		s.publishMu.Lock()
		current := s.snapshot.Load()
		if current == snapshot {
			req.mu.Lock()
			if !req.inflightCounted {
				req.inflightCounted = true
				s.stats.addInflight(1)
			}
			req.mu.Unlock()
			s.publishMu.Unlock()
			break
		}
		s.publishMu.Unlock()
		snapshot = current
		if snapshot == nil || !snapshot.anyEnabled {
			return nil
		}
		if attempt >= 2 {
			// The setting keeps changing under this request: do not inject.
			scope = s.decide(snapshot, *groupID, userID, apiKeyID, req)
			if scope == nil {
				return nil
			}
			if scope.Mode == AnthropicSessionMergeModeApply {
				scope.Mode = AnthropicSessionMergeModeObserve
			}
			break
		}
	}
	s.stats.recordDecision(scope, scope.decision)
	scope.log(ctx, userID)
	if scope.decision != anthropicSessionMergeCandidate {
		return nil
	}
	return scope
}

// decide builds the scope for one snapshot without touching any counter. Nil
// when the group does not have the feature on for this subject.
func (s *AnthropicSessionMergeService) decide(snapshot *anthropicSessionMergeSnapshot, groupID, userID, apiKeyID int64, req *AnthropicSessionMergeRequest) *AnthropicSessionMergeScope {
	matcher, ok := snapshot.groups[groupID]
	if !ok || matcher.rule.Mode == AnthropicSessionMergeModeOff || !matcher.matchesSubject(userID, apiKeyID) {
		return nil
	}
	arrival := s.now()
	if req != nil {
		arrival = req.arrival
	}
	rule := matcher.rule
	scope := &AnthropicSessionMergeScope{
		GroupID:       groupID,
		APIKeyID:      apiKeyID,
		Mode:          rule.Mode,
		req:           req,
		windowMinutes: rule.WindowMinutes,
		buckets:       rule.Buckets,
		windowIndex:   arrival.Unix() / int64(rule.WindowMinutes*60),
		bucket:        -1,
	}
	switch {
	case req == nil:
		scope.decision = anthropicSessionMergeSkipInactive
	case req.tooLarge:
		scope.decision = anthropicSessionMergeSkipTooLarge
	case !matcher.matchesUA(req.uaLower):
		scope.decision = anthropicSessionMergeSkipUAFiltered
	default:
		scope.decision = req.evaluate()
	}
	if scope.decision == anthropicSessionMergeCandidate {
		scope.compute()
	}
	return scope
}

func (sc *AnthropicSessionMergeScope) log(ctx context.Context, userID int64) {
	fields := []zap.Field{
		zap.String("mode", sc.Mode),
		zap.String("decision", sc.decision),
		zap.Int64("group_id", sc.GroupID),
		zap.Int64("user_id", userID),
		zap.Int64("api_key_id", sc.APIKeyID),
	}
	if sc.req != nil {
		fields = append(fields, zap.String("ua_family", anthropicSessionMergeUAFamily(sc.req.ua)), zap.String("model", sc.req.model))
	}
	if sc.decision == anthropicSessionMergeCandidate {
		fields = append(fields, zap.Int("bucket", sc.bucket), zap.String("session_id_prefix", sc.sessionID[:anthropicSessionMergeSessionIDLogPrefix]))
	}
	logger.FromContext(ctx).Info("gateway.anthropic_session_merge", fields...)
}

func anthropicSessionMergeUAFamily(ua string) string {
	ua = strings.TrimSpace(ua)
	if i := strings.IndexAny(ua, "/ "); i >= 0 {
		ua = ua[:i]
	}
	if len(ua) > 64 {
		ua = ua[:64]
	}
	return ua
}

// evaluate runs the eligibility checks once per request.
func (r *AnthropicSessionMergeRequest) evaluate() string {
	r.evalOnce.Do(func() {
		r.decision = r.eligibility()
	})
	return r.decision
}

func (r *AnthropicSessionMergeRequest) eligibility() string {
	if strings.HasPrefix(r.uaLower, anthropicSessionMergeClaudeCLIUAPrefix) {
		return anthropicSessionMergeSkipClaudeCLI
	}
	if anthropicSessionMergeHasSessionHeader(r.header) {
		return anthropicSessionMergeSkipSessionHeader
	}
	body := r.body
	if systemHasBillingAttributionBlock(body) {
		return anthropicSessionMergeSkipCCProxied
	}
	root := gjson.ParseBytes(body)
	metadataCount := 0
	caseVariant := false
	root.ForEach(func(key, _ gjson.Result) bool {
		k := key.String()
		if k == "metadata" {
			metadataCount++
		} else if strings.EqualFold(k, "metadata") {
			caseVariant = true
		}
		return true
	})
	if caseVariant {
		return anthropicSessionMergeSkipMetadataCase
	}
	if metadataCount > 1 {
		return anthropicSessionMergeSkipDuplicateKey
	}
	metadata := root.Get("metadata")
	if metadata.Exists() {
		if !metadata.IsObject() {
			return anthropicSessionMergeSkipMetadataType
		}
		userIDCount := 0
		metadata.ForEach(func(key, _ gjson.Result) bool {
			if key.String() == "user_id" {
				userIDCount++
			}
			return true
		})
		if userIDCount > 1 {
			return anthropicSessionMergeSkipDuplicateKey
		}
		userID := metadata.Get("user_id")
		if userID.Exists() {
			if userID.Type != gjson.String {
				return anthropicSessionMergeSkipUserIDType
			}
			raw := userID.String()
			if ParseMetadataUserID(raw) != nil {
				return anthropicSessionMergeSkipHasSession
			}
			trimmed := strings.TrimSpace(raw)
			if trimmed != "" && !anthropicSessionMergeHexUserID.MatchString(trimmed) {
				return anthropicSessionMergeSkipUnknownUserID
			}
		}
	}
	first := anthropicSessionMergeFirstUserContent(root.Get("messages"))
	if first == "" {
		return anthropicSessionMergeSkipNoFirstUser
	}
	r.systemCanon = anthropicSessionMergeSystemCanon(root.Get("system"))
	h := fnv.New64a()
	_, _ = h.Write([]byte(first))
	r.bucketHash = h.Sum64()
	return anthropicSessionMergeCandidate
}

// anthropicSessionMergeHasSessionHeader looks at every value of every known
// session header. X-Claude-Code-Session-Id counts when any raw value is non
// empty, exactly as the outbound header sync checks it; the others count when
// a value survives the usage-log sanitizer.
func anthropicSessionMergeHasSessionHeader(header http.Header) bool {
	if header == nil {
		return false
	}
	for _, v := range header.Values(claudeCodeSessionHeader) {
		if v != "" {
			return true
		}
	}
	for _, name := range clientSessionIDHeaders {
		for _, v := range header.Values(name) {
			if sanitizeSessionID(v) != "" {
				return true
			}
		}
	}
	return false
}

func anthropicSessionMergeLP(b *strings.Builder, s string) {
	_, _ = b.WriteString(strconv.Itoa(len(s)))
	_ = b.WriteByte(':')
	_, _ = b.WriteString(s)
}

// anthropicSessionMergeFirstUserContent returns a canonical form of the first
// user message's content: independent of JSON whitespace, key order and
// escapes. Empty when there is no such message or it has no content.
func anthropicSessionMergeFirstUserContent(messages gjson.Result) string {
	if !messages.IsArray() {
		return ""
	}
	var content gjson.Result
	found := false
	messages.ForEach(func(_, msg gjson.Result) bool {
		if msg.Get("role").String() == "user" {
			content = msg.Get("content")
			found = true
			return false
		}
		return true
	})
	if !found {
		return ""
	}
	switch {
	case content.Type == gjson.String:
		return content.String()
	case content.IsArray():
		var b strings.Builder
		content.ForEach(func(_, block gjson.Result) bool {
			typ := block.Get("type").String()
			anthropicSessionMergeLP(&b, typ)
			if typ == "text" {
				anthropicSessionMergeLP(&b, block.Get("text").String())
			}
			return true
		})
		return b.String()
	default:
		return ""
	}
}

func anthropicSessionMergeSystemCanon(system gjson.Result) string {
	switch {
	case system.Type == gjson.String:
		return system.String()
	case system.IsArray():
		var b strings.Builder
		system.ForEach(func(_, block gjson.Result) bool {
			if block.Get("type").String() == "text" {
				anthropicSessionMergeLP(&b, block.Get("text").String())
			}
			return true
		})
		return b.String()
	default:
		return ""
	}
}

func anthropicSessionMergeKey(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// compute derives the synthetic session for a candidate in this group.
func (sc *AnthropicSessionMergeScope) compute() {
	req := sc.req
	var base strings.Builder
	anthropicSessionMergeLP(&base, strconv.FormatInt(sc.GroupID, 10))
	anthropicSessionMergeLP(&base, strconv.FormatInt(sc.APIKeyID, 10))
	anthropicSessionMergeLP(&base, req.uaLower)
	anthropicSessionMergeLP(&base, req.systemCanon)
	seed := base.String()
	sc.bucket = int(req.bucketHash % uint64(sc.buckets))
	sc.sessionID = generateUUIDFromSeed(anthropicSessionMergeSessionSeedPrefix + seed + "|" +
		strconv.FormatInt(sc.windowIndex, 10) + "|" + strconv.Itoa(sc.bucket))

	var dev strings.Builder
	anthropicSessionMergeLP(&dev, strconv.FormatInt(sc.GroupID, 10))
	anthropicSessionMergeLP(&dev, strconv.FormatInt(sc.APIKeyID, 10))
	anthropicSessionMergeLP(&dev, req.uaLower)
	devSum := sha256.Sum256([]byte(anthropicSessionMergeDeviceSeedPrefix + dev.String()))
	userID, _ := json.Marshal(jsonUserID{
		DeviceID:    hex.EncodeToString(devSum[:]),
		AccountUUID: "",
		SessionID:   sc.sessionID,
	})
	sc.UserID = string(userID)
	sc.seedKey = anthropicSessionMergeKey(seed)
	sc.sessionKey = anthropicSessionMergeKey(sc.sessionID)
}

func anthropicSessionMergeAccountEligible(account *Account) bool {
	return account != nil && account.Platform == PlatformAnthropic && account.Type == AccountTypeAPIKey &&
		!account.IsAnthropicAPIKeyPassthroughEnabled()
}

// applyAnthropicSessionMerge is the last body rewrite before the upstream
// request is built. It returns body unchanged unless the scope is apply, the
// request has not been disabled and the account is an Anthropic API key
// account without passthrough.
func applyAnthropicSessionMerge(ctx context.Context, account *Account, body []byte) []byte {
	scope := anthropicSessionMergeScopeFromContext(ctx)
	if scope == nil || scope.req == nil || !anthropicSessionMergeAccountEligible(account) {
		return body
	}
	svc := scope.req.svc
	if scope.outboundOnce.CompareAndSwap(false, true) && svc != nil {
		svc.stats.incr(scope, func(w *AnthropicSessionMergeWindowStats) { w.Outbound++ })
	}
	if scope.Mode != AnthropicSessionMergeModeApply || scope.UserID == "" || scope.req.isDisabled() {
		return body
	}
	newBody, err := sjson.SetBytes(body, "metadata.user_id", scope.UserID)
	if err != nil || len(newBody) == 0 {
		return body
	}
	inj := &anthropicSessionMergeInjection{
		preHash: HashUsageRequestPayload(body),
		postLen: len(newBody),
		postSum: sha256.Sum256(newBody),
	}
	scope.mu.Lock()
	scope.last = inj
	scope.forwardInjected = true
	scope.mu.Unlock()
	if scope.appliedOnce.CompareAndSwap(false, true) && svc != nil {
		svc.stats.incr(scope, func(w *AnthropicSessionMergeWindowStats) { w.Applied++ })
		scope.req.mu.Lock()
		if scope.req.first == nil {
			scope.req.first = scope
		}
		scope.req.mu.Unlock()
	}
	return newBody
}

func (r *AnthropicSessionMergeRequest) isDisabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.disabled
}

// anthropicSessionMergeForwardBegin marks the start of one Forward call. A
// request whose current group has no scope (for example a fallback group with
// the feature off) still records its outcome on the request state.
func anthropicSessionMergeForwardBegin(ctx context.Context) *AnthropicSessionMergeScope {
	scope := anthropicSessionMergeScopeFromContext(ctx)
	if scope == nil || scope.req == nil {
		if req := anthropicSessionMergeRequestFromContext(ctx); req != nil {
			return &AnthropicSessionMergeScope{req: req}
		}
		return nil
	}
	scope.mu.Lock()
	scope.forwardInjected = false
	scope.mu.Unlock()
	return scope
}

// anthropicSessionMergeForwardDone runs when Forward returns: a failed Forward
// that sent the synthetic value turns injection off for the rest of the
// logical request, so a failover or fallback group sends the original body.
func anthropicSessionMergeForwardDone(scope *AnthropicSessionMergeScope, result **ForwardResult, err *error) {
	if scope == nil || scope.req == nil {
		return
	}
	var forwardErr error
	if err != nil {
		forwardErr = *err
	}
	var res *ForwardResult
	if result != nil {
		res = *result
	}
	scope.mu.Lock()
	injected := scope.forwardInjected
	scope.mu.Unlock()

	req := scope.req
	req.mu.Lock()
	req.forwardOK = forwardErr == nil && res != nil && !res.ClientDisconnect
	countDisable := false
	if forwardErr != nil && injected {
		req.disabled = true
		if !req.disabledCounted {
			req.disabledCounted = true
			countDisable = true
		}
	}
	first := req.first
	req.mu.Unlock()
	if countDisable && first != nil && req.svc != nil {
		req.svc.stats.incr(first, func(w *AnthropicSessionMergeWindowStats) { w.DisabledAfterFailure++ })
	}
}

// AnthropicSessionMergeBillingHash returns the usage payload hash. When body
// is exactly what the last injection produced, it returns the hash of the body
// before injection, which is what the request would have sent with the
// feature off.
func AnthropicSessionMergeBillingHash(ctx context.Context, body []byte) string {
	if scope := anthropicSessionMergeScopeFromContext(ctx); scope != nil {
		scope.mu.Lock()
		last := scope.last
		scope.mu.Unlock()
		if last != nil && len(body) == last.postLen && sha256.Sum256(body) == last.postSum {
			return last.preHash
		}
	}
	return HashUsageRequestPayload(body)
}

// Finish records the outcome of a request that had an injection. Call it
// once, when the handler returns.
func (s *AnthropicSessionMergeService) Finish(c *gin.Context, req *AnthropicSessionMergeRequest) {
	if s == nil || req == nil || c == nil {
		return
	}
	req.mu.Lock()
	inflight := req.inflightCounted
	req.inflightCounted = false
	first := req.first
	forwardOK := req.forwardOK
	req.mu.Unlock()
	if inflight {
		s.stats.addInflight(-1)
	}
	if first == nil {
		return
	}
	ok := forwardOK
	if ok && c.Request != nil && c.Request.Context().Err() != nil {
		ok = false
	}
	if ok {
		status := c.Writer.Status()
		ok = status >= 200 && status < 300
	}
	if ok && len(c.Errors.ByType(gin.ErrorTypePrivate)) > 0 {
		ok = false
	}
	s.stats.finish(first, ok)
}
