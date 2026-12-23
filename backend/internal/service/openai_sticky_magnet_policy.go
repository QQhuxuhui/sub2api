package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// OpenAI sticky magnet (优先回流, dev 二开): in a group that opts in, a session
// bound to a lower priority account moves back to a strictly higher priority
// (lower number) account that has room, at most once per cooldown. Only the
// legacy OpenAI scheduler is hooked; the advanced scheduler is untouched.
//
// It mirrors the Anthropic sticky magnet's return side and reuses its Redis
// store (bindings, cooldown, observe marker, account results window). It has
// no preserve side: a failover still rebinds the session as before.
//
// Off by default; observe mode keeps the behaviour unchanged and only logs.

// SettingKeyOpenAIStickyMagnetPolicy holds the JSON OpenAIStickyMagnetConfig.
const SettingKeyOpenAIStickyMagnetPolicy = "openai_sticky_magnet_policy"

const openAIStickyMagnetConfigInvalid = "OPENAI_STICKY_MAGNET_CONFIG_INVALID"

// OpenAIStickyMagnetGroupRule is the setting of one group.
type OpenAIStickyMagnetGroupRule struct {
	GroupID         int64  `json:"group_id"`
	Mode            string `json:"mode"`
	CooldownMinutes int    `json:"cooldown_minutes"`
	LoadThreshold   int    `json:"load_threshold"`
}

// OpenAIStickyMagnetConfig is the stored setting.
type OpenAIStickyMagnetConfig struct {
	Groups []OpenAIStickyMagnetGroupRule `json:"groups"`
}

func defaultOpenAIStickyMagnetConfig() OpenAIStickyMagnetConfig {
	return OpenAIStickyMagnetConfig{Groups: []OpenAIStickyMagnetGroupRule{}}
}

// NormalizeOpenAIStickyMagnetConfig trims, fills defaults and validates with
// the same rules as the Anthropic magnet (no user list).
func NormalizeOpenAIStickyMagnetConfig(cfg OpenAIStickyMagnetConfig) (OpenAIStickyMagnetConfig, error) {
	in := AnthropicStickyMagnetConfig{Groups: make([]AnthropicStickyMagnetGroupRule, 0, len(cfg.Groups))}
	for _, rule := range cfg.Groups {
		in.Groups = append(in.Groups, AnthropicStickyMagnetGroupRule{
			GroupID:         rule.GroupID,
			Mode:            rule.Mode,
			CooldownMinutes: rule.CooldownMinutes,
			LoadThreshold:   rule.LoadThreshold,
		})
	}
	out, err := NormalizeAnthropicStickyMagnetConfig(in)
	if err != nil {
		return cfg, infraerrors.BadRequest(openAIStickyMagnetConfigInvalid, infraerrors.Message(err))
	}
	normalized := OpenAIStickyMagnetConfig{Groups: make([]OpenAIStickyMagnetGroupRule, 0, len(out.Groups))}
	for _, rule := range out.Groups {
		normalized.Groups = append(normalized.Groups, OpenAIStickyMagnetGroupRule{
			GroupID:         rule.GroupID,
			Mode:            rule.Mode,
			CooldownMinutes: rule.CooldownMinutes,
			LoadThreshold:   rule.LoadThreshold,
		})
	}
	return normalized, nil
}

// DecodeOpenAIStickyMagnetConfig parses an admin payload, refusing unknown
// fields (a user list included: this feature has none).
func DecodeOpenAIStickyMagnetConfig(raw []byte) (OpenAIStickyMagnetConfig, error) {
	var cfg *OpenAIStickyMagnetConfig
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return OpenAIStickyMagnetConfig{}, infraerrors.BadRequest(openAIStickyMagnetConfigInvalid, "Invalid request: "+err.Error())
	}
	if cfg == nil {
		return OpenAIStickyMagnetConfig{}, infraerrors.BadRequest(openAIStickyMagnetConfigInvalid, "Invalid request: empty body")
	}
	// Anything after the object, a stray closing bracket included, is refused.
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return OpenAIStickyMagnetConfig{}, infraerrors.BadRequest(openAIStickyMagnetConfigInvalid, "Invalid request: trailing data")
	}
	return *cfg, nil
}

// openAIStickyMagnetRule is the resolved setting of one enabled group.
type openAIStickyMagnetRule struct {
	groupID   int64
	mode      string
	cooldown  time.Duration
	threshold int
}

type openAIStickyMagnetSnapshot struct {
	groups     map[int64]openAIStickyMagnetRule
	anyEnabled bool
	loadedAt   time.Time
}

// OpenAIStickyMagnetService holds the setting and the store.
type OpenAIStickyMagnetService struct {
	settings SettingRepository
	store    AnthropicStickyMagnetStore
	gateway  *OpenAIGatewayService

	snapshot  atomic.Pointer[openAIStickyMagnetSnapshot]
	reloading atomic.Bool
	publishMu sync.Mutex
	version   uint64
}

// NewOpenAIStickyMagnetService builds the service and attaches it to the
// OpenAI gateway service. It does not wrap the gateway's cache: the OpenAI
// gateway type-asserts its cache for extra capabilities a wrapper would hide.
func NewOpenAIStickyMagnetService(settings SettingRepository, store AnthropicStickyMagnetStore, gateway *OpenAIGatewayService) *OpenAIStickyMagnetService {
	svc := &OpenAIStickyMagnetService{settings: settings, store: store, gateway: gateway}
	if gateway != nil {
		gateway.openAIStickyMagnet = svc
	}
	return svc
}

