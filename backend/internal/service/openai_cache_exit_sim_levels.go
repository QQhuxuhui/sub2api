package service

import (
	"fmt"
	"math"
	"time"
)

// Operator controls of the exit simulation: a strength level per group (an
// optional custom gap table per group) and per-user / per-account exceptions.
// With no groups and no overrides every ratio is the stored gap table's, as
// before.

const (
	// OpenAICacheExitLevelDefault is the standard strength: the gap table as stored.
	OpenAICacheExitLevelDefault = 50
	// openAICacheExitSimLevelStep is how far "lower"/"higher" moves the level.
	openAICacheExitSimLevelStep     = 30
	openAICacheExitSimMaxOverrides  = 1000
	openAICacheExitSimMaxGroupConfs = 1000
	// openAICacheExitSimShiftCeiling is the highest ratio a raised level reaches.
	openAICacheExitSimShiftCeiling = 99.0
	// openAICacheExitSimShiftUpShare is the share of the room to the ceiling
	// the top level adds.
	openAICacheExitSimShiftUpShare = 0.6
	// openAICacheExitSimShiftDownMax is the most points the lowest level removes.
	openAICacheExitSimShiftDownMax = 30.0
)

// Exception kinds and modes.
const (
	OpenAICacheExitOverrideUser    = "user"
	OpenAICacheExitOverrideAccount = "account"

	OpenAICacheExitModeLower  = "lower"
	OpenAICacheExitModeHigher = "higher"
	OpenAICacheExitModeOff    = "off"

	// OpenAICacheExitReasonOverrideOff: an exception turned the simulation off;
	// the upstream's own cache reads stand.
	OpenAICacheExitReasonOverrideOff = "override_off"
)

// OpenAICacheExitSimGroup is one group's strength. GapRatios empty: the
// global gap table.
type OpenAICacheExitSimGroup struct {
	GroupID   int64                   `json:"group_id"`
	Level     int                     `json:"level"`
	GapRatios []OpenAICacheExitSimGap `json:"gap_ratios,omitempty"`
	// ReachFloor: least reachable share of the total input, percent (0 = off;
	// openai_cache_exit_sim_reach_floor.go).
	ReachFloor float64 `json:"reach_floor,omitempty"`
}

// OpenAICacheExitSimOverride is an exception for one user or account.
type OpenAICacheExitSimOverride struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	Mode string `json:"mode"`
}

type openAICacheExitSimOverrideKey struct {
	kind string
	id   int64
}

// openAICacheExitSimTarget is who a decision is for.
type openAICacheExitSimTarget struct {
	GroupID   int64
	UserID    int64
	AccountID int64
}

func validateOpenAICacheExitSimGapTable(field string, rows []OpenAICacheExitSimGap) error {
	n := len(rows)
	if n < 1 || n > openAICacheExitSimMaxGaps {
		return fmt.Errorf("%s: 1 to %d rows", field, openAICacheExitSimMaxGaps)
	}
	prev := 0
	for i, g := range rows {
		if !openAICacheExitSimValidRatio(g.Ratio) {
			return fmt.Errorf("%s[%d].ratio: must be within 0..100", field, i)
		}
		if i == n-1 {
			if g.MaxSeconds != 0 {
				return fmt.Errorf("%s[%d].max_seconds: the last row must be 0 (every longer gap)", field, i)
			}
			continue
		}
		if g.MaxSeconds <= prev {
			return fmt.Errorf("%s[%d].max_seconds: must be positive and strictly increasing", field, i)
		}
		prev = g.MaxSeconds
	}
	return nil
}

// validateLevels checks the groups and overrides.
func (c OpenAICacheExitSimConfig) validateLevels() error {
	if len(c.Groups) > openAICacheExitSimMaxGroupConfs {
		return fmt.Errorf("groups: at most %d groups", openAICacheExitSimMaxGroupConfs)
	}
	seen := make(map[int64]struct{}, len(c.Groups))
	for i, g := range c.Groups {
		if g.GroupID <= 0 {
			return fmt.Errorf("groups[%d].group_id: invalid group id %d", i, g.GroupID)
		}
		if _, dup := seen[g.GroupID]; dup {
			return fmt.Errorf("groups[%d].group_id: duplicate group %d", i, g.GroupID)
		}
		seen[g.GroupID] = struct{}{}
		if g.Level < 0 || g.Level > 100 {
			return fmt.Errorf("groups[%d].level: must be within 0..100", i)
		}
		if err := validateOpenAICacheExitSimReachFloor(fmt.Sprintf("groups[%d].reach_floor", i), g.ReachFloor); err != nil {
			return err
		}
		if len(g.GapRatios) > 0 {
			if err := validateOpenAICacheExitSimGapTable(fmt.Sprintf("groups[%d].gap_ratios", i), g.GapRatios); err != nil {
				return err
			}
		}
	}
	if len(c.Overrides) > openAICacheExitSimMaxOverrides {
		return fmt.Errorf("overrides: at most %d entries", openAICacheExitSimMaxOverrides)
	}
	type key struct {
		kind string
		id   int64
	}
	seenO := make(map[key]struct{}, len(c.Overrides))
	for i, o := range c.Overrides {
		if o.Kind != OpenAICacheExitOverrideUser && o.Kind != OpenAICacheExitOverrideAccount {
			return fmt.Errorf("overrides[%d].kind: must be user or account", i)
		}
		if o.ID <= 0 {
			return fmt.Errorf("overrides[%d].id: invalid id %d", i, o.ID)
		}
		switch o.Mode {
		case OpenAICacheExitModeLower, OpenAICacheExitModeHigher, OpenAICacheExitModeOff:
		default:
			return fmt.Errorf("overrides[%d].mode: must be lower, higher or off", i)
		}
		k := key{o.Kind, o.ID}
		if _, dup := seenO[k]; dup {
			return fmt.Errorf("overrides[%d]: duplicate %s %d", i, o.Kind, o.ID)
		}
		seenO[k] = struct{}{}
	}
	return nil
}

