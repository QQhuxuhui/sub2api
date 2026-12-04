package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Anthropic session merge: a group that opts in has /v1/messages requests
// that carry no usable session (no metadata.user_id, a blank one, or a bare
// hex string) sent upstream with a synthetic Claude Code style user_id, so an
// upstream that counts sessions by metadata.user_id sees a handful of stable
// sessions instead of one per request. Only Anthropic API key accounts without
// passthrough are rewritten. Off by default; observe mode only counts.

const (
	// SettingKeyAnthropicSessionMergePolicy holds the JSON AnthropicSessionMergeConfig.
	SettingKeyAnthropicSessionMergePolicy = "anthropic_session_merge_policy"

	AnthropicSessionMergeModeOff     = "off"
	AnthropicSessionMergeModeObserve = "observe"
	AnthropicSessionMergeModeApply   = "apply"

	anthropicSessionMergeMaxGroups        = 200
	anthropicSessionMergeMaxIDs           = 1000
	anthropicSessionMergeMaxPrefixes      = 50
	anthropicSessionMergeMaxPrefixLen     = 128
	anthropicSessionMergeDefaultWindowMin = 30
	anthropicSessionMergeMinWindowMin     = 5
	anthropicSessionMergeMaxWindowMin     = 240
	anthropicSessionMergeDefaultBuckets   = 4
	anthropicSessionMergeMaxBuckets       = 32
	anthropicSessionMergeConfigTTL        = 30 * time.Second
	anthropicSessionMergeMaxDistinct      = 10000
)

// AnthropicSessionMergeGroupRule is the setting of one group. Empty ID and
// prefix lists do not restrict; when several are set a request must match all.
type AnthropicSessionMergeGroupRule struct {
	GroupID       int64    `json:"group_id"`
	Mode          string   `json:"mode"`
	UserIDs       []int64  `json:"user_ids"`
	APIKeyIDs     []int64  `json:"api_key_ids"`
	UAPrefixes    []string `json:"ua_prefixes"`
	WindowMinutes int      `json:"window_minutes"`
	Buckets       int      `json:"buckets"`
}

// AnthropicSessionMergeConfig is the stored setting.
type AnthropicSessionMergeConfig struct {
	Groups []AnthropicSessionMergeGroupRule `json:"groups"`
}

// AnthropicSessionMergeConfigView is what the admin API returns: the setting
// and the identifier of its normalized content, comparable across instances.
type AnthropicSessionMergeConfigView struct {
	AnthropicSessionMergeConfig
	ConfigID string `json:"config_id"`
}

func defaultAnthropicSessionMergeConfig() AnthropicSessionMergeConfig {
	return AnthropicSessionMergeConfig{Groups: []AnthropicSessionMergeGroupRule{}}
}

