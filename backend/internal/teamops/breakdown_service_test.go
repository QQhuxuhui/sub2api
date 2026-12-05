//go:build unit

package teamops

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// usd 把美元十进制文本转成 1e-10 单位，测试里一律从文本出发，不经 float。
func usd(t *testing.T, s string) int64 {
	t.Helper()
	v, err := parseCostUnits(s)
	require.NoError(t, err)
	return v
}

func TestParseCostUnits(t *testing.T) {
	t.Parallel()
	cases := map[string]int64{
		"":               0,
		"0":              0,
		"0.0040000000":   40_000_000,
		"0.004":          40_000_000,
		"-1.5":           -15_000_000_000,
		"12":             120_000_000_000,
		".5":             5_000_000_000,
		"0.000000000100": 1,
		"+3.0000000001":  30_000_000_001,
	}
	for in, want := range cases {
		got, err := parseCostUnits(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, bad := range []string{"abc", "1.2.3", "0.00000000001", "-", "1e5", "99999999999999999999"} {
		_, err := parseCostUnits(bad)
		require.Error(t, err, bad)
	}
}

func TestRoundUnitsToCents_HalfAwayFromZero(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{
		"0.005": 1, "0.0049999999": 0, "-0.005": -1, "-0.0049999999": 0,
		"0.015": 2, "1.234": 123, "-1.235": -124, "0": 0,
	} {
		require.Equal(t, want, roundUnitsToCents(usd(t, in)), in)
		// 与 /summary 的 math.Round(x*100) 同一规则（这些值在 float 下没有表示误差问题）。
		f := float64(usd(t, in)) / 1e10
		require.Equal(t, int64(math.Round(f*100)), want, in)
	}
}

// 1.005 美元：概览 roundCents(1.005) = 1.00（float64 下 ×100 是 100.4999…），明细总额必须同为 100 分。
func TestSummaryTargetCentsMatchesSummaryRounding(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"1.0050000000", "0.0150000000", "2.675", "-1.005", "0.055", "0", "123.4550000000"} {
		got, err := summaryTargetCents(s)
		require.NoError(t, err, s)
		f, _ := strconv.ParseFloat(s, 64)
		require.Equal(t, int64(math.Round(roundCents(f)*100)), got, s)
	}
	got, _ := summaryTargetCents("1.0050000000")
	require.Equal(t, int64(100), got)
	_, err := summaryTargetCents("abc")
	require.Error(t, err)
}

func TestBuildBreakdown_HalfCentBoundaryFollowsSummary(t *testing.T) {
	t.Parallel()
	dto, err := buildBreakdown(dayPeriods("2026-11-01"), rawRows(t, nil,
		rawCell{key: 1, model: "m", bucket: "2026-11-01", cost: "1.005"}))
	require.NoError(t, err)
	assertBalanced(t, dto, 100)
}

func TestAllocateCents(t *testing.T) {
	t.Parallel()

	require.Empty(t, allocateCents(0, nil))

	// 余数相同按下标：0.004 与 0.014，目标 2 分，多出的 1 分落到第一项。
	require.Equal(t, []int64{1, 1}, allocateCents(2, []int64{usd(t, "0.004"), usd(t, "0.014")}))

	// 三项各 0.005，总 0.015 → 2 分；各自取整 1 分共 3 分，扣 1 分落在第一项。
	require.Equal(t, []int64{0, 1, 1}, allocateCents(2,
		[]int64{usd(t, "0.005"), usd(t, "0.005"), usd(t, "0.005")}))

	// 补钱给余数最大的项，而不是下标靠前的项。
	require.Equal(t, []int64{0, 1, 1}, allocateCents(2,
		[]int64{usd(t, "0.003"), usd(t, "0.004"), usd(t, "0.011")}))

	// 负数：-0.006 → -1（余数 +0.4），0.002 → 0（余数 0.2）；总 -0.004 → 0 分，diff=+1 给余数大的第一项。
	require.Equal(t, []int64{0, 0}, allocateCents(0, []int64{usd(t, "-0.006"), usd(t, "0.002")}))

	// |diff| 超过项数时恒等式仍成立。
	got := allocateCents(7, []int64{usd(t, "0.01"), usd(t, "0.01")})
	require.Equal(t, int64(7), got[0]+got[1])
}

// raw 构造一行有日志的原料。
type rawCell struct {
	key     int64
	model   string
	bucket  string
	cost    string
	req     int64
	tokens  int64
	deleted bool
}

// rawRows 按 SQL 的形状补齐 key_cost / model_cost / grand_cost（用整数单位求和再转回文本）。
func rawRows(t *testing.T, idle []int64, cells ...rawCell) []BreakdownRawRow {
	t.Helper()
	keyCost := map[int64]int64{}
	modelCost := map[[2]any]int64{}
	var grand int64
	for _, c := range cells {
		v := usd(t, c.cost)
		keyCost[c.key] += v
		modelCost[[2]any{c.key, c.model}] += v
		grand += v
	}
	txt := func(v int64) string {
		sign := ""
		if v < 0 {
			sign, v = "-", -v
		}
		return sign + itoa(v/10_000_000_000) + "." + pad10(v%10_000_000_000)
	}
	var out []BreakdownRawRow
	for _, c := range cells {
		out = append(out, BreakdownRawRow{
			KeyID: c.key, Name: "k" + itoa(c.key), Key: "sk-0123456789abcdef" + itoa(c.key), Deleted: c.deleted,
			HasLog: true, Model: c.model, Bucket: c.bucket, Cost: c.cost, Requests: c.req, TotalTokens: c.tokens,
			KeyCost: txt(keyCost[c.key]), ModelCost: txt(modelCost[[2]any{c.key, c.model}]), GrandCost: txt(grand),
		})
	}
	for _, id := range idle {
		out = append(out, BreakdownRawRow{KeyID: id, Name: "k" + itoa(id), Key: "sk-idle-0123456789" + itoa(id)})
	}
	return out
}

func itoa(v int64) string  { return strconv.FormatInt(v, 10) }
func pad10(v int64) string { return fmt.Sprintf("%010d", v) }

func dayPeriods(keys ...string) []BreakdownPeriod {
	out := make([]BreakdownPeriod, len(keys))
	for i, k := range keys {
		out[i] = BreakdownPeriod{Key: k, StartDate: k, EndDate: k}
	}
	return out
}

// assertBalanced 检查横竖加平：格子横向和 = 行合计，纵向和 = 列合计，全表和 = target，
// 令牌格 = Σ 模型同周期格。
func assertBalanced(t *testing.T, dto *BreakdownDTO, targetCents int64) {
	t.Helper()
	require.Len(t, dto.PeriodTotals, len(dto.Periods))
	col := make([]BreakdownMetrics, len(dto.Periods))
	var grand BreakdownMetrics
	for _, r := range dto.Rows {
		var rowSum BreakdownMetrics
		for i, p := range dto.Periods {
			c := r.Cells[p.Key]
			rowSum.add(c)
			col[i].add(c)
			var fromModels BreakdownMetrics
			for _, m := range r.Models {
				fromModels.add(m.Cells[p.Key])
			}
			require.Equal(t, c, fromModels, "令牌 %d 周期 %s 的格子须等于各模型之和", r.APIKeyID, p.Key)
		}
		require.Equal(t, r.Total, rowSum, "令牌 %d 行合计", r.APIKeyID)
		var modelTotals BreakdownMetrics
		for _, m := range r.Models {
			var ms BreakdownMetrics
			for _, c := range m.Cells {
				ms.add(c)
			}
			require.Equal(t, m.Total, ms)
			modelTotals.add(m.Total)
		}
		require.Equal(t, r.Total, modelTotals)
		grand.add(r.Total)
	}
	require.Equal(t, col, dto.PeriodTotals)
	require.Equal(t, grand, dto.GrandTotal)
	require.Equal(t, targetCents, dto.GrandTotal.CostCents)
}

// spec §4.4 的例子：10 把令牌每把第一天 0.004、第二天 0.006。
// 每行 1 分，分配给出 0 分 / 1 分；第一天列合计 0 分（单查当天是 4 分）——这是接受的语义。
func TestBuildBreakdown_TenKeysColumnTotalSemantics(t *testing.T) {
	t.Parallel()
	var cells []rawCell
	for k := int64(1); k <= 10; k++ {
		cells = append(cells,
			rawCell{key: k, model: "m", bucket: "2026-11-01", cost: "0.004", req: 1},
			rawCell{key: k, model: "m", bucket: "2026-11-02", cost: "0.006", req: 1})
	}
	dto, err := buildBreakdown(dayPeriods("2026-11-01", "2026-11-02"), rawRows(t, nil, cells...))
	require.NoError(t, err)
	assertBalanced(t, dto, 10)
	for _, r := range dto.Rows {
		require.Equal(t, int64(1), r.Total.CostCents)
		require.Equal(t, int64(0), r.Cells["2026-11-01"].CostCents)
		require.Equal(t, int64(1), r.Cells["2026-11-02"].CostCents)
	}
	require.Equal(t, int64(0), dto.PeriodTotals[0].CostCents)
	require.Equal(t, int64(10), dto.PeriodTotals[1].CostCents)
	require.Equal(t, int64(10), dto.PeriodTotals[0].Requests)
}

// 第一级也会动单行：三把令牌各 0.005，总 2 分，下标最小那把为 0。
func TestBuildBreakdown_FirstLevelAdjustsRow(t *testing.T) {
	t.Parallel()
	dto, err := buildBreakdown(dayPeriods("2026-11-01"), rawRows(t, nil,
		rawCell{key: 3, model: "m", bucket: "2026-11-01", cost: "0.005"},
		rawCell{key: 1, model: "m", bucket: "2026-11-01", cost: "0.005"},
		rawCell{key: 2, model: "m", bucket: "2026-11-01", cost: "0.005"}))
	require.NoError(t, err)
	assertBalanced(t, dto, 2)
	require.Equal(t, []int64{1, 2, 3}, []int64{dto.Rows[0].APIKeyID, dto.Rows[1].APIKeyID, dto.Rows[2].APIKeyID})
	require.Equal(t, []int64{0, 1, 1},
		[]int64{dto.Rows[0].Total.CostCents, dto.Rows[1].Total.CostCents, dto.Rows[2].Total.CostCents})
}

// 0.004 与 0.014 两把令牌：余数相同，多出的 1 分按下标落到第一把。
func TestBuildBreakdown_EqualRemainderGoesToFirstKey(t *testing.T) {
	t.Parallel()
	dto, err := buildBreakdown(dayPeriods("2026-11-01"), rawRows(t, nil,
		rawCell{key: 7, model: "m", bucket: "2026-11-01", cost: "0.004"},
		rawCell{key: 9, model: "m", bucket: "2026-11-01", cost: "0.014"}))
	require.NoError(t, err)
	assertBalanced(t, dto, 2)
	require.Equal(t, int64(1), dto.Rows[0].Total.CostCents)
	require.Equal(t, int64(1), dto.Rows[1].Total.CostCents)
}

// 同一令牌多模型：models 按字典序，令牌格 = Σ 模型格，模型维度全表和 = 目标。
func TestBuildBreakdown_MultiModelThreeLevel(t *testing.T) {
	t.Parallel()
	periods := dayPeriods("2026-11-01", "2026-11-02", "2026-11-03")
	dto, err := buildBreakdown(periods, rawRows(t, []int64{5},
		rawCell{key: 1, model: "sonnet", bucket: "2026-11-01", cost: "0.004", req: 2, tokens: 100},
		rawCell{key: 1, model: "sonnet", bucket: "2026-11-03", cost: "0.051", req: 1, tokens: 10},
		rawCell{key: 1, model: "gpt", bucket: "2026-11-02", cost: "1.2345", req: 3, tokens: 1000},
		rawCell{key: 1, model: "free", bucket: "2026-11-02", cost: "0", req: 4, tokens: 7},
		rawCell{key: 2, model: "gpt", bucket: "2026-11-01", cost: "0.0049", req: 1, tokens: 1},
		rawCell{key: 2, model: "gpt", bucket: "2026-11-02", cost: "0.0049", req: 1, tokens: 1},
	))
	require.NoError(t, err)
	// 总 0.004+0.051+1.2345+0.0049*2 = 1.2993 → 130 分
	assertBalanced(t, dto, 130)

	require.Len(t, dto.Rows, 3)
	k1 := dto.Rows[0]
	require.Equal(t, []string{"free", "gpt", "sonnet"}, []string{k1.Models[0].Model, k1.Models[1].Model, k1.Models[2].Model})
	require.Equal(t, int64(0), k1.Models[0].Total.CostCents, "零费用模型不被分到分")
	require.Equal(t, int64(4), k1.Models[0].Total.Requests)
	require.Equal(t, int64(123), k1.Models[1].Total.CostCents)
	require.Equal(t, int64(6), k1.Models[2].Total.CostCents, "0.004+0.051=0.055 → 6 分（NUMERIC 求和，不是 float 的 5.4999…）")
	require.Equal(t, int64(10), k1.Total.Requests)
	require.Equal(t, int64(1117), k1.Total.TotalTokens)

	// 令牌 2：0.0098 → 1 分，两格各 0.0049 → 都取 0，差 1 分给下标靠前的第一格。
	k2 := dto.Rows[1]
	require.Equal(t, int64(1), k2.Total.CostCents)
	require.Equal(t, int64(1), k2.Cells["2026-11-01"].CostCents)
	require.Equal(t, int64(0), k2.Cells["2026-11-02"].CostCents)

	// 闲置令牌：cells {}、models []。
	idle := dto.Rows[2]
	require.Equal(t, int64(5), idle.APIKeyID)
	require.NotNil(t, idle.Cells)
	require.Empty(t, idle.Cells)
	require.NotNil(t, idle.Models)
	require.Empty(t, idle.Models)
	require.NotNil(t, idle.MaskedKey)

	// 模型维度（前端按模型汇总）的全表合计也等于目标。
	byModel := map[string]int64{}
	for _, r := range dto.Rows {
		for _, m := range r.Models {
			byModel[m.Model] += m.Total.CostCents
		}
	}
	require.Equal(t, int64(130), byModel["free"]+byModel["gpt"]+byModel["sonnet"])
}

func TestBuildBreakdown_NegativeCostsBalance(t *testing.T) {
	t.Parallel()
	dto, err := buildBreakdown(dayPeriods("2026-11-01", "2026-11-02"), rawRows(t, nil,
		rawCell{key: 1, model: "m", bucket: "2026-11-01", cost: "1.006"},
		rawCell{key: 1, model: "m", bucket: "2026-11-02", cost: "-0.503"},
		rawCell{key: 2, model: "m", bucket: "2026-11-02", cost: "-0.004"}))
	require.NoError(t, err)
	// 总 0.499 → 50 分
	assertBalanced(t, dto, 50)
}

func TestBuildBreakdown_SoftDeletedKeyHasNoMaskedKey(t *testing.T) {
	t.Parallel()
	dto, err := buildBreakdown(dayPeriods("2026-11-01"), rawRows(t, nil,
		rawCell{key: 1, model: "m", bucket: "2026-11-01", cost: "0", req: 1, deleted: true}))
	require.NoError(t, err)
	require.True(t, dto.Rows[0].Deleted)
	require.Nil(t, dto.Rows[0].MaskedKey)
	assertBalanced(t, dto, 0)
}

func TestBuildBreakdown_UnknownBucketIsAnError(t *testing.T) {
	t.Parallel()
	_, err := buildBreakdown(dayPeriods("2026-11-01"), rawRows(t, nil,
		rawCell{key: 1, model: "m", bucket: "2026-10-31", cost: "1"}))
	require.Error(t, err)
}

// 同一批数据三种粒度：每行合计一致。
func TestBuildBreakdown_RowTotalsIndependentOfGranularity(t *testing.T) {
	t.Parallel()
	cells := []rawCell{
		{key: 1, model: "a", bucket: "2026-11-05", cost: "0.004"},
		{key: 1, model: "a", bucket: "2026-11-10", cost: "0.051"},
		{key: 2, model: "b", bucket: "2026-11-06", cost: "0.333"},
		{key: 2, model: "a", bucket: "2026-11-12", cost: "0.335"},
	}
	weekOf := map[string]string{"2026-11-05": "2026-11-02", "2026-11-06": "2026-11-02", "2026-11-10": "2026-11-09", "2026-11-12": "2026-11-09"}
	cur := mustPeriod(t, "2026-11-05", "2026-11-15", "UTC")
	totals := map[string][]int64{}
	for _, gran := range []string{GranularityDay, GranularityWeek, GranularityMonth} {
		periods := mustBreakdownPeriods(t, cur, gran)
		var cs []rawCell
		for _, c := range cells {
			switch gran {
			case GranularityWeek:
				c.bucket = weekOf[c.bucket]
			case GranularityMonth:
				c.bucket = "2026-11-01"
			}
			cs = append(cs, c)
		}
		// 同一 (令牌, 模型, 周期) SQL 只出一行：周 / 月粒度下合并同桶。
		dto, err := buildBreakdown(periods, mergeCells(t, cs))
		require.NoError(t, err)
		assertBalanced(t, dto, 72) // 0.723 → 72 分
		for _, r := range dto.Rows {
			totals[gran] = append(totals[gran], r.Total.CostCents)
		}
	}
	require.Equal(t, totals[GranularityDay], totals[GranularityWeek])
	require.Equal(t, totals[GranularityDay], totals[GranularityMonth])
}

func mergeCells(t *testing.T, cs []rawCell) []BreakdownRawRow {
	t.Helper()
	type k struct {
		key           int64
		model, bucket string
	}
	sum := map[k]int64{}
	var order []k
	for _, c := range cs {
		kk := k{c.key, c.model, c.bucket}
		if _, ok := sum[kk]; !ok {
			order = append(order, kk)
		}
		sum[kk] += usd(t, c.cost)
	}
	var merged []rawCell
	for _, kk := range order {
		v := sum[kk]
		merged = append(merged, rawCell{key: kk.key, model: kk.model, bucket: kk.bucket,
			cost: itoa(v/10_000_000_000) + "." + pad10(v%10_000_000_000)})
	}
	return rawRows(t, nil, merged...)
}

func TestPeriodBreakdown_ServiceValidatesAndPassesGranularity(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{}
	svc := newTestService(repo, 90, fixedNow)

	_, err := svc.PeriodBreakdown(context.Background(), 7, "2026-08-01", "2026-08-15", "UTC", "year")
	require.ErrorIs(t, err, ErrInvalidGranularity)
	require.Equal(t, 0, repo.calls, "非法粒度不查库")

	dto, err := svc.PeriodBreakdown(context.Background(), 7, " 2026-08-01 ", "2026-08-15", "UTC", "")
	require.NoError(t, err)
	require.Equal(t, int64(7), repo.gotUserID)
	require.Equal(t, GranularityDay, repo.gotGran)
	require.Equal(t, "2026-08-01", repo.gotCur.StartDate)
	require.Equal(t, "day", dto.Granularity)
	require.Len(t, dto.Periods, 15)
	require.Len(t, dto.PeriodTotals, 15)
	require.NotNil(t, dto.Rows)
	require.Nil(t, dto.RetentionWarning)
	require.Equal(t, PeriodDTO{StartDate: "2026-08-01", EndDate: "2026-08-15", Timezone: "UTC"}, dto.Period)
}

func TestPeriodBreakdown_RetentionWarningMatchesSummary(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{}
	svc := newTestService(repo, 30, fixedNow)
	dto, err := svc.PeriodBreakdown(context.Background(), 1, "2026-06-01", "2026-08-15", "UTC", "month")
	require.NoError(t, err)
	sum, err := svc.Summary(context.Background(), 1, "2026-06-01", "2026-08-15", "UTC")
	require.NoError(t, err)
	require.NotNil(t, dto.RetentionWarning)
	require.Equal(t, sum.RetentionWarning, dto.RetentionWarning)
}

func TestPeriodBreakdown_RepoErrorPropagates(t *testing.T) {
	t.Parallel()
	boom := errors.New("pq: relation usage_logs")
	svc := newTestService(&fakeRepo{breakdownErr: boom}, 90, fixedNow)
	_, err := svc.PeriodBreakdown(context.Background(), 1, "", "", "", "week")
	require.ErrorIs(t, err, boom)
}

// ---- handler ----

func TestGetPeriodBreakdown_RequiresAuthenticatedSubject(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewService(nil, 90, true))
	c, w := newTestContext("/", 0)
	h.GetPeriodBreakdown(c)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

// 同一组日期输入，新端点与 /summary 回同样的状态码与文案。
func TestGetPeriodBreakdown_DateErrorsMatchSummary(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"?start_date=%202026-08-01%20&end_date=2026-08-10",
		"?start_date=2026/08/01&end_date=2026-08-10",
		"?start_date=2026-08-01&end_date=bad",
		"?start_date=2026-08-10&end_date=2026-08-01",
		"?start_date=2026-01-01&end_date=2026-08-01",
	} {
		h := NewHandler(newTestService(&fakeRepo{}, 0, fixedNow))
		c1, w1 := newTestContext("/"+q, 1)
		h.GetSummary(c1)
		c2, w2 := newTestContext("/"+q+"&granularity=week", 1)
		h.GetPeriodBreakdown(c2)
		require.Equal(t, w1.Code, w2.Code, q)
		if w1.Code != http.StatusOK {
			require.JSONEq(t, w1.Body.String(), w2.Body.String(), q)
		}
	}
}