// ruleFor returns the rule of the scheduling group when the feature is
// observe or apply for it and the group is an OpenAI group. The policy
// snapshot is read first, so a group without a rule costs no group lookup.
func (s *OpenAIStickyMagnetService) ruleFor(ctx context.Context, groupID *int64) (openAIStickyMagnetRule, bool) {
	var none openAIStickyMagnetRule
	if s == nil || s.settings == nil || s.store == nil || groupID == nil || *groupID <= 0 {
		return none, false
	}
	snapshot := s.currentSnapshot(ctx)
	if snapshot == nil || !snapshot.anyEnabled {
		return none, false
	}
	rule, ok := snapshot.groups[*groupID]
	if !ok || rule.mode == AnthropicStickyMagnetModeOff {
		return none, false
	}
	group := s.resolveGroup(ctx, *groupID)
	if group == nil || group.Platform != PlatformOpenAI {
		return none, false
	}
	return rule, true
}

// resolveGroup reuses the authenticated group when it is the scheduling group
// (no query), and otherwise reads it without account counts.
func (s *OpenAIStickyMagnetService) resolveGroup(ctx context.Context, groupID int64) *Group {
	if ctx != nil {
		if ctxGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(ctxGroup) && ctxGroup.ID == groupID {
			return ctxGroup
		}
	}
	if s.gateway == nil || s.gateway.schedulerSnapshot == nil {
		return nil
	}
	group, err := s.gateway.schedulerSnapshot.GetGroupByIDLite(ctx, groupID)
	if err != nil {
		slog.Debug("openai.sticky_magnet_group_load_failed", "group_id", groupID, "error", err)
		return nil
	}
	return group
}

func (s *OpenAIStickyMagnetService) currentSnapshot(ctx context.Context) *openAIStickyMagnetSnapshot {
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

func (s *OpenAIStickyMagnetService) currentVersion() uint64 {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	return s.version
}

// reload keeps the previous snapshot when the setting can not be read, and
// drops its result when a save was published meanwhile.
func (s *OpenAIStickyMagnetService) reload(ctx context.Context) *openAIStickyMagnetSnapshot {
	startVersion := s.currentVersion()
	cfg, err := s.loadConfig(ctx)

	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	previous := s.snapshot.Load()
	if s.version != startVersion && previous != nil {
		return previous
	}
	if err != nil {
		slog.Warn("openai_sticky_magnet.config_load_failed", "error", err)
		if previous != nil {
			refreshed := *previous
			refreshed.loadedAt = time.Now()
			s.snapshot.Store(&refreshed)
			return &refreshed
		}
		cfg = defaultOpenAIStickyMagnetConfig()
	}
	return s.storeLocked(cfg)
}

func (s *OpenAIStickyMagnetService) storeLocked(cfg OpenAIStickyMagnetConfig) *openAIStickyMagnetSnapshot {
	snapshot := &openAIStickyMagnetSnapshot{
		groups:   make(map[int64]openAIStickyMagnetRule, len(cfg.Groups)),
		loadedAt: time.Now(),
	}
	for _, rule := range cfg.Groups {
		if rule.Mode != AnthropicStickyMagnetModeOff {
			snapshot.anyEnabled = true
		}
		snapshot.groups[rule.GroupID] = openAIStickyMagnetRule{
			groupID:   rule.GroupID,
			mode:      rule.Mode,
			cooldown:  time.Duration(rule.CooldownMinutes) * time.Minute,
			threshold: rule.LoadThreshold,
		}
	}
	s.snapshot.Store(snapshot)
	return snapshot
}

func (s *OpenAIStickyMagnetService) loadConfig(ctx context.Context) (OpenAIStickyMagnetConfig, error) {
	raw, err := s.settings.GetValue(ctx, SettingKeyOpenAIStickyMagnetPolicy)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return defaultOpenAIStickyMagnetConfig(), nil
		}
		return OpenAIStickyMagnetConfig{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return defaultOpenAIStickyMagnetConfig(), nil
	}
	var cfg OpenAIStickyMagnetConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return OpenAIStickyMagnetConfig{}, fmt.Errorf("parse %s: %w", SettingKeyOpenAIStickyMagnetPolicy, err)
	}
	return NormalizeOpenAIStickyMagnetConfig(cfg)
}

// Config returns the stored setting, the defaults when nothing was saved.
func (s *OpenAIStickyMagnetService) Config(ctx context.Context) (OpenAIStickyMagnetConfig, error) {
	return s.loadConfig(ctx)
}

// UpdateConfig validates, saves and applies the setting on this instance.
func (s *OpenAIStickyMagnetService) UpdateConfig(ctx context.Context, cfg OpenAIStickyMagnetConfig) (OpenAIStickyMagnetConfig, error) {
	cfg, err := NormalizeOpenAIStickyMagnetConfig(cfg)
	if err != nil {
		return cfg, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if err := s.settings.Set(ctx, SettingKeyOpenAIStickyMagnetPolicy, string(raw)); err != nil {
		return cfg, err
	}
	s.version++
	s.storeLocked(cfg)
	return cfg, nil
}
