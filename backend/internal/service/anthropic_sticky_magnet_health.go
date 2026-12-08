package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
)

// Health side of the Anthropic sticky magnet. The magnet keeps sessions on,
// and brings them back to, high priority accounts; it must not do either for
// an account that keeps failing. Pool mode accounts with custom error codes
// stay schedulable however often they fail (by design: an occasional error
// must not cost them traffic), so the magnet reads real upstream outcomes
// produced by ordinary scheduling instead of the account state. The signals
// are only read by the magnet: they never change an account's scheduling.

const (
	// stickyMagnetModelFailThreshold: an account+model with this many
	// consecutive failed requests (no success in between) is no return target.
	stickyMagnetModelFailThreshold = 3
	// stickyMagnetSessionWindowSize / stickyMagnetSessionFailMin: a session's
	// latest results on an account; at least this many failures and more
	// failures than successes means the session no longer stays there.
	stickyMagnetSessionWindowSize = StickyMagnetSessionWindowSize
	stickyMagnetSessionFailMin    = 3
	// stickyMagnetHealthTTL: signals expire this long after the last write,
	// and session results older than this no longer count.
	stickyMagnetHealthTTL = 15 * time.Minute
	// stickyMagnetHealthWriteTimeout bounds a signal write made after the
	// client may have gone.
	stickyMagnetHealthWriteTimeout = 2 * time.Second
)

// StickyMagnetSessionWindowSize is the length of a session results list; the
// store reads the same length.
const StickyMagnetSessionWindowSize = 6

// observeStickyMagnetStreamData / Event mark an upstream error event in
// a stream (an error frame followed by [DONE] still ends "normally").
func observeStickyMagnetStreamData(ctx context.Context, data string) {
	if strings.HasPrefix(data, "{") && gjson.Get(data, "type").String() == "error" {
		MarkStickyMagnetStreamError(ctx)
	}
}

func observeStickyMagnetPassthroughEvent(ctx context.Context, line string) {
	if strings.TrimSpace(strings.TrimPrefix(line, "event:")) == "error" && strings.HasPrefix(line, "event:") {
		MarkStickyMagnetStreamError(ctx)
	}
}

// stickyMagnetSSEScanLimit bounds the data kept per SSE event for the error
// check; larger events are not checked (error frames are small) and pass
// through as before.
const stickyMagnetSSEScanLimit = 64 << 10

// stickyMagnetSSEScanEnabled: the check only matters where outcomes are
// recorded, i.e. Messages requests of groups with the magnet on.
func stickyMagnetSSEScanEnabled(ctx context.Context) bool {
	return stickyMagnetAttemptFromContext(ctx) != nil && anthropicStickyMagnetHealthFromContext(ctx) != nil
}

// observeStickyMagnetSSEEventLines checks one complete SSE event (all its
// lines) of the standard stream: the joined data's top-level type.
func observeStickyMagnetSSEEventLines(ctx context.Context, lines []string) {
	if !stickyMagnetSSEScanEnabled(ctx) {
		return
	}
	scanner := stickyMagnetSSEErrorScanner{ctx: ctx}
	for _, line := range lines {
		scanner.line(line)
	}
	scanner.line("")
}

// stickyMagnetSSEErrorScanner joins the data lines of one SSE event (up to
// the blank line) and checks the event's top-level type once, so neither an
// error frame split over several data lines is missed nor a nested
// {"type":"error"} inside one line of a normal event is taken for an error.
type stickyMagnetSSEErrorScanner struct {
	ctx      context.Context
	data     strings.Builder
	lines    int
	overflow bool
}

