-- 在同一快照内对照管理员四类统计的新旧查询结果（只读，不依赖读取开关）。
-- 先用 verify_user_usage_rollup.sql 确认该区间 status=ok，再用同样的起止运行本脚本：
--   psql -v ON_ERROR_STOP=1 -v start='2026-12-27 00:00+08' -v end='2026-12-28 00:00+08' -f compare_admin_usage_rollup.sql
-- 每行 diff_rows 都应为 0。用户趋势分别按 tokens 与 actual_cost 取前 12 名；排行含全部用户合计。
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
-- query:begin
WITH models_old AS MATERIALIZED (
	SELECT COALESCE(NULLIF(TRIM(ul.requested_model), ''), ul.model) AS dim, COUNT(*)::numeric AS requests, SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens)::numeric AS tokens,
		SUM(ul.total_cost)::numeric AS cost, SUM(ul.actual_cost)::numeric AS actual_cost, SUM(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1))::numeric AS account_cost
	FROM usage_logs ul WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz GROUP BY 1
),
models_new AS MATERIALIZED (
	SELECT r.model AS dim, SUM(r.requests)::numeric AS requests, SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens)::numeric AS tokens,
		SUM(r.total_cost)::numeric AS cost, SUM(r.actual_cost)::numeric AS actual_cost, SUM(r.account_cost)::numeric AS account_cost
	FROM usage_user_hourly_rollups r WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz GROUP BY 1
),
groups_old AS MATERIALIZED (
	SELECT COALESCE(ul.group_id, 0) AS dim, COUNT(*)::numeric AS requests, SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens)::numeric AS tokens,
		SUM(ul.total_cost)::numeric AS cost, SUM(ul.actual_cost)::numeric AS actual_cost, SUM(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1))::numeric AS account_cost
	FROM usage_logs ul WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz GROUP BY 1
),
groups_new AS MATERIALIZED (
	SELECT r.group_id AS dim, SUM(r.requests)::numeric AS requests, SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens)::numeric AS tokens,
		SUM(r.total_cost)::numeric AS cost, SUM(r.actual_cost)::numeric AS actual_cost, SUM(r.account_cost)::numeric AS account_cost
	FROM usage_user_hourly_rollups r WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz GROUP BY 1
),
trend_tokens_old AS MATERIALIZED (
	SELECT TO_CHAR(ul.created_at, 'YYYY-MM-DD HH24:00') AS bucket, ul.user_id, COUNT(*)::numeric AS requests, SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens)::numeric AS tokens,
		SUM(ul.total_cost)::numeric AS cost, SUM(ul.actual_cost)::numeric AS actual_cost
	FROM usage_logs ul
	WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz AND ul.user_id IN (
		SELECT ul.user_id FROM usage_logs ul WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz
		GROUP BY ul.user_id ORDER BY SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens) DESC, ul.user_id ASC LIMIT 12)
	GROUP BY 1, 2
),
trend_tokens_new AS MATERIALIZED (
	SELECT TO_CHAR(r.bucket_start, 'YYYY-MM-DD HH24:00') AS bucket, r.user_id, SUM(r.requests)::numeric AS requests, SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens)::numeric AS tokens,
		SUM(r.total_cost)::numeric AS cost, SUM(r.actual_cost)::numeric AS actual_cost
	FROM usage_user_hourly_rollups r
	WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz AND r.user_id IN (
		SELECT r.user_id FROM usage_user_hourly_rollups r WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz
		GROUP BY r.user_id ORDER BY SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens) DESC, r.user_id ASC LIMIT 12)
	GROUP BY 1, 2
),
trend_cost_old AS MATERIALIZED (
	SELECT TO_CHAR(ul.created_at, 'YYYY-MM-DD HH24:00') AS bucket, ul.user_id, COUNT(*)::numeric AS requests, SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens)::numeric AS tokens,
		SUM(ul.total_cost)::numeric AS cost, SUM(ul.actual_cost)::numeric AS actual_cost
	FROM usage_logs ul
	WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz AND ul.user_id IN (
		SELECT ul.user_id FROM usage_logs ul WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz
		GROUP BY ul.user_id ORDER BY SUM(ul.actual_cost) DESC, ul.user_id ASC LIMIT 12)
	GROUP BY 1, 2
),
trend_cost_new AS MATERIALIZED (
	SELECT TO_CHAR(r.bucket_start, 'YYYY-MM-DD HH24:00') AS bucket, r.user_id, SUM(r.requests)::numeric AS requests, SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens)::numeric AS tokens,
		SUM(r.total_cost)::numeric AS cost, SUM(r.actual_cost)::numeric AS actual_cost
	FROM usage_user_hourly_rollups r
	WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz AND r.user_id IN (
		SELECT r.user_id FROM usage_user_hourly_rollups r WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz
		GROUP BY r.user_id ORDER BY SUM(r.actual_cost) DESC, r.user_id ASC LIMIT 12)
	GROUP BY 1, 2
),
ranking_old AS MATERIALIZED (
	SELECT u.*, ROW_NUMBER() OVER (ORDER BY u.actual_cost DESC, u.tokens DESC, u.user_id ASC) AS position,
		SUM(u.actual_cost) OVER () AS total_actual_cost, SUM(u.requests) OVER () AS total_requests, SUM(u.tokens) OVER () AS total_tokens
	FROM (
		SELECT ul.user_id, SUM(ul.actual_cost)::numeric AS actual_cost, COUNT(*)::numeric AS requests, SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens)::numeric AS tokens
		FROM usage_logs ul WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz GROUP BY ul.user_id
	) u ORDER BY u.actual_cost DESC, u.tokens DESC, u.user_id ASC LIMIT 12
),
ranking_new AS MATERIALIZED (
	SELECT u.*, ROW_NUMBER() OVER (ORDER BY u.actual_cost DESC, u.tokens DESC, u.user_id ASC) AS position,
		SUM(u.actual_cost) OVER () AS total_actual_cost, SUM(u.requests) OVER () AS total_requests, SUM(u.tokens) OVER () AS total_tokens
	FROM (
		SELECT r.user_id, SUM(r.actual_cost)::numeric AS actual_cost, SUM(r.requests)::numeric AS requests, SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens)::numeric AS tokens
		FROM usage_user_hourly_rollups r WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz GROUP BY r.user_id
	) u ORDER BY u.actual_cost DESC, u.tokens DESC, u.user_id ASC LIMIT 12
)
SELECT 'models' AS query, (SELECT COUNT(*) FROM models_old) AS old_rows, (SELECT COUNT(*) FROM models_new) AS new_rows,
	(SELECT COUNT(*) FROM ((TABLE models_old EXCEPT ALL TABLE models_new) UNION ALL (TABLE models_new EXCEPT ALL TABLE models_old)) d) AS diff_rows
