package teamops

import (
	"context"
	"database/sql"
	"fmt"
)

// BreakdownRawRow 是周期明细查询的一行原料：一个 令牌 × 模型 × 周期 的聚合格子。
//
// 区间内没有日志的未删令牌也会出一行，此时 Bucket 为空串（SQL 里是 NULL），
// Model / 费用 / 计数一律为零值，服务层据此只建令牌行。
//
// 费用全部是 PG 里 NUMERIC 精确求和后的十进制文本，由服务层解析成整数单位：
// 在 Go 里把 float 格子相加得出合计，与 NUMERIC 求和后取整可以差 1 分。
type BreakdownRawRow struct {
	KeyID   int64
	Name    string
	Key     string
	Deleted bool

	HasLog      bool
	Model       string
	Bucket      string
	Cost        string // 本格费用
	Requests    int64
	TotalTokens int64

	KeyCost   string // 该令牌区间内的费用合计
	ModelCost string // 该令牌 × 模型区间内的费用合计
	GrandCost string // 全表费用合计，与 /summary 的 total_cost_raw 同一批日志
}

// periodBreakdownSQL 的参数：$1=user_id $2=Start $3=End $4=粒度（只能是代码内常量）$5=时区。
//
// 时区转换只出现在分组表达式里，WHERE 仍是 (user_id, created_at) 区间，走
// idx_usage_logs_user_created。口径与 /summary 的 cur ⋈ k 相同（user_id 匹配且令牌属于该用户）。
const periodBreakdownSQL = `
WITH k AS (
    SELECT id, name, key, deleted_at FROM api_keys WHERE user_id = $1
),
agg AS (
    SELECT u.api_key_id,
           u.model,
           to_char(date_trunc($4, u.created_at AT TIME ZONE $5), 'YYYY-MM-DD') AS bucket,
           SUM(u.actual_cost) AS cost,
           COUNT(*) AS requests,
           SUM(u.input_tokens::bigint + u.output_tokens + u.cache_creation_tokens + u.cache_read_tokens) AS total_tokens
    FROM usage_logs u
    JOIN k ON k.id = u.api_key_id
    WHERE u.user_id = $1 AND u.created_at >= $2 AND u.created_at < $3
    GROUP BY u.api_key_id, u.model, bucket
)
SELECT k.id, k.name, k.key, k.deleted_at IS NOT NULL,
       agg.model, agg.bucket,
       agg.cost::text, agg.requests, agg.total_tokens,
       (SUM(agg.cost) OVER (PARTITION BY k.id))::text,
       (SUM(agg.cost) OVER (PARTITION BY k.id, agg.model))::text,
       (SUM(agg.cost) OVER ())::text
FROM k LEFT JOIN agg ON agg.api_key_id = k.id
WHERE k.deleted_at IS NULL OR agg.api_key_id IS NOT NULL
ORDER BY k.id, agg.model, agg.bucket`

// PeriodBreakdown 返回 cur 区间内按 令牌 × 模型 × 周期 聚合的原料，按 api_key_id 升序。
// granularity 必须已经过 normalizeGranularity。
func (r *Repo) PeriodBreakdown(ctx context.Context, userID int64, cur Period, granularity string) ([]BreakdownRawRow, error) {
	// $4 进 SQL，只放行三个常量本身（空串也不放行：那是调用方漏了归一化）。
	switch granularity {
	case GranularityDay, GranularityWeek, GranularityMonth:
	default:
		return nil, fmt.Errorf("period breakdown: %w", ErrInvalidGranularity)
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := r.db.QueryContext(ctx, periodBreakdownSQL,
		userID, cur.Start, cur.End, granularity, cur.Timezone)
	if err != nil {
		return nil, fmt.Errorf("query team period breakdown: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []BreakdownRawRow{}
	for rows.Next() {
		var (
			raw                           BreakdownRawRow
			model, bucket, cost           sql.NullString
			requests, tokens              sql.NullInt64
			keyCost, modelCost, grandCost sql.NullString
		)
		if err := rows.Scan(&raw.KeyID, &raw.Name, &raw.Key, &raw.Deleted,
			&model, &bucket, &cost, &requests, &tokens,
			&keyCost, &modelCost, &grandCost); err != nil {
			return nil, fmt.Errorf("scan team period breakdown: %w", err)
		}
		raw.HasLog = bucket.Valid
		raw.Model = model.String
		raw.Bucket = bucket.String
		raw.Cost = cost.String
		raw.Requests = requests.Int64
		raw.TotalTokens = tokens.Int64
		raw.KeyCost = keyCost.String
		raw.ModelCost = modelCost.String
		raw.GrandCost = grandCost.String
		out = append(out, raw)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate team period breakdown: %w", err)
	}
	return out, nil
}
