-- 用户仪表盘按小时预汇总。
-- 汇总表只在 [retained_from, published_until) 且不在脏小时表中的小时内与 usage_logs 一致；
-- 其余部分由读取方直接查 usage_logs 补齐。历史数据由后台作业分块回填。
-- usage_logs 上的触发器在已发布（或正在构建）的小时发生写入、修改、删除时记脏，
-- 只影响对应小时，不回退全局发布水位。

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS usage_user_hourly_rollups (
    bucket_start          TIMESTAMPTZ NOT NULL,
    user_id               BIGINT      NOT NULL,
    api_key_id            BIGINT      NOT NULL,
    group_id              BIGINT      NOT NULL,
    account_id            BIGINT      NOT NULL,
    model                 TEXT        NOT NULL,
    requests              BIGINT      NOT NULL DEFAULT 0,
    input_tokens          BIGINT      NOT NULL DEFAULT 0,
    output_tokens         BIGINT      NOT NULL DEFAULT 0,
    cache_creation_tokens BIGINT      NOT NULL DEFAULT 0,
    cache_read_tokens     BIGINT      NOT NULL DEFAULT 0,
    total_cost            NUMERIC     NOT NULL DEFAULT 0,
    actual_cost           NUMERIC     NOT NULL DEFAULT 0,
    account_cost          NUMERIC     NOT NULL DEFAULT 0,
    duration_ms_sum       BIGINT      NOT NULL DEFAULT 0,
    duration_count        BIGINT      NOT NULL DEFAULT 0,
    success_requests      BIGINT      NOT NULL DEFAULT 0,
    success_tokens        BIGINT      NOT NULL DEFAULT 0,
    success_actual_cost   NUMERIC     NOT NULL DEFAULT 0,
    PRIMARY KEY (bucket_start, user_id, api_key_id, group_id, account_id, model)
);

