//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// userRollupFixture 是一个独立用户及其 Key/分组/账号，用于对比汇总路径与原查询。
type userRollupFixture struct {
	userID   int64
	keys     []int64
	groups   []int64 // 第三个分组只有失败请求
	accounts []int64
	seq      int
	rng      *rand.Rand
}

func newUserRollupFixture(t *testing.T) *userRollupFixture {
	t.Helper()
	client := testEntClient(t)
	suffix := time.Now().UnixNano()
	user := mustCreateUser(t, client, &service.User{Email: fmt.Sprintf("rollup-%d@example.com", suffix)})
	fx := &userRollupFixture{userID: user.ID, rng: rand.New(rand.NewSource(suffix))}
	for i := 0; i < 2; i++ {
		key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: fmt.Sprintf("sk-rollup-%d-%d", suffix, i), Name: fmt.Sprintf("k%d", i)})
		fx.keys = append(fx.keys, key.ID)
	}
	for i, platform := range []string{service.PlatformAnthropic, service.PlatformOpenAI, service.PlatformGemini} {
		g := mustCreateGroup(t, client, &service.Group{Name: fmt.Sprintf("rollup-g-%d-%d", suffix, i), Platform: platform})
		fx.groups = append(fx.groups, g.ID)
	}
	for i, platform := range []string{service.PlatformAnthropic, service.PlatformOpenAI} {
		a := mustCreateAccount(t, client, &service.Account{Name: fmt.Sprintf("rollup-a-%d-%d", suffix, i), Platform: platform})
		fx.accounts = append(fx.accounts, a.ID)
	}
	return fx
}

type userRollupRow struct {
	at          time.Time
	key         int64
	group       *int64
	account     int64
	model       string
	requested   *string
	input       int
	output      int
	cacheCreate int
	cacheRead   int
	totalCost   float64
	actualCost  float64
	statsCost   *float64
	rateMult    *float64
	duration    *int
}

func (fx *userRollupFixture) randomRow(at time.Time) userRollupRow {
	r := fx.rng
	row := userRollupRow{
		at:          at,
		key:         fx.keys[r.Intn(len(fx.keys))],
		account:     fx.accounts[r.Intn(len(fx.accounts))],
		model:       []string{"m-a", "m-b", "m-c"}[r.Intn(3)],
		input:       r.Intn(5000),
		output:      r.Intn(2000),
		cacheCreate: r.Intn(300),
		cacheRead:   r.Intn(8000),
		totalCost:   float64(r.Intn(100000)) / 1e6,
	}
	switch r.Intn(4) {
	case 0:
		// 无分组
	case 1:
		g := fx.groups[0]
		row.group = &g
	default:
		g := fx.groups[1]
		row.group = &g
	}
	if r.Intn(3) > 0 {
		req := []string{"req-x", " ", "req-y"}[r.Intn(3)]
		row.requested = &req
	}
	if r.Intn(5) == 0 {
		row.actualCost = 0
	} else {
		row.actualCost = row.totalCost * 0.7
	}
	if r.Intn(3) == 0 {
		v := row.totalCost * 0.5
		row.statsCost = &v
	}
	if r.Intn(3) == 0 {
		v := 1.25
		row.rateMult = &v
	}
	if r.Intn(4) > 0 {
		d := r.Intn(60000)
		row.duration = &d
	}
	return row
}

func (fx *userRollupFixture) failedOnlyRow(at time.Time) userRollupRow {
	g := fx.groups[2]
	return userRollupRow{at: at, key: fx.keys[0], group: &g, account: fx.accounts[0], model: "m-fail", input: 10, totalCost: 0.001}
}

func (fx *userRollupFixture) insert(t *testing.T, q sqlExecutor, rows ...userRollupRow) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	query := `INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, request_id, model, requested_model,
		input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost,
		account_stats_cost, account_rate_multiplier, duration_ms, created_at) VALUES `
	args := make([]any, 0, len(rows)*17)
	for i, row := range rows {
		fx.seq++
		if i > 0 {
			query += ","
		}
		base := len(args)
		query += "("
		for j := 1; j <= 17; j++ {
			if j > 1 {
				query += ","
			}
			query += fmt.Sprintf("$%d", base+j)
		}
		query += ")"
		args = append(args, fx.userID, row.key, row.account, row.group, fmt.Sprintf("rollup-%d-%d", fx.userID, fx.seq), row.model, row.requested,
			row.input, row.output, row.cacheCreate, row.cacheRead, row.totalCost, row.actualCost,
			row.statsCost, row.rateMult, row.duration, row.at)
	}
	_, err := q.ExecContext(context.Background(), query, args...)
	require.NoError(t, err)
}