// newStickyMagnetSSEErrorScanner returns nil (a no-op scanner) where nothing
// is recorded, so streams outside the magnet copy nothing.
// finishEvent checks the event's top-level type. A truncated event is read
// from its prefix (gjson stops at the first top-level "type"); when the type
// is not in the prefix the outcome is unknown and the attempt is no clean
// success.
func (s *stickyMagnetSSEErrorScanner) finishEvent() {
	data := strings.TrimSpace(s.data.String())
	if !s.overflow {
		observeStickyMagnetStreamData(s.ctx, data)
		return
	}
	typ := gjson.Get(data, "type")
	if !strings.HasPrefix(data, "{") || !typ.Exists() || typ.String() == "error" {
		MarkStickyMagnetStreamError(s.ctx)
	}
}

func newStickyMagnetSSEErrorScanner(ctx context.Context) *stickyMagnetSSEErrorScanner {
	if !stickyMagnetSSEScanEnabled(ctx) {
		return nil
	}
	return &stickyMagnetSSEErrorScanner{ctx: ctx}
}

func (s *stickyMagnetSSEErrorScanner) line(line string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimRight(line, "\r\n")
	switch {
	case trimmed == "": // SSE: only an empty line ends the event
		if s.lines > 0 {
			s.finishEvent()
		}
		s.data.Reset()
		s.lines = 0
		s.overflow = false
	case strings.HasPrefix(trimmed, "data:"):
		if s.overflow {
			return
		}
		part := strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " ")
		if s.lines > 0 {
			if s.data.Len() >= stickyMagnetSSEScanLimit {
				s.overflow = true
				return
			}
			s.data.WriteByte('\n')
		}
		// Keep the bounded prefix (no copy of the whole line): the top-level
		// type is read from it.
		if room := stickyMagnetSSEScanLimit - s.data.Len(); len(part) > room {
			part = part[:room]
			s.overflow = true
		}
		s.data.WriteString(part)
		s.lines++
	}
}

// StickyMagnetHealthEvent is one real upstream outcome to record.
type StickyMagnetHealthEvent struct {
	AccountID int64
	Model     string
	// GroupID/SessionHash: the session's results are recorded only when
	// SessionHash is set (request inside the magnet scope).
	GroupID     int64
	SessionHash string
	At          time.Time
	TTL         time.Duration
	WindowSize  int
}

// StickyMagnetHealthCounts is what ReadHealth returns for one account.
type StickyMagnetHealthCounts struct {
	ModelFailures    int
	SessionFailures  int
	SessionSuccesses int
}

// StickyMagnetHealthCheck carries the target recheck into CommitReturn.
type StickyMagnetHealthCheck struct {
	Model              string
	WindowStart        time.Time
	ModelFailThreshold int
	SessionWindowSize  int
	SessionFailMin     int
}

func (c StickyMagnetHealthCounts) modelTripped() bool {
	return c.ModelFailures >= stickyMagnetModelFailThreshold
}

func (c StickyMagnetHealthCounts) sessionTripped() bool {
	return c.SessionFailures >= stickyMagnetSessionFailMin && c.SessionFailures > c.SessionSuccesses
}

func stickyMagnetHealthCheck(model string, now time.Time) StickyMagnetHealthCheck {
	return StickyMagnetHealthCheck{
		Model:              model,
		WindowStart:        now.Add(-stickyMagnetHealthTTL),
		ModelFailThreshold: stickyMagnetModelFailThreshold,
		SessionWindowSize:  stickyMagnetSessionWindowSize,
		SessionFailMin:     stickyMagnetSessionFailMin,
	}
}

// stickyMagnetHealthEligible: only plain Anthropic accounts give a reliable
// outcome (mixed Antigravity accounts forward elsewhere; Bedrock streams end
// without checking message_stop). For the others the magnet acts as off.
func stickyMagnetHealthEligible(account *Account) bool {
	return account != nil && account.Platform == PlatformAnthropic && !account.IsBedrock()
}

// AnthropicStickyMagnetHealth marks a /v1/messages request in a group whose
// magnet is observe or apply, whoever the user is: account+model signals are
// collected for all of them. count_tokens never carries it.
type AnthropicStickyMagnetHealth struct {
	GroupID int64
	svc     *AnthropicStickyMagnetService
}

type anthropicStickyMagnetHealthKey struct{}