UNION ALL
SELECT 'groups' AS query, (SELECT COUNT(*) FROM groups_old) AS old_rows, (SELECT COUNT(*) FROM groups_new) AS new_rows,
	(SELECT COUNT(*) FROM ((TABLE groups_old EXCEPT ALL TABLE groups_new) UNION ALL (TABLE groups_new EXCEPT ALL TABLE groups_old)) d) AS diff_rows
UNION ALL
SELECT 'trend_tokens' AS query, (SELECT COUNT(*) FROM trend_tokens_old) AS old_rows, (SELECT COUNT(*) FROM trend_tokens_new) AS new_rows,
	(SELECT COUNT(*) FROM ((TABLE trend_tokens_old EXCEPT ALL TABLE trend_tokens_new) UNION ALL (TABLE trend_tokens_new EXCEPT ALL TABLE trend_tokens_old)) d) AS diff_rows
UNION ALL
SELECT 'trend_cost' AS query, (SELECT COUNT(*) FROM trend_cost_old) AS old_rows, (SELECT COUNT(*) FROM trend_cost_new) AS new_rows,
	(SELECT COUNT(*) FROM ((TABLE trend_cost_old EXCEPT ALL TABLE trend_cost_new) UNION ALL (TABLE trend_cost_new EXCEPT ALL TABLE trend_cost_old)) d) AS diff_rows
UNION ALL
SELECT 'ranking' AS query, (SELECT COUNT(*) FROM ranking_old) AS old_rows, (SELECT COUNT(*) FROM ranking_new) AS new_rows,
	(SELECT COUNT(*) FROM ((TABLE ranking_old EXCEPT ALL TABLE ranking_new) UNION ALL (TABLE ranking_new EXCEPT ALL TABLE ranking_old)) d) AS diff_rows;
-- query:end
COMMIT;
