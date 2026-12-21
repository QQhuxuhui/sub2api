package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAICacheExitSimReachFloor_ParseAndValidate(t *testing.T) {
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[16],"groups":[{"group_id":16,"level":70,"reach_floor":95}]}`)
	require.NoError(t, err)
	require.Equal(t, []OpenAICacheExitSimGroup{{GroupID: 16, Level: 70, ReachFloor: 95}}, cfg.Groups)
	require.Equal(t, 95.0, cfg.reachFloorOf(16))
	require.Zero(t, cfg.reachFloorOf(4), "group without settings: no floor")

	for _, v := range []string{"-1", "100.5"} {
		_, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"groups":[{"group_id":16,"level":50,"reach_floor":` + v + `}]}`)
		require.Error(t, err, v)
	}

	// Omitted when zero, so an older page saving the config writes the same JSON.
	old, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"groups":[{"group_id":4,"level":40}]}`)
	require.NoError(t, err)
	require.Zero(t, old.reachFloorOf(4))
}

func TestOpenAICacheExitSimReachFloor_Decide(t *testing.T) {
	floorCfg := func(p *OpenAIExitCacheSimPlan) {
		p.GroupID = 16
		p.Config.Groups = []OpenAICacheExitSimGroup{{GroupID: 16, Level: 50, ReachFloor: 95}}
	}

	// A session's first request without history: nothing reachable before,
	// floor% of the total now, at the unknown-gap ratio (95).
	p := exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	before := p.decideFor(100000, 0, 1)
	require.Zero(t, before.Sim)
	require.Equal(t, OpenAICacheExitReasonNoHistory, before.Reason)
	floorCfg(p)
	d := p.decideFor(100000, 0, 1)
	require.Equal(t, 95000, d.Reachable)
	require.Equal(t, OpenAICacheExitReasonReachFloor, d.Reason)
	require.Equal(t, 90240, d.Sim, "95000 × 95% = 90250, down to the 128 granularity")

	// History above the floor: unchanged.
	now := time.Now()
	p = exitPlan(0.99, OpenAICacheExitSimSnapshot{SessionTS: now.Add(-10 * time.Second).UnixMilli(), HasSession: true}, nil)
	p.PreparedAt = now
	std := p.decideFor(100000, 0, 1)
	floorCfg(p)
	require.Equal(t, std, p.decideFor(100000, 0, 1))

	// Another group is not affected.
	p = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	floorCfg(p)
	p.GroupID = 4
	require.Zero(t, p.decideFor(100000, 0, 1).Sim)

	// A failed read keeps its reason (it still floors at the upstream).
	p = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	p.ReadOK = false
	floorCfg(p)
	d = p.decideFor(100000, 0, 1)
	require.Equal(t, OpenAICacheExitReasonRedisFail, d.Reason)
	require.Equal(t, 95000, d.Reachable)
	require.True(t, d.readFailed)

	// A continuation whose parent is unknown is raised too.
	p = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	p.PreviousResponseID = "resp_x"
	floorCfg(p)
	d = p.decideFor(100000, 0, 1)
	require.Equal(t, OpenAICacheExitReasonReachFloor, d.Reason)
	require.Equal(t, 95000, d.Reachable)

	// Cache writes still cap, and small prompts stay below the minimum.
	p = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	floorCfg(p)
	require.Equal(t, OpenAICacheExitReasonCreationCap, p.decideFor(100000, 20000, 1).Reason)
	require.Zero(t, p.decideFor(900, 0, 1).Sim)

	// An "off" exception still turns it off.
	p = exitPlan(0, OpenAICacheExitSimSnapshot{}, nil)
	floorCfg(p)
	p.Config.Overrides = []OpenAICacheExitSimOverride{{Kind: OpenAICacheExitOverrideAccount, ID: 9, Mode: OpenAICacheExitModeOff}}
	p.Config.indexLevels()
	require.Zero(t, p.decideFor(100000, 0, 9).Sim)
}

func TestOpenAICacheExitSimReachFloor_EstimateBound(t *testing.T) {
	require.Equal(t, 0.0, opsReachFloorShown(1000, 0, 90))
	require.InDelta(t, 855.0, opsReachFloorShown(1000, 95, 90), 1e-9)
	require.InDelta(t, 90.0, opsGapAverage([]float64{80, 100, 50}), 1e-9, "the last entry (unknown gap) is left out")
	require.Zero(t, opsGapAverage([]float64{50}))
}