CREATE INDEX IF NOT EXISTS idx_usage_user_hourly_rollups_user_bucket
    ON usage_user_hourly_rollups (user_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_usage_user_hourly_rollups_api_key_bucket
    ON usage_user_hourly_rollups (api_key_id, bucket_start);

COMMENT ON TABLE usage_user_hourly_rollups IS '用户仪表盘按 UTC 整点聚合的用量；group_id 为 NULL 时记 0，model 为有效请求模型。';
COMMENT ON COLUMN usage_user_hourly_rollups.account_cost IS 'SUM(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1))。';
COMMENT ON COLUMN usage_user_hourly_rollups.duration_count IS 'COUNT(duration_ms)，与 duration_ms_sum 一起还原 AVG(duration_ms)。';
COMMENT ON COLUMN usage_user_hourly_rollups.success_requests IS 'actual_cost > 0 的请求数，用于平台拆分。';

CREATE TABLE IF NOT EXISTS usage_user_rollup_state (
    id              SMALLINT    PRIMARY KEY CHECK (id = 1),
    published_until TIMESTAMPTZ NOT NULL DEFAULT TIMESTAMPTZ '1970-01-01 00:00:00+00',
    retained_from   TIMESTAMPTZ NOT NULL DEFAULT TIMESTAMPTZ '1970-01-01 00:00:00+00',
    expired_before  TIMESTAMPTZ NOT NULL DEFAULT TIMESTAMPTZ '1970-01-01 00:00:00+00',
    building_until  TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE usage_user_rollup_state IS '用户小时汇总的单行状态。';
COMMENT ON COLUMN usage_user_rollup_state.published_until IS '已发布小时桶的排他上界（UTC 整点）。';
COMMENT ON COLUMN usage_user_rollup_state.retained_from IS '可读小时桶的起点（UTC 整点）；之前的数据只在 usage_logs。';
COMMENT ON COLUMN usage_user_rollup_state.expired_before IS '早于该时刻的 usage_logs 已超出保留期，其变更不记脏。';
COMMENT ON COLUMN usage_user_rollup_state.building_until IS '进行中向前构建的目标上界；没有构建时为 NULL。';

INSERT INTO usage_user_rollup_state (id) VALUES (1) ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS usage_user_rollup_dirty_hours (
    bucket_start TIMESTAMPTZ PRIMARY KEY,
    gen          BIGINT      NOT NULL DEFAULT 1,
    marked_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE usage_user_rollup_dirty_hours IS '源记录已变化、汇总待重算的小时；gen 每次记脏递增，重算只删除与读取时 gen 相同的行。';

-- 按 bucket_start 升序记脏，避免两个事务以相反顺序锁同一批小时而死锁。
CREATE OR REPLACE FUNCTION mark_user_usage_rollup_dirty_hours(hours TIMESTAMPTZ[])
RETURNS INTEGER
LANGUAGE plpgsql
AS $$
DECLARE
    affected INTEGER;
BEGIN
    IF hours IS NULL OR cardinality(hours) = 0 THEN
        RETURN 0;
    END IF;
    INSERT INTO usage_user_rollup_dirty_hours AS d (bucket_start, gen, marked_at)
    SELECT h, 1, NOW()
    FROM (SELECT DISTINCT unnest(hours) AS h) s
    WHERE h IS NOT NULL
    ORDER BY h
    ON CONFLICT (bucket_start) DO UPDATE
        SET gen = d.gen + 1,
            marked_at = NOW();
    GET DIAGNOSTICS affected = ROW_COUNT;
    RETURN affected;
END;
$$;

-- INSERT 语句级触发器：每个批量 INSERT 只读一次状态行（FOR KEY SHARE）；
-- 正常写入落在 published_until 之后，不写任何行。
CREATE OR REPLACE FUNCTION user_usage_rollup_after_insert()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    st_published TIMESTAMPTZ;
    st_retained TIMESTAMPTZ;
    st_expired TIMESTAMPTZ;
    st_building TIMESTAMPTZ;
    mark_limit TIMESTAMPTZ;
    hours TIMESTAMPTZ[];
BEGIN
    SELECT published_until, retained_from, expired_before, building_until
    INTO st_published, st_retained, st_expired, st_building
    FROM usage_user_rollup_state
    WHERE id = 1
    FOR KEY SHARE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;

    mark_limit := GREATEST(st_published, COALESCE(st_building, st_published));
    IF mark_limit <= st_retained THEN
        RETURN NULL;
    END IF;

    SELECT array_agg(DISTINCT date_trunc('hour', created_at, 'UTC'))
    INTO hours
    FROM inserted_usage_logs
    WHERE created_at >= st_expired
        AND created_at >= st_retained
        AND created_at < mark_limit;

    IF hours IS NOT NULL THEN
        PERFORM mark_user_usage_rollup_dirty_hours(hours);
    END IF;
    RETURN NULL;
END;
$$;

-- UPDATE / DELETE 语句级触发器：从转换表收集本语句涉及的全部小时，按升序一次记脏。
-- 不用行级触发器：逐行记脏的加锁顺序取决于行顺序，两个事务反序批量修改会死锁。
-- 分区表上跨分区移动的行出现在 UPDATE 的转换表中（不会触发语句级 INSERT/DELETE），同样覆盖。
-- UPDATE 只统计影响汇总的列确有变化的行。
CREATE OR REPLACE FUNCTION user_usage_rollup_after_update()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    st_published TIMESTAMPTZ;
    st_retained TIMESTAMPTZ;
    st_expired TIMESTAMPTZ;
    st_building TIMESTAMPTZ;
    mark_limit TIMESTAMPTZ;
    hours TIMESTAMPTZ[];
BEGIN
    SELECT published_until, retained_from, expired_before, building_until
    INTO st_published, st_retained, st_expired, st_building
    FROM usage_user_rollup_state
    WHERE id = 1
    FOR KEY SHARE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;

    mark_limit := GREATEST(st_published, COALESCE(st_building, st_published));
    IF mark_limit <= st_retained THEN
        RETURN NULL;
    END IF;

    WITH changed AS (
        SELECT o.created_at AS old_at, n.created_at AS new_at
        FROM old_usage_logs o
        JOIN new_usage_logs n ON n.id = o.id
        WHERE (o.created_at, o.user_id, o.api_key_id, o.group_id, o.account_id, o.model, o.requested_model,
               o.input_tokens, o.output_tokens, o.cache_creation_tokens, o.cache_read_tokens,
               o.total_cost, o.actual_cost, o.account_stats_cost, o.account_rate_multiplier, o.duration_ms)
            IS DISTINCT FROM
              (n.created_at, n.user_id, n.api_key_id, n.group_id, n.account_id, n.model, n.requested_model,
               n.input_tokens, n.output_tokens, n.cache_creation_tokens, n.cache_read_tokens,
               n.total_cost, n.actual_cost, n.account_stats_cost, n.account_rate_multiplier, n.duration_ms)
    ),
    touched AS (
        SELECT old_at AS at FROM changed
        UNION ALL
        SELECT new_at FROM changed
    )
    SELECT array_agg(DISTINCT date_trunc('hour', at, 'UTC'))
    INTO hours
    FROM touched
    WHERE at >= st_expired
        AND at >= st_retained
        AND at < mark_limit;

    IF hours IS NOT NULL THEN
        PERFORM mark_user_usage_rollup_dirty_hours(hours);
    END IF;
    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION user_usage_rollup_after_delete()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    st_published TIMESTAMPTZ;
    st_retained TIMESTAMPTZ;
    st_expired TIMESTAMPTZ;
    st_building TIMESTAMPTZ;
    mark_limit TIMESTAMPTZ;
    hours TIMESTAMPTZ[];
BEGIN
    SELECT published_until, retained_from, expired_before, building_until
    INTO st_published, st_retained, st_expired, st_building
    FROM usage_user_rollup_state
    WHERE id = 1
    FOR KEY SHARE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;

    mark_limit := GREATEST(st_published, COALESCE(st_building, st_published));
    IF mark_limit <= st_retained THEN
        RETURN NULL;
    END IF;

    SELECT array_agg(DISTINCT date_trunc('hour', created_at, 'UTC'))
    INTO hours
    FROM old_usage_logs
    WHERE created_at >= st_expired
        AND created_at >= st_retained
        AND created_at < mark_limit;

    IF hours IS NOT NULL THEN
        PERFORM mark_user_usage_rollup_dirty_hours(hours);
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS usage_logs_user_rollup_insert ON usage_logs;
CREATE TRIGGER usage_logs_user_rollup_insert
AFTER INSERT ON usage_logs
REFERENCING NEW TABLE AS inserted_usage_logs
FOR EACH STATEMENT
EXECUTE FUNCTION user_usage_rollup_after_insert();

DROP TRIGGER IF EXISTS usage_logs_user_rollup_delete ON usage_logs;
CREATE TRIGGER usage_logs_user_rollup_delete
AFTER DELETE ON usage_logs
REFERENCING OLD TABLE AS old_usage_logs
FOR EACH STATEMENT
EXECUTE FUNCTION user_usage_rollup_after_delete();

DROP TRIGGER IF EXISTS usage_logs_user_rollup_update ON usage_logs;
CREATE TRIGGER usage_logs_user_rollup_update
AFTER UPDATE ON usage_logs
REFERENCING OLD TABLE AS old_usage_logs NEW TABLE AS new_usage_logs
FOR EACH STATEMENT
EXECUTE FUNCTION user_usage_rollup_after_update();


-- 区间记脏：把与 [range_from, range_to) 相交的小时与可读区间求交后记脏。
-- include_building 为 true 时上界覆盖进行中构建（分区 DROP 用），否则只覆盖已发布区间（管理重算用）。
CREATE OR REPLACE FUNCTION mark_user_usage_rollup_dirty_range(range_from TIMESTAMPTZ, range_to TIMESTAMPTZ, include_building BOOLEAN)
RETURNS INTEGER
LANGUAGE plpgsql
AS $$
DECLARE
    st_published TIMESTAMPTZ;
    st_retained TIMESTAMPTZ;
    st_building TIMESTAMPTZ;
    upper_limit TIMESTAMPTZ;
    lo TIMESTAMPTZ;
    hi TIMESTAMPTZ;
    hours TIMESTAMPTZ[];
BEGIN
    IF range_from IS NULL OR range_to IS NULL OR range_from >= range_to THEN
        RETURN 0;
    END IF;

    SELECT published_until, retained_from, building_until
    INTO st_published, st_retained, st_building
    FROM usage_user_rollup_state
    WHERE id = 1
    FOR KEY SHARE;
    IF NOT FOUND THEN
        RETURN 0;
    END IF;

    upper_limit := st_published;
    IF include_building THEN
        upper_limit := GREATEST(st_published, COALESCE(st_building, st_published));
    END IF;

    lo := GREATEST(date_trunc('hour', range_from, 'UTC'), st_retained);
    hi := date_trunc('hour', range_to, 'UTC');
    IF hi < range_to THEN
        hi := hi + INTERVAL '1 hour';
    END IF;
    hi := LEAST(hi, upper_limit);
    IF lo >= hi THEN
        RETURN 0;
    END IF;

    SELECT array_agg(h ORDER BY h)
    INTO hours
    FROM generate_series(lo, hi - INTERVAL '1 hour', INTERVAL '1 hour') AS h;
    RETURN mark_user_usage_rollup_dirty_hours(hours);
END;
$$;

-- 保留期推进：单个语句内持状态行 FOR UPDATE，推进下界、作废被越过的构建登记，并清理过期汇总与脏小时。
CREATE OR REPLACE FUNCTION expire_user_usage_rollups_before(cutoff TIMESTAMPTZ)
RETURNS VOID
LANGUAGE plpgsql
AS $$
DECLARE
    st_published TIMESTAMPTZ;
    st_retained TIMESTAMPTZ;
    st_expired TIMESTAMPTZ;
    new_expired TIMESTAMPTZ;
    new_retained TIMESTAMPTZ;
    cutoff_hour TIMESTAMPTZ;
BEGIN
    IF cutoff IS NULL THEN
        RETURN;
    END IF;

    SELECT published_until, retained_from, expired_before
    INTO st_published, st_retained, st_expired
    FROM usage_user_rollup_state
    WHERE id = 1
    FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    new_expired := GREATEST(st_expired, cutoff);
    cutoff_hour := date_trunc('hour', cutoff, 'UTC');
    IF cutoff_hour < cutoff THEN
        cutoff_hour := cutoff_hour + INTERVAL '1 hour';
    END IF;
    new_retained := GREATEST(st_retained, cutoff_hour);

    IF new_expired = st_expired AND new_retained = st_retained THEN
        RETURN;
    END IF;

    UPDATE usage_user_rollup_state
    SET expired_before = new_expired,
        retained_from = new_retained,
        published_until = GREATEST(published_until, new_retained),
        building_until = CASE WHEN new_retained <> st_retained THEN NULL ELSE building_until END,
        updated_at = NOW()
    WHERE id = 1;

    DELETE FROM usage_user_hourly_rollups WHERE bucket_start < new_retained;
    DELETE FROM usage_user_rollup_dirty_hours WHERE bucket_start < new_retained;
END;
$$;
