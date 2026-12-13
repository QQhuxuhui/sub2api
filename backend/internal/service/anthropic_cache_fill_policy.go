package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Anthropic cache fill: a group that opts in gets one ephemeral cache
// breakpoint on the last message of /v1/messages requests that carry none, so
// clients that only cache their system prompt stop paying full price for the
// whole history every turn. Off by default; observe mode only logs what would
// happen.

const (
	// SettingKeyAnthropicCacheFillPolicy holds the JSON AnthropicCacheFillConfig.
	SettingKeyAnthropicCacheFillPolicy = "anthropic_cache_fill_policy"

	AnthropicCacheFillModeOff     = "off"
	AnthropicCacheFillModeObserve = "observe"
	AnthropicCacheFillModeApply   = "apply"

	anthropicCacheFillMaxGroups   = 200
	anthropicCacheFillMaxIDs      = 1000
	anthropicCacheFillConfigTTL   = 30 * time.Second
	anthropicCacheFillCooldownTTL = time.Hour
	anthropicCacheFillCooldownMax = 10000
)

// AnthropicCacheFillGroupRule is the setting of one group. Empty ID lists do
// not restrict; when both are set a request must match both.
type AnthropicCacheFillGroupRule struct {
	GroupID   int64   `json:"group_id"`
	Mode      string  `json:"mode"`
	UserIDs   []int64 `json:"user_ids"`
	APIKeyIDs []int64 `json:"api_key_ids"`
}

// AnthropicCacheFillConfig is the stored setting.
type AnthropicCacheFillConfig struct {
	Groups []AnthropicCacheFillGroupRule `json:"groups"`
}

func defaultAnthropicCacheFillConfig() AnthropicCacheFillConfig {
	return AnthropicCacheFillConfig{Groups: []AnthropicCacheFillGroupRule{}}
}