func TestGetPeriodBreakdown_RejectsInvalidGranularity(t *testing.T) {
	t.Parallel()
	h := NewHandler(newTestService(&fakeRepo{}, 90, fixedNow))
	c, w := newTestContext("/?granularity=year", 1)
	h.GetPeriodBreakdown(c)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "统计粒度只能是 day、week 或 month")
}

func TestGetPeriodBreakdown_MapsRepoFailureToInternalError(t *testing.T) {
	t.Parallel()
	h := NewHandler(newTestService(&fakeRepo{breakdownErr: errors.New("pq: secret column")}, 90, fixedNow))
	c, w := newTestContext("/", 1)
	h.GetPeriodBreakdown(c)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.NotContains(t, w.Body.String(), "secret")
}

func TestGetPeriodBreakdown_EmptyCollectionsSerializeAsArraysAndObjects(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{breakdown: rawRows(t, []int64{3})}
	h := NewHandler(newTestService(repo, 90, fixedNow))
	c, w := newTestContext("/?start_date=2026-08-01&end_date=2026-08-02&granularity=day&timezone=UTC", 1)
	h.GetPeriodBreakdown(c)
	require.Equal(t, http.StatusOK, w.Code)
	data := decodeData(t, w.Body.Bytes())
	require.ElementsMatch(t, []string{"period", "granularity", "periods", "rows", "period_totals", "grand_total", "retention_warning"}, keysOf(data))
	rows := data["rows"].([]any)
	require.Len(t, rows, 1)
	row := rows[0].(map[string]any)
	require.Equal(t, map[string]any{}, row["cells"])
	require.Equal(t, []any{}, row["models"])
	require.Len(t, data["period_totals"].([]any), 2)

	// 没有令牌：rows 是 [] 不是 null。
	h = NewHandler(newTestService(&fakeRepo{}, 90, fixedNow))
	c, w = newTestContext("/?start_date=2026-08-01&end_date=2026-08-01", 1)
	h.GetPeriodBreakdown(c)
	data = decodeData(t, w.Body.Bytes())
	require.Equal(t, []any{}, data["rows"])
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