func resetUserRollupState(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	_, err := integrationDB.ExecContext(ctx, `
		UPDATE usage_user_rollup_state
		SET published_until = 'epoch', retained_from = 'epoch', expired_before = 'epoch', building_until = NULL
		WHERE id = 1`)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM usage_user_hourly_rollups`)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM usage_user_rollup_dirty_hours`)
	require.NoError(t, err)
	userUsageRollupChunkHours.Store(userUsageRollupMaxChunkHours)
	userUsageRollupDirtyBatch.Store(userUsageRollupMaxDirtyBatch)
}

func setUserRollupReadEnabled(t *testing.T, enabled bool) {
	t.Helper()
	value := "false"
	if enabled {
		value = "true"
	}
	_, err := integrationDB.ExecContext(context.Background(), `
		INSERT INTO settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, userUsageRollupReadEnabledKey, value)
	require.NoError(t, err)
}

func syncUserRollup(t *testing.T, now time.Time) {
	t.Helper()
	repo := newDashboardAggregationRepositoryWithSQL(integrationDB)
	require.NoError(t, repo.SyncUserUsageRollups(context.Background(), now))
}

func userRollupDirtyCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM usage_user_rollup_dirty_hours`).Scan(&n))
	return n
}

func userRollupState(t *testing.T) (published, retained time.Time, building sql.NullTime) {
	t.Helper()
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), `
		SELECT published_until, retained_from, building_until FROM usage_user_rollup_state WHERE id = 1`).
		Scan(&published, &retained, &building))
	return published.UTC(), retained.UTC(), building
}

const userRollupFloatDelta = 1e-6

// assertUserRollupMatches 对比汇总路径（必须命中）与原查询（开关关闭）。
func assertUserRollupMatches(t *testing.T, fx *userRollupFixture, now time.Time) {
	t.Helper()
	ctx := context.Background()
	repo := newUsageLogRepositoryWithSQL(testEntClient(t), integrationDB)
	trendStart := timezone.StartOfDay(now.AddDate(0, 0, -8))
	trendEnd := timezone.StartOfDay(now.AddDate(0, 0, 1))

	setUserRollupReadEnabled(t, false)
	wantStats, err := repo.GetUserDashboardStats(ctx, fx.userID)
	require.NoError(t, err)
	wantTrend := map[string][]TrendDataPoint{}
	for _, g := range []string{"day", "hour", "week"} {
		wantTrend[g], err = repo.GetUsageTrendWithFilters(ctx, trendStart, trendEnd, g, fx.userID, 0, 0, 0, "", nil, nil, nil)
		require.NoError(t, err)
	}
	wantKeyTrend, err := repo.GetUsageTrendWithFilters(ctx, trendStart, trendEnd, "day", 0, fx.keys[0], 0, 0, "", nil, nil, nil)
	require.NoError(t, err)
	wantModels, err := repo.GetModelStatsWithFiltersBySource(ctx, trendStart, trendEnd, fx.userID, 0, 0, 0, nil, nil, nil, usagestats.ModelSourceRequested)
	require.NoError(t, err)
	wantGroups, err := repo.GetGroupStatsWithFilters(ctx, trendStart, trendEnd, fx.userID, 0, 0, 0, nil, nil, nil)
	require.NoError(t, err)
	listFilters := UsageLogFilters{UserID: fx.userID, ModelFilterSource: usagestats.ModelSourceRequested, StartTime: &trendStart, EndTime: &trendEnd}
	params := pagination.PaginationParams{Page: 1, PageSize: 100, SortBy: "created_at", SortOrder: "desc"}
	wantLogs, wantPage, err := repo.ListWithFilters(ctx, params, listFilters)
	require.NoError(t, err)
	wantAllLogs, wantAllPage, err := repo.ListWithFilters(ctx, params, UsageLogFilters{UserID: fx.userID, ModelFilterSource: usagestats.ModelSourceRequested})
	require.NoError(t, err)

	setUserRollupReadEnabled(t, true)
	gotStats, ok, err := repo.tryUserRollupDashboardStats(ctx, fx.userID)
	require.NoError(t, err)
	require.True(t, ok, "stats 应命中汇总路径")
	assertDashboardStatsEqual(t, wantStats, gotStats)

	for g, want := range wantTrend {
		got, ok, err := repo.tryUserRollupTrend(ctx, trendStart, trendEnd, g, userRollupOwner{userID: fx.userID})
		require.NoError(t, err)
		require.True(t, ok, "trend %s 应命中汇总路径", g)
		assertTrendEqual(t, want, got)
	}
	gotKeyTrend, ok, err := repo.tryUserRollupTrend(ctx, trendStart, trendEnd, "day", userRollupOwner{apiKeyID: fx.keys[0]})
	require.NoError(t, err)
	require.True(t, ok)
	assertTrendEqual(t, wantKeyTrend, gotKeyTrend)

	gotModels, ok, err := repo.tryUserRollupModelStats(ctx, trendStart, trendEnd, userRollupOwner{userID: fx.userID})
	require.NoError(t, err)
	require.True(t, ok)
	assertModelStatsEqual(t, wantModels, gotModels)

	gotGroups, ok, err := repo.tryUserRollupGroupStats(ctx, trendStart, trendEnd, userRollupOwner{userID: fx.userID})
	require.NoError(t, err)
	require.True(t, ok)
	assertGroupStatsEqual(t, wantGroups, gotGroups)

	gotLogs, gotPage, err := repo.ListWithFilters(ctx, params, listFilters)
	require.NoError(t, err)
	require.Equal(t, wantPage.Total, gotPage.Total)
	require.Equal(t, userRollupLogIDs(wantLogs), userRollupLogIDs(gotLogs))
	gotAllLogs, gotAllPage, err := repo.ListWithFilters(ctx, params, UsageLogFilters{UserID: fx.userID, ModelFilterSource: usagestats.ModelSourceRequested})
	require.NoError(t, err)
	require.Equal(t, wantAllPage.Total, gotAllPage.Total)
	require.Equal(t, userRollupLogIDs(wantAllLogs), userRollupLogIDs(gotAllLogs))
	_, _, listOK, err := repo.tryUserRollupList(ctx, listFilters, "", nil, params)
	require.NoError(t, err)
	require.True(t, listOK, "列表应命中汇总路径（真实过滤形状含 ModelFilterSource=requested）")
}