// WithAnthropicStickyMagnetHealth stores the marker; nil overrides one set
// for an earlier group.
func WithAnthropicStickyMagnetHealth(ctx context.Context, health *AnthropicStickyMagnetHealth) context.Context {
	return context.WithValue(ctx, anthropicStickyMagnetHealthKey{}, health)
}

func anthropicStickyMagnetHealthFromContext(ctx context.Context) *AnthropicStickyMagnetHealth {
	if ctx == nil {
		return nil
	}
	health, _ := ctx.Value(anthropicStickyMagnetHealthKey{}).(*AnthropicStickyMagnetHealth)
	return health
}

// HealthFor returns the marker for a Messages request, nil when the magnet is
// off for the group the scheduler will use.
func (s *AnthropicStickyMagnetService) HealthFor(ctx context.Context, groupID *int64, platform string, resolveGroup func(context.Context, *int64) *Group) *AnthropicStickyMagnetHealth {
	_, health := s.MessagesScopeFor(ctx, groupID, platform, 0, resolveGroup, nil)
	return health
}

// MessagesScopeFor resolves the scheduling group once and derives both the
// health marker (any user) and the scope (listed users) from that one
// result, so a request never carries a scope without its health marker.
func (s *AnthropicStickyMagnetService) MessagesScopeFor(ctx context.Context, groupID *int64, platform string, userID int64, resolveGroup func(context.Context, *int64) *Group, lookup func(context.Context, int64, int64) (bool, bool)) (*AnthropicStickyMagnetScope, *AnthropicStickyMagnetHealth) {
	gid, matcher, ok := s.enabledGroup(ctx, groupID, platform, resolveGroup)
	if !ok {
		return nil, nil
	}
	health := &AnthropicStickyMagnetHealth{GroupID: gid, svc: s}
	if userID <= 0 || !matcher.matches(userID) {
		return nil, health
	}
	return &AnthropicStickyMagnetScope{
		Mode:      matcher.mode,
		GroupID:   gid,
		UserID:    userID,
		Cooldown:  matcher.cooldown,
		Threshold: matcher.threshold,
		svc:       s,
		lookup:    lookup,
	}, health
}

// StickyMagnetAttempt tells, for one Forward call, whether the request really
// went to the account's upstream and whether that upstream reported an error
// inside an otherwise normal stream.
type StickyMagnetAttempt struct {
	eligible    atomic.Bool
	sent        atomic.Bool
	streamError atomic.Bool
}

type stickyMagnetAttemptKey struct{}

// WithStickyMagnetAttempt starts the record of one Forward call.
func WithStickyMagnetAttempt(ctx context.Context) (context.Context, *StickyMagnetAttempt) {
	attempt := &StickyMagnetAttempt{}
	return context.WithValue(ctx, stickyMagnetAttemptKey{}, attempt), attempt
}

func stickyMagnetAttemptFromContext(ctx context.Context) *StickyMagnetAttempt {
	if ctx == nil {
		return nil
	}
	attempt, _ := ctx.Value(stickyMagnetAttemptKey{}).(*StickyMagnetAttempt)
	return attempt
}

// MarkStickyMagnetUpstreamEligible: Forward passed the branches answered
// without the account (Web Search emulation).
func MarkStickyMagnetUpstreamEligible(ctx context.Context) {
	if attempt := stickyMagnetAttemptFromContext(ctx); attempt != nil {
		attempt.eligible.Store(true)
	}
}

// BeginStickyMagnetUpstreamSend: a new HTTP send starts; until it holds a
// client it has not reached the account (a resend inside one Forward must
// not inherit the previous send's mark).
func BeginStickyMagnetUpstreamSend(ctx context.Context) {
	if attempt := stickyMagnetAttemptFromContext(ctx); attempt != nil {
		attempt.sent.Store(false)
	}
}

// MarkStickyMagnetUpstreamSent: the transport holds a client and is about to
// send; local failures before this point are not the account's.
func MarkStickyMagnetUpstreamSent(ctx context.Context) {
	if attempt := stickyMagnetAttemptFromContext(ctx); attempt != nil {
		attempt.sent.Store(true)
	}
}

