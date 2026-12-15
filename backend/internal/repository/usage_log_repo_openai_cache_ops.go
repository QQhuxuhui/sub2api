package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Queries of the operator cache page (service/openai_cache_ops.go).

// ListOpenAICacheOpsGroups aggregates OpenAI usage by (group, hour).
func (r *openAICacheStatsRepository) ListOpenAICacheOpsGroups(ctx context.Context, start, end time.Time) ([]service.OpenAICacheOpsGroupRow, error) {
	query := `
		SELECT group_id,
		       $1::timestamptz + FLOOR(EXTRACT(EPOCH FROM (created_at - $1::timestamptz)) / 3600) * INTERVAL '1 hour' AS hour,
		       COUNT(*),
		       COALESCE(SUM(input_tokens + cache_read_tokens + cache_creation_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0),
		       COALESCE(SUM(COALESCE(raw_cache_read_tokens, cache_read_tokens)), 0),
		       COALESCE(SUM(actual_cost), 0),
		       COUNT(*) FILTER (WHERE cache_read_tokens = 0 AND input_tokens + cache_read_tokens + cache_creation_tokens >= $3),
		       COUNT(*) FILTER (WHERE input_tokens + cache_read_tokens + cache_creation_tokens >= $3)
		FROM usage_logs
		WHERE created_at >= $1 AND created_at < $2
		  AND group_id IS NOT NULL
		  AND account_id IN (SELECT id FROM accounts WHERE platform = 'openai')
		  AND ` + openAICacheTextRequestPredicate + `
		GROUP BY group_id, hour
	`
	rows, err := r.sql.QueryContext(ctx, query, start, end, service.OpenAICacheOpsBigPrompt)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []service.OpenAICacheOpsGroupRow
	for rows.Next() {
		var g service.OpenAICacheOpsGroupRow
		if err := rows.Scan(&g.GroupID, &g.Hour, &g.Requests, &g.Prompt, &g.Shown, &g.Raw, &g.Revenue, &g.ZeroBig, &g.BigPrompt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ListOpenAICacheOpsBins reads, for one group, the lifted requests by
// permille of shown/reachable, the reachable totals and the revenue per
// shown cache token.
func (r *openAICacheStatsRepository) ListOpenAICacheOpsBins(ctx context.Context, groupID int64, start, end time.Time, opts service.OpenAICacheOpsBinsOptions) (service.OpenAICacheOpsBins, error) {
	var out service.OpenAICacheOpsBins
	args := []any{groupID, start, end}
	base := `
		FROM usage_logs
		WHERE group_id = $1 AND created_at >= $2 AND created_at < $3
		  AND cache_sim_reachable_tokens > 0
		  AND account_id IN (SELECT id FROM accounts WHERE platform = 'openai')
		  AND ` + openAICacheTextRequestPredicate
	// "Off" exceptions show the upstream's value whatever the strength: they
	// take no part in the estimate. A condition only for a non-empty list (an
	// empty array parameter must not reach <> ALL).
	if len(opts.ExcludeUsers) > 0 {
		args = append(args, pq.Array(opts.ExcludeUsers))
		base += fmt.Sprintf(" AND user_id <> ALL($%d)", len(args))
	}
	if len(opts.ExcludeAccounts) > 0 {
		args = append(args, pq.Array(opts.ExcludeAccounts))
		base += fmt.Sprintf(" AND account_id <> ALL($%d)", len(args))
	}
	lifted := `
		  AND cache_read_tokens > COALESCE(raw_cache_read_tokens, 0)`
	if opts.IncludeAll {
		// The simulated value stands, also below the upstream: every request
		// with a reachable value scales with the strength.
		lifted = ""
	}
	rows, err := r.sql.QueryContext(ctx, `
		SELECT LEAST(1000, FLOOR(cache_read_tokens * 1000.0 / cache_sim_reachable_tokens))::int AS bin,
		       COALESCE(SUM(cache_read_tokens), 0), COALESCE(SUM(cache_sim_reachable_tokens), 0)
		`+base+lifted+`
		GROUP BY bin`, args...)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var b service.OpenAICacheOpsBin
		if err := rows.Scan(&b.Permille, &b.Shown, &b.Reach); err != nil {
			return out, err
		}
		out.Bins = append(out.Bins, b)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	// Revenue per shown cache token: (input unit price − cache read unit
	// price) × the request's actual/total cost ratio, weighted by shown.
	var unitNum, unitDen sql.NullFloat64
	err = r.queryOneRow(ctx, `
		SELECT COALESCE(SUM(cache_sim_reachable_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0),
		       COALESCE(SUM(COALESCE(raw_cache_read_tokens, cache_read_tokens)), 0),
		       SUM(cache_read_tokens * u), SUM(cache_read_tokens) FILTER (WHERE u IS NOT NULL)
		FROM (
		  SELECT cache_sim_reachable_tokens, cache_read_tokens, raw_cache_read_tokens,
		         (input_cost / NULLIF(input_tokens, 0) - COALESCE(cache_read_cost / NULLIF(cache_read_tokens, 0), 0))
		           * COALESCE(actual_cost / NULLIF(total_cost, 0), 1) AS u
		  `+base+`
		) x`, args, &out.Reach, &out.ReachShown, &out.ReachRaw, &unitNum, &unitDen)
	if err != nil {
		return out, err
	}
	if unitNum.Valid && unitDen.Valid && unitDen.Float64 > 0 && unitNum.Float64 > 0 {
		out.Unit = unitNum.Float64 / unitDen.Float64
	}
	return out, nil
}

// GetOpenAICacheOpsHealth counts consecutive same-session pairs (Responses,
// under 5 minutes apart, prompts ≥ 1024) and the sudden drops among them.
func (r *openAICacheStatsRepository) GetOpenAICacheOpsHealth(ctx context.Context, groupID int64, start, end time.Time) (service.OpenAICacheOpsHealth, error) {
	var h service.OpenAICacheOpsHealth
	err := r.queryOneRow(ctx, `
		WITH s AS (
		  SELECT input_tokens + cache_read_tokens + cache_creation_tokens AS tot, cache_read_tokens AS shown,
		         LAG(input_tokens + cache_read_tokens + cache_creation_tokens) OVER w AS ptot,
		         LAG(cache_read_tokens) OVER w AS pshown,
		         EXTRACT(EPOCH FROM created_at - LAG(created_at) OVER w) AS gap
		  FROM usage_logs
		  WHERE group_id = $1 AND created_at >= $2 AND created_at < $3
		    AND COALESCE(session_id, '') <> ''
		    AND inbound_endpoint IN ('/v1/responses', '/responses', '/backend-api/codex/responses')
		    AND openai_ws_mode = false
		  WINDOW w AS (PARTITION BY api_key_id, session_id ORDER BY created_at, id)
		)
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE pshown > 0.5 * ptot AND shown < 0.1 * tot),
		       COUNT(*) FILTER (WHERE shown::numeric / tot < pshown::numeric / ptot - 0.2)
		FROM s
		WHERE ptot IS NOT NULL AND gap < 300 AND tot >= 1024 AND ptot >= 1024`, []any{groupID, start, end}, &h.Pairs, &h.Cliff, &h.Drop)
	return h, err
}

// ListOpenAICacheOpsNames returns active OpenAI groups, user e-mails and
// account names.
func (r *openAICacheStatsRepository) ListOpenAICacheOpsNames(ctx context.Context, userIDs, accountIDs []int64) (map[int64]string, map[int64]string, map[int64]string, error) {
	groups, users, accounts := map[int64]string{}, map[int64]string{}, map[int64]string{}
	load := func(dst map[int64]string, query string, args ...any) error {
		rows, err := r.sql.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			dst[id] = name
		}
		return rows.Err()
	}
	if err := load(groups, `SELECT id, name FROM groups WHERE platform = 'openai' AND deleted_at IS NULL AND status = 'active'`); err != nil {
		return nil, nil, nil, err
	}
	if len(userIDs) > 0 {
		if err := load(users, `SELECT id, COALESCE(NULLIF(username, ''), email) FROM users WHERE id = ANY($1)`, pq.Array(userIDs)); err != nil {
			return nil, nil, nil, err
		}
	}
	if len(accountIDs) > 0 {
		if err := load(accounts, `SELECT id, name FROM accounts WHERE id = ANY($1)`, pq.Array(accountIDs)); err != nil {
			return nil, nil, nil, err
		}
	}
	return groups, users, accounts, nil
}

// queryOneRow scans the single row of an aggregate query.
func (r *openAICacheStatsRepository) queryOneRow(ctx context.Context, query string, args []any, dest ...any) error {
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	return rows.Err()
}
