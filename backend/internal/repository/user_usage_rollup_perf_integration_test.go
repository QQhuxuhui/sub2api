//go:build integration

package repository

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 本地性能验收：USER_ROLLUP_PERF=1 才运行。
// 单用户约 300 万行/天 × 8 天原表 + 约 60 天的合成汇总历史；水位留约 65 分钟尾段并另加 3 个脏小时；
// 四接口（stats、trend 7 天、models 7 天、列表 100 条）并发多轮，报告 P95 与 EXPLAIN。
func TestUserUsageRollupPerf(t *testing.T) {
	if os.Getenv("USER_ROLLUP_PERF") != "1" {
		t.Skip("设置 USER_ROLLUP_PERF=1 运行性能验收")
	}
	ctx := context.Background()
	resetUserRollupState(t)
	defer setUserRollupReadEnabled(t, false)

	client := testEntClient(t)
	suffix := time.Now().UnixNano()
	user := mustCreateUser(t, client, &service.User{Email: fmt.Sprintf("perf-%d@example.com", suffix)})
	keys := make([]int64, 0, 5)
	for i := 0; i < 5; i++ {
		k := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: fmt.Sprintf("sk-perf-%d-%d", suffix, i)})
		keys = append(keys, k.ID)
	}
	groups := make([]int64, 0, 3)
	for i, p := range []string{service.PlatformAnthropic, service.PlatformOpenAI, service.PlatformGemini} {
		g := mustCreateGroup(t, client, &service.Group{Name: fmt.Sprintf("perf-g-%d-%d", suffix, i), Platform: p})
		groups = append(groups, g.ID)
	}
	accounts := make([]int64, 0, 10)
	for i := 0; i < 10; i++ {
		a := mustCreateAccount(t, client, &service.Account{Name: fmt.Sprintf("perf-a-%d-%d", suffix, i)})
		accounts = append(accounts, a.ID)
	}
	arr := func(ids []int64) string {
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = fmt.Sprint(id)
		}
		return "ARRAY[" + strings.Join(parts, ",") + "]::bigint[]"
	}

	now := time.Now().UTC()
	rawStart := userUsageRollupHour(now.Add(-8 * 24 * time.Hour))
	historyStart := rawStart.Add(-60 * 24 * time.Hour)
	const perDay = 3_000_000
	perSecond := float64(perDay) / 86400

	// 原表：按小时分批插入（每批约 12.5 万行，一条语句）。
	insertStart := time.Now()
	for h := rawStart; h.Before(now); h = h.Add(time.Hour) {
		end := h.Add(time.Hour)
		if end.After(now) {
			end = now
		}
		n := int(end.Sub(h).Seconds() * perSecond)
		if n <= 0 {
			continue
		}
		_, err := integrationDB.ExecContext(ctx, fmt.Sprintf(`
			INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, request_id, model, requested_model,
				input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, duration_ms, created_at)
			SELECT $1,
				(%[1]s)[1 + (i %% 5)],
				(%[2]s)[1 + ((i / 7) %% 10)],
				CASE WHEN i %% 11 = 0 THEN NULL ELSE (%[3]s)[1 + ((i / 3) %% 3)] END,
				'perf-' || $2::text || '-' || i,
				'm-' || ((i / 13) %% 6),
				NULL,
				(i %% 5000), (i %% 1500), (i %% 200), (i %% 9000),
				(i %% 1000) / 100000.0, CASE WHEN i %% 9 = 0 THEN 0 ELSE (i %% 1000) / 150000.0 END,
				(i %% 30000),
				$3::timestamptz + ((i - $4) * $5::double precision) * INTERVAL '1 millisecond'
			FROM generate_series($4::bigint, $4::bigint + $6::bigint - 1) AS i`,
			arr(keys), arr(accounts), arr(groups)),
			user.ID, h.Unix(), h, h.Unix()*1_000_000, end.Sub(h).Seconds()*1000/float64(n), n)
		require.NoError(t, err)
	}
	t.Logf("原表插入耗时 %s", time.Since(insertStart))
	_, err := integrationDB.ExecContext(ctx, `ANALYZE usage_logs`)
	require.NoError(t, err)

	// 合成 60 天汇总历史（这些小时在原表里没有数据，只用于放大汇总读取量）。
	_, err = integrationDB.ExecContext(ctx, fmt.Sprintf(`
		INSERT INTO usage_user_hourly_rollups (bucket_start, user_id, api_key_id, group_id, account_id, model,
			requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, account_cost,
			duration_ms_sum, duration_count, success_requests, success_tokens, success_actual_cost)
		SELECT h, $1, (%[1]s)[1 + (c %% 5)], (%[3]s)[1 + ((c / 5) %% 3)], (%[2]s)[1 + ((c / 15) %% 10)], 'm-' || (c / 150),
			400, 1000000, 300000, 40000, 2000000, 2.5, 1.7, 2.5, 6000000, 400, 360, 3000000, 1.7
		FROM generate_series($2::timestamptz, $3::timestamptz - INTERVAL '1 hour', INTERVAL '1 hour') AS h,
			generate_series(0, 299) AS c`, arr(keys), arr(accounts), arr(groups)),
		user.ID, historyStart, rawStart)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `
		UPDATE usage_user_rollup_state SET retained_from = $1, published_until = $2, building_until = NULL WHERE id = 1`,
		historyStart, rawStart)
	require.NoError(t, err)

	// 构建 8 天原表，记录单块耗时。
	buildStart := time.Now()
	syncUserRollup(t, now)
	t.Logf("构建 8 天（约 %d 行）耗时 %s，当前分块 %d 小时", 8*perDay, time.Since(buildStart), userUsageRollupChunkHours.Load())
	var rollupRows, userRawRows int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_user_hourly_rollups WHERE user_id = $1 AND bucket_start >= $2`, user.ID, rawStart).Scan(&rollupRows))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_logs WHERE user_id = $1`, user.ID).Scan(&userRawRows))
	t.Logf("压缩率：原表 %d 行 → 汇总 %d 行（%.0f:1）", userRawRows, rollupRows, float64(userRawRows)/float64(rollupRows))

	// 约 65 分钟尾段 + 3 个脏小时。
	tailP := userUsageRollupHour(now.Add(-65 * time.Minute))
	_, err = integrationDB.ExecContext(ctx, `UPDATE usage_user_rollup_state SET published_until = $1 WHERE id = 1`, tailP)
	require.NoError(t, err)
	repoAgg := newDashboardAggregationRepositoryWithSQL(integrationDB)
	for _, back := range []time.Duration{5, 30, 100} {
		h := tailP.Add(-back * time.Hour)
		_, err := repoAgg.MarkUserUsageRollupsDirty(ctx, h, h.Add(time.Hour))
		require.NoError(t, err)
	}
	setUserRollupReadEnabled(t, true)

	repo := newUsageLogRepositoryWithSQL(client, integrationDB)
	trendStart := timezone.StartOfDay(now.AddDate(0, 0, -6))
	trendEnd := timezone.StartOfDay(now.AddDate(0, 0, 1))
	listFilters := UsageLogFilters{UserID: user.ID, ModelFilterSource: usagestats.ModelSourceRequested, StartTime: &trendStart, EndTime: &trendEnd}
	params := pagination.PaginationParams{Page: 1, PageSize: 100, SortBy: "created_at", SortOrder: "desc"}

	calls := map[string]func() error{
		"stats": func() error {
			_, ok, err := repo.tryUserRollupDashboardStats(ctx, user.ID)
			if err == nil && !ok {
				err = fmt.Errorf("stats 未命中汇总")
			}
			return err
		},
		"trend": func() error {
			_, ok, err := repo.tryUserRollupTrend(ctx, trendStart, trendEnd, "day", userRollupOwner{userID: user.ID})
			if err == nil && !ok {
				err = fmt.Errorf("trend 未命中汇总")
			}
			return err
		},
		"models": func() error {
			_, ok, err := repo.tryUserRollupModelStats(ctx, trendStart, trendEnd, userRollupOwner{userID: user.ID})
			if err == nil && !ok {
				err = fmt.Errorf("models 未命中汇总")
			}
			return err
		},
		"list": func() error {
			_, _, err := repo.ListWithFilters(ctx, params, listFilters)
			return err
		},
	}
	latencies := map[string][]time.Duration{}
	var mu sync.Mutex
	const rounds = 8
	for round := 0; round < rounds; round++ {
		var wg sync.WaitGroup
		for name, fn := range calls {
			wg.Add(1)
			go func(name string, fn func() error) {
				defer wg.Done()
				start := time.Now()
				err := fn()
				d := time.Since(start)
				require.NoError(t, err, name)
				mu.Lock()
				latencies[name] = append(latencies[name], d)
				mu.Unlock()
			}(name, fn)
		}
		wg.Wait()
	}
	for name, ds := range latencies {
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		p95 := ds[int(float64(len(ds)-1)*0.95)]
		t.Logf("汇总路径 %-6s min=%s p50=%s p95=%s max=%s", name, ds[0], ds[len(ds)/2], p95, ds[len(ds)-1])
		require.Less(t, p95, 2*time.Second, "%s P95 超过 2s", name)
	}

	// 对照：原查询（开关关闭）单次耗时。
	setUserRollupReadEnabled(t, false)
	for name, fn := range map[string]func() error{
		"stats": func() error { _, err := repo.GetUserDashboardStats(ctx, user.ID); return err },
		"trend": func() error {
			_, err := repo.GetUsageTrendWithFilters(ctx, trendStart, trendEnd, "day", user.ID, 0, 0, 0, "", nil, nil, nil)
			return err
		},
		"models": func() error {
			_, err := repo.GetModelStatsWithFiltersBySource(ctx, trendStart, trendEnd, user.ID, 0, 0, 0, nil, nil, nil, usagestats.ModelSourceRequested)
			return err
		},
		"list": func() error { _, _, err := repo.ListWithFilters(ctx, params, listFilters); return err },
	} {
		start := time.Now()
		require.NoError(t, fn())
		t.Logf("原查询   %-6s %s", name, time.Since(start))
	}

	// 汇总路径下累计 stats 的执行计划。
	setUserRollupReadEnabled(t, true)
	_, _ = repo.withUserRollupRead(ctx, "explain", func(s *userRollupSnapshot) error {
		q := &userRollupSQL{}
		src := q.source(userRollupOwner{userID: user.ID}, s.split(nil, nil, false))
		rows, err := s.tx.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS) SELECT COALESCE(SUM(s.requests),0) FROM "+src+" s", q.args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		var b strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			b.WriteString(line + "\n")
		}
		t.Logf("累计 stats EXPLAIN:\n%s", b.String())
		return rows.Err()
	})
}
