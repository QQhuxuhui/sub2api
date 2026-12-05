// 约定同 repo_integration_test.go：用例不得 t.Parallel()；本文件独占 user_id 70~79、api_key_id 7000~7999。
//
//go:build integration

package teamops_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/teamops"
	"github.com/stretchr/testify/require"
)

// newBreakdownService 关掉保留期清理：测试数据落在 2026-08，按真实时钟判越界会让提示条随运行日期漂移。
func newBreakdownService() *teamops.Service {
	return teamops.NewService(teamops.NewRepo(integrationDB), 90, false)
}

func breakdown(t *testing.T, ctx context.Context, userID int64, start, end, tz, gran string) *teamops.BreakdownDTO {
	t.Helper()
	dto, err := newBreakdownService().PeriodBreakdown(ctx, userID, start, end, tz, gran)
	require.NoError(t, err)
	return dto
}

func summaryCents(t *testing.T, ctx context.Context, userID int64, start, end, tz string) int64 {
	t.Helper()
	s, err := newBreakdownService().Summary(ctx, userID, start, end, tz)
	require.NoError(t, err)
	return int64(math.Round(s.TotalCost * 100))
}

func rowByID(t *testing.T, dto *teamops.BreakdownDTO, id int64) teamops.BreakdownRow {
	t.Helper()
	for _, r := range dto.Rows {
		if r.APIKeyID == id {
			return r
		}
	}
	t.Fatalf("row %d not found", id)
	return teamops.BreakdownRow{}
}

// 0.004 + 0.051 落在同一令牌同一周的两天：三种粒度下全表与该行都是 6 分（NUMERIC 精确求和），
// 等于 /summary 的 total_cost 取整。在 Go 里 float 逐格相加会得到 5.4999… → 5 分。
func TestPeriodBreakdown_NumericSumMatchesSummaryAcrossGranularities(t *testing.T) {
	ctx := context.Background()
	seedUser(t, ctx, 70)
	seedKey(t, ctx, 7001, 70, "亚分")
	seedLogSpec(t, ctx, logSpec{userID: 70, keyID: 7001, at: time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC), model: "m", cost: 0.004})
	seedLogSpec(t, ctx, logSpec{userID: 70, keyID: 7001, at: time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC), model: "m", cost: 0.051})

	want := summaryCents(t, ctx, 70, "2026-08-01", "2026-08-15", "UTC")
	require.Equal(t, int64(6), want)
	for _, gran := range []string{"day", "week", "month"} {
		dto := breakdown(t, ctx, 70, "2026-08-01", "2026-08-15", "UTC", gran)
		require.Equal(t, want, dto.GrandTotal.CostCents, gran)
		require.Equal(t, want, rowByID(t, dto, 7001).Total.CostCents, gran)
		require.Len(t, dto.PeriodTotals, len(dto.Periods), gran)
	}
}

