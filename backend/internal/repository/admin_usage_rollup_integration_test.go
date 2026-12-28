//go:build integration

package repository

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func setAdminRollupReadEnabled(t *testing.T, enabled bool) {
	t.Helper()
	_, err := integrationDB.ExecContext(context.Background(), `
		INSERT INTO settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, adminUsageRollupReadEnabledKey, fmt.Sprint(enabled))
	require.NoError(t, err)
}

type adminRollupResults struct {
	models     []ModelStat
	groups     []usagestats.GroupStat
	trends     map[string][]UserUsageTrendPoint
	ranking    *UserSpendingRankingResponse
	rankingTop *UserSpendingRankingResponse
}

// readAdminStats 走公开方法，结果来自哪条路径由开关决定。
func readAdminStats(t *testing.T, repo *usageLogRepository, start, end time.Time) adminRollupResults {
	t.Helper()
	ctx := context.Background()
	var out adminRollupResults
	var err error
	out.models, err = repo.GetModelStatsWithFiltersBySource(ctx, start, end, 0, 0, 0, 0, nil, nil, nil, usagestats.ModelSourceRequested)
	require.NoError(t, err)
	out.groups, err = repo.GetGroupStatsWithFilters(ctx, start, end, 0, 0, 0, 0, nil, nil, nil)
	require.NoError(t, err)
	out.trends = map[string][]UserUsageTrendPoint{}
	for _, granularity := range []string{"hour", "day"} {
		for _, metric := range []string{"tokens", "actual_cost"} {
			for _, limit := range []int{2, 50} {
				points, err := repo.GetUserUsageTrend(ctx, start, end, granularity, limit, metric)
				require.NoError(t, err)
				out.trends[fmt.Sprintf("%s/%s/%d", granularity, metric, limit)] = points
			}
		}
	}
	out.ranking, err = repo.GetUserSpendingRanking(ctx, start, end, 50)
	require.NoError(t, err)
	out.rankingTop, err = repo.GetUserSpendingRanking(ctx, start, end, 2)
	require.NoError(t, err)
	return out
}

func assertAdminStatsEqual(t *testing.T, want, got adminRollupResults) {
	t.Helper()
	assertModelStatsEqual(t, want.models, got.models)
	assertGroupStatsEqual(t, want.groups, got.groups)
	require.Len(t, got.trends, len(want.trends))
	for name, w := range want.trends {
		g := got.trends[name]
		require.Len(t, g, len(w), name)
		index := map[string]UserUsageTrendPoint{}
		for _, p := range g {
			index[fmt.Sprintf("%s/%d", p.Date, p.UserID)] = p
		}
		for i, p := range w {
			q, ok := index[fmt.Sprintf("%s/%d", p.Date, p.UserID)]
			require.True(t, ok, "%s 缺少 %s/%d", name, p.Date, p.UserID)
			require.Equal(t, []any{p.Email, p.Username, p.Requests, p.Tokens}, []any{q.Email, q.Username, q.Requests, q.Tokens}, name)
			require.InDelta(t, p.Cost, q.Cost, userRollupFloatDelta)
			require.InDelta(t, p.ActualCost, q.ActualCost, userRollupFloatDelta)
			// 原查询对同一时间桶内 tokens 相同的用户不保证次序，只比对排序键。
			require.Equal(t, []any{w[i].Date, w[i].Tokens}, []any{g[i].Date, g[i].Tokens}, name)
		}
	}
	for _, pair := range [][2]*UserSpendingRankingResponse{{want.ranking, got.ranking}, {want.rankingTop, got.rankingTop}} {
		w, g := pair[0], pair[1]
		require.Equal(t, w.TotalRequests, g.TotalRequests)
		require.Equal(t, w.TotalTokens, g.TotalTokens)
		require.InDelta(t, w.TotalActualCost, g.TotalActualCost, userRollupFloatDelta)
		require.Len(t, g.Ranking, len(w.Ranking))
		for i := range w.Ranking {
			a, b := w.Ranking[i], g.Ranking[i]
			require.Equal(t, []any{a.UserID, a.Email, a.Username, a.Requests, a.Tokens}, []any{b.UserID, b.Email, b.Username, b.Requests, b.Tokens})
			require.InDelta(t, a.ActualCost, b.ActualCost, userRollupFloatDelta)
		}
	}
}

func adminReadDelta(before, after map[string]service.UsageRollupReadCounters, kind string) service.UsageRollupReadCounters {
	b, a := before[kind], after[kind]
	return service.UsageRollupReadCounters{Rollup: a.Rollup - b.Rollup, Mixed: a.Mixed - b.Mixed, Raw: a.Raw - b.Raw, Fallback: a.Fallback - b.Fallback}
}

// rollupScriptQuery 取出脚本中 query:begin/end 之间的查询，替换 psql 变量。
func rollupScriptQuery(t *testing.T, name string, start, end time.Time) string {
	t.Helper()
	body, err := os.ReadFile("../../../deploy/sql/" + name)
	require.NoError(t, err)
	_, rest, ok := strings.Cut(string(body), "-- query:begin")
	require.True(t, ok)
	query, _, ok := strings.Cut(rest, "-- query:end")
	require.True(t, ok)
	query = strings.ReplaceAll(query, ":'start'", "'"+start.UTC().Format(time.RFC3339)+"'")
	return strings.ReplaceAll(query, ":'end'", "'"+end.UTC().Format(time.RFC3339)+"'")
}

func runVerifyScript(t *testing.T, start, end time.Time) (status, reason string, diff int64) {
	t.Helper()
	var total int64
	var rawReq, rollReq, rawCost, rollCost, retained, published any
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), rollupScriptQuery(t, "verify_user_usage_rollup.sql", start, end)).
		Scan(&status, &reason, &diff, &total, &rawReq, &rollReq, &rawCost, &rollCost, &retained, &published))
	return status, reason, diff
}

func runCompareScript(t *testing.T, start, end time.Time) map[string]int64 {
	t.Helper()
	rows, err := integrationDB.QueryContext(context.Background(), rollupScriptQuery(t, "compare_admin_usage_rollup.sql", start, end))
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var oldRows, newRows, diff int64
		require.NoError(t, rows.Scan(&name, &oldRows, &newRows, &diff))
		require.Positive(t, oldRows, name)
		out[name] = diff
	}
	require.NoError(t, rows.Err())
	return out
}

func TestAdminUsageRollupMatchesRawQueries(t *testing.T) {
	ctx := context.Background()
	resetUserRollupState(t)
	setAdminRollupReadEnabled(t, false)
	setUserRollupReadEnabled(t, false)
	defer setAdminRollupReadEnabled(t, false)
	now := time.Now().UTC()
	fixtures := []*userRollupFixture{newUserRollupFixture(t), newUserRollupFixture(t), newUserRollupFixture(t)}
	// 本包的集成测试共用一个库，清掉已提交的数据以免影响其他用例的全站计数。
	t.Cleanup(func() {
		for _, fx := range fixtures {
			_, err := integrationDB.ExecContext(ctx, `DELETE FROM usage_logs WHERE user_id = $1`, fx.userID)
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(ctx, `DELETE FROM api_keys WHERE user_id = $1`, fx.userID)
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, fx.userID)
			require.NoError(t, err)
			for _, id := range fx.accounts {
				_, err = integrationDB.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, id)
				require.NoError(t, err)
			}
			for _, id := range fx.groups {
				_, err = integrationDB.ExecContext(ctx, `DELETE FROM groups WHERE id = $1`, id)
				require.NoError(t, err)
			}
		}
		resetUserRollupState(t)
	})
	for i, fx := range fixtures {
		seedUserRollup(t, fx, now, 150*(i+1))
	}
	// 软删除用户仍应显示邮箱（usage_logs.user_id 有外键，不会出现用户行缺失）。
	_, err := integrationDB.ExecContext(ctx, `UPDATE users SET deleted_at = NOW() WHERE id = $1`, fixtures[0].userID)
	require.NoError(t, err)

	syncUserRollup(t, now)
	published, retained, _ := userRollupState(t)
	repo := newUsageLogRepositoryWithSQL(testEntClient(t), integrationDB)

	kinds := []string{"models", "groups", "users_trend", "users_ranking"}
	check := func(t *testing.T, start, end time.Time, expect func(service.UsageRollupReadCounters) bool) {
		t.Helper()
		setAdminRollupReadEnabled(t, false)
		want := readAdminStats(t, repo, start, end)
		require.NotEmpty(t, want.models)
		setAdminRollupReadEnabled(t, true)
		before := adminRollupReads.snapshot()
		got := readAdminStats(t, repo, start, end)
		after := adminRollupReads.snapshot()
		assertAdminStatsEqual(t, want, got)
		for _, kind := range kinds {
			delta := adminReadDelta(before, after, kind)
			require.Zero(t, delta.Fallback, kind)
			require.True(t, expect(delta), "%s: %+v", kind, delta)
		}
	}
	onlyRollup := func(c service.UsageRollupReadCounters) bool { return c.Rollup > 0 && c.Mixed == 0 && c.Raw == 0 }
	onlyMixed := func(c service.UsageRollupReadCounters) bool { return c.Mixed > 0 && c.Rollup == 0 && c.Raw == 0 }
	onlyRaw := func(c service.UsageRollupReadCounters) bool { return c.Raw > 0 && c.Rollup == 0 && c.Mixed == 0 }

	dayStart := timezone.StartOfDay(now.AddDate(0, 0, -8))
	dayEnd := timezone.StartOfDay(now.AddDate(0, 0, 1))

	t.Run("published range reads rollup only", func(t *testing.T) { check(t, published.Add(-96*time.Hour), published, onlyRollup) })
	t.Run("page range mixes the live tail", func(t *testing.T) { check(t, dayStart, dayEnd, onlyMixed) })
	t.Run("unaligned edges", func(t *testing.T) {
		check(t, published.Add(-96*time.Hour).Add(17*time.Minute), published.Add(-5*time.Hour).Add(-23*time.Minute), onlyMixed)
	})
	t.Run("range before retained and after published", func(t *testing.T) {
		check(t, retained.Add(-24*time.Hour), now.Add(time.Hour), onlyMixed)
	})
	t.Run("range after watermark is raw", func(t *testing.T) { check(t, published, now.Add(time.Hour), onlyRaw) })

	t.Run("partially caught up", func(t *testing.T) {
		_, err := integrationDB.ExecContext(ctx, `UPDATE usage_user_rollup_state SET published_until = $1 WHERE id = 1`, published.Add(-72*time.Hour))
		require.NoError(t, err)
		defer func() {
			_, err := integrationDB.ExecContext(ctx, `UPDATE usage_user_rollup_state SET published_until = $1 WHERE id = 1`, published)
			require.NoError(t, err)
		}()
		check(t, dayStart, dayEnd, onlyMixed)
	})

	t.Run("reads the rollup table, and raw rows again once dirty", func(t *testing.T) {
		start, end := published.Add(-96*time.Hour), published
		setAdminRollupReadEnabled(t, false)
		want := readAdminStats(t, repo, start, end)
		setAdminRollupReadEnabled(t, true)
		var bucket time.Time
		require.NoError(t, integrationDB.QueryRowContext(ctx, `
			UPDATE usage_user_hourly_rollups SET requests = requests + 1000000, actual_cost = actual_cost + 1000000
			WHERE ctid = (SELECT ctid FROM usage_user_hourly_rollups WHERE bucket_start >= $1 AND bucket_start < $2 AND user_id = $3 LIMIT 1)
			RETURNING bucket_start`, start, end, fixtures[1].userID).Scan(&bucket))
		tampered := readAdminStats(t, repo, start, end)
		sumModels := func(r adminRollupResults) (n int64) {
			for _, m := range r.models {
				n += m.Requests
			}
			return n
		}
		sumGroups := func(r adminRollupResults) (n int64) {
			for _, g := range r.groups {
				n += g.Requests
			}
			return n
		}
		sumTrend := func(r adminRollupResults) (n int64) {
			for _, p := range r.trends["hour/tokens/50"] {
				n += p.Requests
			}
			return n
		}
		require.Equal(t, sumModels(want)+1000000, sumModels(tampered))
		require.Equal(t, sumGroups(want)+1000000, sumGroups(tampered))
		require.Equal(t, sumTrend(want)+1000000, sumTrend(tampered))
		require.Equal(t, want.ranking.TotalRequests+1000000, tampered.ranking.TotalRequests)
		require.Equal(t, fixtures[1].userID, tampered.rankingTop.Ranking[0].UserID)

		status, _, diff := runVerifyScript(t, start, end)
		require.Equal(t, "diff", status)
		require.Equal(t, int64(1), diff)
		for name, n := range runCompareScript(t, start, end) {
			require.Positive(t, n, name)
		}

		_, err := integrationDB.ExecContext(ctx, `INSERT INTO usage_user_rollup_dirty_hours (bucket_start) VALUES ($1) ON CONFLICT DO NOTHING`, bucket)
		require.NoError(t, err)
		check(t, start, end, onlyMixed)
		status, reason, _ := runVerifyScript(t, start, end)
		require.Equal(t, "not_checkable", status)
		require.Contains(t, reason, "脏小时")

		syncUserRollup(t, now)
		check(t, start, end, onlyRollup)
		status, _, diff = runVerifyScript(t, start, end)
		require.Equal(t, "ok", status)
		require.Zero(t, diff)
		for name, n := range runCompareScript(t, start, end) {
			require.Zero(t, n, name)
		}
	})

	t.Run("verify script refuses unpublished ranges", func(t *testing.T) {
		status, _, _ := runVerifyScript(t, published.Add(-time.Hour), published.Add(time.Hour))
		require.Equal(t, "not_checkable", status)
		status, _, _ = runVerifyScript(t, retained.Add(-time.Hour), published)
		require.Equal(t, "not_checkable", status)
		status, _, _ = runVerifyScript(t, published.Add(-90*time.Minute), published)
		require.Equal(t, "not_checkable", status)
	})

	t.Run("every hour dirty", func(t *testing.T) {
		_, err := integrationDB.ExecContext(ctx, `
			INSERT INTO usage_user_rollup_dirty_hours (bucket_start)
			SELECT generate_series($1::timestamptz, $2::timestamptz - INTERVAL '1 hour', INTERVAL '1 hour') ON CONFLICT DO NOTHING`, retained, published)
		require.NoError(t, err)
		check(t, dayStart, dayEnd, onlyMixed)
		syncUserRollup(t, now)
	})

	t.Run("filters and other model sources stay on raw", func(t *testing.T) {
		setAdminRollupReadEnabled(t, true)
		before := adminRollupReads.snapshot()
		_, err := repo.GetModelStatsWithFiltersBySource(ctx, dayStart, dayEnd, 0, 0, fixtures[0].accounts[0], 0, nil, nil, nil, usagestats.ModelSourceRequested)
		require.NoError(t, err)
		_, err = repo.GetModelStatsWithFiltersBySource(ctx, dayStart, dayEnd, 0, 0, 0, 0, nil, nil, nil, usagestats.ModelSourceUpstream)
		require.NoError(t, err)
		_, err = repo.GetGroupStatsWithFilters(ctx, dayStart, dayEnd, 0, 0, 0, fixtures[0].groups[0], nil, nil, nil)
		require.NoError(t, err)
		require.Equal(t, before, adminRollupReads.snapshot())
	})

	t.Run("switches are independent and fall back", func(t *testing.T) {
		setAdminRollupReadEnabled(t, false)
		setUserRollupReadEnabled(t, true)
		defer setUserRollupReadEnabled(t, false)
		before := adminRollupReads.snapshot()
		_, ok, err := repo.tryAdminRollupSpendingRanking(ctx, dayStart, dayEnd, 5)
		require.NoError(t, err)
		require.False(t, ok)
		after := adminRollupReads.snapshot()
		require.Equal(t, int64(1), adminReadDelta(before, after, "users_ranking").Fallback)
		require.Equal(t, userRollupReasonDisabled, after["users_ranking"].LastFallbackReason)

		setAdminRollupReadEnabled(t, true)
		setUserRollupReadEnabled(t, false)
		_, ok, err = repo.tryUserRollupModelStats(ctx, dayStart, dayEnd, userRollupOwner{userID: fixtures[1].userID})
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("future watermark is not caught up", func(t *testing.T) {
		agg := newDashboardAggregationRepositoryWithSQL(integrationDB)
		status, err := agg.GetUserUsageRollupStatus(ctx, now)
		require.NoError(t, err)
		require.True(t, status.CaughtUp)
		require.True(t, status.AdminReadEnabled)
		require.Len(t, status.AdminReads, 4)
		_, err = integrationDB.ExecContext(ctx, `UPDATE usage_user_rollup_state SET published_until = NOW() + INTERVAL '2 hours' WHERE id = 1`)
		require.NoError(t, err)
		status, err = agg.GetUserUsageRollupStatus(ctx, now)
		require.NoError(t, err)
		require.False(t, status.CaughtUp)
		_, ok, err := repo.tryAdminRollupSpendingRanking(ctx, dayStart, dayEnd, 5)
		require.NoError(t, err)
		require.False(t, ok)
		_, err = integrationDB.ExecContext(ctx, `UPDATE usage_user_rollup_state SET published_until = $1 WHERE id = 1`, published)
		require.NoError(t, err)
	})

	t.Run("disable and rebuild scripts", func(t *testing.T) {
		run := func(name string) {
			body, err := os.ReadFile("../../../deploy/sql/" + name)
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(ctx, string(body))
			require.NoError(t, err)
		}
		setAdminRollupReadEnabled(t, true)
		run("user_usage_rollup_triggers_disable.sql")
		_, ok, err := repo.tryAdminRollupSpendingRanking(ctx, dayStart, dayEnd, 5)
		require.NoError(t, err)
		require.False(t, ok, "停用脚本应关闭读取开关")
		// 停用期间的历史变更不会记脏。
		fixtures[1].insert(t, integrationDB, fixtures[1].randomRow(now.Add(-70*time.Hour)))
		require.Zero(t, userRollupDirtyCount(t))
		run("user_usage_rollup_triggers_enable.sql")
		syncUserRollup(t, now)
		check(t, dayStart, dayEnd, onlyMixed)
		fixtures[1].insert(t, integrationDB, fixtures[1].randomRow(now.Add(-70*time.Hour)))
		require.Equal(t, int64(1), userRollupDirtyCount(t), "触发器应已恢复")
		syncUserRollup(t, now)
	})
}