// NormalizeAnthropicSessionMergeConfig trims, fills defaults and validates.
func NormalizeAnthropicSessionMergeConfig(cfg AnthropicSessionMergeConfig) (AnthropicSessionMergeConfig, error) {
	invalid := func(format string, args ...any) (AnthropicSessionMergeConfig, error) {
		return cfg, infraerrors.BadRequest("ANTHROPIC_SESSION_MERGE_CONFIG_INVALID", fmt.Sprintf(format, args...))
	}
	if len(cfg.Groups) > anthropicSessionMergeMaxGroups {
		return invalid("at most %d groups", anthropicSessionMergeMaxGroups)
	}
	ids := func(name string, groupID int64, in []int64) ([]int64, error) {
		if len(in) > anthropicSessionMergeMaxIDs {
			return nil, fmt.Errorf("group %d: at most %d %s", groupID, anthropicSessionMergeMaxIDs, name)
		}
		out := make([]int64, 0, len(in))
		seen := make(map[int64]struct{}, len(in))
		for _, id := range in {
			if id <= 0 {
				return nil, fmt.Errorf("group %d: invalid %s entry %d", groupID, name, id)
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
		return out, nil
	}
	groups := make([]AnthropicSessionMergeGroupRule, 0, len(cfg.Groups))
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
			rule.Mode = AnthropicSessionMergeModeOff
		case AnthropicSessionMergeModeOff, AnthropicSessionMergeModeObserve, AnthropicSessionMergeModeApply:
		default:
			return invalid("group %d: mode must be off, observe or apply", rule.GroupID)
		}
		var err error
		if rule.UserIDs, err = ids("user_ids", rule.GroupID, rule.UserIDs); err != nil {
			return invalid("%s", err.Error())
		}
		if rule.APIKeyIDs, err = ids("api_key_ids", rule.GroupID, rule.APIKeyIDs); err != nil {
			return invalid("%s", err.Error())
		}
		if len(rule.UAPrefixes) > anthropicSessionMergeMaxPrefixes {
			return invalid("group %d: at most %d ua_prefixes", rule.GroupID, anthropicSessionMergeMaxPrefixes)
		}
		prefixes := make([]string, 0, len(rule.UAPrefixes))
		seenPrefix := make(map[string]struct{}, len(rule.UAPrefixes))
		for i, p := range rule.UAPrefixes {
			p = strings.TrimSpace(p)
			// An empty prefix would match every User-Agent and silently widen
			// the rollout, so it is an error rather than something to drop.
			if p == "" {
				return invalid("group %d: ua_prefixes[%d] is empty", rule.GroupID, i)
			}
			if len(p) > anthropicSessionMergeMaxPrefixLen {
				return invalid("group %d: ua_prefixes[%d] longer than %d", rule.GroupID, i, anthropicSessionMergeMaxPrefixLen)
			}
			key := strings.ToLower(p)
			if _, dup := seenPrefix[key]; dup {
				continue
			}
			seenPrefix[key] = struct{}{}
			prefixes = append(prefixes, p)
		}
		rule.UAPrefixes = prefixes
		if rule.WindowMinutes == 0 {
			rule.WindowMinutes = anthropicSessionMergeDefaultWindowMin
		}
		if rule.WindowMinutes < anthropicSessionMergeMinWindowMin || rule.WindowMinutes > anthropicSessionMergeMaxWindowMin {
			return invalid("group %d: window_minutes must be %d-%d", rule.GroupID, anthropicSessionMergeMinWindowMin, anthropicSessionMergeMaxWindowMin)
		}
		if rule.Buckets == 0 {
			rule.Buckets = anthropicSessionMergeDefaultBuckets
		}
		if rule.Buckets < 1 || rule.Buckets > anthropicSessionMergeMaxBuckets {
			return invalid("group %d: buckets must be 1-%d", rule.GroupID, anthropicSessionMergeMaxBuckets)
		}
		groups = append(groups, rule)
	}
	cfg.Groups = groups
	return cfg, nil
}

func anthropicSessionMergeConfigID(cfg AnthropicSessionMergeConfig) string {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:12]
}

type anthropicSessionMergeGroupMatcher struct {
	rule     AnthropicSessionMergeGroupRule
	users    map[int64]struct{}
	apiKeys  map[int64]struct{}
	prefixes []string // lower case
}

func (m anthropicSessionMergeGroupMatcher) matchesSubject(userID, apiKeyID int64) bool {
	if len(m.users) > 0 {
		if _, ok := m.users[userID]; !ok {
			return false
		}
	}
	if len(m.apiKeys) > 0 {
		if _, ok := m.apiKeys[apiKeyID]; !ok {
			return false
		}
	}
	return true
}

func (m anthropicSessionMergeGroupMatcher) matchesUA(uaLower string) bool {
	if len(m.prefixes) == 0 {
		return true
	}
	for _, p := range m.prefixes {
		if strings.HasPrefix(uaLower, p) {
			return true
		}
	}
	return false
}

type anthropicSessionMergeSnapshot struct {
	groups     map[int64]anthropicSessionMergeGroupMatcher
	anyEnabled bool
	configID   string
	loadedAt   time.Time
}

// AnthropicSessionMergeService owns the setting and the per-process counters.
type AnthropicSessionMergeService struct {
	settings SettingRepository

	snapshot  atomic.Pointer[anthropicSessionMergeSnapshot]
	reloading atomic.Bool
	writeMu   sync.Mutex // serializes UpdateConfig
	publishMu sync.Mutex // guards snapshot publish and apply in-flight registration
	version   uint64

	stats    *anthropicSessionMergeStats
	now      func() time.Time
	instance string
}