// 同一令牌两个模型分到 models 两项且按字典序；闲置令牌与有消费令牌同在一个响应里；
// 三项指标数值；令牌格 = 各模型之和。
func TestPeriodBreakdown_ModelsIdleKeysAndMetrics(t *testing.T) {
	ctx := context.Background()
	seedUser(t, ctx, 71)
	seedKey(t, ctx, 7101, 71, "多模型")
	seedKey(t, ctx, 7102, 71, "闲置")
	seedLogSpec(t, ctx, logSpec{userID: 71, keyID: 7101, at: time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC),
		model: "zeta", cost: 1.25, inputTokens: 10, cacheCreationTokens: 20, cacheReadTokens: 30})
	seedLogSpec(t, ctx, logSpec{userID: 71, keyID: 7101, at: time.Date(2026, 8, 10, 2, 0, 0, 0, time.UTC),
		model: "alpha", cost: 0.5, inputTokens: 1})
	seedLogSpec(t, ctx, logSpec{userID: 71, keyID: 7101, at: time.Date(2026, 8, 10, 3, 0, 0, 0, time.UTC),
		model: "alpha", cost: 0, inputTokens: 2}) // 免费请求也计入请求数

	dto := breakdown(t, ctx, 71, "2026-08-10", "2026-08-11", "UTC", "day")
	require.Len(t, dto.Rows, 2)

	r := rowByID(t, dto, 7101)
	require.Len(t, r.Models, 2)
	require.Equal(t, "alpha", r.Models[0].Model)
	require.Equal(t, "zeta", r.Models[1].Model)
	require.Equal(t, teamops.BreakdownMetrics{CostCents: 50, Requests: 2, TotalTokens: 3}, r.Models[0].Total)
	require.Equal(t, teamops.BreakdownMetrics{CostCents: 125, Requests: 1, TotalTokens: 60}, r.Models[1].Total)
	require.Equal(t, teamops.BreakdownMetrics{CostCents: 175, Requests: 3, TotalTokens: 63}, r.Cells["2026-08-10"])
	require.NotContains(t, r.Cells, "2026-08-11", "无日志的周期缺键")
	require.NotNil(t, r.MaskedKey)
	require.False(t, r.Deleted)

	idle := rowByID(t, dto, 7102)
	require.Empty(t, idle.Cells)
	require.NotNil(t, idle.Cells)
	require.Empty(t, idle.Models)
	require.NotNil(t, idle.Models)
	require.Equal(t, teamops.BreakdownMetrics{}, idle.Total)

	require.Equal(t, teamops.BreakdownMetrics{}, dto.PeriodTotals[1], "没有日志的周期合计为三个 0")
	require.Equal(t, summaryCents(t, ctx, 71, "2026-08-10", "2026-08-11", "UTC"), dto.GrandTotal.CostCents)
}

// 两个用户隔离；同名令牌各占一行；软删令牌：有免费请求的显示、只有区间外日志的不显示。
func TestPeriodBreakdown_IsolationSameNameAndSoftDeleted(t *testing.T) {
	ctx := context.Background()
	seedUser(t, ctx, 72)
	seedUser(t, ctx, 73)
	seedKey(t, ctx, 7201, 72, "同名")
	seedKey(t, ctx, 7202, 72, "同名")
	seedKey(t, ctx, 7203, 72, "删了但有免费请求")
	seedKey(t, ctx, 7204, 72, "删了只有上期")
	seedKey(t, ctx, 7301, 73, "别人的")
	seedLogSpec(t, ctx, logSpec{userID: 72, keyID: 7201, at: inPeriod, model: "m", cost: 1})
	seedLogSpec(t, ctx, logSpec{userID: 72, keyID: 7202, at: inPeriod, model: "m", cost: 2})
	seedLogSpec(t, ctx, logSpec{userID: 72, keyID: 7203, at: inPeriod, model: "m", cost: 0})
	seedLogSpec(t, ctx, logSpec{userID: 72, keyID: 7204, at: inPrevOnly, model: "m", cost: 5})
	seedLogSpec(t, ctx, logSpec{userID: 73, keyID: 7301, at: inPeriod, model: "m", cost: 99})
	softDeleteKey(t, ctx, 7203)
	softDeleteKey(t, ctx, 7204)

	dto := breakdown(t, ctx, 72, "2026-08-01", "2026-08-15", "UTC", "week")
	ids := []int64{}
	for _, r := range dto.Rows {
		ids = append(ids, r.APIKeyID)
	}
	require.Equal(t, []int64{7201, 7202, 7203}, ids)
	del := rowByID(t, dto, 7203)
	require.True(t, del.Deleted)
	require.Nil(t, del.MaskedKey)
	require.Equal(t, int64(1), del.Total.Requests)
	require.Equal(t, int64(300), dto.GrandTotal.CostCents)
	require.Equal(t, summaryCents(t, ctx, 72, "2026-08-01", "2026-08-15", "UTC"), dto.GrandTotal.CostCents)
}