// MarkStickyMagnetStreamError: the upstream sent an error event in a stream.
func MarkStickyMagnetStreamError(ctx context.Context) {
	if attempt := stickyMagnetAttemptFromContext(ctx); attempt != nil {
		attempt.streamError.Store(true)
	}
}

// Counts reports whether this attempt's outcome belongs to the account.
func (a *StickyMagnetAttempt) Counts() bool {
	return a != nil && a.eligible.Load() && a.sent.Load()
}

// CleanSuccess reports whether a nil-error Forward was a real success.
func (a *StickyMagnetAttempt) CleanSuccess() bool {
	return a.Counts() && !a.streamError.Load()
}

// recordContext picks the marker, the session scope of the same group and
// the store; ok is false when nothing is to be recorded.
func stickyMagnetRecordTargets(ctx context.Context, account *Account) (*AnthropicStickyMagnetHealth, *AnthropicStickyMagnetScope, AnthropicStickyMagnetStore, bool) {
	health := anthropicStickyMagnetHealthFromContext(ctx)
	if health == nil || health.svc == nil || health.svc.store == nil || !stickyMagnetHealthEligible(account) {
		return nil, nil, nil, false
	}
	scope := anthropicStickyMagnetScopeFromContext(ctx)
	if scope != nil && scope.GroupID != health.GroupID {
		scope = nil
	}
	return health, scope, health.svc.store, true
}

func stickyMagnetHealthEventFor(health *AnthropicStickyMagnetHealth, scope *AnthropicStickyMagnetScope, account *Account, model, sessionHash string) StickyMagnetHealthEvent {
	event := StickyMagnetHealthEvent{
		AccountID:  account.ID,
		Model:      model,
		GroupID:    health.GroupID,
		At:         time.Now(),
		TTL:        stickyMagnetHealthTTL,
		WindowSize: stickyMagnetSessionWindowSize,
	}
	if scope != nil && sessionHash != "" {
		event.SessionHash = sessionHash
	}
	return event
}

func stickyMagnetWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), stickyMagnetHealthWriteTimeout)
}

// RecordStickyMagnetFailure records that a request left account after a real
// upstream failure.
func RecordStickyMagnetFailure(ctx context.Context, account *Account, model, sessionHash string) {
	health, scope, store, ok := stickyMagnetRecordTargets(ctx, account)
	if !ok {
		return
	}
	scope.clearReturnedIf(account.ID)
	writeCtx, cancel := stickyMagnetWriteContext(ctx)
	defer cancel()
	if err := store.RecordHealthFailure(writeCtx, stickyMagnetHealthEventFor(health, scope, account, model, sessionHash)); err != nil {
		slog.Debug("gateway.sticky_magnet_health_write_failed", "account_id", account.ID, "error", err)
	}
}

// RecordStickyMagnetSuccess records a real, normally finished request.
func RecordStickyMagnetSuccess(ctx context.Context, account *Account, model, sessionHash string) {
	health, scope, store, ok := stickyMagnetRecordTargets(ctx, account)
	if !ok {
		return
	}
	writeCtx, cancel := stickyMagnetWriteContext(ctx)
	defer cancel()
	if err := store.RecordHealthSuccess(writeCtx, stickyMagnetHealthEventFor(health, scope, account, model, sessionHash)); err != nil {
		slog.Debug("gateway.sticky_magnet_health_write_failed", "account_id", account.ID, "error", err)
	}
}

// sessionResultsTripped reports whether the session's recent results on
// accountID are mostly failures. ok is false on a read error.
func (sc *AnthropicStickyMagnetScope) sessionResultsTripped(ctx context.Context, groupID int64, sessionHash string, accountID int64) (StickyMagnetHealthCounts, bool, bool) {
	store := sc.store()
	if store == nil {
		return StickyMagnetHealthCounts{}, false, false
	}
	counts, err := store.ReadHealth(ctx, groupID, sessionHash, "", []int64{accountID}, time.Now().Add(-stickyMagnetHealthTTL))
	if err != nil {
		return StickyMagnetHealthCounts{}, false, false
	}
	c := counts[accountID]
	return c, c.sessionTripped(), true
}