// NormalizeAnthropicCacheFillConfig trims and validates a config.
func NormalizeAnthropicCacheFillConfig(cfg AnthropicCacheFillConfig) (AnthropicCacheFillConfig, error) {
	invalid := func(format string, args ...any) (AnthropicCacheFillConfig, error) {
		return cfg, infraerrors.BadRequest("ANTHROPIC_CACHE_FILL_CONFIG_INVALID", fmt.Sprintf(format, args...))
	}
	if len(cfg.Groups) > anthropicCacheFillMaxGroups {
		return invalid("at most %d groups", anthropicCacheFillMaxGroups)
	}
	ids := func(name string, groupID int64, in []int64) ([]int64, error) {
		if len(in) > anthropicCacheFillMaxIDs {
			return nil, fmt.Errorf("group %d: at most %d %s", groupID, anthropicCacheFillMaxIDs, name)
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
	groups := make([]AnthropicCacheFillGroupRule, 0, len(cfg.Groups))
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
			rule.Mode = AnthropicCacheFillModeOff
		case AnthropicCacheFillModeOff, AnthropicCacheFillModeObserve, AnthropicCacheFillModeApply:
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
		groups = append(groups, rule)
	}
	cfg.Groups = groups
	return cfg, nil
}

type anthropicCacheFillGroupMatcher struct {
	mode    string
	users   map[int64]struct{}
	apiKeys map[int64]struct{}
}

func (m anthropicCacheFillGroupMatcher) matches(userID, apiKeyID int64) bool {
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

type anthropicCacheFillSnapshot struct {
	groups     map[int64]anthropicCacheFillGroupMatcher
	anyEnabled bool
	loadedAt   time.Time
}

// AnthropicCacheFillScope is what a request carries to the forward path when
// its group opted in and the user/key filter matched.
type AnthropicCacheFillScope struct {
	Mode       string
	GroupID    int64
	UserID     int64
	APIKeyID   int64
	ClientBody []byte

	svc *AnthropicCacheFillService
}

type anthropicCacheFillScopeKey struct{}

// WithAnthropicCacheFillScope stores the scope; nil turns the feature off for
// this request, overriding a scope set for an earlier group.
func WithAnthropicCacheFillScope(ctx context.Context, scope *AnthropicCacheFillScope) context.Context {
	return context.WithValue(ctx, anthropicCacheFillScopeKey{}, scope)
}

func anthropicCacheFillScopeFromContext(ctx context.Context) *AnthropicCacheFillScope {
	if ctx == nil {
		return nil
	}
	scope, _ := ctx.Value(anthropicCacheFillScopeKey{}).(*AnthropicCacheFillScope)
	return scope
}

// AnthropicCacheFillService owns the setting and the per-process memory of
// account/model pairs whose upstream rejected the added breakpoint.
type AnthropicCacheFillService struct {
	settings SettingRepository

	snapshot  atomic.Pointer[anthropicCacheFillSnapshot]
	reloading atomic.Bool
	publishMu sync.Mutex
	version   uint64

	cooldownMu sync.Mutex
	cooldown   map[string]time.Time
	now        func() time.Time
}

// NewAnthropicCacheFillService builds the service.
func NewAnthropicCacheFillService(settings SettingRepository) *AnthropicCacheFillService {
	return &AnthropicCacheFillService{
		settings: settings,
		cooldown: make(map[string]time.Time),
		now:      time.Now,
	}
}

// ScopeFor returns the scope for a request, nil when the feature is off for it.
// resolveGroup maps the key's group to the group the scheduler will actually
// use; it is only called when some group has the feature on.
func (s *AnthropicCacheFillService) ScopeFor(ctx context.Context, groupID *int64, userID, apiKeyID int64, clientBody []byte, resolveGroup func(context.Context, *int64) *int64) *AnthropicCacheFillScope {
	if s == nil || s.settings == nil || groupID == nil {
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
	matcher, ok := snapshot.groups[*groupID]
	if !ok || matcher.mode == AnthropicCacheFillModeOff || !matcher.matches(userID, apiKeyID) {
		return nil
	}
	return &AnthropicCacheFillScope{
		Mode:       matcher.mode,
		GroupID:    *groupID,
		UserID:     userID,
		APIKeyID:   apiKeyID,
		ClientBody: clientBody,
		svc:        s,
	}
}

func (s *AnthropicCacheFillService) currentSnapshot(ctx context.Context) *anthropicCacheFillSnapshot {
	snapshot := s.snapshot.Load()
	if snapshot == nil {
		return s.reload(ctx)
	}
	if time.Since(snapshot.loadedAt) >= anthropicCacheFillConfigTTL && s.reloading.CompareAndSwap(false, true) {
		go func() {
			defer s.reloading.Store(false)
			reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.reload(reloadCtx)
		}()
	}
	return snapshot
}

func (s *AnthropicCacheFillService) currentVersion() uint64 {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	return s.version
}

// reload keeps the previous snapshot when the setting can not be read, and
// drops its result when a save was published meanwhile.
func (s *AnthropicCacheFillService) reload(ctx context.Context) *anthropicCacheFillSnapshot {
	startVersion := s.currentVersion()
	cfg, err := s.loadConfig(ctx)

	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	previous := s.snapshot.Load()
	if s.version != startVersion && previous != nil {
		return previous
	}
	if err != nil {
		slog.Warn("anthropic_cache_fill.config_load_failed", "error", err)
		if previous != nil {
			refreshed := *previous
			refreshed.loadedAt = time.Now()
			s.snapshot.Store(&refreshed)
			return &refreshed
		}
		cfg = defaultAnthropicCacheFillConfig()
	}
	return s.storeLocked(cfg)
}

func (s *AnthropicCacheFillService) storeLocked(cfg AnthropicCacheFillConfig) *anthropicCacheFillSnapshot {
	snapshot := &anthropicCacheFillSnapshot{
		groups:   make(map[int64]anthropicCacheFillGroupMatcher, len(cfg.Groups)),
		loadedAt: time.Now(),
	}
	for _, rule := range cfg.Groups {
		matcher := anthropicCacheFillGroupMatcher{mode: rule.Mode}
		if rule.Mode != AnthropicCacheFillModeOff {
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
		snapshot.groups[rule.GroupID] = matcher
	}
	s.snapshot.Store(snapshot)
	return snapshot
}

func (s *AnthropicCacheFillService) loadConfig(ctx context.Context) (AnthropicCacheFillConfig, error) {
	raw, err := s.settings.GetValue(ctx, SettingKeyAnthropicCacheFillPolicy)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return defaultAnthropicCacheFillConfig(), nil
		}
		return AnthropicCacheFillConfig{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return defaultAnthropicCacheFillConfig(), nil
	}
	var cfg AnthropicCacheFillConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return AnthropicCacheFillConfig{}, fmt.Errorf("parse %s: %w", SettingKeyAnthropicCacheFillPolicy, err)
	}
	return NormalizeAnthropicCacheFillConfig(cfg)
}

// Config returns the stored setting, the defaults when nothing was saved.
func (s *AnthropicCacheFillService) Config(ctx context.Context) (AnthropicCacheFillConfig, error) {
	return s.loadConfig(ctx)
}

// UpdateConfig validates, saves and applies the setting on this instance.
func (s *AnthropicCacheFillService) UpdateConfig(ctx context.Context, cfg AnthropicCacheFillConfig) (AnthropicCacheFillConfig, error) {
	cfg, err := NormalizeAnthropicCacheFillConfig(cfg)
	if err != nil {
		return cfg, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if err := s.settings.Set(ctx, SettingKeyAnthropicCacheFillPolicy, string(raw)); err != nil {
		return cfg, err
	}
	s.version++
	s.storeLocked(cfg)
	return cfg, nil
}

func anthropicCacheFillCooldownKey(accountID int64, model string) string {
	return fmt.Sprintf("%d:%s", accountID, model)
}

// inCooldown reports whether the pair was recently found to reject the
// added breakpoint. Expired entries are dropped on read.
func (s *AnthropicCacheFillService) inCooldown(accountID int64, model string) bool {
	if s == nil {
		return false
	}
	key := anthropicCacheFillCooldownKey(accountID, model)
	s.cooldownMu.Lock()
	defer s.cooldownMu.Unlock()
	until, ok := s.cooldown[key]
	if !ok {
		return false
	}
	if s.now().Before(until) {
		return true
	}
	delete(s.cooldown, key)
	return false
}

// markCooldown remembers the pair for an hour. When the table is full of live
// entries the pair is not remembered; the next request just reverts again.
func (s *AnthropicCacheFillService) markCooldown(accountID int64, model string) bool {
	if s == nil {
		return false
	}
	key := anthropicCacheFillCooldownKey(accountID, model)
	now := s.now()
	s.cooldownMu.Lock()
	defer s.cooldownMu.Unlock()
	if _, exists := s.cooldown[key]; !exists && len(s.cooldown) >= anthropicCacheFillCooldownMax {
		for k, until := range s.cooldown {
			if !now.Before(until) {
				delete(s.cooldown, k)
			}
		}
		if len(s.cooldown) >= anthropicCacheFillCooldownMax {
			return false
		}
	}
	s.cooldown[key] = now.Add(anthropicCacheFillCooldownTTL)
	return true
}
