package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Anthropic sticky magnet: in a group that opts in, sessions stay on, and
// return to, the group's higher priority (lower number, usually cheaper)
// accounts.
//
//   - Preserve: a failover or a request the bound account could not take does
//     not rebind the session while the bound account is still schedulable.
//   - Return: a session bound to a lower priority account moves to a strictly
//     higher priority account that has room, at most once per cooldown.
//
// Off by default; observe mode keeps the behaviour unchanged and only logs.

const (
	// SettingKeyAnthropicStickyMagnetPolicy holds the JSON AnthropicStickyMagnetConfig.
	SettingKeyAnthropicStickyMagnetPolicy = "anthropic_sticky_magnet_policy"

	AnthropicStickyMagnetModeOff     = "off"
	AnthropicStickyMagnetModeObserve = "observe"
	AnthropicStickyMagnetModeApply   = "apply"

	anthropicStickyMagnetMaxGroups        = 200
	anthropicStickyMagnetMaxIDs           = 1000
	anthropicStickyMagnetDefaultCooldown  = 10
	anthropicStickyMagnetMinCooldown      = 1
	anthropicStickyMagnetMaxCooldown      = 240
	anthropicStickyMagnetDefaultThreshold = 100
	anthropicStickyMagnetMinThreshold     = 1
	anthropicStickyMagnetMaxThreshold     = 100
	anthropicStickyMagnetConfigTTL        = 30 * time.Second
)

// AnthropicStickyMagnetGroupRule is the setting of one group. An empty user
// list with an enabled mode covers the whole group.
type AnthropicStickyMagnetGroupRule struct {
	GroupID         int64   `json:"group_id"`
	Mode            string  `json:"mode"`
	UserIDs         []int64 `json:"user_ids"`
	CooldownMinutes int     `json:"cooldown_minutes"`
	LoadThreshold   int     `json:"load_threshold"`
}

// AnthropicStickyMagnetConfig is the stored setting.
type AnthropicStickyMagnetConfig struct {
	Groups []AnthropicStickyMagnetGroupRule `json:"groups"`
}

func defaultAnthropicStickyMagnetConfig() AnthropicStickyMagnetConfig {
	return AnthropicStickyMagnetConfig{Groups: []AnthropicStickyMagnetGroupRule{}}
}

// NormalizeAnthropicStickyMagnetConfig trims, fills defaults and validates.
func NormalizeAnthropicStickyMagnetConfig(cfg AnthropicStickyMagnetConfig) (AnthropicStickyMagnetConfig, error) {
	invalid := func(format string, args ...any) (AnthropicStickyMagnetConfig, error) {
		return cfg, infraerrors.BadRequest("ANTHROPIC_STICKY_MAGNET_CONFIG_INVALID", fmt.Sprintf(format, args...))
	}
	if len(cfg.Groups) > anthropicStickyMagnetMaxGroups {
		return invalid("at most %d groups", anthropicStickyMagnetMaxGroups)
	}
	groups := make([]AnthropicStickyMagnetGroupRule, 0, len(cfg.Groups))
	seenGroups := make(map[int64]struct{}, len(cfg.Groups))
	for _, rule := range cfg.Groups {
		if rule.GroupID <= 0 {
			return invalid("invalid group id %d", rule.GroupID)
		}
		if _, dup := seenGroups[rule.GroupID]; dup {
			return invalid("duplicate group id %d", rule.GroupID)
		}
		seenGroups[rule.GroupID] = struct{}{}
		rule.Mode = strings.ToLower(strings.TrimSpace(rule.Mode))
		switch rule.Mode {
		case "":
			rule.Mode = AnthropicStickyMagnetModeOff
		case AnthropicStickyMagnetModeOff, AnthropicStickyMagnetModeObserve, AnthropicStickyMagnetModeApply:
		default:
			return invalid("group %d: mode must be off, observe or apply", rule.GroupID)
		}
		if len(rule.UserIDs) > anthropicStickyMagnetMaxIDs {
			return invalid("group %d: at most %d user_ids", rule.GroupID, anthropicStickyMagnetMaxIDs)
		}
		users := make([]int64, 0, len(rule.UserIDs))
		seenUsers := make(map[int64]struct{}, len(rule.UserIDs))
		for _, id := range rule.UserIDs {
			if id <= 0 {
				return invalid("group %d: invalid user_ids entry %d", rule.GroupID, id)
			}
			if _, dup := seenUsers[id]; dup {
				continue
			}
			seenUsers[id] = struct{}{}
			users = append(users, id)
		}
		sort.Slice(users, func(i, j int) bool { return users[i] < users[j] })
		rule.UserIDs = users
		if rule.CooldownMinutes == 0 {
			rule.CooldownMinutes = anthropicStickyMagnetDefaultCooldown
		}
		if rule.CooldownMinutes < anthropicStickyMagnetMinCooldown || rule.CooldownMinutes > anthropicStickyMagnetMaxCooldown {
			return invalid("group %d: cooldown_minutes must be %d-%d", rule.GroupID, anthropicStickyMagnetMinCooldown, anthropicStickyMagnetMaxCooldown)
		}
		if rule.LoadThreshold == 0 {
			rule.LoadThreshold = anthropicStickyMagnetDefaultThreshold
		}
		if rule.LoadThreshold < anthropicStickyMagnetMinThreshold || rule.LoadThreshold > anthropicStickyMagnetMaxThreshold {
			return invalid("group %d: load_threshold must be %d-%d", rule.GroupID, anthropicStickyMagnetMinThreshold, anthropicStickyMagnetMaxThreshold)
		}
		groups = append(groups, rule)
	}
	cfg.Groups = groups
	return cfg, nil
}