// NewAnthropicSessionMergeService builds the service.
func NewAnthropicSessionMergeService(settings SettingRepository) *AnthropicSessionMergeService {
	host, _ := os.Hostname()
	svc := &AnthropicSessionMergeService{
		settings: settings,
		stats:    newAnthropicSessionMergeStats(),
		now:      time.Now,
		instance: host,
	}
	// Statistics follow the service clock (replaceable in tests).
	svc.stats.clock = func() time.Time { return svc.now() }
	return svc
}

func (s *AnthropicSessionMergeService) currentSnapshot(ctx context.Context) *anthropicSessionMergeSnapshot {
	snapshot := s.snapshot.Load()
	if snapshot == nil {
		return s.reload(ctx)
	}
	if time.Since(snapshot.loadedAt) >= anthropicSessionMergeConfigTTL && s.reloading.CompareAndSwap(false, true) {
		go func() {
			defer s.reloading.Store(false)
			reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.reload(reloadCtx)
		}()
	}
	return snapshot
}

func (s *AnthropicSessionMergeService) currentVersion() uint64 {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	return s.version
}

// reload keeps the previous snapshot when the setting can not be read, and
// drops its result when a save was published meanwhile.
func (s *AnthropicSessionMergeService) reload(ctx context.Context) *anthropicSessionMergeSnapshot {
	startVersion := s.currentVersion()
	cfg, err := s.loadConfig(ctx)

	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	previous := s.snapshot.Load()
	if s.version != startVersion && previous != nil {
		return previous
	}
	if err != nil {
		slog.Warn("anthropic_session_merge.config_load_failed", "error", err)
		if previous != nil {
			refreshed := *previous
			refreshed.loadedAt = time.Now()
			s.snapshot.Store(&refreshed)
			return &refreshed
		}
		cfg = defaultAnthropicSessionMergeConfig()
	}
	return s.storeLocked(cfg)
}

func (s *AnthropicSessionMergeService) storeLocked(cfg AnthropicSessionMergeConfig) *anthropicSessionMergeSnapshot {
	snapshot := &anthropicSessionMergeSnapshot{
		groups:   make(map[int64]anthropicSessionMergeGroupMatcher, len(cfg.Groups)),
		configID: anthropicSessionMergeConfigID(cfg),
		loadedAt: time.Now(),
	}
	for _, rule := range cfg.Groups {
		matcher := anthropicSessionMergeGroupMatcher{rule: rule}
		if rule.Mode != AnthropicSessionMergeModeOff {
			snapshot.anyEnabled = true
		}
		if len(rule.UserIDs) > 0 {
			matcher.users = make(map[int64]struct{}, len(rule.UserIDs))
			for _, id := range rule.UserIDs {
				matcher.users[id] = struct{}{}
			}
		}
		if len(rule.APIKeyIDs) > 0 {
			matcher.apiKeys = make(map[int64]struct{}, len(rule.APIKeyIDs))
			for _, id := range rule.APIKeyIDs {
				matcher.apiKeys[id] = struct{}{}
			}
		}
		for _, p := range rule.UAPrefixes {
			matcher.prefixes = append(matcher.prefixes, strings.ToLower(p))
		}
		snapshot.groups[rule.GroupID] = matcher
	}
	s.snapshot.Store(snapshot)
	return snapshot
}

func (s *AnthropicSessionMergeService) loadConfig(ctx context.Context) (AnthropicSessionMergeConfig, error) {
	if s.settings == nil {
		return defaultAnthropicSessionMergeConfig(), nil
	}
	raw, err := s.settings.GetValue(ctx, SettingKeyAnthropicSessionMergePolicy)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return defaultAnthropicSessionMergeConfig(), nil
		}
		return AnthropicSessionMergeConfig{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return defaultAnthropicSessionMergeConfig(), nil
	}
	var cfg AnthropicSessionMergeConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return AnthropicSessionMergeConfig{}, fmt.Errorf("parse %s: %w", SettingKeyAnthropicSessionMergePolicy, err)
	}
	return NormalizeAnthropicSessionMergeConfig(cfg)
}

