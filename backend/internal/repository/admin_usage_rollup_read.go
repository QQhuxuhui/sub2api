package repository

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// 管理员仪表盘读取路径：全站统计复用用户小时汇总（见 user_usage_rollup_read.go）。
// 用独立开关控制，默认关闭；不适用时返回「不适用」，调用方照常走原查询。

const adminUsageRollupReadEnabledKey = "admin_usage_rollup_read_enabled"

// adminRollupReadKinds 是计数的四类查询，status 接口总是全部列出。
var adminRollupReadKinds = []string{"models", "groups", "users_trend", "users_ranking"}

var adminRollupReads = &adminRollupReadStats{counters: map[string]service.UsageRollupReadCounters{}}

// adminRollupReadStats 记录每类管理员查询实际读了什么，用于上线验收逐项确认命中汇总。
type adminRollupReadStats struct {
	mu       sync.Mutex
	counters map[string]service.UsageRollupReadCounters
}

func (s *adminRollupReadStats) hit(kind string, used userRollupRange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.counters[kind]
	switch {
	case !used.hasRollup:
		c.Raw++
	case used.readsRaw():
		c.Mixed++
	default:
		c.Rollup++
	}
	s.counters[kind] = c
}

func (s *adminRollupReadStats) fallback(kind, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.counters[kind]
	c.Fallback++
	c.LastFallbackReason = reason
	s.counters[kind] = c
}

func (s *adminRollupReadStats) snapshot() map[string]service.UsageRollupReadCounters {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]service.UsageRollupReadCounters, len(adminRollupReadKinds))
	for _, kind := range adminRollupReadKinds {
		out[kind] = s.counters[kind]
	}
	return out
}

// readsRaw 判断区间除汇总段外是否还要读原表（首尾补段或脏小时）。
func (rng userRollupRange) readsRaw() bool {
	return !rng.hasRollup || rng.qs == nil || rng.qs.Before(rng.a) ||
		rng.qe == nil || rng.qe.After(rng.b) || len(rng.dirty) > 0
}

// withOwnerRollupRead 按归属选择开关：全站统计用管理员开关并计数，其余沿用用户开关。
func (r *usageLogRepository) withOwnerRollupRead(ctx context.Context, owner userRollupOwner, kind string, fn func(s *userRollupSnapshot) error) (bool, error) {
	if !owner.allUsers {
		return r.withUserRollupRead(ctx, kind, fn)
	}
	var snap *userRollupSnapshot
	ok, reason, err := r.withRollupRead(ctx, adminUsageRollupReadEnabledKey, "admin "+kind, func(s *userRollupSnapshot) error {
		snap = s
		return fn(s)
	})
	switch {
	case err != nil:
	case ok:
		adminRollupReads.hit(kind, snap.used)
	default:
		adminRollupReads.fallback(kind, reason)
	}
	return ok, err
}