func userRollupLogIDs(logs []service.UsageLog) []int64 {
	ids := make([]int64, 0, len(logs))
	for _, l := range logs {
		ids = append(ids, l.ID)
	}
	return ids
}

func assertDashboardStatsEqual(t *testing.T, want, got *UserDashboardStats) {
	t.Helper()
	require.NotNil(t, got)
	require.Equal(t, want.TotalAPIKeys, got.TotalAPIKeys)
	require.Equal(t, want.ActiveAPIKeys, got.ActiveAPIKeys)
	require.Equal(t, want.TotalRequests, got.TotalRequests)
	require.Equal(t, want.TotalInputTokens, got.TotalInputTokens)
	require.Equal(t, want.TotalOutputTokens, got.TotalOutputTokens)
	require.Equal(t, want.TotalCacheCreationTokens, got.TotalCacheCreationTokens)
	require.Equal(t, want.TotalCacheReadTokens, got.TotalCacheReadTokens)
	require.Equal(t, want.TotalTokens, got.TotalTokens)
	require.InDelta(t, want.TotalCost, got.TotalCost, userRollupFloatDelta)
	require.InDelta(t, want.TotalActualCost, got.TotalActualCost, userRollupFloatDelta)
	require.Equal(t, want.TodayRequests, got.TodayRequests)
	require.Equal(t, want.TodayTokens, got.TodayTokens)
	require.Equal(t, want.TodayInputTokens, got.TodayInputTokens)
	require.InDelta(t, want.TodayCost, got.TodayCost, userRollupFloatDelta)
	require.InDelta(t, want.TodayActualCost, got.TodayActualCost, userRollupFloatDelta)
	require.InDelta(t, want.AverageDurationMs, got.AverageDurationMs, 1e-6)
	require.Equal(t, want.Rpm, got.Rpm)
	require.Equal(t, want.Tpm, got.Tpm)
	sortPlatforms := func(in []PlatformDashboardStats) []PlatformDashboardStats {
		out := append([]PlatformDashboardStats(nil), in...)
		sort.Slice(out, func(i, j int) bool { return out[i].Platform < out[j].Platform })
		return out
	}
	w, g := sortPlatforms(want.ByPlatform), sortPlatforms(got.ByPlatform)
	require.Len(t, g, len(w))
	for i := range w {
		require.Equal(t, w[i].Platform, g[i].Platform)
		require.Equal(t, w[i].TotalRequests, g[i].TotalRequests)
		require.Equal(t, w[i].TotalTokens, g[i].TotalTokens)
		require.InDelta(t, w[i].TotalActualCost, g[i].TotalActualCost, userRollupFloatDelta)
		require.Equal(t, w[i].TodayRequests, g[i].TodayRequests)
		require.Equal(t, w[i].TodayTokens, g[i].TodayTokens)
		require.InDelta(t, w[i].TodayActualCost, g[i].TodayActualCost, userRollupFloatDelta)
	}
}

func assertTrendEqual(t *testing.T, want, got []TrendDataPoint) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		require.Equal(t, want[i].Date, got[i].Date)
		require.Equal(t, want[i].Requests, got[i].Requests)
		require.Equal(t, want[i].InputTokens, got[i].InputTokens)
		require.Equal(t, want[i].OutputTokens, got[i].OutputTokens)
		require.Equal(t, want[i].CacheCreationTokens, got[i].CacheCreationTokens)
		require.Equal(t, want[i].CacheReadTokens, got[i].CacheReadTokens)
		require.Equal(t, want[i].TotalTokens, got[i].TotalTokens)
		require.InDelta(t, want[i].Cost, got[i].Cost, userRollupFloatDelta)
		require.InDelta(t, want[i].ActualCost, got[i].ActualCost, userRollupFloatDelta)
	}
}