// Config returns the stored setting, the defaults when nothing was saved.
func (s *AnthropicSessionMergeService) Config(ctx context.Context) (AnthropicSessionMergeConfigView, error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return AnthropicSessionMergeConfigView{}, err
	}
	return AnthropicSessionMergeConfigView{AnthropicSessionMergeConfig: cfg, ConfigID: anthropicSessionMergeConfigID(cfg)}, nil
}

// UpdateConfig validates, saves and applies the setting on this instance.
// expectedConfigID, when set, must equal the id of the stored setting: a save
// based on a stale view (another tab, another admin) is refused with a
// conflict instead of silently undoing a newer change such as a rollback.
//
// Saves are serialized by writeMu; publishMu only guards publishing the
// in-memory snapshot, so a slow settings write never blocks requests.
// The compare and the write are atomic within this process; the settings
// repository offers no compare-and-set, so two instances saving at the same
// moment are not detected (saves go through one admin at a time in practice).
func (s *AnthropicSessionMergeService) UpdateConfig(ctx context.Context, cfg AnthropicSessionMergeConfig, expectedConfigID string) (AnthropicSessionMergeConfigView, error) {
	cfg, err := NormalizeAnthropicSessionMergeConfig(cfg)
	if err != nil {
		return AnthropicSessionMergeConfigView{}, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return AnthropicSessionMergeConfigView{}, err
	}
	if s.settings == nil {
		return AnthropicSessionMergeConfigView{}, errors.New("settings repository unavailable")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if expected := strings.TrimSpace(expectedConfigID); expected != "" {
		stored, err := s.loadConfig(ctx)
		if err != nil {
			return AnthropicSessionMergeConfigView{}, err
		}
		if current := anthropicSessionMergeConfigID(stored); current != expected {
			return AnthropicSessionMergeConfigView{}, infraerrors.Conflict("ANTHROPIC_SESSION_MERGE_CONFIG_CONFLICT",
				fmt.Sprintf("the setting changed since it was loaded (now %s); reload and edit again", current))
		}
	}
	if err := s.settings.Set(ctx, SettingKeyAnthropicSessionMergePolicy, string(raw)); err != nil {
		return AnthropicSessionMergeConfigView{}, err
	}
	s.publishMu.Lock()
	s.version++
	s.storeLocked(cfg)
	s.publishMu.Unlock()
	return AnthropicSessionMergeConfigView{AnthropicSessionMergeConfig: cfg, ConfigID: anthropicSessionMergeConfigID(cfg)}, nil
}

// ---- statistics ----

// AnthropicSessionMergeWindowStats are the counters of one group in one window.
// Requests are counted by logical request; results go to the group and window
// of the first injection.
type AnthropicSessionMergeWindowStats struct {
	WindowStart          time.Time        `json:"window_start"`
	WindowEnd            time.Time        `json:"window_end"`
	Eligible             int64            `json:"eligible"`
	Skipped              map[string]int64 `json:"skipped"`
	Outbound             int64            `json:"outbound"`
	Applied              int64            `json:"applied"`
	Finished             int64            `json:"finished"`
	FinalOK              int64            `json:"final_ok"`
	DisabledAfterFailure int64            `json:"disabled_after_failure"`
	DistinctSeeds        int              `json:"distinct_seeds"`
	DistinctSessions     int              `json:"distinct_sessions"`
	SeedsTruncated       bool             `json:"seeds_truncated"`
	SessionsTruncated    bool             `json:"sessions_truncated"`
	Buckets              []int64          `json:"buckets"`

	index    int64
	seeds    map[uint64]struct{}
	sessions map[uint64]struct{}
}

// AnthropicSessionMergeGroupStats lists the retained windows of one group,
// newest first.
type AnthropicSessionMergeGroupStats struct {
	GroupID       int64                               `json:"group_id"`
	Mode          string                              `json:"mode"`
	WindowMinutes int                                 `json:"window_minutes"`
	Buckets       int                                 `json:"buckets"`
	Windows       []*AnthropicSessionMergeWindowStats `json:"windows"`
}

// AnthropicSessionMergeStatsView is the per-instance statistics response.
type AnthropicSessionMergeStatsView struct {
	Instance      string                            `json:"instance"`
	ConfigID      string                            `json:"config_id"`
	InflightApply int64                             `json:"inflight_apply"`
	LateFinished  int64                             `json:"late_finished"`
	LateFinalOK   int64                             `json:"late_final_ok"`
	Groups        []AnthropicSessionMergeGroupStats `json:"groups"`
}

type anthropicSessionMergeGroupWindows struct {
	windowMinutes int
	buckets       int
	cur, prev     *AnthropicSessionMergeWindowStats
}

type anthropicSessionMergeStats struct {
	clock        func() time.Time
	mu           sync.Mutex
	groups       map[int64]*anthropicSessionMergeGroupWindows
	inflight     int64
	lateFinished int64
	lateFinalOK  int64
}

func newAnthropicSessionMergeStats() *anthropicSessionMergeStats {
	return &anthropicSessionMergeStats{clock: time.Now, groups: make(map[int64]*anthropicSessionMergeGroupWindows)}
}

func newAnthropicSessionMergeWindow(index int64, windowMinutes, buckets int) *AnthropicSessionMergeWindowStats {
	span := time.Duration(windowMinutes) * time.Minute
	start := time.Unix(index*int64(span/time.Second), 0).UTC()
	return &AnthropicSessionMergeWindowStats{
		WindowStart: start,
		WindowEnd:   start.Add(span),
		Skipped:     make(map[string]int64),
		Buckets:     make([]int64, buckets),
		index:       index,
		seeds:       make(map[uint64]struct{}),
		sessions:    make(map[uint64]struct{}),
	}
}

// windowLocked returns the window for index, rotating forward when index is
// newer. create=false never rotates and returns nil for a window that is not
// retained (late results). Callers hold s.mu.
func (s *anthropicSessionMergeStats) windowLocked(groupID int64, windowMinutes, buckets int, index int64, create bool) *AnthropicSessionMergeWindowStats {
	g := s.groups[groupID]
	if g == nil || g.windowMinutes != windowMinutes || g.buckets != buckets {
		if !create {
			return nil
		}
		g = &anthropicSessionMergeGroupWindows{windowMinutes: windowMinutes, buckets: buckets}
		s.groups[groupID] = g
	}
	switch {
	case g.cur != nil && g.cur.index == index:
		return g.cur
	case g.prev != nil && g.prev.index == index:
		return g.prev
	case !create:
		return nil
	case g.cur != nil && g.prev == nil && index == g.cur.index-1:
		// A request that arrived in the previous window but was decided
		// after the current window opened (it waited for a slot).
		g.prev = newAnthropicSessionMergeWindow(index, windowMinutes, buckets)
		return g.prev
	case g.cur == nil || index > g.cur.index:
		switch {
		case g.cur != nil && index == g.cur.index+1:
			g.prev = g.cur
		case g.cur == nil && g.prev != nil && g.prev.index == index-1:
			// Stats already moved the old current window to prev: keep it.
		default:
			g.prev = nil
		}
		g.cur = newAnthropicSessionMergeWindow(index, windowMinutes, buckets)
		return g.cur
	default:
		return nil
	}
}

func addDistinct(set map[uint64]struct{}, key uint64, truncated *bool) {
	if _, ok := set[key]; ok {
		return
	}
	if len(set) >= anthropicSessionMergeMaxDistinct {
		*truncated = true
		return
	}
	set[key] = struct{}{}
}

func (s *anthropicSessionMergeStats) recordDecision(scope *AnthropicSessionMergeScope, decision string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.windowLocked(scope.GroupID, scope.windowMinutes, scope.buckets, scope.windowIndex, true)
	if w == nil {
		return
	}
	if decision != anthropicSessionMergeCandidate {
		w.Skipped[decision]++
		return
	}
	w.Eligible++
	addDistinct(w.seeds, scope.seedKey, &w.SeedsTruncated)
	addDistinct(w.sessions, scope.sessionKey, &w.SessionsTruncated)
	if scope.bucket >= 0 && scope.bucket < len(w.Buckets) {
		w.Buckets[scope.bucket]++
	}
}

func (s *anthropicSessionMergeStats) incr(scope *AnthropicSessionMergeScope, field func(*AnthropicSessionMergeWindowStats)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.clock())
	w := s.windowLocked(scope.GroupID, scope.windowMinutes, scope.buckets, scope.windowIndex, false)
	if w == nil {
		return false
	}
	field(w)
	return true
}