// tryAdminRollupUserTrend 对应 GetUserUsageTrend：先取区间内前 limit 名用户，再出各自的曲线。
func (r *usageLogRepository) tryAdminRollupUserTrend(ctx context.Context, startTime, endTime time.Time, granularity string, limit int, metric string) ([]UserUsageTrendPoint, bool, error) {
	const kind = "users_trend"
	if !userRollupWholeHourOffset(startTime) || !userRollupWholeHourOffset(endTime) {
		adminRollupReads.fallback(kind, userRollupReasonTimezone)
		return nil, false, nil
	}
	rankExpr := "SUM(tokens)"
	if metric == "actual_cost" {
		rankExpr = "SUM(actual_cost)"
	}
	owner := userRollupOwner{allUsers: true}
	var results []UserUsageTrendPoint
	ok, err := r.withOwnerRollupRead(ctx, owner, kind, func(s *userRollupSnapshot) error {
		q := &userRollupSQL{}
		src := q.source(owner, s.split(timePtr(startTime), timePtr(endTime), false))
		query := fmt.Sprintf(`
			WITH points AS MATERIALIZED (
				SELECT
					s.user_id,
					TO_CHAR(s.ts, '%s') AS bucket,
					SUM(s.requests) AS requests,
					SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens) AS tokens,
					SUM(s.total_cost) AS cost,
					SUM(s.actual_cost) AS actual_cost
				FROM %s s
				GROUP BY 1, 2
			),
			top_users AS (
				SELECT user_id
				FROM points
				GROUP BY user_id
				ORDER BY %s DESC, user_id ASC
				LIMIT %s
			)
			SELECT
				p.bucket,
				p.user_id,
				COALESCE(us.email, '') AS email,
				COALESCE(us.username, '') AS username,
				p.requests::bigint,
				p.tokens::bigint,
				p.cost,
				p.actual_cost
			FROM points p
			JOIN top_users t ON t.user_id = p.user_id
			LEFT JOIN users us ON us.id = p.user_id
			ORDER BY p.bucket ASC, p.tokens DESC, p.user_id ASC
		`, safeDateFormat(granularity), src, rankExpr, q.arg(limit))
		rows, err := s.tx.QueryContext(ctx, query, q.args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		results = make([]UserUsageTrendPoint, 0)
		for rows.Next() {
			var row UserUsageTrendPoint
			if err := rows.Scan(&row.Date, &row.UserID, &row.Email, &row.Username, &row.Requests, &row.Tokens, &row.Cost, &row.ActualCost); err != nil {
				return err
			}
			results = append(results, row)
		}
		return rows.Err()
	})
	if !ok || err != nil {
		return nil, false, err
	}
	return results, true, nil
}

// tryAdminRollupSpendingRanking 对应 GetUserSpendingRanking；总额是全部用户合计，不受 limit 影响。
func (r *usageLogRepository) tryAdminRollupSpendingRanking(ctx context.Context, startTime, endTime time.Time, limit int) (*UserSpendingRankingResponse, bool, error) {
	owner := userRollupOwner{allUsers: true}
	var result *UserSpendingRankingResponse
	ok, err := r.withOwnerRollupRead(ctx, owner, "users_ranking", func(s *userRollupSnapshot) error {
		q := &userRollupSQL{}
		src := q.source(owner, s.split(timePtr(startTime), timePtr(endTime), false))
		query := `
			WITH user_spend AS (
				SELECT
					s.user_id,
					SUM(s.actual_cost) AS actual_cost,
					SUM(s.requests) AS requests,
					SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens) AS tokens
				FROM ` + src + ` s
				GROUP BY s.user_id
			),
			ranked AS (
				SELECT
					user_id,
					actual_cost,
					requests,
					tokens,
					SUM(actual_cost) OVER () AS total_actual_cost,
					SUM(requests) OVER () AS total_requests,
					SUM(tokens) OVER () AS total_tokens
				FROM user_spend
				ORDER BY actual_cost DESC, tokens DESC, user_id ASC
				LIMIT ` + q.arg(limit) + `
			)
			SELECT
				k.user_id,
				COALESCE(us.email, '') AS email,
				COALESCE(us.username, '') AS username,
				k.actual_cost,
				k.requests::bigint,
				k.tokens::bigint,
				k.total_actual_cost,
				k.total_requests::bigint,
				k.total_tokens::bigint
			FROM ranked k
			LEFT JOIN users us ON us.id = k.user_id
			ORDER BY k.actual_cost DESC, k.tokens DESC, k.user_id ASC`
		rows, err := s.tx.QueryContext(ctx, query, q.args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		result = &UserSpendingRankingResponse{Ranking: make([]UserSpendingRankingItem, 0)}
		for rows.Next() {
			var row UserSpendingRankingItem
			if err := rows.Scan(&row.UserID, &row.Email, &row.Username, &row.ActualCost, &row.Requests, &row.Tokens,
				&result.TotalActualCost, &result.TotalRequests, &result.TotalTokens); err != nil {
				return err
			}
			result.Ranking = append(result.Ranking, row)
		}
		return rows.Err()
	})
	if !ok || err != nil {
		return nil, false, err
	}
	return result, true, nil
}