// groupConf returns the group's settings (ok=false: none stored).
func (c OpenAICacheExitSimConfig) groupConf(groupID int64) (OpenAICacheExitSimGroup, bool) {
	if groupID <= 0 {
		return OpenAICacheExitSimGroup{}, false
	}
	for _, g := range c.Groups {
		if g.GroupID == groupID {
			return g, true
		}
	}
	return OpenAICacheExitSimGroup{}, false
}

// overrideMode returns the exception mode of a user or account ("" = none).
func (c OpenAICacheExitSimConfig) overrideMode(kind string, id int64) string {
	if id <= 0 || len(c.Overrides) == 0 {
		return ""
	}
	if c.overrideIndex != nil {
		return c.overrideIndex[openAICacheExitSimOverrideKey{kind, id}]
	}
	for _, o := range c.Overrides {
		if o.Kind == kind && o.ID == id {
			return o.Mode
		}
	}
	return ""
}

// levelFor is the target's effective level; off: an exception turned the
// simulation off. An account exception and a user exception add up.
func (c OpenAICacheExitSimConfig) levelFor(t openAICacheExitSimTarget) (level int, off bool) {
	level = OpenAICacheExitLevelDefault
	if g, ok := c.groupConf(t.GroupID); ok {
		level = g.Level
	}
	for _, mode := range []string{
		c.overrideMode(OpenAICacheExitOverrideAccount, t.AccountID),
		c.overrideMode(OpenAICacheExitOverrideUser, t.UserID),
	} {
		switch mode {
		case OpenAICacheExitModeOff:
			return 0, true
		case OpenAICacheExitModeLower:
			level -= openAICacheExitSimLevelStep
		case OpenAICacheExitModeHigher:
			level += openAICacheExitSimLevelStep
		}
	}
	return min(max(level, 0), 100), false
}

// tableFor is the gap table a group uses (its own, else the global one).
func (c OpenAICacheExitSimConfig) tableFor(groupID int64) OpenAICacheExitSimConfig {
	if g, ok := c.groupConf(groupID); ok && len(g.GapRatios) > 0 {
		out := c
		out.GapRatios = g.GapRatios
		return out
	}
	return c
}

// OpenAICacheExitSimShift moves a ratio by a level: 50 keeps it; above 50 it
// rises toward 99 (at most 60% of the room); below 50 it falls (at most 30
// points, never below 0). Exported for the operator page's preview.
func OpenAICacheExitSimShift(ratio float64, level int) float64 {
	if level == OpenAICacheExitLevelDefault || math.IsNaN(ratio) {
		return ratio
	}
	k := float64(min(max(level, 0), 100)-OpenAICacheExitLevelDefault) / 50
	out := ratio
	if k > 0 {
		if ratio < openAICacheExitSimShiftCeiling {
			out = ratio + k*openAICacheExitSimShiftUpShare*(openAICacheExitSimShiftCeiling-ratio)
		}
	} else {
		out = ratio + k*math.Min(ratio, openAICacheExitSimShiftDownMax)
	}
	out = math.Round(out*10) / 10
	return math.Min(math.Max(out, 0), 100)
}

// ratioForTarget is the percentage kept for a gap, for a target.
func (c OpenAICacheExitSimConfig) ratioForTarget(gap time.Duration, known bool, t openAICacheExitSimTarget) (float64, bool) {
	level, off := c.levelFor(t)
	if off {
		return 0, true
	}
	return OpenAICacheExitSimShift(c.tableFor(t.GroupID).ratioFor(gap, known), level), false
}

// OpenAICacheExitSimCurve is a group's effective table at a level, for the
// operator page (custom: the group's own table, else the global one).
func (c OpenAICacheExitSimConfig) OpenAICacheExitSimCurve(custom []OpenAICacheExitSimGap, level int) ([]OpenAICacheExitSimGap, float64) {
	base := c.GapRatios
	if len(custom) > 0 {
		base = custom
	}
	out := make([]OpenAICacheExitSimGap, len(base))
	for i, g := range base {
		out[i] = OpenAICacheExitSimGap{MaxSeconds: g.MaxSeconds, Ratio: OpenAICacheExitSimShift(g.Ratio, level)}
	}
	return out, OpenAICacheExitSimShift(c.UnknownRatio, level)
}

// indexLevels builds the override lookup (normalized configurations only).
func (c *OpenAICacheExitSimConfig) indexLevels() {
	c.Groups = append([]OpenAICacheExitSimGroup(nil), c.Groups...)
	for i := range c.Groups {
		c.Groups[i].GapRatios = append([]OpenAICacheExitSimGap(nil), c.Groups[i].GapRatios...)
		if len(c.Groups[i].GapRatios) == 0 {
			c.Groups[i].GapRatios = nil
		}
	}
	c.Overrides = append([]OpenAICacheExitSimOverride(nil), c.Overrides...)
	if c.Groups == nil {
		c.Groups = []OpenAICacheExitSimGroup{}
	}
	if c.Overrides == nil {
		c.Overrides = []OpenAICacheExitSimOverride{}
	}
	if len(c.Overrides) == 0 {
		c.overrideIndex = nil
		return
	}
	c.overrideIndex = make(map[openAICacheExitSimOverrideKey]string, len(c.Overrides))
	for _, o := range c.Overrides {
		c.overrideIndex[openAICacheExitSimOverrideKey{o.Kind, o.ID}] = o.Mode
	}
}