// DecodeAnthropicStickyMagnetConfig parses an admin payload, refusing unknown
// fields so a misspelled user list can not silently cover the whole group.
func DecodeAnthropicStickyMagnetConfig(raw []byte) (AnthropicStickyMagnetConfig, error) {
	var cfg AnthropicStickyMagnetConfig
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, infraerrors.BadRequest("ANTHROPIC_STICKY_MAGNET_CONFIG_INVALID", "Invalid request: "+err.Error())
	}
	if dec.More() {
		return cfg, infraerrors.BadRequest("ANTHROPIC_STICKY_MAGNET_CONFIG_INVALID", "Invalid request: trailing data")
	}
	return cfg, nil
}

type anthropicStickyMagnetGroupMatcher struct {
	mode      string
	users     map[int64]struct{}
	cooldown  time.Duration
	threshold int
}

func (m anthropicStickyMagnetGroupMatcher) matches(userID int64) bool {
	if len(m.users) == 0 {
		return true
	}
	_, ok := m.users[userID]
	return ok
}

type anthropicStickyMagnetSnapshot struct {
	groups     map[int64]anthropicStickyMagnetGroupMatcher
	anyEnabled bool
	loadedAt   time.Time
}

// StickyMagnetCommitResult is the outcome of an atomic return commit.
type StickyMagnetCommitResult int

const (
	// StickyMagnetCommitOK: the binding moved to the new account and the cooldown started.
	StickyMagnetCommitOK StickyMagnetCommitResult = iota
	// StickyMagnetCommitAlready: the binding already points at the new account.
	StickyMagnetCommitAlready
	// StickyMagnetCommitCooldown: a return happened recently; nothing changed.
	StickyMagnetCommitCooldown
	// StickyMagnetCommitConflict: the binding is no longer the expected account; nothing changed.
	StickyMagnetCommitConflict
	// StickyMagnetCommitUnhealthy: the target failed recently (health recheck
	// in the same script); nothing changed.
	StickyMagnetCommitUnhealthy
)

