package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

// OpenAI exit cache simulation: the cache reads shown (and billed) for a
// Responses request are simulated once at the gateway exit, from the request
// itself and the session's timing, independent of the upstream account. Its
// configuration is one settings key; with it off nothing changes.
const SettingKeyOpenAICacheExitSim = "openai_cache_exit_sim"

const (
	openAICacheExitSimMaxGaps      = 16
	openAICacheExitSimCacheTTL     = 10 * time.Second
	openAICacheExitSimErrorTTL     = 2 * time.Second
	openAICacheExitSimDBTimeout    = 2 * time.Second
	openAICacheExitSimMaxGroupIDs  = 1000
	openAICacheExitSimDefaultRatio = 95.0
)

// OpenAICacheExitSimGap is one row of the gap table: a gap below MaxSeconds
// (0 = every longer gap, the last row) keeps Ratio percent of the reachable
// cache reads.
type OpenAICacheExitSimGap struct {
	MaxSeconds int     `json:"max_seconds"`
	Ratio      float64 `json:"ratio"`
}

// OpenAICacheExitSimConfig is the stored configuration.
type OpenAICacheExitSimConfig struct {
	Enabled bool `json:"enabled"`
	// GroupIDs empty: every OpenAI group; otherwise only these groups.
	GroupIDs     []int64                 `json:"group_ids"`
	GapRatios    []OpenAICacheExitSimGap `json:"gap_ratios"`
	UnknownRatio float64                 `json:"unknown_ratio"`
	// Groups: per-group strength (openai_cache_exit_sim_levels.go).
	Groups []OpenAICacheExitSimGroup `json:"groups"`
	// Overrides: per-user / per-account exceptions.
	Overrides []OpenAICacheExitSimOverride `json:"overrides"`
	// UpstreamFloor: never show fewer cache reads than the serving account
	// really read. nil or false: the simulated value stands, also below the
	// upstream (an "off" exception and a failed session read still floor).
	// A PUT without the field keeps the stored value.
	UpstreamFloor *bool `json:"upstream_floor,omitempty"`

	overrideIndex map[openAICacheExitSimOverrideKey]string
}

// DefaultOpenAICacheExitSimConfig is off, with the gap table measured on
// 2026-12-10 (same-account continuations, real cache reads over the history
// share estimate).
func DefaultOpenAICacheExitSimConfig() OpenAICacheExitSimConfig {
	return OpenAICacheExitSimConfig{
		GroupIDs: []int64{},
		GapRatios: []OpenAICacheExitSimGap{
			{MaxSeconds: 30, Ratio: 96.5},
			{MaxSeconds: 60, Ratio: 94.0},
			{MaxSeconds: 180, Ratio: 92.5},
			{MaxSeconds: 300, Ratio: 92.4},
			{MaxSeconds: 600, Ratio: 91.1},
			{MaxSeconds: 1800, Ratio: 86.2},
			{MaxSeconds: 3600, Ratio: 81.2},
			{MaxSeconds: 0, Ratio: 37.5},
		},
		UnknownRatio: openAICacheExitSimDefaultRatio,
		Groups:       []OpenAICacheExitSimGroup{},
		Overrides:    []OpenAICacheExitSimOverride{},
	}
}

func openAICacheExitSimValidRatio(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100
}

// Validate checks a configuration; the error names the field.
func (c OpenAICacheExitSimConfig) Validate() error {
	if len(c.GroupIDs) > openAICacheExitSimMaxGroupIDs {
		return fmt.Errorf("group_ids: at most %d groups", openAICacheExitSimMaxGroupIDs)
	}
	for _, id := range c.GroupIDs {
		if id <= 0 {
			return fmt.Errorf("group_ids: invalid group id %d", id)
		}
	}
	if err := validateOpenAICacheExitSimGapTable("gap_ratios", c.GapRatios); err != nil {
		return err
	}
	if !openAICacheExitSimValidRatio(c.UnknownRatio) {
		return errors.New("unknown_ratio: must be within 0..100")
	}
	return c.validateLevels()
}

// upstreamFloorOn reports whether every decision is floored at the upstream's
// own cache reads.
func (c OpenAICacheExitSimConfig) upstreamFloorOn() bool {
	return c.UpstreamFloor != nil && *c.UpstreamFloor
}

// normalized returns a copy with group ids sorted and de-duplicated.
func (c OpenAICacheExitSimConfig) normalized() OpenAICacheExitSimConfig {
	out := c
	ids := make([]int64, 0, len(c.GroupIDs))
	seen := make(map[int64]struct{}, len(c.GroupIDs))
	for _, id := range c.GroupIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out.GroupIDs = ids
	out.GapRatios = append([]OpenAICacheExitSimGap(nil), c.GapRatios...)
	out.indexLevels()
	return out
}

// appliesToGroup reports whether a request of this group is simulated.
func (c OpenAICacheExitSimConfig) appliesToGroup(groupID *int64) bool {
	if !c.Enabled {
		return false
	}
	if len(c.GroupIDs) == 0 {
		return true
	}
	if groupID == nil {
		return false
	}
	for _, id := range c.GroupIDs {
		if id == *groupID {
			return true
		}
	}
	return false
}

