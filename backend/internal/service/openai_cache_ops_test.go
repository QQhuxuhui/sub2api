package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeOpsRepo struct {
	OpenAICacheStatsRepository
	rows   []OpenAICacheOpsGroupRow
	bins   map[int64]OpenAICacheOpsBins
	groups map[int64]string
	users  map[int64]string
	calls  int
	// binOpts: the options of every bins call.
	binOpts []OpenAICacheOpsBinsOptions
}

func (f *fakeOpsRepo) ListOpenAICacheOpsGroups(context.Context, time.Time, time.Time) ([]OpenAICacheOpsGroupRow, error) {
	f.calls++
	return f.rows, nil
}

func (f *fakeOpsRepo) ListOpenAICacheOpsBins(_ context.Context, g int64, _, _ time.Time, opts OpenAICacheOpsBinsOptions) (OpenAICacheOpsBins, error) {
	f.binOpts = append(f.binOpts, opts)
	return f.bins[g], nil
}

func (f *fakeOpsRepo) GetOpenAICacheOpsHealth(context.Context, int64, time.Time, time.Time) (OpenAICacheOpsHealth, error) {
	return OpenAICacheOpsHealth{Pairs: 10, Cliff: 1}, nil
}

func (f *fakeOpsRepo) ListOpenAICacheOpsNames(_ context.Context, users, _ []int64) (map[int64]string, map[int64]string, map[int64]string, error) {
	return f.groups, f.users, map[int64]string{}, nil
}

func opsTestService(t *testing.T, repo *fakeOpsRepo, now time.Time) *OpenAICacheStatsService {
	t.Helper()
	openAICacheOpsCache.mu.Lock()
	openAICacheOpsCache.m = map[string]openAICacheOpsCacheEntry{}
	openAICacheOpsCache.mu.Unlock()
	s := &OpenAICacheStatsService{repo: repo}
	s.now = func() time.Time { return now }
	return s
}

func TestOpenAICacheOps_Overview(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	start := now.Truncate(time.Hour).Add(time.Hour - 24*time.Hour)
	repo := &fakeOpsRepo{
		rows: []OpenAICacheOpsGroupRow{
			{GroupID: 4, Hour: start.Add(22 * time.Hour), Requests: 10, Prompt: 1000, Shown: 800, Raw: 500, Revenue: 1.234, ZeroBig: 1, BigPrompt: 4},
			{GroupID: 4, Hour: start.Add(23 * time.Hour), Requests: 10, Prompt: 1000, Shown: 900, Raw: 500, Revenue: 1},
			{GroupID: 77, Hour: start, Requests: 5, Prompt: 100, Shown: 1}, // not an active OpenAI group
		},
		groups: map[int64]string{4: "速刷", 8: "Team"},
		users:  map[int64]string{14: "u14"},
	}
	s := opsTestService(t, repo, now)
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4],"groups":[{"group_id":4,"level":70}],"overrides":[{"kind":"user","id":14,"mode":"higher"}]}`)
	require.NoError(t, err)
	out, err := s.OpsOverview(context.Background(), cfg, 24)
	require.NoError(t, err)
	require.Len(t, out.Groups, 2)
	g := out.Groups[0]
	require.Equal(t, int64(4), g.GroupID)
	require.True(t, g.Enabled)
	require.Equal(t, 70, g.Level)
	require.Equal(t, 85.0, *g.Rate)
	require.Equal(t, 50.0, *g.RawRate)
	require.Equal(t, 25.0, *g.ZeroBigPct)
	require.Equal(t, 2.23, g.Revenue)
	require.Len(t, g.Spark, 24)
	require.Nil(t, g.Spark[0])
	require.Equal(t, 80.0, *g.Spark[22])
	require.Equal(t, 90.0, *g.Spark[23])
	require.False(t, out.Groups[1].Enabled)
	require.Nil(t, out.Groups[1].Rate)
	require.Equal(t, "u14", out.Overrides[0].Name)

	_, err = s.OpsOverview(context.Background(), cfg, 24)
	require.NoError(t, err)
	require.Equal(t, 1, repo.calls, "cached for a minute")
}

func TestOpenAICacheOps_Estimate(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	start := now.Truncate(time.Hour).Add(time.Hour - 24*time.Hour)
	repo := &fakeOpsRepo{
		rows: []OpenAICacheOpsGroupRow{
			{GroupID: 4, Hour: start, Prompt: 100000, Shown: 80000, Revenue: 100},
			{GroupID: 3, Hour: start, Prompt: 100000, Shown: 50000, Revenue: 50},
		},
		bins: map[int64]OpenAICacheOpsBins{
			// 96% of reach shown: the 30-second row (96.5).
			4: {Bins: []OpenAICacheOpsBin{{Permille: 960, Shown: 48000, Reach: 50000}}, Unit: 0.001},
			3: {Reach: 60000, ReachShown: 50000, ReachRaw: 40000, Unit: 0.001},
		},
	}
	s := opsTestService(t, repo, now)
	cfg, err := ParseOpenAICacheExitSimConfig(`{"enabled":true,"group_ids":[4]}`)
	require.NoError(t, err)
	ctx := context.Background()

	same, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 50}, 24)
	require.NoError(t, err)
	require.Equal(t, "scaled", same.Basis)
	require.Equal(t, 80.0, *same.EstRate, "unchanged draft estimates the current rate")
	require.Equal(t, 100.0, *same.EstRevenue)
	require.Equal(t, 96.5, same.Curve[0].Ratio)

	high, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 100}, 24)
	require.NoError(t, err)
	require.Greater(t, *high.EstRate, 80.0)
	require.Less(t, *high.EstRevenue, 100.0)
	require.LessOrEqual(t, *high.EstRate, 82.0, "a bin never exceeds its reachable reads")

	low, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 0}, 24)
	require.NoError(t, err)
	require.Less(t, *low.EstRate, 80.0)
	require.Greater(t, *low.EstRevenue, 100.0)

	off, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: false, Level: 50}, 24)
	require.NoError(t, err)
	require.Equal(t, "off", off.Basis)
	require.Nil(t, off.EstRate)

	reach, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 3, Enabled: true, Level: 50}, 24)
	require.NoError(t, err)
	require.Equal(t, "reach", reach.Basis)
	require.NotNil(t, reach.EstRate)

	none, err := s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 99, Enabled: true, Level: 50}, 24)
	require.NoError(t, err)
	require.Equal(t, "none", none.Basis)

	_, err = s.OpsEstimate(ctx, cfg, OpenAICacheOpsDraft{GroupID: 4, Enabled: true, Level: 101}, 24)
	require.Error(t, err)
}