// AnthropicStickyMagnetStore holds the atomic operations on sticky bindings
// and the return cooldown. Every write compares the binding it expects.
type AnthropicStickyMagnetStore interface {
	// CompareAndSetSticky writes newID when the binding equals old (old 0: no binding).
	CompareAndSetSticky(ctx context.Context, groupID int64, sessionHash string, old, newID int64, ttl time.Duration) (bool, error)
	// CompareAndExpireSticky refreshes the TTL when the binding equals value.
	CompareAndExpireSticky(ctx context.Context, groupID int64, sessionHash string, value int64, ttl time.Duration) (bool, error)
	// CompareAndDeleteSticky deletes the binding when it equals value.
	CompareAndDeleteSticky(ctx context.Context, groupID int64, sessionHash string, value int64) (bool, error)
	// InReturnCooldown reports whether the session returned recently.
	InReturnCooldown(ctx context.Context, groupID int64, sessionHash string) (bool, error)
	// MarkReturnObserved sets the observe-mode marker; false when it already exists.
	MarkReturnObserved(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) (bool, error)
	// CommitReturn moves the binding from expectedOld to newID and starts the
	// cooldown, after rechecking newID's health in the same atomic step.
	CommitReturn(ctx context.Context, groupID int64, sessionHash string, expectedOld, newID int64, stickyTTL, cooldown time.Duration, health StickyMagnetHealthCheck) (StickyMagnetCommitResult, error)

	// RecordHealthFailure / RecordHealthSuccess record one real upstream
	// outcome: the account+model streak always, the session's recent results
	// on the account when sessionHash is set.
	RecordHealthFailure(ctx context.Context, event StickyMagnetHealthEvent) error
	RecordHealthSuccess(ctx context.Context, event StickyMagnetHealthEvent) error
	// ReadHealth reads both signals for each account.
	ReadHealth(ctx context.Context, groupID int64, sessionHash, model string, accountIDs []int64, windowStart time.Time) (map[int64]StickyMagnetHealthCounts, error)
	// MarkLogOnce sets a marker; false when it already exists.
	MarkLogOnce(ctx context.Context, key string, ttl time.Duration) (bool, error)
}

// stickyMagnetUsabilityLookup reports whether an account is still schedulable
// in the group. known is false when that could not be determined.
type stickyMagnetUsabilityLookup func(ctx context.Context, groupID, accountID int64) (usable bool, known bool)

type stickyMagnetObservation struct {
	set       bool
	groupID   int64
	accountID int64
	usable    bool
	priority  int
}

// AnthropicStickyMagnetScope is created per request for a group that opted in
// and a user that matched. It is mutable: the scheduler records what it saw
// so later cache writes of the same request can use it.
type AnthropicStickyMagnetScope struct {
	Mode      string
	GroupID   int64
	UserID    int64
	Cooldown  time.Duration
	Threshold int

	svc    *AnthropicStickyMagnetService
	lookup stickyMagnetUsabilityLookup

	mu         sync.Mutex
	obs        stickyMagnetObservation
	returnedTo int64
}