// 按用户时区分桶：跨本地午夜的日志落到次日；恰落在右边界的日志不计入；
// 左边界本地零点的日志计入首日。
func TestPeriodBreakdown_TimezoneBucketsAndBoundaries(t *testing.T) {
	ctx := context.Background()
	seedUser(t, ctx, 74)
	seedKey(t, ctx, 7401, 74, "时区")
	sh, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	seedLogSpec(t, ctx, logSpec{userID: 74, keyID: 7401, at: time.Date(2026, 8, 10, 0, 0, 0, 0, sh), model: "m", cost: 1})
	seedLogSpec(t, ctx, logSpec{userID: 74, keyID: 7401, at: time.Date(2026, 8, 10, 16, 30, 0, 0, time.UTC), model: "m", cost: 2}) // 上海 08-11 00:30
	seedLogSpec(t, ctx, logSpec{userID: 74, keyID: 7401, at: time.Date(2026, 8, 12, 0, 0, 0, 0, sh).Add(-time.Second), model: "m", cost: 4})
	seedLogSpec(t, ctx, logSpec{userID: 74, keyID: 7401, at: time.Date(2026, 8, 12, 0, 0, 0, 0, sh), model: "m", cost: 8}) // 右边界，不计入

	dto := breakdown(t, ctx, 74, "2026-08-10", "2026-08-11", "Asia/Shanghai", "day")
	r := rowByID(t, dto, 7401)
	require.Equal(t, int64(100), r.Cells["2026-08-10"].CostCents)
	require.Equal(t, int64(600), r.Cells["2026-08-11"].CostCents)
	require.Equal(t, int64(700), dto.GrandTotal.CostCents)
	require.Equal(t, "Asia/Shanghai", dto.Period.Timezone)
}

// 周粒度：8-10（周一）与 8-16（周日）同一周，8-17 下一周；key 是周一。
func TestPeriodBreakdown_WeekBucketsMatchPeriodKeys(t *testing.T) {
	ctx := context.Background()
	seedUser(t, ctx, 75)
	seedKey(t, ctx, 7501, 75, "周")
	seedLogSpec(t, ctx, logSpec{userID: 75, keyID: 7501, at: time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC), model: "m", cost: 1})
	seedLogSpec(t, ctx, logSpec{userID: 75, keyID: 7501, at: time.Date(2026, 8, 16, 23, 0, 0, 0, time.UTC), model: "m", cost: 2})
	seedLogSpec(t, ctx, logSpec{userID: 75, keyID: 7501, at: time.Date(2026, 8, 17, 1, 0, 0, 0, time.UTC), model: "m", cost: 4})

	dto := breakdown(t, ctx, 75, "2026-08-12", "2026-08-18", "UTC", "week")
	require.Equal(t, []teamops.BreakdownPeriod{
		{Key: "2026-08-10", StartDate: "2026-08-12", EndDate: "2026-08-16"},
		{Key: "2026-08-17", StartDate: "2026-08-17", EndDate: "2026-08-18"},
	}, dto.Periods)
	r := rowByID(t, dto, 7501)
	require.Equal(t, int64(200), r.Cells["2026-08-10"].CostCents, "8-10 的日志在选区外")
	require.Equal(t, int64(400), r.Cells["2026-08-17"].CostCents)
}

// 精确半分边界：1.005 美元在概览里经 float64 取整为 $1.00，明细总额必须同为 100 分。
func TestPeriodBreakdown_HalfCentBoundaryMatchesSummary(t *testing.T) {
	ctx := context.Background()
	seedUser(t, ctx, 76)
	seedKey(t, ctx, 7601, 76, "半分")
	seedLogSpec(t, ctx, logSpec{userID: 76, keyID: 7601, at: inPeriod, model: "m", cost: 1.005})

	want := summaryCents(t, ctx, 76, "2026-08-01", "2026-08-15", "UTC")
	require.Equal(t, int64(100), want)
	for _, gran := range []string{"day", "week", "month"} {
		dto := breakdown(t, ctx, 76, "2026-08-01", "2026-08-15", "UTC", gran)
		require.Equal(t, want, dto.GrandTotal.CostCents, gran)
	}
}
