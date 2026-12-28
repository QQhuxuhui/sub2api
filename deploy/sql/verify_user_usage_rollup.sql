-- 核对用户用量小时汇总与 usage_logs 是否逐行一致（只读，不依赖读取开关）。
-- 用法（起止为整点，左闭右开，建议一次不超过一天）：
--   psql -v ON_ERROR_STOP=1 -v start='2026-12-27 00:00+08' -v end='2026-12-28 00:00+08' -f verify_user_usage_rollup.sql
-- status=ok 且 diff_rows=0 为一致；not_checkable 表示区间未发布、已过期或含脏小时，追平后重试。
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
-- query:begin
WITH chk AS (
	SELECT st.published_until, st.retained_from,
		CASE
			WHEN :'end'::timestamptz <= :'start'::timestamptz
				OR date_trunc('hour', :'start'::timestamptz, 'UTC') <> :'start'::timestamptz
				OR date_trunc('hour', :'end'::timestamptz, 'UTC') <> :'end'::timestamptz THEN '起止必须是整点且止晚于起'
			WHEN st.published_until > NOW() THEN '水位位于未来'
			WHEN :'start'::timestamptz < st.retained_from THEN '起点早于 retained_from'
			WHEN :'end'::timestamptz > st.published_until THEN '终点晚于 published_until'
			WHEN EXISTS (
				SELECT 1 FROM usage_user_rollup_dirty_hours d
				WHERE d.bucket_start >= :'start'::timestamptz AND d.bucket_start < :'end'::timestamptz
			) THEN '区间含待重算的脏小时'
		END AS reason
	FROM (SELECT 1) one
	LEFT JOIN usage_user_rollup_state st ON st.id = 1
),
gate AS (
	SELECT CASE WHEN published_until IS NULL THEN '状态行不存在' ELSE reason END AS reason, published_until, retained_from FROM chk
),
raw AS (
	SELECT
		date_trunc('hour', ul.created_at, 'UTC') AS bucket_start,
		ul.user_id, ul.api_key_id, COALESCE(ul.group_id, 0) AS group_id, ul.account_id,
		COALESCE(NULLIF(TRIM(ul.requested_model), ''), ul.model) AS model,
		COUNT(*)::numeric AS requests,
		COALESCE(SUM(ul.input_tokens), 0)::numeric AS input_tokens,
		COALESCE(SUM(ul.output_tokens), 0)::numeric AS output_tokens,
		COALESCE(SUM(ul.cache_creation_tokens), 0)::numeric AS cache_creation_tokens,
		COALESCE(SUM(ul.cache_read_tokens), 0)::numeric AS cache_read_tokens,
		COALESCE(SUM(ul.total_cost), 0)::numeric AS total_cost,
		COALESCE(SUM(ul.actual_cost), 0)::numeric AS actual_cost,
		COALESCE(SUM(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1)), 0)::numeric AS account_cost,
		COALESCE(SUM(ul.duration_ms), 0)::numeric AS duration_ms_sum,
		COUNT(ul.duration_ms)::numeric AS duration_count,
		(COUNT(*) FILTER (WHERE ul.actual_cost > 0))::numeric AS success_requests,
		COALESCE(SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens) FILTER (WHERE ul.actual_cost > 0), 0)::numeric AS success_tokens,
		COALESCE(SUM(ul.actual_cost) FILTER (WHERE ul.actual_cost > 0), 0)::numeric AS success_actual_cost
	FROM usage_logs ul
	WHERE ul.created_at >= :'start'::timestamptz AND ul.created_at < :'end'::timestamptz
		AND (SELECT reason FROM gate) IS NULL
	GROUP BY 1, 2, 3, 4, 5, 6
),
rolled AS (
	SELECT * FROM usage_user_hourly_rollups r
	WHERE r.bucket_start >= :'start'::timestamptz AND r.bucket_start < :'end'::timestamptz
		AND (SELECT reason FROM gate) IS NULL
),
joined AS (
	SELECT
		a.requests AS raw_requests, b.requests AS rollup_requests,
		a.actual_cost AS raw_actual_cost, b.actual_cost AS rollup_actual_cost,
		(a.requests, a.input_tokens, a.output_tokens, a.cache_creation_tokens, a.cache_read_tokens,
		 a.total_cost, a.actual_cost, a.account_cost, a.duration_ms_sum, a.duration_count,
		 a.success_requests, a.success_tokens, a.success_actual_cost)
		IS DISTINCT FROM
		(b.requests::numeric, b.input_tokens::numeric, b.output_tokens::numeric, b.cache_creation_tokens::numeric, b.cache_read_tokens::numeric,
		 b.total_cost, b.actual_cost, b.account_cost, b.duration_ms_sum::numeric, b.duration_count::numeric,
		 b.success_requests::numeric, b.success_tokens::numeric, b.success_actual_cost) AS differs
	FROM raw a
	FULL JOIN rolled b USING (bucket_start, user_id, api_key_id, group_id, account_id, model)
)
SELECT
	CASE WHEN g.reason IS NOT NULL THEN 'not_checkable' WHEN t.diff_rows = 0 THEN 'ok' ELSE 'diff' END AS status,
	COALESCE(g.reason, '') AS reason,
	t.diff_rows, t.total_rows,
	t.raw_requests, t.rollup_requests, t.raw_actual_cost, t.rollup_actual_cost,
	g.retained_from, g.published_until
FROM gate g
CROSS JOIN (
	SELECT COUNT(*) FILTER (WHERE differs) AS diff_rows, COUNT(*) AS total_rows,
		COALESCE(SUM(raw_requests), 0) AS raw_requests, COALESCE(SUM(rollup_requests), 0) AS rollup_requests,
		COALESCE(SUM(raw_actual_cost), 0) AS raw_actual_cost, COALESCE(SUM(rollup_actual_cost), 0) AS rollup_actual_cost
	FROM joined
) t;
-- query:end
COMMIT;
