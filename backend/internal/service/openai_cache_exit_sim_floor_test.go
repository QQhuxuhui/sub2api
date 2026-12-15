package service

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The simulated value stands, also below the upstream; the upstream's reads
// are a floor only when upstream_floor is on, for an "off" exception, and
// after a failed session read.

func TestOpenAICacheExitSimConfig_UpstreamFloorParse(t *testing.T) {
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true}`)
	require.NoError(t, err)
	require.Nil(t, cfg.UpstreamFloor, "missing: not set")
	require.False(t, cfg.upstreamFloorOn())

	cfg, err = ParseOpenAICacheExitSimConfig(`{"enabled":true,"upstream_floor":false}`)
	require.NoError(t, err)
	require.NotNil(t, cfg.UpstreamFloor)
	require.False(t, cfg.upstreamFloorOn())

	cfg, err = ParseOpenAICacheExitSimConfig(`{"enabled":true,"upstream_floor":true}`)
	require.NoError(t, err)
	require.True(t, cfg.upstreamFloorOn())

	// Stored and read back (as the setting service does): the switch stays.
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	back, err := ParseOpenAICacheExitSimConfig(string(raw))
	require.NoError(t, err)
	require.True(t, back.upstreamFloorOn())

	raw, err = json.Marshal(DefaultOpenAICacheExitSimConfig())
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(raw, "upstream_floor").Exists(), "the default omits the field")
}

func floorTestShown(t *testing.T, plan *OpenAIExitCacheSimPlan, upstreamCached int) int64 {
	t.Helper()
	c, _ := exitSimContext(t, plan)
	body := `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":100000,"output_tokens":5,"input_tokens_details":{"cached_tokens":` + strconv.Itoa(upstreamCached) + `}}}}`
	out := zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(body))
	return gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int()
}

func TestOpenAICacheExitSim_FloorCases(t *testing.T) {
	snap := OpenAICacheExitSimSnapshot{SessionTS: time.Now().Add(-10 * time.Second).UnixMilli(), HasSession: true}

	// Default: the simulated value, below the upstream's 99968.
	require.Equal(t, int64(86784), floorTestShown(t, exitPlan(0.9, snap, nil), 99968))
	// Below the simulated value the upstream does not matter either.
	require.Equal(t, int64(86784), floorTestShown(t, exitPlan(0.9, snap, nil), 4096))

	// upstream_floor on: the upstream's reads stand.
	plan := exitPlan(0.9, snap, nil)
	on := true
	plan.Config.UpstreamFloor = &on
	require.Equal(t, int64(99968), floorTestShown(t, plan, 99968))
	off := false
	plan = exitPlan(0.9, snap, nil)
	plan.Config.UpstreamFloor = &off
	require.Equal(t, int64(86784), floorTestShown(t, plan, 99968), "explicit false is off")

	// An "off" exception shows the upstream's reads.
	plan = exitPlan(0.9, snap, nil)
	plan.UserID = 7
	plan.Config.Overrides = []OpenAICacheExitSimOverride{{Kind: OpenAICacheExitOverrideUser, ID: 7, Mode: OpenAICacheExitModeOff}}
	plan.Config.indexLevels()
	require.Equal(t, int64(99968), floorTestShown(t, plan, 99968))
	// A "lower" exception does not floor.
	plan = exitPlan(0.9, snap, nil)
	plan.UserID = 7
	plan.Config.Overrides = []OpenAICacheExitSimOverride{{Kind: OpenAICacheExitOverrideUser, ID: 7, Mode: OpenAICacheExitModeLower}}
	plan.Config.indexLevels()
	require.Less(t, floorTestShown(t, plan, 99968), int64(86784))

	// A failed session read floors.
	plan = exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	plan.ReadOK = false
	require.Equal(t, int64(99968), floorTestShown(t, plan, 99968))
}

// The floor does not hang on the reason: a later cap may overwrite it.
func TestOpenAICacheExitSim_FloorSurvivesReasonOverwrite(t *testing.T) {
	plan := exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	plan.ReadOK = false
	d := plan.decideFor(900, 0, 1)
	require.Equal(t, OpenAICacheExitReasonBelowMin, d.Reason)
	require.True(t, d.floors(plan.Config))

	plan = exitPlan(0.9, OpenAICacheExitSimSnapshot{}, nil)
	d = plan.decideFor(900, 0, 1)
	require.False(t, d.floors(plan.Config))
}

func TestOpenAICacheExitSim_BelowUpstreamCounted(t *testing.T) {
	read := func() (int64, int64) {
		openAICacheExitSimStats.mu.Lock()
		defer openAICacheExitSimStats.mu.Unlock()
		openAICacheExitSimStats.since = time.Now()
		return openAICacheExitSimStats.reasons[openAICacheExitSimBelowUpstream], openAICacheExitSimStats.reasons[openAICacheExitSimUpstreamFloor]
	}
	snap := OpenAICacheExitSimSnapshot{SessionTS: time.Now().Add(-10 * time.Second).UnixMilli(), HasSession: true}

	below0, floor0 := read()
	floorTestShown(t, exitPlan(0.9, snap, nil), 99968)
	below1, floor1 := read()
	require.Equal(t, below0+1, below1)
	require.Equal(t, floor0, floor1)

	plan := exitPlan(0.9, snap, nil)
	on := true
	plan.Config.UpstreamFloor = &on
	floorTestShown(t, plan, 99968)
	below2, floor2 := read()
	require.Equal(t, below1, below2)
	require.Equal(t, floor1+1, floor2)
}