// stickyMagnetPreserveAllowed decides, for an account that is still
// schedulable, whether the binding may stay on it. Outside Messages (no
// health marker) the earlier behavior is kept. A read error counts as not
// allowed: the worst case is the magnet being off.
func stickyMagnetPreserveAllowed(ctx context.Context, scope *AnthropicStickyMagnetScope, groupID int64, sessionHash string, accountID int64) (allowed bool, counts StickyMagnetHealthCounts, checked bool) {
	health := anthropicStickyMagnetHealthFromContext(ctx)
	if health == nil || health.GroupID != groupID {
		return true, StickyMagnetHealthCounts{}, false
	}
	counts, tripped, ok := scope.sessionResultsTripped(ctx, groupID, sessionHash, accountID)
	if !ok {
		return false, counts, true
	}
	return !tripped, counts, true
}

func logStickyMagnetHealth(ctx context.Context, scope *AnthropicStickyMagnetScope, event, reason, sessionHash string, accountID int64, counts StickyMagnetHealthCounts) {
	slog.Info("gateway.sticky_magnet",
		"event", event,
		"reason", reason,
		"mode", scope.Mode,
		"group_id", scope.GroupID,
		"user_id", scope.UserID,
		"session", shortSessionHash(sessionHash),
		"request_id", anthropicCacheFillRequestID(ctx),
		"account", accountID,
		"model_failures", counts.ModelFailures,
		"session_failures", counts.SessionFailures,
		"session_successes", counts.SessionSuccesses,
	)
}

// stickyMagnetFilterReturnCandidates drops return candidates that are not
// eligible or failed recently, for this model or for this session. ok is
// false when health could not be read: no return then.
func (s *GatewayService) stickyMagnetFilterReturnCandidates(ctx context.Context, scope *AnthropicStickyMagnetScope, in *stickyMagnetReturnInput, better []*Account) ([]*Account, bool) {
	eligible := make([]*Account, 0, len(better))
	for _, acc := range better {
		if stickyMagnetHealthEligible(acc) {
			eligible = append(eligible, acc)
		}
	}
	if len(eligible) == 0 {
		return nil, true
	}
	if anthropicStickyMagnetHealthFromContext(ctx) == nil {
		// Not a Messages request: no signals are kept for it.
		return eligible, true
	}
	ids := make([]int64, 0, len(eligible))
	for _, acc := range eligible {
		ids = append(ids, acc.ID)
	}
	counts, err := scope.store().ReadHealth(ctx, scope.GroupID, in.sessionHash, in.requestedModel, ids, time.Now().Add(-stickyMagnetHealthTTL))
	if err != nil {
		return nil, false
	}
	kept := make([]*Account, 0, len(eligible))
	var dropped []int64
	for _, acc := range eligible {
		c := counts[acc.ID]
		if c.modelTripped() || c.sessionTripped() {
			dropped = append(dropped, acc.ID)
			continue
		}
		kept = append(kept, acc)
	}
	if len(dropped) > 0 {
		event := "skip_return"
		if scope.Mode == AnthropicStickyMagnetModeObserve {
			event = "would_skip_return"
		}
		key := fmt.Sprintf("sticky_magnet_skiplog:%d:%s", scope.GroupID, in.sessionHash)
		if marked, err := scope.store().MarkLogOnce(ctx, key, scope.Cooldown); err == nil && marked {
			for _, id := range dropped {
				reason := "healthy_left"
				if len(kept) == 0 {
					reason = "none_left"
				}
				logStickyMagnetHealth(ctx, scope, event, reason, in.sessionHash, id, counts[id])
			}
		}
	}
	return kept, true
}
