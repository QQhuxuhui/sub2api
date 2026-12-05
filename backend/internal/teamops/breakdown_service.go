package teamops

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// costUnitsPerCent 是 1 分对应的费用单位数。费用单位是 1e-10 美元，
// 与 usage_logs.actual_cost 的 DECIMAL(20,10) 精度一致，int64 可表示约 9.2 亿美元。
const costUnitsPerCent = int64(100_000_000)

// BreakdownMetrics 是一个格子 / 合计的三项指标。费用是已分配好的整数分。
type BreakdownMetrics struct {
	CostCents   int64 `json:"cost_cents"`
	Requests    int64 `json:"requests"`
	TotalTokens int64 `json:"total_tokens"`
}

func (m *BreakdownMetrics) add(o BreakdownMetrics) {
	m.CostCents += o.CostCents
	m.Requests += o.Requests
	m.TotalTokens += o.TotalTokens
}

// BreakdownModelRow 是一把令牌下某个模型的各周期数值。
type BreakdownModelRow struct {
	Model string                      `json:"model"`
	Cells map[string]BreakdownMetrics `json:"cells"`
	Total BreakdownMetrics            `json:"total"`
}

// BreakdownRow 是一把令牌。Cells / Total 恒等于其各模型同周期格子之和（整数相加）。
type BreakdownRow struct {
	APIKeyID  int64                       `json:"api_key_id"`
	Name      string                      `json:"name"`
	MaskedKey *string                     `json:"masked_key"`
	Deleted   bool                        `json:"deleted"`
	Cells     map[string]BreakdownMetrics `json:"cells"`
	Total     BreakdownMetrics            `json:"total"`
	Models    []BreakdownModelRow         `json:"models"`
}

// BreakdownDTO 是 /user/team/period-breakdown 的响应体。
type BreakdownDTO struct {
	Period           PeriodDTO          `json:"period"`
	Granularity      string             `json:"granularity"`
	Periods          []BreakdownPeriod  `json:"periods"`
	Rows             []BreakdownRow     `json:"rows"`
	PeriodTotals     []BreakdownMetrics `json:"period_totals"`
	GrandTotal       BreakdownMetrics   `json:"grand_total"`
	RetentionWarning *RetentionWarning  `json:"retention_warning"`
}

// PeriodBreakdown 给出按 令牌 × 模型 × 周期 统计的明细。
//
// 日期参数的默认值、空白、倒挂、超长、格式错误与 /summary 完全同一条路径（resolvePeriods），
// 保留期提示也与 /summary 同一判定。
func (s *Service) PeriodBreakdown(ctx context.Context, userID int64, startDate, endDate, tz, granularity string) (*BreakdownDTO, error) {
	now := s.now()
	pair, err := s.resolvePeriods(startDate, endDate, tz, now)
	if err != nil {
		return nil, err
	}
	gran, err := normalizeGranularity(granularity)
	if err != nil {
		return nil, err
	}
	cur := pair.Cur

	periods, err := breakdownPeriods(cur, gran)
	if err != nil {
		return nil, fmt.Errorf("build breakdown periods: %w", err)
	}

	raw, err := s.repo.PeriodBreakdown(ctx, userID, cur, gran)
	if err != nil {
		return nil, err
	}

	dto, err := buildBreakdown(periods, raw)
	if err != nil {
		return nil, err
	}
	dto.Period = PeriodDTO{StartDate: cur.StartDate, EndDate: cur.EndDate, Timezone: cur.Timezone}
	dto.Granularity = gran
	if CurBeyondRetention(cur, s.retentionDays, now) {
		dto.RetentionWarning = &RetentionWarning{
			Kind:    "period_partial",
			CutDate: retentionCutDate(now.AddDate(0, 0, -s.retentionDays), cur.Start.Location()),
		}
	}
	return dto, nil
}

// 以下是 buildBreakdown 的中间结构：按 令牌 → 模型 → 周期 三层收拢原料。
type bdCell struct {
	period int   // periods 下标
	cost   int64 // 1e-10 美元单位
	m      BreakdownMetrics
}

type bdModel struct {
	name  string
	cost  int64
	cells []bdCell
}

type bdKey struct {
	id      int64
	name    string
	key     string
	deleted bool
	cost    int64
	models  []*bdModel
	byModel map[string]*bdModel
}