func assertModelStatsEqual(t *testing.T, want, got []ModelStat) {
	t.Helper()
	sortFn := func(in []ModelStat) []ModelStat {
		out := append([]ModelStat(nil), in...)
		sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
		return out
	}
	w, g := sortFn(want), sortFn(got)
	require.Len(t, g, len(w))
	for i := range w {
		require.Equal(t, w[i].Model, g[i].Model)
		require.Equal(t, w[i].Requests, g[i].Requests)
		require.Equal(t, w[i].TotalTokens, g[i].TotalTokens)
		require.Equal(t, w[i].CacheReadTokens, g[i].CacheReadTokens)
		require.InDelta(t, w[i].Cost, g[i].Cost, userRollupFloatDelta)
		require.InDelta(t, w[i].ActualCost, g[i].ActualCost, userRollupFloatDelta)
		require.InDelta(t, w[i].AccountCost, g[i].AccountCost, userRollupFloatDelta)
	}
}

func assertGroupStatsEqual(t *testing.T, want, got []usagestats.GroupStat) {
	t.Helper()
	sortFn := func(in []usagestats.GroupStat) []usagestats.GroupStat {
		out := append([]usagestats.GroupStat(nil), in...)
		sort.Slice(out, func(i, j int) bool { return out[i].GroupID < out[j].GroupID })
		return out
	}
	w, g := sortFn(want), sortFn(got)
	require.Len(t, g, len(w))
	for i := range w {
		require.Equal(t, w[i].GroupID, g[i].GroupID)
		require.Equal(t, w[i].GroupName, g[i].GroupName)
		require.Equal(t, w[i].Requests, g[i].Requests)
		require.Equal(t, w[i].TotalTokens, g[i].TotalTokens)
		require.InDelta(t, w[i].Cost, g[i].Cost, userRollupFloatDelta)
		require.InDelta(t, w[i].ActualCost, g[i].ActualCost, userRollupFloatDelta)
		require.InDelta(t, w[i].AccountCost, g[i].AccountCost, userRollupFloatDelta)
	}
}

// seedUserRollup 在 [now-10d, now) 内造随机数据，避开 RPM 窗口边界（now-6m~now-4m）。
func seedUserRollup(t *testing.T, fx *userRollupFixture, now time.Time, n int) {
	t.Helper()
	rows := make([]userRollupRow, 0, n+4)
	for i := 0; i < n; i++ {
		at := now.Add(-time.Duration(fx.rng.Int63n(int64(10 * 24 * time.Hour))))
		if at.After(now.Add(-6*time.Minute)) && at.Before(now.Add(-4*time.Minute)) {
			at = at.Add(-10 * time.Minute)
		}
		rows = append(rows, fx.randomRow(at))
	}
	// 尾段与最近一分钟
	rows = append(rows, fx.randomRow(now.Add(-30*time.Second)), fx.randomRow(now.Add(-90*time.Minute)))
	// 只有失败请求的平台
	rows = append(rows, fx.failedOnlyRow(now.Add(-48*time.Hour)), fx.failedOnlyRow(now.Add(-time.Minute)))
	for len(rows) > 0 {
		batch := rows
		if len(batch) > 200 {
			batch = rows[:200]
		}
		fx.insert(t, integrationDB, batch...)
		rows = rows[len(batch):]
	}
}

