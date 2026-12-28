package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// 用户仪表盘读取路径：已发布且未记脏的小时读 usage_user_hourly_rollups，其余部分读 usage_logs，
// 在同一个 REPEATABLE READ 只读事务（同一快照）里拼接，结果与直接查 usage_logs 一致。
// 开关关闭、状态无效、过滤条件不适用或读取出错时返回「不适用」，调用方照常走原查询。

const userUsageRollupReadEnabledKey = "user_usage_rollup_read_enabled"

// userRollupSnapshot 是一次读取的快照：事务、绑定该事务的临时仓储与汇总状态。
type userRollupSnapshot struct {
	tx        *sql.Tx
	repo      *usageLogRepository
	published time.Time
	retained  time.Time
	dirty     []time.Time     // [retained, published) 内的脏小时，升序
	used      userRollupRange // 最近一次 split 的结果，供管理员读取计数区分全汇总/混合/原表
}

// userRollupOwner 是读取范围的归属条件：用户、用户下的某个 API Key，或全站（管理员）。
type userRollupOwner struct {
	userID   int64
	apiKeyID int64
	allUsers bool
}

// userRollupRange 是一个查询区间的切分结果。
// 汇总段 [a, b) 排除 dirty；原表读 [qs, a)、[b, qe) 与 dirty 小时。
type userRollupRange struct {
	qs, qe    *time.Time
	hasRollup bool
	a, b      time.Time
	dirty     []time.Time
}

func userRollupFiltersEligible(accountID, groupID int64, model string, requestType *int16, stream *bool, billingType *int8, billingMode string, upstreamModelMismatch, nativeCompactionV2 *bool) bool {
	return accountID == 0 &&
		groupID == 0 &&
		strings.TrimSpace(model) == "" &&
		requestType == nil &&
		stream == nil &&
		billingType == nil &&
		strings.TrimSpace(billingMode) == "" &&
		upstreamModelMismatch == nil &&
		nativeCompactionV2 == nil
}

// userRollupListEligible 判断列表过滤是否可由汇总给出总数。Model 为空时 ModelFilterSource 不影响结果。
func userRollupListEligible(filters UsageLogFilters) bool {
	if filters.UserID <= 0 && filters.APIKeyID <= 0 {
		return false
	}
	return strings.TrimSpace(filters.RequestID) == "" &&
		userRollupFiltersEligible(filters.AccountID, filters.GroupID, filters.Model, filters.RequestType, filters.Stream,
			filters.BillingType, filters.BillingMode, filters.UpstreamModelMismatch, filters.NativeCompactionV2)
}

func userRollupWholeHourOffset(t time.Time) bool {
	_, offset := t.In(timezone.Location()).Zone()
	return offset%3600 == 0
}

// withUserRollupRead 在只读快照中执行 fn。返回 false 表示不适用（调用方走原查询）。
// ctx 已取消时返回 ctx 错误，避免再发起一次原查询。
func (r *usageLogRepository) withUserRollupRead(ctx context.Context, name string, fn func(s *userRollupSnapshot) error) (bool, error) {
	ok, _, err := r.withRollupRead(ctx, userUsageRollupReadEnabledKey, name, fn)
	return ok, err
}