// pruneLocked drops windows older than the previous one at now, also when no
// request has come in since, and groups left with no window. Callers hold s.mu.
func (s *anthropicSessionMergeStats) pruneLocked(now time.Time) {
	for id, g := range s.groups {
		nowIndex := now.Unix() / int64(g.windowMinutes*60)
		if g.prev != nil && g.prev.index < nowIndex-1 {
			g.prev = nil
		}
		if g.cur != nil && g.cur.index < nowIndex-1 {
			g.cur = nil
		}
		if g.cur != nil && g.cur.index < nowIndex {
			// cur is the previous window now.
			g.prev, g.cur = g.cur, nil
		}
		if g.cur == nil && g.prev == nil {
			delete(s.groups, id)
		}
	}
}

func (s *anthropicSessionMergeStats) addInflight(delta int64) {
	s.mu.Lock()
	s.inflight += delta
	s.mu.Unlock()
}

func (s *anthropicSessionMergeStats) finish(scope *AnthropicSessionMergeScope, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A window past retention counts as late even if nothing has pruned it yet.
	s.pruneLocked(s.clock())
	w := s.windowLocked(scope.GroupID, scope.windowMinutes, scope.buckets, scope.windowIndex, false)
	if w == nil {
		s.lateFinished++
		if ok {
			s.lateFinalOK++
		}
		return
	}
	w.Finished++
	if ok {
		w.FinalOK++
	}
}

