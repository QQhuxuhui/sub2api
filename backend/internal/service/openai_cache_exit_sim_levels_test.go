package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAICacheExitSimShift(t *testing.T) {
	require.Equal(t, 92.5, OpenAICacheExitSimShift(92.5, 50), "standard keeps the ratio exactly")
	require.Equal(t, 96.4, OpenAICacheExitSimShift(92.5, 100), "top level adds 60% of the room to 99")
	require.Equal(t, 62.5, OpenAICacheExitSimShift(92.5, 0), "lowest level removes 30 points")
	require.Equal(t, 10.0, OpenAICacheExitSimShift(20, 25), "falls by at most half its own value at 25")
	require.Equal(t, 0.0, OpenAICacheExitSimShift(10, 0), "never below 0")
	require.Equal(t, 100.0, OpenAICacheExitSimShift(100, 100), "a ratio above the ceiling is not lowered by raising")
	prev := -1.0
	for level := 0; level <= 100; level += 5 {
		v := OpenAICacheExitSimShift(81.2, level)
		require.GreaterOrEqual(t, v, prev, "monotonic in level")
		prev = v
	}
}

func TestOpenAICacheExitSimConfig_LevelsValidate(t *testing.T) {
	base := DefaultOpenAICacheExitSimConfig()
	ok := base
	ok.Groups = []OpenAICacheExitSimGroup{{GroupID: 4, Level: 80}, {GroupID: 3, Level: 20, GapRatios: []OpenAICacheExitSimGap{{MaxSeconds: 60, Ratio: 90}, {MaxSeconds: 0, Ratio: 50}}}}
	ok.Overrides = []OpenAICacheExitSimOverride{{Kind: "user", ID: 14, Mode: "higher"}, {Kind: "account", ID: 14, Mode: "off"}}
	require.NoError(t, ok.Validate())

	bad := []func(c *OpenAICacheExitSimConfig){
		func(c *OpenAICacheExitSimConfig) { c.Groups = []OpenAICacheExitSimGroup{{GroupID: 0, Level: 50}} },
		func(c *OpenAICacheExitSimConfig) { c.Groups = []OpenAICacheExitSimGroup{{GroupID: 4, Level: 101}} },
		func(c *OpenAICacheExitSimConfig) { c.Groups = []OpenAICacheExitSimGroup{{GroupID: 4, Level: -1}} },
		func(c *OpenAICacheExitSimConfig) {
			c.Groups = []OpenAICacheExitSimGroup{{GroupID: 4, Level: 50}, {GroupID: 4, Level: 60}}
		},
		func(c *OpenAICacheExitSimConfig) {
			c.Groups = []OpenAICacheExitSimGroup{{GroupID: 4, Level: 50, GapRatios: []OpenAICacheExitSimGap{{MaxSeconds: 60, Ratio: 90}}}}
		},
		func(c *OpenAICacheExitSimConfig) {
			c.Overrides = []OpenAICacheExitSimOverride{{Kind: "group", ID: 1, Mode: "off"}}
		},
		func(c *OpenAICacheExitSimConfig) {
			c.Overrides = []OpenAICacheExitSimOverride{{Kind: "user", ID: 1, Mode: "max"}}
		},
		func(c *OpenAICacheExitSimConfig) {
			c.Overrides = []OpenAICacheExitSimOverride{{Kind: "user", ID: 0, Mode: "off"}}
		},
		func(c *OpenAICacheExitSimConfig) {
			c.Overrides = []OpenAICacheExitSimOverride{{Kind: "user", ID: 1, Mode: "off"}, {Kind: "user", ID: 1, Mode: "lower"}}
		},
	}
	for i, mutate := range bad {
		c := DefaultOpenAICacheExitSimConfig()
		mutate(&c)
		require.Error(t, c.Validate(), "case %d", i)
	}
}

func TestOpenAICacheExitSimConfig_ParseKeepsLevels(t *testing.T) {
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4],"groups":[{"group_id":4,"level":80}],"overrides":[{"kind":"user","id":14,"mode":"lower"}]}`)
	require.NoError(t, err)
	require.Len(t, cfg.GapRatios, 8, "missing table takes the default")
	require.Equal(t, []OpenAICacheExitSimGroup{{GroupID: 4, Level: 80}}, cfg.Groups)
	require.Equal(t, OpenAICacheExitModeLower, cfg.overrideMode(OpenAICacheExitOverrideUser, 14))

	old, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4]}`)
	require.NoError(t, err)
	require.Empty(t, old.Groups)
	require.Empty(t, old.Overrides)
}

func TestOpenAICacheExitSimConfig_RatioForTarget(t *testing.T) {
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,
		"groups":[{"group_id":4,"level":100},{"group_id":3,"level":50,"gap_ratios":[{"max_seconds":60,"ratio":80},{"max_seconds":0,"ratio":40}]}],
		"overrides":[{"kind":"user","id":7,"mode":"lower"},{"kind":"account","id":9,"mode":"off"},{"kind":"account","id":5,"mode":"lower"}]}`)
	require.NoError(t, err)
	gap := 10 * time.Second
	r := func(t openAICacheExitSimTarget) float64 {
		v, _ := cfg.ratioForTarget(gap, true, t)
		return v
	}
	require.Equal(t, 96.5, r(openAICacheExitSimTarget{GroupID: 99}), "group without settings: stored table")
	require.Equal(t, 98.0, r(openAICacheExitSimTarget{GroupID: 4}), "level 100")
	require.Equal(t, 80.0, r(openAICacheExitSimTarget{GroupID: 3}), "group's own table")
	require.Equal(t, 40.0, func() float64 {
		v, _ := cfg.ratioForTarget(2*time.Hour, true, openAICacheExitSimTarget{GroupID: 3})
		return v
	}())
	require.Equal(t, OpenAICacheExitSimShift(96.5, 70), r(openAICacheExitSimTarget{GroupID: 4, UserID: 7}), "user lower: 100-30")
	require.Equal(t, OpenAICacheExitSimShift(96.5, 40), r(openAICacheExitSimTarget{GroupID: 4, UserID: 7, AccountID: 5}), "user and account add up")
	v, off := cfg.ratioForTarget(gap, true, openAICacheExitSimTarget{GroupID: 4, UserID: 7, AccountID: 9})
	require.True(t, off)
	require.Zero(t, v)
}

// An account turned off shows the upstream's own cache reads; a raised group
// shows more than the standard one.
func TestOpenAICacheExitSimPlan_DecideForLevels(t *testing.T) {
	now := time.Now()
	snap := OpenAICacheExitSimSnapshot{SessionTS: now.Add(-10 * time.Second).UnixMilli(), HasSession: true}
	p := exitPlan(0.9, snap, nil)
	p.PreparedAt = now
	std := p.decideFor(100000, 0, 1)
	require.Equal(t, 86784, std.Sim)

	p.GroupID = 4
	p.Config.Groups = []OpenAICacheExitSimGroup{{GroupID: 4, Level: 100}}
	high := p.decideFor(100000, 0, 1)
	require.Greater(t, high.Sim, std.Sim)
	require.Zero(t, high.Sim%128)

	p.Config.Overrides = []OpenAICacheExitSimOverride{{Kind: OpenAICacheExitOverrideAccount, ID: 9, Mode: OpenAICacheExitModeOff}}
	p.Config.indexLevels()
	off := p.decideFor(100000, 0, 9)
	require.Zero(t, off.Sim)
	require.Equal(t, OpenAICacheExitReasonOverrideOff, off.Reason)
	require.Equal(t, high.Sim, p.decideFor(100000, 0, 1).Sim, "other accounts unaffected")
}