// withRollupRead 是用户侧与管理员侧共用的读取流程，enabledKey 决定看哪个开关。
// 未命中时 reason 说明原因（见 userRollupReason*）；ctx 取消时返回错误且 reason 为空。
func (r *usageLogRepository) withRollupRead(ctx context.Context, enabledKey, name string, fn func(s *userRollupSnapshot) error) (ok bool, reason string, err error) {
	if r == nil || r.db == nil {
		return false, userRollupReasonUnavailable, nil
	}
	fail := func(cause error) (bool, string, error) {
		_, err := userRollupFallback(ctx, name, cause)
		if err != nil {
			return false, "", err
		}
		if isUserUsageRollupMissing(cause) {
			return false, userRollupReasonUnavailable, nil
		}
		return false, userRollupReasonError, nil
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()

	snap, reason, err := loadUserRollupSnapshot(ctx, tx, enabledKey)
	if err != nil {
		return fail(err)
	}
	if snap == nil {
		return false, reason, nil
	}
	if err := fn(snap); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return true, "", nil
}

const (
	userRollupReasonDisabled    = "disabled"
	userRollupReasonNoState     = "no_state"
	userRollupReasonWatermark   = "invalid_watermark"
	userRollupReasonUnavailable = "unavailable"
	userRollupReasonError       = "query_error"
	userRollupReasonTimezone    = "timezone"
)

// userRollupWatermarkValid 判断水位能否用于读取：有已发布区间且不在未来（以数据库时间为准）。
// 读取与 status 接口共用，避免 status 显示已追平而读取仍在回退。
func userRollupWatermarkValid(published, retained, nowDB time.Time) bool {
	return published.After(retained) && !published.After(nowDB)
}

func userRollupFallback(ctx context.Context, name string, err error) (bool, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, ctxErr
	}
	if !isUserUsageRollupMissing(err) {
		log.Printf("[UserUsageRollup] %s 汇总读取失败，回退原查询: %v", name, err)
	}
	return false, nil
}