// ratioFor is the percentage kept for a gap (known=false: unknown gap).
func (c OpenAICacheExitSimConfig) ratioFor(gap time.Duration, known bool) float64 {
	if !known || len(c.GapRatios) == 0 {
		return c.UnknownRatio
	}
	if gap < 0 {
		gap = 0
	}
	for _, g := range c.GapRatios {
		if g.MaxSeconds == 0 || gap < time.Duration(g.MaxSeconds)*time.Second {
			return g.Ratio
		}
	}
	return c.GapRatios[len(c.GapRatios)-1].Ratio
}

// openAICacheExitSimStored is the stored JSON; missing fields take defaults.
type openAICacheExitSimStored struct {
	Enabled       *bool                        `json:"enabled"`
	GroupIDs      []int64                      `json:"group_ids"`
	GapRatios     []OpenAICacheExitSimGap      `json:"gap_ratios"`
	UnknownRatio  *float64                     `json:"unknown_ratio"`
	Groups        []OpenAICacheExitSimGroup    `json:"groups"`
	Overrides     []OpenAICacheExitSimOverride `json:"overrides"`
	UpstreamFloor *bool                        `json:"upstream_floor"`
}

// ParseOpenAICacheExitSimConfig parses a stored or submitted value. Empty →
// defaults (off); missing fields take their defaults; an invalid value is an
// error (callers reading the setting treat it as off).
func ParseOpenAICacheExitSimConfig(raw string) (OpenAICacheExitSimConfig, error) {
	cfg := DefaultOpenAICacheExitSimConfig()
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return cfg, nil
	}
	var stored openAICacheExitSimStored
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return DefaultOpenAICacheExitSimConfig(), fmt.Errorf("invalid JSON: %w", err)
	}
	if stored.Enabled != nil {
		cfg.Enabled = *stored.Enabled
	}
	if stored.GroupIDs != nil {
		cfg.GroupIDs = stored.GroupIDs
	}
	if stored.GapRatios != nil {
		cfg.GapRatios = stored.GapRatios
	}
	if stored.UnknownRatio != nil {
		cfg.UnknownRatio = *stored.UnknownRatio
	}
	if stored.Groups != nil {
		cfg.Groups = stored.Groups
	}
	if stored.Overrides != nil {
		cfg.Overrides = stored.Overrides
	}
	if stored.UpstreamFloor != nil {
		floor := *stored.UpstreamFloor
		cfg.UpstreamFloor = &floor
	}
	if err := cfg.Validate(); err != nil {
		return DefaultOpenAICacheExitSimConfig(), err
	}
	return cfg.normalized(), nil
}

// ---- process cache (hot path) ----

type openAICacheExitSimCacheEntry struct {
	cfg       OpenAICacheExitSimConfig
	expiresAt int64
}

var (
	openAICacheExitSimCache   atomic.Pointer[openAICacheExitSimCacheEntry]
	openAICacheExitSimGen     atomic.Uint64
	openAICacheExitSimSF      singleflight.Group
	openAICacheExitSimPublish sync.Mutex
	openAICacheExitSimSaveMu  sync.Mutex
)

func resetOpenAICacheExitSimCacheForTest() {
	openAICacheExitSimCache.Store(nil)
	openAICacheExitSimGen.Add(1)
	openAICacheExitSimSF = singleflight.Group{}
}

func publishOpenAICacheExitSimCache(gen uint64, cfg OpenAICacheExitSimConfig, ttl time.Duration) {
	openAICacheExitSimPublish.Lock()
	defer openAICacheExitSimPublish.Unlock()
	if openAICacheExitSimGen.Load() != gen {
		return
	}
	openAICacheExitSimCache.Store(&openAICacheExitSimCacheEntry{cfg: cfg, expiresAt: time.Now().Add(ttl).UnixNano()})
}

func storeOpenAICacheExitSimCacheAfterSave(cfg OpenAICacheExitSimConfig) {
	openAICacheExitSimPublish.Lock()
	defer openAICacheExitSimPublish.Unlock()
	openAICacheExitSimGen.Add(1)
	openAICacheExitSimCache.Store(&openAICacheExitSimCacheEntry{cfg: cfg, expiresAt: time.Now().Add(openAICacheExitSimCacheTTL).UnixNano()})
}

// loadOpenAICacheExitSimConfig reads the setting; a broken value is off.
func loadOpenAICacheExitSimConfig(ctx context.Context, repo SettingRepository) (OpenAICacheExitSimConfig, error) {
	if repo == nil {
		return DefaultOpenAICacheExitSimConfig(), nil
	}
	raw, err := repo.GetValue(ctx, SettingKeyOpenAICacheExitSim)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return DefaultOpenAICacheExitSimConfig(), err
	}
	cfg, perr := ParseOpenAICacheExitSimConfig(raw)
	if perr != nil {
		slog.Warn("openai_cache_exit_sim_parse_failed", "error", perr)
		return DefaultOpenAICacheExitSimConfig(), nil
	}
	return cfg, nil
}