func TestUserUsageRollupMatchesRawQueries(t *testing.T) {
	resetUserRollupState(t)
	defer setUserRollupReadEnabled(t, false)
	fx := newUserRollupFixture(t)
	now := time.Now().UTC()
	seedUserRollup(t, fx, now, 800)

	// 分块回填：从 2 小时块开始，验证多块推进。
	userUsageRollupChunkHours.Store(2)
	syncUserRollup(t, now)
	published, retained, building := userRollupState(t)
	require.Equal(t, userUsageRollupTarget(now), published)
	require.True(t, retained.Before(published))
	require.False(t, building.Valid)
	assertUserRollupMatches(t, fx, now)

	t.Run("late insert marks only its hour", func(t *testing.T) {
		before := userRollupDirtyCount(t)
		fx.insert(t, integrationDB, fx.randomRow(now.Add(-72*time.Hour)))
		require.Equal(t, before+1, userRollupDirtyCount(t))
		published2, _, _ := userRollupState(t)
		require.Equal(t, published, published2, "迟写入不回退发布水位")
		assertUserRollupMatches(t, fx, now)
		syncUserRollup(t, now)
		require.Zero(t, userRollupDirtyCount(t))
		assertUserRollupMatches(t, fx, now)
	})

	t.Run("bulk insert across past hours", func(t *testing.T) {
		h5 := userUsageRollupHour(now.Add(-5 * time.Hour))
		h50 := userUsageRollupHour(now.Add(-50 * time.Hour))
		fx.insert(t, integrationDB,
			fx.randomRow(h5.Add(5*time.Minute)), fx.randomRow(h50.Add(5*time.Minute)),
			fx.randomRow(h5.Add(20*time.Minute)), fx.randomRow(now.Add(-2*time.Minute)))
		require.Equal(t, int64(2), userRollupDirtyCount(t))
		assertUserRollupMatches(t, fx, now)
		syncUserRollup(t, now)
		assertUserRollupMatches(t, fx, now)
	})

	t.Run("key-only queries ignore current key owner", func(t *testing.T) {
		ctx := context.Background()
		other := mustCreateUser(t, testEntClient(t), &service.User{Email: fmt.Sprintf("rollup-other-%d@example.com", time.Now().UnixNano())})
		_, err := integrationDB.ExecContext(ctx, `
			UPDATE usage_logs SET user_id = $1
			WHERE id = (SELECT id FROM usage_logs WHERE user_id = $2 AND api_key_id = $3 AND created_at < $4 ORDER BY id LIMIT 1)`,
			other.ID, fx.userID, fx.keys[0], now.Add(-30*time.Hour))
		require.NoError(t, err)
		syncUserRollup(t, now)
		repo := newUsageLogRepositoryWithSQL(testEntClient(t), integrationDB)
		start := timezone.StartOfDay(now.AddDate(0, 0, -8))
		end := timezone.StartOfDay(now.AddDate(0, 0, 1))
		filters := UsageLogFilters{APIKeyID: fx.keys[0], StartTime: &start, EndTime: &end}
		params := pagination.PaginationParams{Page: 1, PageSize: 50, SortBy: "created_at", SortOrder: "desc"}

		setUserRollupReadEnabled(t, false)
		wantTrend, err := repo.GetUsageTrendWithFilters(ctx, start, end, "day", 0, fx.keys[0], 0, 0, "", nil, nil, nil)
		require.NoError(t, err)
		_, wantPage, err := repo.ListWithFilters(ctx, params, filters)
		require.NoError(t, err)
		setUserRollupReadEnabled(t, true)
		gotTrend, ok, err := repo.tryUserRollupTrend(ctx, start, end, "day", userRollupOwner{apiKeyID: fx.keys[0]})
		require.NoError(t, err)
		require.True(t, ok)
		assertTrendEqual(t, wantTrend, gotTrend)
		_, gotPage, err := repo.ListWithFilters(ctx, params, filters)
		require.NoError(t, err)
		require.Equal(t, wantPage.Total, gotPage.Total)
		assertUserRollupMatches(t, fx, now)
	})

	t.Run("update moves row across hours", func(t *testing.T) {
		_, err := integrationDB.ExecContext(context.Background(), `
			UPDATE usage_logs SET created_at = created_at - INTERVAL '30 hours', input_tokens = input_tokens + 7, actual_cost = actual_cost + 0.5
			WHERE id = (SELECT id FROM usage_logs WHERE user_id = $1 AND created_at < $2 ORDER BY id LIMIT 1)`,
			fx.userID, now.Add(-40*time.Hour))
		require.NoError(t, err)
		require.GreaterOrEqual(t, userRollupDirtyCount(t), int64(1))
		assertUserRollupMatches(t, fx, now)
		syncUserRollup(t, now)
		assertUserRollupMatches(t, fx, now)
	})

	t.Run("delete rows", func(t *testing.T) {
		_, err := integrationDB.ExecContext(context.Background(), `
			DELETE FROM usage_logs WHERE id IN (
				SELECT id FROM usage_logs WHERE user_id = $1 AND created_at < $2 ORDER BY id DESC LIMIT 5)`,
			fx.userID, now.Add(-3*time.Hour))
		require.NoError(t, err)
		assertUserRollupMatches(t, fx, now)
		syncUserRollup(t, now)
		assertUserRollupMatches(t, fx, now)
	})

	t.Run("today without published hours still uses rollup for totals", func(t *testing.T) {
		today := timezone.Today().UTC()
		for _, published := range []time.Time{today, today.Add(-time.Hour), today.Add(-26 * time.Hour)} {
			_, err := integrationDB.ExecContext(context.Background(),
				`UPDATE usage_user_rollup_state SET published_until = $1 WHERE id = 1`, published)
			require.NoError(t, err)
			assertUserRollupMatches(t, fx, now)
		}
		syncUserRollup(t, now)
		assertUserRollupMatches(t, fx, now)
	})

	t.Run("recompute marks intersecting hours", func(t *testing.T) {
		repo := newDashboardAggregationRepositoryWithSQL(integrationDB)
		base := userUsageRollupHour(now.Add(-48 * time.Hour))
		marked, err := repo.MarkUserUsageRollupsDirty(context.Background(), base.Add(15*time.Minute), base.Add(45*time.Minute))
		require.NoError(t, err)
		require.Equal(t, int64(1), marked)
		marked, err = repo.MarkUserUsageRollupsDirty(context.Background(), base.Add(15*time.Minute), base.Add(75*time.Minute))
		require.NoError(t, err)
		require.Equal(t, int64(2), marked)
		marked, err = repo.MarkUserUsageRollupsDirty(context.Background(), base, base.Add(2*time.Hour))
		require.NoError(t, err)
		require.Equal(t, int64(2), marked)
		marked, err = repo.MarkUserUsageRollupsDirty(context.Background(), base.Add(time.Hour), base)
		require.NoError(t, err)
		require.Zero(t, marked)
		assertUserRollupMatches(t, fx, now)
		syncUserRollup(t, now)
		require.Zero(t, userRollupDirtyCount(t))
	})

	t.Run("switch off and invalid state fall back", func(t *testing.T) {
		repo := newUsageLogRepositoryWithSQL(testEntClient(t), integrationDB)
		setUserRollupReadEnabled(t, false)
		_, ok, err := repo.tryUserRollupDashboardStats(context.Background(), fx.userID)
		require.NoError(t, err)
		require.False(t, ok)
		setUserRollupReadEnabled(t, true)
		_, err = integrationDB.ExecContext(context.Background(),
			`UPDATE usage_user_rollup_state SET published_until = NOW() + INTERVAL '2 hours' WHERE id = 1`)
		require.NoError(t, err)
		_, ok, err = repo.tryUserRollupDashboardStats(context.Background(), fx.userID)
		require.NoError(t, err)
		require.False(t, ok)
		_, err = integrationDB.ExecContext(context.Background(),
			`UPDATE usage_user_rollup_state SET published_until = $1 WHERE id = 1`, published)
		require.NoError(t, err)
	})

	t.Run("expire keeps raw rows before retained_from", func(t *testing.T) {
		cutoff := now.Add(-5*24*time.Hour + 30*time.Minute)
		require.NoError(t, expireUserUsageRollupsBefore(context.Background(), integrationDB, cutoff))
		_, retained, _ := userRollupState(t)
		require.Equal(t, userUsageRollupCeilHour(cutoff), retained)
		var stale int64
		require.NoError(t, integrationDB.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM usage_user_hourly_rollups WHERE bucket_start < $1`, retained).Scan(&stale))
		require.Zero(t, stale)
		// usage_logs 未删除：原表仍包含 retained_from 之前的记录，汇总路径须由原表补齐。
		assertUserRollupMatches(t, fx, now)
		syncUserRollup(t, now)
		assertUserRollupMatches(t, fx, now)
	})
}

// 构建登记之后的写入记脏；计算提交后、发布前的分区删除覆盖在途构建区间；保留期推进作废在途登记。
func TestUserUsageRollupBuildConcurrency(t *testing.T) {
	resetUserRollupState(t)
	defer setUserRollupReadEnabled(t, false)
	fx := newUserRollupFixture(t)
	now := time.Now().UTC()
	seedUserRollup(t, fx, now, 200)
	ctx := context.Background()

	run := func(ctx context.Context, fn func(q sqlExecutor) error) error {
		tx, err := integrationDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}
	target := userUsageRollupTarget(now)

	// 先发布到 target-6h，留出一块待构建。
	syncUserRollup(t, now.Add(-6*time.Hour))

	var plan *userUsageRollupBuildPlan
	require.NoError(t, run(ctx, func(q sqlExecutor) error {
		var err error
		plan, err = beginUserUsageRollupBuild(ctx, q, target, now)
		return err
	}))
	require.NotNil(t, plan)

	// 登记后写入构建区间：必须记脏。
	fx.insert(t, integrationDB, fx.randomRow(plan.start.Add(10*time.Minute)))
	require.Equal(t, int64(1), userRollupDirtyCount(t))

	require.NoError(t, run(ctx, func(q sqlExecutor) error { return computeUserUsageRollupChunk(ctx, q, plan) }))
	// 计算提交后、发布前：分区删除式记脏覆盖在途构建区间。
	require.NoError(t, markUserUsageRollupsDirtyForDroppedPartition(ctx, integrationDB, "usage_logs_invalid", plan.start.Add(2*time.Hour)))
	require.GreaterOrEqual(t, userRollupDirtyCount(t), int64(2))

	var published bool
	require.NoError(t, run(ctx, func(q sqlExecutor) error {
		var err error
		published, err = publishUserUsageRollupChunk(ctx, q, plan)
		return err
	}))
	require.True(t, published)
	setUserRollupReadEnabled(t, true)
	assertUserRollupMatches(t, fx, now)

	// 保留期推进作废在途登记：旧构建的计算/发布都不生效。
	syncUserRollup(t, now)
	require.NoError(t, run(ctx, func(q sqlExecutor) error {
		var err error
		plan, err = beginUserUsageRollupBuild(ctx, q, userUsageRollupTarget(now.Add(2*time.Hour)), now.Add(2*time.Hour))
		return err
	}))
	if plan != nil {
		_, retainedBefore, _ := userRollupState(t)
		require.NoError(t, expireUserUsageRollupsBefore(ctx, integrationDB, retainedBefore.Add(3*time.Hour)))
		err := run(ctx, func(q sqlExecutor) error { return computeUserUsageRollupChunk(ctx, q, plan) })
		require.ErrorIs(t, err, errUserUsageRollupBuildPreempted)
		require.NoError(t, run(ctx, func(q sqlExecutor) error {
			ok, err := publishUserUsageRollupChunk(ctx, q, plan)
			require.False(t, ok)
			return err
		}))
		p, r, _ := userRollupState(t)
		require.False(t, p.Before(r), "published_until 不得低于 retained_from")
	}
	assertUserRollupMatches(t, fx, now)
}

// 两个事务反序修改相同两个历史小时：每条语句内按小时升序记脏，不死锁。
func TestUserUsageRollupReverseOrderUpdatesDoNotDeadlock(t *testing.T) {
	resetUserRollupState(t)
	fx := newUserRollupFixture(t)
	now := time.Now().UTC()
	hourA := userUsageRollupHour(now.Add(-30 * time.Hour))
	hourB := userUsageRollupHour(now.Add(-20 * time.Hour))
	fx.insert(t, integrationDB, fx.randomRow(hourA.Add(5*time.Minute)), fx.randomRow(hourB.Add(5*time.Minute)))
	syncUserRollup(t, now)

	var idA, idB int64
	ctx := context.Background()
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT id FROM usage_logs WHERE user_id = $1 AND created_at = $2`, fx.userID, hourA.Add(5*time.Minute)).Scan(&idA))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT id FROM usage_logs WHERE user_id = $1 AND created_at = $2`, fx.userID, hourB.Add(5*time.Minute)).Scan(&idB))

	tx1, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx1.ExecContext(ctx, `UPDATE usage_logs SET created_at = $1 WHERE id = $2`, hourB.Add(10*time.Minute), idA)
	require.NoError(t, err)

	var wg sync.WaitGroup
	var err2 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		tx2, err := integrationDB.BeginTx(ctx, nil)
		if err != nil {
			err2 = err
			return
		}
		if _, err := tx2.ExecContext(ctx, `UPDATE usage_logs SET created_at = $1 WHERE id = $2`, hourA.Add(10*time.Minute), idB); err != nil {
			_ = tx2.Rollback()
			err2 = err
			return
		}
		err2 = tx2.Commit()
	}()
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, tx1.Commit())
	wg.Wait()
	require.NoError(t, err2)
	require.Equal(t, int64(2), userRollupDirtyCount(t))
}

// 非整小时时区：今日与保留下界都不是整点，trend 不适用，其余仍与原查询一致。
func TestUserUsageRollupHalfHourTimezone(t *testing.T) {
	require.NoError(t, timezone.Init("Asia/Kolkata"))
	defer func() { require.NoError(t, timezone.Init("UTC")) }()
	resetUserRollupState(t)
	defer setUserRollupReadEnabled(t, false)
	fx := newUserRollupFixture(t)
	now := time.Now().UTC()
	seedUserRollup(t, fx, now, 300)
	syncUserRollup(t, now)
	require.NoError(t, expireUserUsageRollupsBefore(context.Background(), integrationDB, timezone.StartOfDay(now.AddDate(0, 0, -4))))
	setUserRollupReadEnabled(t, true)

	repo := newUsageLogRepositoryWithSQL(testEntClient(t), integrationDB)
	start := timezone.StartOfDay(now.AddDate(0, 0, -3))
	_, ok, err := repo.tryUserRollupTrend(context.Background(), start, now, "day", userRollupOwner{userID: fx.userID})
	require.NoError(t, err)
	require.False(t, ok)

	setUserRollupReadEnabled(t, false)
	want, err := repo.GetUserDashboardStats(context.Background(), fx.userID)
	require.NoError(t, err)
	setUserRollupReadEnabled(t, true)
	got, ok, err := repo.tryUserRollupDashboardStats(context.Background(), fx.userID)
	require.NoError(t, err)
	require.True(t, ok)
	assertDashboardStatsEqual(t, want, got)
}

// 分区表跨分区 UPDATE：只触发语句级 UPDATE，移动的行出现在转换表中，新旧小时都须记脏。
func TestUserUsageRollupCrossPartitionUpdateMarksBothHours(t *testing.T) {
	resetUserRollupState(t)
	ctx := context.Background()
	now := time.Now().UTC()
	hourA := userUsageRollupHour(now.Add(-40 * 24 * time.Hour))
	hourB := userUsageRollupHour(now.Add(-2 * 24 * time.Hour))
	_, err := integrationDB.ExecContext(ctx, `UPDATE usage_user_rollup_state SET retained_from = $1, published_until = $2 WHERE id = 1`,
		hourA.Add(-2*time.Hour), userUsageRollupHour(now).Add(-time.Hour))
	require.NoError(t, err)

	stmts := []string{
		`DROP SCHEMA IF EXISTS user_rollup_part CASCADE`,
		`CREATE SCHEMA user_rollup_part`,
		`CREATE TABLE user_rollup_part.usage_logs (LIKE public.usage_logs INCLUDING DEFAULTS) PARTITION BY RANGE (created_at)`,
		fmt.Sprintf(`CREATE TABLE user_rollup_part.p1 PARTITION OF user_rollup_part.usage_logs FOR VALUES FROM ('%s') TO ('%s')`,
			hourA.Add(-24*time.Hour).Format(time.RFC3339), hourA.Add(24*time.Hour).Format(time.RFC3339)),
		fmt.Sprintf(`CREATE TABLE user_rollup_part.p2 PARTITION OF user_rollup_part.usage_logs FOR VALUES FROM ('%s') TO ('%s')`,
			hourB.Add(-24*time.Hour).Format(time.RFC3339), hourB.Add(24*time.Hour).Format(time.RFC3339)),
		`CREATE TRIGGER usage_logs_user_rollup_update AFTER UPDATE ON user_rollup_part.usage_logs
			REFERENCING OLD TABLE AS old_usage_logs NEW TABLE AS new_usage_logs
			FOR EACH STATEMENT EXECUTE FUNCTION public.user_usage_rollup_after_update()`,
	}
	for _, stmt := range stmts {
		_, err := integrationDB.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	defer func() { _, _ = integrationDB.ExecContext(ctx, `DROP SCHEMA IF EXISTS user_rollup_part CASCADE`) }()

	_, err = integrationDB.ExecContext(ctx, `
		INSERT INTO user_rollup_part.usage_logs (id, user_id, api_key_id, account_id, request_id, model, created_at)
		VALUES (900000001, 1, 1, 1, 'part-move', 'm', $1)`, hourA.Add(10*time.Minute))
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE user_rollup_part.usage_logs SET created_at = $1 WHERE id = 900000001`, hourB.Add(10*time.Minute))
	require.NoError(t, err)

	rows, err := integrationDB.QueryContext(ctx, `SELECT bucket_start FROM usage_user_rollup_dirty_hours ORDER BY bucket_start`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var got []time.Time
	for rows.Next() {
		var h time.Time
		require.NoError(t, rows.Scan(&h))
		got = append(got, h.UTC())
	}
	require.Equal(t, []time.Time{hourA, hourB}, got)
}

// 两个事务以相反顺序批量补写同两个历史小时：每条语句一次按升序记脏，不死锁。
func TestUserUsageRollupReverseOrderBulkInsertsDoNotDeadlock(t *testing.T) {
	resetUserRollupState(t)
	fx := newUserRollupFixture(t)
	now := time.Now().UTC()
	hourA := userUsageRollupHour(now.Add(-30 * time.Hour))
	hourB := userUsageRollupHour(now.Add(-20 * time.Hour))
	fx.insert(t, integrationDB, fx.randomRow(hourA.Add(time.Minute)), fx.randomRow(hourB.Add(time.Minute)))
	syncUserRollup(t, now)
	require.Zero(t, userRollupDirtyCount(t))

	ctx := context.Background()
	tx1, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	fx.insert(t, tx1, fx.randomRow(hourA.Add(2*time.Minute)), fx.randomRow(hourB.Add(2*time.Minute)))

	var wg sync.WaitGroup
	var err2 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		tx2, err := integrationDB.BeginTx(ctx, nil)
		if err != nil {
			err2 = err
			return
		}
		defer func() { _ = tx2.Rollback() }()
		rows := []userRollupRow{fx.randomRow(hourB.Add(3 * time.Minute)), fx.randomRow(hourA.Add(3 * time.Minute))}
		query := `INSERT INTO usage_logs (user_id, api_key_id, account_id, request_id, model, created_at) VALUES
			($1, $2, $3, $4, 'm', $5), ($1, $2, $3, $6, 'm', $7)`
		suffix := time.Now().UnixNano()
		if _, err := tx2.ExecContext(ctx, query, fx.userID, rows[0].key, rows[0].account,
			fmt.Sprintf("rev-b-%d", suffix), rows[0].at, fmt.Sprintf("rev-a-%d", suffix), rows[1].at); err != nil {
			err2 = err
			return
		}
		err2 = tx2.Commit()
	}()
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, tx1.Commit())
	wg.Wait()
	require.NoError(t, err2)
	require.Equal(t, int64(2), userRollupDirtyCount(t))
}