// 快照不可用时返回 nil 与原因。
func loadUserRollupSnapshot(ctx context.Context, tx *sql.Tx, enabledKey string) (*userRollupSnapshot, string, error) {
	var enabled string
	if err := scanSingleRow(ctx, tx,
		"SELECT COALESCE((SELECT value FROM settings WHERE key = $1), '')",
		[]any{enabledKey}, &enabled,
	); err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(enabled) != "true" {
		return nil, userRollupReasonDisabled, nil
	}

	var published, retained time.Time
	var nowDB time.Time
	if err := scanSingleRow(ctx, tx, `
		SELECT published_until, retained_from, NOW()
		FROM usage_user_rollup_state
		WHERE id = 1
	`, nil, &published, &retained, &nowDB); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, userRollupReasonNoState, nil
		}
		return nil, "", err
	}
	published, retained = published.UTC(), retained.UTC()
	if !userRollupWatermarkValid(published, retained, nowDB) {
		return nil, userRollupReasonWatermark, nil
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT bucket_start
		FROM usage_user_rollup_dirty_hours
		WHERE bucket_start >= $1 AND bucket_start < $2
		ORDER BY bucket_start
	`, retained, published)
	if err != nil {
		return nil, "", err
	}
	dirty := make([]time.Time, 0)
	for rows.Next() {
		var h time.Time
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return nil, "", err
		}
		dirty = append(dirty, h.UTC())
	}
	if err := rows.Close(); err != nil {
		return nil, "", err
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}

	return &userRollupSnapshot{
		tx:        tx,
		repo:      &usageLogRepository{sql: tx},
		published: published,
		retained:  retained,
		dirty:     dirty,
	}, "", nil
}

// split 切分 [qs, qe)（nil 表示无界）。forceRaw 为 true 时整段读原表。
func (s *userRollupSnapshot) split(qs, qe *time.Time, forceRaw bool) (rng userRollupRange) {
	defer func() { s.used = rng }()
	rng = userRollupRange{qs: qs, qe: qe}
	if forceRaw {
		return rng
	}
	a := s.retained
	if qs != nil && qs.After(a) {
		a = userUsageRollupCeilHour(*qs)
	}
	b := s.published
	if qe != nil {
		if h := userUsageRollupHour(*qe); h.Before(b) {
			b = h
		}
	}
	if !b.After(a) {
		return rng
	}
	rng.hasRollup = true
	rng.a, rng.b = a, b
	for _, h := range s.dirty {
		if !h.Before(a) && h.Before(b) {
			rng.dirty = append(rng.dirty, h)
		}
	}
	return rng
}

// userRollupSQL 累积查询参数。
type userRollupSQL struct {
	args []any
}

func (q *userRollupSQL) arg(v any) string {
	q.args = append(q.args, v)
	return fmt.Sprintf("$%d", len(q.args))
}

// ownerCond 只使用调用方给定的条件，与原查询一致（不按 api_keys 当前归属补 user_id）。
func (q *userRollupSQL) ownerCond(owner userRollupOwner, alias string) string {
	if owner.allUsers {
		return "TRUE"
	}
	conds := make([]string, 0, 2)
	if owner.userID > 0 {
		conds = append(conds, fmt.Sprintf("%suser_id = %s", alias, q.arg(owner.userID)))
	}
	if owner.apiKeyID > 0 {
		conds = append(conds, fmt.Sprintf("%sapi_key_id = %s", alias, q.arg(owner.apiKeyID)))
	}
	return strings.Join(conds, " AND ")
}

const userRollupRawColumns = `
	ul.created_at AS ts,
	ul.user_id,
	COALESCE(ul.group_id, 0) AS group_id,
	ul.account_id,
	COALESCE(NULLIF(TRIM(ul.requested_model), ''), ul.model) AS model,
	1::bigint AS requests,
	ul.input_tokens::bigint AS input_tokens,
	ul.output_tokens::bigint AS output_tokens,
	ul.cache_creation_tokens::bigint AS cache_creation_tokens,
	ul.cache_read_tokens::bigint AS cache_read_tokens,
	ul.total_cost::numeric AS total_cost,
	ul.actual_cost::numeric AS actual_cost,
	(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1))::numeric AS account_cost,
	COALESCE(ul.duration_ms, 0)::bigint AS duration_ms_sum,
	(CASE WHEN ul.duration_ms IS NULL THEN 0 ELSE 1 END)::bigint AS duration_count,
	(CASE WHEN ul.actual_cost > 0 THEN 1 ELSE 0 END)::bigint AS success_requests,
	(CASE WHEN ul.actual_cost > 0 THEN ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens ELSE 0 END)::bigint AS success_tokens,
	(CASE WHEN ul.actual_cost > 0 THEN ul.actual_cost ELSE 0 END)::numeric AS success_actual_cost`

const userRollupRollupColumns = `
	r.bucket_start AS ts,
	r.user_id,
	r.group_id,
	r.account_id,
	r.model,
	r.requests,
	r.input_tokens,
	r.output_tokens,
	r.cache_creation_tokens,
	r.cache_read_tokens,
	r.total_cost,
	r.actual_cost,
	r.account_cost,
	r.duration_ms_sum,
	r.duration_count,
	r.success_requests,
	r.success_tokens,
	r.success_actual_cost`

// source 生成一个统一列结构的 UNION ALL 子查询，覆盖区间内的全部用量。
func (q *userRollupSQL) source(owner userRollupOwner, rng userRollupRange) string {
	parts := make([]string, 0, 4)
	rawRange := func(from, to *time.Time) string {
		conds := []string{q.ownerCond(owner, "ul.")}
		if from != nil {
			conds = append(conds, "ul.created_at >= "+q.arg(*from))
		}
		if to != nil {
			conds = append(conds, "ul.created_at < "+q.arg(*to))
		}
		return "SELECT " + userRollupRawColumns + " FROM usage_logs ul WHERE " + strings.Join(conds, " AND ")
	}
	if !rng.hasRollup {
		parts = append(parts, rawRange(rng.qs, rng.qe))
		return "(" + strings.Join(parts, " UNION ALL ") + ")"
	}

	a, b := rng.a, rng.b
	if rng.qs == nil || rng.qs.Before(a) {
		parts = append(parts, rawRange(rng.qs, &a))
	}
	if rng.qe == nil || rng.qe.After(b) {
		parts = append(parts, rawRange(&b, rng.qe))
	}
	// nil 切片会被编码成 NULL，使 <> ALL(NULL) 为 NULL 而滤掉全部汇总行，必须传空数组。
	dirty := rng.dirty
	if dirty == nil {
		dirty = []time.Time{}
	}
	dirtyArg := q.arg(pq.Array(dirty))
	parts = append(parts, "SELECT "+userRollupRollupColumns+
		" FROM usage_user_hourly_rollups r WHERE "+q.ownerCond(owner, "r.")+
		" AND r.bucket_start >= "+q.arg(a)+" AND r.bucket_start < "+q.arg(b)+
		" AND r.bucket_start <> ALL("+dirtyArg+"::timestamptz[])")
	if len(rng.dirty) > 0 {
		parts = append(parts, "SELECT "+userRollupRawColumns+
			" FROM unnest("+dirtyArg+"::timestamptz[]) AS d(h) JOIN usage_logs ul ON "+q.ownerCond(owner, "ul.")+
			" AND ul.created_at >= d.h AND ul.created_at < d.h + INTERVAL '1 hour'")
	}
	return "(" + strings.Join(parts, " UNION ALL ") + ")"
}

func timePtr(t time.Time) *time.Time { return &t }

// ---- trend ----

func (r *usageLogRepository) tryUserRollupTrend(ctx context.Context, startTime, endTime time.Time, granularity string, owner userRollupOwner) ([]TrendDataPoint, bool, error) {
	if owner.userID <= 0 && owner.apiKeyID <= 0 {
		return nil, false, nil
	}
	if !userRollupWholeHourOffset(startTime) || !userRollupWholeHourOffset(endTime) {
		return nil, false, nil
	}
	var results []TrendDataPoint
	ok, err := r.withUserRollupRead(ctx, "trend", func(s *userRollupSnapshot) error {
		q := &userRollupSQL{}
		src := q.source(owner, s.split(timePtr(startTime), timePtr(endTime), false))
		query := fmt.Sprintf(`
			SELECT
				TO_CHAR(s.ts, '%s') AS date,
				SUM(s.requests)::bigint AS requests,
				SUM(s.input_tokens)::bigint AS input_tokens,
				SUM(s.output_tokens)::bigint AS output_tokens,
				SUM(s.cache_creation_tokens)::bigint AS cache_creation_tokens,
				SUM(s.cache_read_tokens)::bigint AS cache_read_tokens,
				SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens)::bigint AS total_tokens,
				SUM(s.total_cost) AS cost,
				SUM(s.actual_cost) AS actual_cost
			FROM %s s
			GROUP BY date
			ORDER BY date ASC
		`, safeDateFormat(granularity), src)
		rows, err := s.tx.QueryContext(ctx, query, q.args...)
		if err != nil {
			return err
		}
		results, err = scanTrendRows(rows)
		closeErr := rows.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
	return results, ok, err
}

// ---- models ----

func (r *usageLogRepository) tryUserRollupModelStats(ctx context.Context, startTime, endTime time.Time, owner userRollupOwner) ([]ModelStat, bool, error) {
	if owner.userID <= 0 && owner.apiKeyID <= 0 {
		// 未限定用户或 Key 即全站统计，由管理员开关控制。
		owner = userRollupOwner{allUsers: true}
	}
	var results []ModelStat
	ok, err := r.withOwnerRollupRead(ctx, owner, "models", func(s *userRollupSnapshot) error {
		q := &userRollupSQL{}
		src := q.source(owner, s.split(timePtr(startTime), timePtr(endTime), false))
		query := `
			SELECT
				s.model,
				SUM(s.requests)::bigint AS requests,
				SUM(s.input_tokens)::bigint AS input_tokens,
				SUM(s.output_tokens)::bigint AS output_tokens,
				SUM(s.cache_creation_tokens)::bigint AS cache_creation_tokens,
				SUM(s.cache_read_tokens)::bigint AS cache_read_tokens,
				SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens)::bigint AS total_tokens,
				SUM(s.total_cost) AS cost,
				SUM(s.actual_cost) AS actual_cost,
				SUM(s.account_cost) AS account_cost
			FROM ` + src + ` s
			GROUP BY s.model
			ORDER BY total_tokens DESC`
		rows, err := s.tx.QueryContext(ctx, query, q.args...)
		if err != nil {
			return err
		}
		results, err = scanModelStatsRows(rows)
		closeErr := rows.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
	return results, ok, err
}

// ---- groups ----

func (r *usageLogRepository) tryUserRollupGroupStats(ctx context.Context, startTime, endTime time.Time, owner userRollupOwner) ([]usagestats.GroupStat, bool, error) {
	if owner.userID <= 0 && owner.apiKeyID <= 0 {
		// 未限定用户或 Key 即全站统计，由管理员开关控制。
		owner = userRollupOwner{allUsers: true}
	}
	var results []usagestats.GroupStat
	ok, err := r.withOwnerRollupRead(ctx, owner, "groups", func(s *userRollupSnapshot) error {
		q := &userRollupSQL{}
		src := q.source(owner, s.split(timePtr(startTime), timePtr(endTime), false))
		query := `
			SELECT
				agg.group_id,
				COALESCE(g.name, '') AS group_name,
				agg.requests,
				agg.total_tokens,
				agg.cost,
				agg.actual_cost,
				agg.account_cost
			FROM (
				SELECT
					s.group_id,
					SUM(s.requests)::bigint AS requests,
					SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens)::bigint AS total_tokens,
					SUM(s.total_cost) AS cost,
					SUM(s.actual_cost) AS actual_cost,
					SUM(s.account_cost) AS account_cost
				FROM ` + src + ` s
				GROUP BY s.group_id
			) agg
			LEFT JOIN groups g ON g.id = agg.group_id
			ORDER BY agg.total_tokens DESC`
		rows, err := s.tx.QueryContext(ctx, query, q.args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		results = make([]usagestats.GroupStat, 0)
		for rows.Next() {
			var row usagestats.GroupStat
			if err := rows.Scan(&row.GroupID, &row.GroupName, &row.Requests, &row.TotalTokens, &row.Cost, &row.ActualCost, &row.AccountCost); err != nil {
				return err
			}
			results = append(results, row)
		}
		return rows.Err()
	})
	return results, ok, err
}

// ---- dashboard stats ----

type userRollupTotals struct {
	requests, input, output, cacheCreation, cacheRead int64
	cost, actualCost                                  float64
	durationSum, durationCount                        int64
}

func (s *userRollupSnapshot) totals(ctx context.Context, owner userRollupOwner, rng userRollupRange) (userRollupTotals, error) {
	q := &userRollupSQL{}
	src := q.source(owner, rng)
	var t userRollupTotals
	err := scanSingleRow(ctx, s.tx, `
		SELECT
			COALESCE(SUM(s.requests), 0)::bigint,
			COALESCE(SUM(s.input_tokens), 0)::bigint,
			COALESCE(SUM(s.output_tokens), 0)::bigint,
			COALESCE(SUM(s.cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(s.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(s.total_cost), 0),
			COALESCE(SUM(s.actual_cost), 0),
			COALESCE(SUM(s.duration_ms_sum), 0)::bigint,
			COALESCE(SUM(s.duration_count), 0)::bigint
		FROM `+src+` s`, q.args,
		&t.requests, &t.input, &t.output, &t.cacheCreation, &t.cacheRead, &t.cost, &t.actualCost, &t.durationSum, &t.durationCount)
	return t, err
}

type userRollupPlatformRow struct {
	requests, tokens int64
	actualCost       float64
}

func (s *userRollupSnapshot) platforms(ctx context.Context, owner userRollupOwner, rng userRollupRange) (map[string]userRollupPlatformRow, error) {
	q := &userRollupSQL{}
	src := q.source(owner, rng)
	rows, err := s.tx.QueryContext(ctx, `
		SELECT
			`+usageLogEffectivePlatformExpr+` AS platform,
			SUM(agg.requests)::bigint,
			SUM(agg.tokens)::bigint,
			SUM(agg.actual_cost)
		FROM (
			SELECT
				s.group_id,
				s.account_id,
				SUM(s.success_requests) AS requests,
				SUM(s.success_tokens) AS tokens,
				SUM(s.success_actual_cost) AS actual_cost
			FROM `+src+` s
			WHERE s.success_requests > 0
			GROUP BY s.group_id, s.account_id
		) agg
		LEFT JOIN groups g ON g.id = agg.group_id
		LEFT JOIN accounts a ON a.id = agg.account_id
		GROUP BY `+usageLogEffectivePlatformExpr+`
		HAVING `+usageLogEffectivePlatformExpr+` IS NOT NULL AND `+usageLogEffectivePlatformExpr+` <> ''`, q.args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]userRollupPlatformRow)
	for rows.Next() {
		var platform string
		var row userRollupPlatformRow
		if err := rows.Scan(&platform, &row.requests, &row.tokens, &row.actualCost); err != nil {
			return nil, err
		}
		out[platform] = row
	}
	return out, rows.Err()
}

func (r *usageLogRepository) tryUserRollupDashboardStats(ctx context.Context, userID int64) (*UserDashboardStats, bool, error) {
	if userID <= 0 {
		return nil, false, nil
	}
	today := timezone.Today()
	var stats *UserDashboardStats
	ok, err := r.withUserRollupRead(ctx, "dashboard stats", func(s *userRollupSnapshot) error {
		owner := userRollupOwner{userID: userID}
		out := &UserDashboardStats{}
		if err := scanSingleRow(ctx, s.tx,
			"SELECT COUNT(*) FROM api_keys WHERE user_id = $1 AND deleted_at IS NULL",
			[]any{userID}, &out.TotalAPIKeys); err != nil {
			return err
		}
		if err := scanSingleRow(ctx, s.tx,
			"SELECT COUNT(*) FROM api_keys WHERE user_id = $1 AND status = $2 AND deleted_at IS NULL",
			[]any{userID, service.StatusActive}, &out.ActiveAPIKeys); err != nil {
			return err
		}

		// RPM/TPM 紧跟快照建立计算：其窗口按当前时刻取，放到长查询之后会因快照看不到期间提交的请求而少计。
		rpm, tpm, err := s.repo.getPerformanceStats(ctx, userID)
		if err != nil {
			return err
		}
		out.Rpm, out.Tpm = rpm, tpm

		allRange := s.split(nil, nil, false)
		// 今日起点不是整点时，今日部分整段读原表；今日没有完整已发布小时时 split 也会整段读原表。
		todayAligned := today.UTC().Equal(userUsageRollupHour(today))
		todayRange := s.split(timePtr(today), nil, !todayAligned)

		var total, todayTotals userRollupTotals
		var allPlatforms, todayPlatforms map[string]userRollupPlatformRow
		if todayAligned {
			// 一次扫描同时得到累计、今日与两者的平台拆分，避免原表尾段被读多遍。
			total, todayTotals, allPlatforms, todayPlatforms, err = s.statsOnePass(ctx, owner, allRange, today)
		} else {
			total, todayTotals, allPlatforms, todayPlatforms, err = s.statsMultiPass(ctx, owner, allRange, todayRange)
		}
		if err != nil {
			return err
		}
		out.TotalRequests = total.requests
		out.TotalInputTokens = total.input
		out.TotalOutputTokens = total.output
		out.TotalCacheCreationTokens = total.cacheCreation
		out.TotalCacheReadTokens = total.cacheRead
		out.TotalCost = total.cost
		out.TotalActualCost = total.actualCost
		if total.durationCount > 0 {
			out.AverageDurationMs = float64(total.durationSum) / float64(total.durationCount)
		}
		out.TotalTokens = out.TotalInputTokens + out.TotalOutputTokens + out.TotalCacheCreationTokens + out.TotalCacheReadTokens

		out.TodayRequests = todayTotals.requests
		out.TodayInputTokens = todayTotals.input
		out.TodayOutputTokens = todayTotals.output
		out.TodayCacheCreationTokens = todayTotals.cacheCreation
		out.TodayCacheReadTokens = todayTotals.cacheRead
		out.TodayCost = todayTotals.cost
		out.TodayActualCost = todayTotals.actualCost
		out.TodayTokens = out.TodayInputTokens + out.TodayOutputTokens + out.TodayCacheCreationTokens + out.TodayCacheReadTokens

		for platform, all := range allPlatforms {
			td := todayPlatforms[platform]
			out.ByPlatform = append(out.ByPlatform, PlatformDashboardStats{
				Platform:        platform,
				TotalRequests:   all.requests,
				TotalTokens:     all.tokens,
				TotalActualCost: all.actualCost,
				TodayRequests:   td.requests,
				TodayTokens:     td.tokens,
				TodayActualCost: td.actualCost,
			})
		}
		sort.SliceStable(out.ByPlatform, func(i, j int) bool {
			if out.ByPlatform[i].TotalActualCost != out.ByPlatform[j].TotalActualCost {
				return out.ByPlatform[i].TotalActualCost > out.ByPlatform[j].TotalActualCost
			}
			return out.ByPlatform[i].Platform < out.ByPlatform[j].Platform
		})
		stats = out
		return nil
	})
	return stats, ok, err
}

// statsMultiPass 分别查询累计与今日（今日起点不是整点时使用）。
func (s *userRollupSnapshot) statsMultiPass(ctx context.Context, owner userRollupOwner, allRange, todayRange userRollupRange) (total, today userRollupTotals, allPlatforms, todayPlatforms map[string]userRollupPlatformRow, err error) {
	if total, err = s.totals(ctx, owner, allRange); err != nil {
		return
	}
	if today, err = s.totals(ctx, owner, todayRange); err != nil {
		return
	}
	if allPlatforms, err = s.platforms(ctx, owner, allRange); err != nil {
		return
	}
	todayPlatforms, err = s.platforms(ctx, owner, todayRange)
	return
}

// statsOnePass 只扫描一次全历史拼接结果，按 (分组, 账号, 是否今日) 预聚合后用 GROUPING SETS 得到
// 累计/今日合计与累计/今日平台拆分。要求 todayStart 为整点，使汇总小时桶整体落在今日之内或之外。
func (s *userRollupSnapshot) statsOnePass(ctx context.Context, owner userRollupOwner, allRange userRollupRange, todayStart time.Time) (total, today userRollupTotals, allPlatforms, todayPlatforms map[string]userRollupPlatformRow, err error) {
	q := &userRollupSQL{}
	src := q.source(owner, allRange)
	todayArg := q.arg(todayStart)
	rows, err := s.tx.QueryContext(ctx, `
		WITH agg AS (
			SELECT
				s.group_id,
				s.account_id,
				(s.ts >= `+todayArg+`) AS is_today,
				SUM(s.requests) AS requests,
				SUM(s.input_tokens) AS input_tokens,
				SUM(s.output_tokens) AS output_tokens,
				SUM(s.cache_creation_tokens) AS cache_creation_tokens,
				SUM(s.cache_read_tokens) AS cache_read_tokens,
				SUM(s.total_cost) AS total_cost,
				SUM(s.actual_cost) AS actual_cost,
				SUM(s.duration_ms_sum) AS duration_ms_sum,
				SUM(s.duration_count) AS duration_count,
				SUM(s.success_requests) AS success_requests,
				SUM(s.success_tokens) AS success_tokens,
				SUM(s.success_actual_cost) AS success_actual_cost
			FROM `+src+` s
			GROUP BY 1, 2, 3
		)
		SELECT
			FALSE AS is_platform,
			''::text AS platform,
			GROUPING(agg.is_today) = 1 AS is_all,
			COALESCE(BOOL_OR(agg.is_today), FALSE) AS is_today,
			COALESCE(SUM(agg.requests), 0)::bigint,
			COALESCE(SUM(agg.input_tokens), 0)::bigint,
			COALESCE(SUM(agg.output_tokens), 0)::bigint,
			COALESCE(SUM(agg.cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(agg.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(agg.total_cost), 0),
			COALESCE(SUM(agg.actual_cost), 0),
			COALESCE(SUM(agg.duration_ms_sum), 0)::bigint,
			COALESCE(SUM(agg.duration_count), 0)::bigint
		FROM agg
		GROUP BY GROUPING SETS ((agg.is_today), ())
		UNION ALL
		SELECT
			TRUE,
			`+usageLogEffectivePlatformExpr+`,
			GROUPING(agg.is_today) = 1,
			COALESCE(BOOL_OR(agg.is_today), FALSE),
			COALESCE(SUM(agg.success_requests), 0)::bigint,
			COALESCE(SUM(agg.success_tokens), 0)::bigint,
			0::bigint, 0::bigint, 0::bigint,
			0::numeric,
			COALESCE(SUM(agg.success_actual_cost), 0),
			0::bigint, 0::bigint
		FROM agg
		LEFT JOIN groups g ON g.id = agg.group_id
		LEFT JOIN accounts a ON a.id = agg.account_id
		WHERE agg.success_requests > 0
		GROUP BY GROUPING SETS ((`+usageLogEffectivePlatformExpr+`, agg.is_today), (`+usageLogEffectivePlatformExpr+`))
		HAVING `+usageLogEffectivePlatformExpr+` IS NOT NULL AND `+usageLogEffectivePlatformExpr+` <> ''`, q.args...)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	allPlatforms = make(map[string]userRollupPlatformRow)
	todayPlatforms = make(map[string]userRollupPlatformRow)
	for rows.Next() {
		var isPlatform, isAll, isToday bool
		var platform string
		var t userRollupTotals
		if err = rows.Scan(&isPlatform, &platform, &isAll, &isToday,
			&t.requests, &t.input, &t.output, &t.cacheCreation, &t.cacheRead,
			&t.cost, &t.actualCost, &t.durationSum, &t.durationCount); err != nil {
			return
		}
		switch {
		case !isPlatform && isAll:
			total = t
		case !isPlatform && isToday:
			today = t
		case isPlatform && isAll:
			allPlatforms[platform] = userRollupPlatformRow{requests: t.requests, tokens: t.input, actualCost: t.actualCost}
		case isPlatform && isToday:
			todayPlatforms[platform] = userRollupPlatformRow{requests: t.requests, tokens: t.input, actualCost: t.actualCost}
		}
	}
	err = rows.Err()
	return
}

// ---- list ----

// tryUserRollupList 用汇总给出精确总数，明细照原 SQL 在同一快照查询；关联在提交后由调用方加载。
func (r *usageLogRepository) tryUserRollupList(ctx context.Context, filters UsageLogFilters, whereClause string, args []any, params pagination.PaginationParams) ([]service.UsageLog, *pagination.PaginationResult, bool, error) {
	if !userRollupListEligible(filters) {
		return nil, nil, false, nil
	}
	var logs []service.UsageLog
	var page *pagination.PaginationResult
	ok, err := r.withUserRollupRead(ctx, "list", func(s *userRollupSnapshot) error {
		owner := userRollupOwner{userID: filters.UserID, apiKeyID: filters.APIKeyID}
		q := &userRollupSQL{}
		src := q.source(owner, s.split(filters.StartTime, filters.EndTime, false))
		var total int64
		if err := scanSingleRow(ctx, s.tx, "SELECT COALESCE(SUM(s.requests), 0)::bigint FROM "+src+" s", q.args, &total); err != nil {
			return err
		}
		limitPos := len(args) + 1
		offsetPos := len(args) + 2
		listArgs := append(append([]any{}, args...), params.Limit(), params.Offset())
		query := fmt.Sprintf("SELECT %s FROM usage_logs %s ORDER BY %s LIMIT $%d OFFSET $%d", usageLogSelectColumns, whereClause, usageLogOrderBy(params), limitPos, offsetPos)
		var err error
		logs, err = s.repo.queryUsageLogs(ctx, query, listArgs...)
		if err != nil {
			return err
		}
		page = paginationResultFromTotal(total, params)
		return nil
	})
	if err != nil || !ok {
		return nil, nil, ok, err
	}
	return logs, page, true, nil
}