// Stats returns this instance's counters.
func (s *AnthropicSessionMergeService) Stats(ctx context.Context) AnthropicSessionMergeStatsView {
	view := AnthropicSessionMergeStatsView{Instance: s.instance, Groups: []AnthropicSessionMergeGroupStats{}}
	s.currentSnapshot(ctx) // may trigger a reload; must run before publishMu is held
	// The config id and the in-flight count are read under the lock that
	// publishes snapshots and registers apply scopes, so they agree.
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	snapshot := s.snapshot.Load()
	modes := map[int64]string{}
	if snapshot != nil {
		view.ConfigID = snapshot.configID
		for id, m := range snapshot.groups {
			modes[id] = m.rule.Mode
		}
	}
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	s.stats.pruneLocked(s.stats.clock())
	view.InflightApply = s.stats.inflight
	view.LateFinished = s.stats.lateFinished
	view.LateFinalOK = s.stats.lateFinalOK
	for id, g := range s.stats.groups {
		gs := AnthropicSessionMergeGroupStats{GroupID: id, Mode: modes[id], WindowMinutes: g.windowMinutes, Buckets: g.buckets, Windows: []*AnthropicSessionMergeWindowStats{}}
		for _, w := range []*AnthropicSessionMergeWindowStats{g.cur, g.prev} {
			if w == nil {
				continue
			}
			cp := *w
			cp.Skipped = make(map[string]int64, len(w.Skipped))
			for k, v := range w.Skipped {
				cp.Skipped[k] = v
			}
			cp.Buckets = append([]int64(nil), w.Buckets...)
			cp.DistinctSeeds = len(w.seeds)
			cp.DistinctSessions = len(w.sessions)
			cp.seeds, cp.sessions = nil, nil
			gs.Windows = append(gs.Windows, &cp)
		}
		view.Groups = append(view.Groups, gs)
	}
	sort.Slice(view.Groups, func(i, j int) bool { return view.Groups[i].GroupID < view.Groups[j].GroupID })
	return view
}