func (sc *AnthropicStickyMagnetScope) observation() stickyMagnetObservation {
	if sc == nil {
		return stickyMagnetObservation{}
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.obs
}

func (sc *AnthropicStickyMagnetScope) setObservation(obs stickyMagnetObservation) {
	sc.mu.Lock()
	sc.obs = obs
	sc.mu.Unlock()
}

func (sc *AnthropicStickyMagnetScope) returnedTarget() int64 {
	if sc == nil {
		return 0
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.returnedTo
}

func (sc *AnthropicStickyMagnetScope) markReturned(accountID int64) {
	sc.mu.Lock()
	sc.returnedTo = accountID
	sc.mu.Unlock()
}

// clearReturnedIf stops this request from treating accountID as its return
// target once it failed there (a cleared exclusion set must not bring it
// back). The billing fact is kept by the handler.
func (sc *AnthropicStickyMagnetScope) clearReturnedIf(accountID int64) {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	if sc.returnedTo == accountID {
		sc.returnedTo = 0
	}
	sc.mu.Unlock()
}

func (sc *AnthropicStickyMagnetScope) store() AnthropicStickyMagnetStore {
	if sc == nil || sc.svc == nil {
		return nil
	}
	return sc.svc.store
}

// accountUsable answers from this request's latest observation when it is
// about the same account, otherwise from the read-only lookup.
func (sc *AnthropicStickyMagnetScope) accountUsable(ctx context.Context, groupID, accountID int64) (bool, bool) {
	obs := sc.observation()
	if obs.set && obs.groupID == groupID && obs.accountID == accountID {
		return obs.usable, true
	}
	if sc.lookup == nil {
		return false, false
	}
	return sc.lookup(ctx, groupID, accountID)
}

type anthropicStickyMagnetScopeKey struct{}

// WithAnthropicStickyMagnetScope stores the scope; nil turns the feature off
// for this request, overriding a scope set for an earlier group.
func WithAnthropicStickyMagnetScope(ctx context.Context, scope *AnthropicStickyMagnetScope) context.Context {
	return context.WithValue(ctx, anthropicStickyMagnetScopeKey{}, scope)
}

func anthropicStickyMagnetScopeFromContext(ctx context.Context) *AnthropicStickyMagnetScope {
	if ctx == nil {
		return nil
	}
	scope, _ := ctx.Value(anthropicStickyMagnetScopeKey{}).(*AnthropicStickyMagnetScope)
	return scope
}

// AnthropicStickyMagnetReturnedFromContext reports whether this request was
// moved to a higher priority account, so it gets the cache billing a sticky
// failover gets.
func AnthropicStickyMagnetReturnedFromContext(ctx context.Context) bool {
	return anthropicStickyMagnetScopeFromContext(ctx).returnedTarget() > 0
}

// AnthropicStickyMagnetService owns the setting and the store.
type AnthropicStickyMagnetService struct {
	settings SettingRepository
	store    AnthropicStickyMagnetStore

	snapshot  atomic.Pointer[anthropicStickyMagnetSnapshot]
	reloading atomic.Bool
	publishMu sync.Mutex
	version   uint64
}

// NewAnthropicStickyMagnetService builds the service and, when given the
// gateway service, wraps that service's own sticky cache so binding writes
// follow the policy. Only the Anthropic gateway service is wrapped: the
// OpenAI gateway type-asserts its cache for extra capabilities a wrapper
// would hide. This runs during wiring, before any traffic.
func NewAnthropicStickyMagnetService(settings SettingRepository, store AnthropicStickyMagnetStore, gateway *GatewayService) *AnthropicStickyMagnetService {
	svc := &AnthropicStickyMagnetService{settings: settings, store: store}
	if gateway != nil && store != nil {
		gateway.cache = wrapGatewayCacheWithStickyMagnet(gateway.cache)
	}
	return svc
}

// ScopeFor returns the scope for a request, nil when the feature is off for
// it. platform is the request's target platform; resolveGroup maps the key's
// group to the group the scheduler will actually use. Both the target
// platform and that group's platform must be anthropic.
func (s *AnthropicStickyMagnetService) ScopeFor(ctx context.Context, groupID *int64, platform string, userID int64, resolveGroup func(context.Context, *int64) *Group, lookup func(context.Context, int64, int64) (bool, bool)) *AnthropicStickyMagnetScope {
	if userID <= 0 {
		return nil
	}
	gid, matcher, ok := s.enabledGroup(ctx, groupID, platform, resolveGroup)
	if !ok || !matcher.matches(userID) {
		return nil
	}
	return &AnthropicStickyMagnetScope{
		Mode:      matcher.mode,
		GroupID:   gid,
		UserID:    userID,
		Cooldown:  matcher.cooldown,
		Threshold: matcher.threshold,
		svc:       s,
		lookup:    lookup,
	}
}

// enabledGroup resolves the scheduling group and returns its rule when the
// feature is observe or apply for it, whoever the user is.
func (s *AnthropicStickyMagnetService) enabledGroup(ctx context.Context, groupID *int64, platform string, resolveGroup func(context.Context, *int64) *Group) (int64, anthropicStickyMagnetGroupMatcher, bool) {
	var none anthropicStickyMagnetGroupMatcher
	if s == nil || s.settings == nil || s.store == nil || groupID == nil || platform != PlatformAnthropic {
		return 0, none, false
	}
	snapshot := s.currentSnapshot(ctx)
	if snapshot == nil || !snapshot.anyEnabled {
		return 0, none, false
	}
	if resolveGroup == nil {
		return 0, none, false
	}
	group := resolveGroup(ctx, groupID)
	if group == nil || group.ID <= 0 || group.Platform != PlatformAnthropic {
		return 0, none, false
	}
	matcher, ok := snapshot.groups[group.ID]
	if !ok || matcher.mode == AnthropicStickyMagnetModeOff {
		return 0, none, false
	}
	return group.ID, matcher, true
}

func (s *AnthropicStickyMagnetService) currentSnapshot(ctx context.Context) *anthropicStickyMagnetSnapshot {
	snapshot := s.snapshot.Load()
	if snapshot == nil {
		return s.reload(ctx)
	}
	if time.Since(snapshot.loadedAt) >= anthropicStickyMagnetConfigTTL && s.reloading.CompareAndSwap(false, true) {
		go func() {
			defer s.reloading.Store(false)
			reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.reload(reloadCtx)
		}()
	}
	return snapshot
}

func (s *AnthropicStickyMagnetService) currentVersion() uint64 {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	return s.version
}

// reload keeps the previous snapshot when the setting can not be read, and
// drops its result when a save was published meanwhile.
func (s *AnthropicStickyMagnetService) reload(ctx context.Context) *anthropicStickyMagnetSnapshot {
	startVersion := s.currentVersion()
	cfg, err := s.loadConfig(ctx)

	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	previous := s.snapshot.Load()
	if s.version != startVersion && previous != nil {
		return previous
	}
	if err != nil {
		slog.Warn("anthropic_sticky_magnet.config_load_failed", "error", err)
		if previous != nil {
			refreshed := *previous
			refreshed.loadedAt = time.Now()
			s.snapshot.Store(&refreshed)
			return &refreshed
		}
		cfg = defaultAnthropicStickyMagnetConfig()
	}
	return s.storeLocked(cfg)
}

func (s *AnthropicStickyMagnetService) storeLocked(cfg AnthropicStickyMagnetConfig) *anthropicStickyMagnetSnapshot {
	snapshot := &anthropicStickyMagnetSnapshot{
		groups:   make(map[int64]anthropicStickyMagnetGroupMatcher, len(cfg.Groups)),
		loadedAt: time.Now(),
	}
	for _, rule := range cfg.Groups {
		matcher := anthropicStickyMagnetGroupMatcher{
			mode:      rule.Mode,
			cooldown:  time.Duration(rule.CooldownMinutes) * time.Minute,
			threshold: rule.LoadThreshold,
		}
		if rule.Mode != AnthropicStickyMagnetModeOff {
			snapshot.anyEnabled = true
		}
		if len(rule.UserIDs) > 0 {
			matcher.users = make(map[int64]struct{}, len(rule.UserIDs))
			for _, id := range rule.UserIDs {
				matcher.users[id] = struct{}{}
			}
		}
		snapshot.groups[rule.GroupID] = matcher
	}
	s.snapshot.Store(snapshot)
	return snapshot
}

func (s *AnthropicStickyMagnetService) loadConfig(ctx context.Context) (AnthropicStickyMagnetConfig, error) {
	raw, err := s.settings.GetValue(ctx, SettingKeyAnthropicStickyMagnetPolicy)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return defaultAnthropicStickyMagnetConfig(), nil
		}
		return AnthropicStickyMagnetConfig{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return defaultAnthropicStickyMagnetConfig(), nil
	}
	var cfg AnthropicStickyMagnetConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return AnthropicStickyMagnetConfig{}, fmt.Errorf("parse %s: %w", SettingKeyAnthropicStickyMagnetPolicy, err)
	}
	return NormalizeAnthropicStickyMagnetConfig(cfg)
}

// Config returns the stored setting, the defaults when nothing was saved.
func (s *AnthropicStickyMagnetService) Config(ctx context.Context) (AnthropicStickyMagnetConfig, error) {
	return s.loadConfig(ctx)
}

// UpdateConfig validates, saves and applies the setting on this instance.
func (s *AnthropicStickyMagnetService) UpdateConfig(ctx context.Context, cfg AnthropicStickyMagnetConfig) (AnthropicStickyMagnetConfig, error) {
	cfg, err := NormalizeAnthropicStickyMagnetConfig(cfg)
	if err != nil {
		return cfg, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if err := s.settings.Set(ctx, SettingKeyAnthropicStickyMagnetPolicy, string(raw)); err != nil {
		return cfg, err
	}
	s.version++
	s.storeLocked(cfg)
	return cfg, nil
}