// cachedOpenAICacheExitSimConfig is the hot-path read (10s process cache). A
// failed load keeps the last known value; without one, it is off.
func cachedOpenAICacheExitSimConfig(ctx context.Context, repo SettingRepository) OpenAICacheExitSimConfig {
	cached := openAICacheExitSimCache.Load()
	if cached != nil && time.Now().UnixNano() < cached.expiresAt {
		return cached.cfg
	}
	if repo == nil {
		if cached != nil {
			return cached.cfg
		}
		return DefaultOpenAICacheExitSimConfig()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, _, _ := openAICacheExitSimSF.Do("config", func() (any, error) {
		gen := openAICacheExitSimGen.Load()
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAICacheExitSimDBTimeout)
		defer cancel()
		cfg, err := loadOpenAICacheExitSimConfig(dbCtx, repo)
		if err != nil {
			slog.Warn("openai_cache_exit_sim_load_failed", "error", err)
			cfg = DefaultOpenAICacheExitSimConfig()
			if previous := openAICacheExitSimCache.Load(); previous != nil {
				cfg = previous.cfg
			}
			publishOpenAICacheExitSimCache(gen, cfg, openAICacheExitSimErrorTTL)
			return cfg, nil
		}
		publishOpenAICacheExitSimCache(gen, cfg, openAICacheExitSimCacheTTL)
		if latest := openAICacheExitSimCache.Load(); latest != nil && openAICacheExitSimGen.Load() != gen {
			return latest.cfg, nil
		}
		return cfg, nil
	})
	cfg, ok := result.(OpenAICacheExitSimConfig)
	if !ok {
		return DefaultOpenAICacheExitSimConfig()
	}
	return cfg
}

// ---- admin read/write (direct DB) ----

// GetOpenAICacheExitSim returns the stored configuration (defaults when unset
// or broken).
func (s *SettingService) GetOpenAICacheExitSim(ctx context.Context) (OpenAICacheExitSimConfig, error) {
	if s == nil || s.settingRepo == nil {
		return DefaultOpenAICacheExitSimConfig(), nil
	}
	return loadOpenAICacheExitSimConfig(ctx, s.settingRepo)
}

// SetOpenAICacheExitSim validates and stores a configuration, then refreshes
// this process's cache at once.
func (s *SettingService) SetOpenAICacheExitSim(ctx context.Context, cfg OpenAICacheExitSimConfig) (OpenAICacheExitSimConfig, error) {
	if s == nil || s.settingRepo == nil {
		return cfg, errors.New("setting repository unavailable")
	}
	openAICacheExitSimSaveMu.Lock()
	defer openAICacheExitSimSaveMu.Unlock()
	return s.setOpenAICacheExitSimLocked(ctx, cfg)
}

// MergeOpenAICacheExitSim stores a submitted configuration whose omitted
// fields (groups, overrides, upstream_floor: nil) keep the stored values. The
// stored value is read under the save lock, so a concurrent save of an
// omitted field is not written back with its old value.
func (s *SettingService) MergeOpenAICacheExitSim(ctx context.Context, cfg OpenAICacheExitSimConfig) (OpenAICacheExitSimConfig, error) {
	if s == nil || s.settingRepo == nil {
		return cfg, errors.New("setting repository unavailable")
	}
	openAICacheExitSimSaveMu.Lock()
	defer openAICacheExitSimSaveMu.Unlock()
	if cfg.Groups == nil || cfg.Overrides == nil || cfg.UpstreamFloor == nil {
		current, err := loadOpenAICacheExitSimConfig(ctx, s.settingRepo)
		if err != nil {
			return cfg, err
		}
		if cfg.Groups == nil {
			cfg.Groups = current.Groups
		}
		if cfg.Overrides == nil {
			cfg.Overrides = current.Overrides
		}
		if cfg.UpstreamFloor == nil {
			cfg.UpstreamFloor = current.UpstreamFloor
		}
	}
	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("%w: %s", ErrOpenAICacheExitSimInvalid, err.Error())
	}
	return s.setOpenAICacheExitSimLocked(ctx, cfg)
}

// ErrOpenAICacheExitSimInvalid wraps a validation error of a submitted
// configuration (the message names the field).
var ErrOpenAICacheExitSimInvalid = errors.New("invalid exit cache simulation configuration")

// setOpenAICacheExitSimLocked validates and stores; the caller holds
// openAICacheExitSimSaveMu.
func (s *SettingService) setOpenAICacheExitSimLocked(ctx context.Context, cfg OpenAICacheExitSimConfig) (OpenAICacheExitSimConfig, error) {
	if cfg.GroupIDs == nil {
		cfg.GroupIDs = []int64{}
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	cfg = cfg.normalized()
	data, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	if err := s.settingRepo.Set(ctx, SettingKeyOpenAICacheExitSim, string(data)); err != nil {
		return cfg, err
	}
	storeOpenAICacheExitSimCacheAfterSave(cfg)
	return cfg, nil
}