// buildBreakdown 把仓储原料组装成响应，并做三级金额分配（spec §4.4）：
//
//  1. 目标 = 全表 NUMERIC 原始总额按「半数远离零」取整到分，与 /summary 的 total_cost 一致；
//  2. 第一级把目标分给各令牌，第二级把令牌的分配额分给它的各模型，第三级再分给各格子；
//  3. 其余全部合计都是整数分相加，因此横竖加平且全表合计 == 目标。
func buildBreakdown(periods []BreakdownPeriod, raw []BreakdownRawRow) (*BreakdownDTO, error) {
	periodIdx := make(map[string]int, len(periods))
	for i, p := range periods {
		periodIdx[p.Key] = i
	}

	var (
		keys      []*bdKey
		byID      = map[int64]*bdKey{}
		grandText string
	)
	for _, r := range raw {
		k, ok := byID[r.KeyID]
		if !ok {
			k = &bdKey{id: r.KeyID, name: r.Name, key: r.Key, deleted: r.Deleted, byModel: map[string]*bdModel{}}
			byID[r.KeyID] = k
			keys = append(keys, k)
		}
		if !r.HasLog {
			continue // 区间内无日志的令牌：只建行，不做周期键校验
		}

		grandText = r.GrandCost
		var err error
		if k.cost, err = parseCostUnits(r.KeyCost); err != nil {
			return nil, err
		}
		m, ok := k.byModel[r.Model]
		if !ok {
			m = &bdModel{name: r.Model}
			if m.cost, err = parseCostUnits(r.ModelCost); err != nil {
				return nil, err
			}
			k.byModel[r.Model] = m
			k.models = append(k.models, m)
		}
		pi, ok := periodIdx[r.Bucket]
		if !ok {
			// 理论不可达：SQL 用同一区间、同一时区分桶。静默丢弃会让合计对不上，宁可报错。
			return nil, fmt.Errorf("period breakdown: bucket %q outside periods", r.Bucket)
		}
		cost, err := parseCostUnits(r.Cost)
		if err != nil {
			return nil, err
		}
		m.cells = append(m.cells, bdCell{
			period: pi,
			cost:   cost,
			m:      BreakdownMetrics{Requests: r.Requests, TotalTokens: r.TotalTokens},
		})
	}

	sort.SliceStable(keys, func(a, b int) bool { return keys[a].id < keys[b].id })

	targetCents, err := summaryTargetCents(grandText)
	if err != nil {
		return nil, err
	}

	// 第一级：令牌。
	keyCents := allocateNonZero(targetCents, len(keys), func(i int) int64 { return keys[i].cost })

	dto := &BreakdownDTO{
		Periods:      periods,
		Rows:         make([]BreakdownRow, 0, len(keys)),
		PeriodTotals: make([]BreakdownMetrics, len(periods)),
	}
	if dto.Periods == nil {
		dto.Periods = []BreakdownPeriod{}
	}

	for ki, k := range keys {
		sort.SliceStable(k.models, func(a, b int) bool { return k.models[a].name < k.models[b].name })

		row := BreakdownRow{
			APIKeyID: k.id,
			Name:     k.name,
			Deleted:  k.deleted,
			Cells:    map[string]BreakdownMetrics{},
			Models:   make([]BreakdownModelRow, 0, len(k.models)),
		}
		if !k.deleted {
			masked := MaskKey(k.key)
			row.MaskedKey = &masked
		}

		// 第二级：令牌 × 模型。
		modelCents := allocateNonZero(keyCents[ki], len(k.models), func(i int) int64 { return k.models[i].cost })

		for mi, m := range k.models {
			sort.SliceStable(m.cells, func(a, b int) bool { return m.cells[a].period < m.cells[b].period })

			// 第三级：令牌 × 模型 × 周期。
			cellCents := allocateNonZero(modelCents[mi], len(m.cells), func(i int) int64 { return m.cells[i].cost })

			mr := BreakdownModelRow{Model: m.name, Cells: map[string]BreakdownMetrics{}}
			for ci, c := range m.cells {
				v := c.m
				v.CostCents = cellCents[ci]
				key := periods[c.period].Key
				cell := mr.Cells[key]
				cell.add(v) // 同一 (令牌, 模型, 周期) SQL 只出一行；+= 只是兜底
				mr.Cells[key] = cell
				mr.Total.add(v)

				kc := row.Cells[key]
				kc.add(v)
				row.Cells[key] = kc
				dto.PeriodTotals[c.period].add(v)
			}
			row.Total.add(mr.Total)
			row.Models = append(row.Models, mr)
		}
		dto.GrandTotal.add(row.Total)
		dto.Rows = append(dto.Rows, row)
	}
	return dto, nil
}

