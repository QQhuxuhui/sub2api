package service

import (
	"context"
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

type fakeFloorOpsRepo struct {
	*fakeOpsRepo
	base     map[int64]OpenAICacheOpsFloorBase
	baseOpts []OpenAICacheOpsBinsOptions
}

func (f *fakeFloorOpsRepo) GetOpenAICacheOpsFloorBase(_ context.Context, g int64, _, _ time.Time, opts OpenAICacheOpsBinsOptions) (OpenAICacheOpsFloorBase, error) {
	f.baseOpts = append(f.baseOpts, opts)
	return f.base[g], nil
}

// The floor raises only what it can raise: Responses text prompts at or above
// the minimum, without "off" exceptions (the repository's floor base).
func TestOpenAICacheExitSimReachFloor_OpsEstimate(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	start := now.Truncate(time.Hour).Add(time.Hour - 24*time.Hour)
	newRepo := func(base OpenAICacheOpsFloorBase) *fakeFloorOpsRepo {
		return &fakeFloorOpsRepo{
			fakeOpsRepo: &fakeOpsRepo{
				rows: []OpenAICacheOpsGroupRow{{GroupID: 4, Hour: start, Prompt: 200000, Shown: 80000, Revenue: 100}},
				bins: map[int64]OpenAICacheOpsBins{4: {Bins: []OpenAICacheOpsBin{{Permille: 960, Shown: 48000, Reach: 50000}}, Unit: 0.001}},
			},
			base: map[int64]OpenAICacheOpsFloorBase{4: base},
		}
	}
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4],"overrides":[{"kind":"user","id":7,"mode":"off"}]}`)
	require.NoError(t, err)
	ctx := context.Background()
	draft := OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 50}
	floorDraft := draft
	floorDraft.ReachFloor = 95

	// Every request an "off" exception or a short prompt: nothing to raise.
	floorService := func(repo *fakeFloorOpsRepo) *OpenAICacheStatsService {
		s := opsTestService(t, repo.fakeOpsRepo, now)
		s.repo = repo
		return s
	}
	repo := newRepo(OpenAICacheOpsFloorBase{})
	s := floorService(repo)
	plain, err := s.OpsEstimate(ctx, cfg, draft, 24)
	require.NoError(t, err)
	require.Equal(t, 40.0, *plain.EstRate)
	none, err := s.OpsEstimate(ctx, cfg, floorDraft, 24)
	require.NoError(t, err)
	require.Equal(t, *plain.EstRate, *none.EstRate)
	require.Equal(t, *plain.EstRevenue, *none.EstRevenue)
	require.Len(t, repo.baseOpts, 1)
	require.Equal(t, []int64{7}, repo.baseOpts[0].ExcludeUsers, "off exceptions are left out of the floor base")

	// Mixed: half the group can be raised, from 30000 shown to 95% × the
	// average gap ratio (83.925) of its 100000 prompt; the rest stays.
	repo = newRepo(OpenAICacheOpsFloorBase{Prompt: 100000, Shown: 30000})
	s = floorService(repo)
	mixed, err := s.OpsEstimate(ctx, cfg, floorDraft, 24)
	require.NoError(t, err)
	require.Equal(t, 64.9, *mixed.EstRate, "(80000 + 79728.75 − 30000) / 200000")
	require.Less(t, *mixed.EstRevenue, 100.0)

	// A repository without the floor base: the estimate leaves the floor out.
	s = opsTestService(t, repo.fakeOpsRepo, now)
	noBase, err := s.OpsEstimate(ctx, cfg, floorDraft, 24)
	require.NoError(t, err)
	require.Equal(t, *plain.EstRate, *noBase.EstRate)

	_, err = s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 50, ReachFloor: 101}, 24)
	require.Error(t, err)
}