// Billing takes the simulated value below the upstream: the concession is
// negative (charged above the upstream's cache reads).
func TestOpenAICacheExitSim_RecordBelowUpstream(t *testing.T) {
	snap := OpenAICacheExitSimSnapshot{SessionTS: time.Now().Add(-10 * time.Second).UnixMilli(), HasSession: true}
	c, _ := exitSimContext(t, exitPlan(0.9, snap, nil))
	out := zeroRewrite(c, simTestAccount(nil)).applyJSON([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":99968}}}}`))
	require.Equal(t, int64(86784), gjson.GetBytes(out, "response.usage.input_tokens_details.cached_tokens").Int())

	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	require.NoError(t, svc.RecordUsage(c.Request.Context(), &OpenAIRecordUsageInput{
		Result:  &OpenAIForwardResult{RequestID: "below-1", Model: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 100000, CacheReadInputTokens: 99968}},
		APIKey:  &APIKey{ID: 10, UserID: 20},
		User:    &User{ID: 20},
		Account: simTestAccount(nil),
	}))
	require.Equal(t, 86784, repo.lastLog.CacheReadTokens)
	require.Equal(t, 99968, *repo.lastLog.RawCacheReadTokens)
	require.Less(t, repo.lastLog.CacheSimCostDelta, 0.0, "charged above the upstream's cache reads")
}

func TestOpenAICacheOps_EstimateFollowsUpstreamFloor(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	start := now.Truncate(time.Hour).Add(time.Hour - 24*time.Hour)
	repo := &fakeOpsRepo{
		rows: []OpenAICacheOpsGroupRow{
			{GroupID: 4, Hour: start, Prompt: 100000, Shown: 80000, Revenue: 100},
			{GroupID: 3, Hour: start, Prompt: 100000, Shown: 50000, Revenue: 50},
		},
		bins: map[int64]OpenAICacheOpsBins{
			4: {Bins: []OpenAICacheOpsBin{{Permille: 960, Shown: 48000, Reach: 50000}}, Unit: 0.001},
			// Upstream reads above the draft's average share of reachable.
			3: {Reach: 60000, ReachShown: 50000, ReachRaw: 58000, Unit: 0.001},
		},
	}
	s := opsTestService(t, repo, now)
	ctx := context.Background()

	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4],"overrides":[
		{"kind":"user","id":7,"mode":"off"},{"kind":"user","id":3,"mode":"off"},{"kind":"user","id":8,"mode":"lower"},
		{"kind":"account","id":9,"mode":"off"}]}`)
	require.NoError(t, err)
	_, err = s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 20}, 24)
	require.NoError(t, err)
	require.Len(t, repo.binOpts, 1)
	require.Equal(t, OpenAICacheOpsBinsOptions{IncludeAll: true, ExcludeUsers: []int64{3, 7}, ExcludeAccounts: []int64{9}}, repo.binOpts[0])

	// Same options: cached.
	_, err = s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 30}, 24)
	require.NoError(t, err)
	require.Len(t, repo.binOpts, 1)

	// A changed exception list is a new query.
	cfg.Overrides = cfg.Overrides[:1]
	cfg.indexLevels()
	_, err = s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 20}, 24)
	require.NoError(t, err)
	require.Len(t, repo.binOpts, 2)
	require.Equal(t, []int64{7}, repo.binOpts[1].ExcludeUsers)
	require.Empty(t, repo.binOpts[1].ExcludeAccounts)

	// upstream_floor on: lifted requests only; "off" exceptions still left out
	// (their reachable reads would otherwise lift a group not yet simulated).
	on := true
	cfg.UpstreamFloor = &on
	_, err = s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 20}, 24)
	require.NoError(t, err)
	require.Len(t, repo.binOpts, 3)
	require.Equal(t, OpenAICacheOpsBinsOptions{IncludeAll: false, ExcludeUsers: []int64{7}, ExcludeAccounts: []int64{}}, repo.binOpts[2])

	// Group not on the exit simulation: the floor lifts the estimate only
	// when on.
	floored, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 3, Enabled: true, Level: 50}, 24)
	require.NoError(t, err)
	cfg.UpstreamFloor = nil
	plain, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 3, Enabled: true, Level: 50}, 24)
	require.NoError(t, err)
	require.Equal(t, "reach", plain.Basis)
	require.Less(t, *plain.EstRate, *floored.EstRate)
	require.Greater(t, *plain.EstRevenue, *floored.EstRevenue)
}