// summaryTargetCents 用与 /summary 完全相同的路径把全表原始总额取整到分：
// lib/pq 把 NUMERIC 文本经 strconv.ParseFloat 读成 float64，再由 roundCents 取 math.Round(x*100)。
//
// 不能用精确整数舍入：1.005 在 float64 下乘 100 是 100.49999999999999，概览显示 $1.00，
// 精确舍入却得 101 分，对账（D2：明细总额 == 概览总额）就差 1 分。
// 两边读的是同一批日志的 NUMERIC 精确和（只是分组方式不同，NUMERIC 加法与分组无关），
// 所以同一路径取整必然得到同一个分值。目标之下的三级分配仍全部用精确整数。
func summaryTargetCents(grandText string) (int64, error) {
	if strings.TrimSpace(grandText) == "" {
		return 0, nil
	}
	if _, err := parseCostUnits(grandText); err != nil {
		return 0, err
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(grandText), 64)
	if err != nil {
		return 0, fmt.Errorf("parse grand cost %q: %w", grandText, err)
	}
	return int64(math.Round(roundCents(f) * 100)), nil
}

// allocateNonZero 只对原始费用非零的项调用 allocateCents，为零的项固定 0 分、不参与分配。
func allocateNonZero(targetCents int64, n int, costAt func(int) int64) []int64 {
	out := make([]int64, n)
	var idx []int
	var vals []int64
	for i := 0; i < n; i++ {
		if v := costAt(i); v != 0 {
			idx = append(idx, i)
			vals = append(vals, v)
		}
	}
	for j, c := range allocateCents(targetCents, vals) {
		out[idx[j]] = c
	}
	return out
}

// roundUnitsToCents 把 1e-10 美元单位按「半数远离零」取整到分（与 math.Round 同一规则）。
func roundUnitsToCents(v int64) int64 {
	q, r := v/costUnitsPerCent, v%costUnitsPerCent // Go 整除向零截断，r 与 v 同号
	if 2*abs64(r) >= costUnitsPerCent {
		if v < 0 {
			q--
		} else {
			q++
		}
	}
	return q
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// allocateCents 把 targetCents 分给 values（1e-10 美元单位），返回与 values 等长的整数分，
// 且各项之和恒等于 targetCents。
//
// 各项先「半数远离零」取整到分，差额 diff = target − Σ 按精确整数余数
// （v − 取整分×1e8）分摊：diff > 0 时余数大的先 +1，diff < 0 时余数小的先 −1，
// 余数相同按输入下标升序。|diff| 超过项数时先均摊 diff/n，保证恒等式不断。
// values 为空时返回空切片（此时 target 应为 0，调用方保证同源）。
func allocateCents(targetCents int64, values []int64) []int64 {
	out := make([]int64, len(values))
	if len(values) == 0 {
		return out
	}
	rem := make([]int64, len(values))
	var sum int64
	for i, v := range values {
		out[i] = roundUnitsToCents(v)
		rem[i] = v - out[i]*costUnitsPerCent
		sum += out[i]
	}
	diff := targetCents - sum
	if diff == 0 {
		return out
	}

	idx := make([]int, len(values))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ra, rb := rem[idx[a]], rem[idx[b]]
		if ra == rb {
			return idx[a] < idx[b]
		}
		if diff > 0 {
			return ra > rb
		}
		return ra < rb
	})

	n := int64(len(values))
	base, rest := diff/n, diff%n
	step := int64(1)
	if rest < 0 {
		step, rest = -1, -rest
	}
	for k, i := range idx {
		out[i] += base
		if int64(k) < rest {
			out[i] += step
		}
	}
	return out
}

// parseCostUnits 把 PG NUMERIC 的十进制文本解析成 1e-10 美元整数单位，全程不经 float64。
// 空串（SQL NULL）按 0 处理。小数超过 10 位时只接受多出的位全是 0（NUMERIC 求和可能补零）。
func parseCostUnits(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	neg := false
	switch s[0] {
	case '-':
		neg, s = true, s[1:]
	case '+':
		s = s[1:]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	if intPart == "" && frac == "" {
		return 0, fmt.Errorf("parse cost %q: empty number", s)
	}
	if len(frac) > 10 {
		if strings.Trim(frac[10:], "0") != "" {
			return 0, fmt.Errorf("parse cost %q: more than 10 decimal places", s)
		}
		frac = frac[:10]
	}
	frac += strings.Repeat("0", 10-len(frac))
	if intPart == "" {
		intPart = "0"
	}
	for _, part := range []string{intPart, frac} {
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return 0, fmt.Errorf("parse cost %q: invalid digit", s)
			}
		}
	}
	ip, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse cost %q: %w", s, err)
	}
	fp, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse cost %q: %w", s, err)
	}
	const scale = int64(10_000_000_000)
	if ip > (math.MaxInt64-fp)/scale {
		return 0, fmt.Errorf("parse cost %q: out of range", s)
	}
	v := ip*scale + fp
	if neg {
		v = -v
	}
	return v, nil
}
