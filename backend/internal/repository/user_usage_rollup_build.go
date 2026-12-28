package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// 用户仪表盘小时汇总的构建、重算与保留期维护。
//
// 不变式：对 [retained_from, published_until) 内且不在脏小时表中的小时 h，
// usage_user_hourly_rollups 中 h 的行等于同一快照下 usage_logs 中 created_at ∈ h 的聚合。
// 读取方在汇总不可用的部分直接查 usage_logs 补齐。
//
// 并发模型与分组日汇总（迁移 251）相同：usage_logs 写入的触发器持状态行 FOR KEY SHARE 直到提交，
// 登记与发布持 FOR UPDATE，因此在途写入要么先提交、被随后的构建快照看到，要么看到 building_until 并记脏。

const (
	userUsageRollupBuildLockSQL   = "SELECT pg_try_advisory_lock(hashtext('usage_user_hourly_rollups:build'))"
	userUsageRollupBuildUnlockSQL = "SELECT pg_advisory_unlock(hashtext('usage_user_hourly_rollups:build'))"

	// userUsageRollupSettleDelay 让异步批量写入先落库再发布，减少整点之后的记脏。
	userUsageRollupSettleDelay = 5 * time.Minute
	// userUsageRollupStepTimeout 是单块构建或单批重算的上限。
	userUsageRollupStepTimeout = 45 * time.Second

	userUsageRollupMaxChunkHours = 24
	userUsageRollupMaxDirtyBatch = 24
)

var (
	// 分块大小在进程内自适应：超时减半（最小 1），成功翻倍（不超过上限）。
	userUsageRollupChunkHours atomic.Int32
	userUsageRollupDirtyBatch atomic.Int32

	errUserUsageRollupBuildPreempted = errors.New("用户用量小时汇总构建登记已被替换")
)

func init() {
	userUsageRollupChunkHours.Store(userUsageRollupMaxChunkHours)
	userUsageRollupDirtyBatch.Store(userUsageRollupMaxDirtyBatch)
}

func userUsageRollupHour(t time.Time) time.Time {
	return t.UTC().Truncate(time.Hour)
}

func userUsageRollupCeilHour(t time.Time) time.Time {
	h := userUsageRollupHour(t)
	if h.Before(t.UTC()) {
		h = h.Add(time.Hour)
	}
	return h
}

// userUsageRollupTarget 是本次构建要发布到的上界。
func userUsageRollupTarget(now time.Time) time.Time {
	return userUsageRollupHour(now.Add(-userUsageRollupSettleDelay))
}

// isUserUsageRollupMissing 判断错误是否因汇总对象不存在（未执行迁移 264 的库，如部分测试夹具）。
func isUserUsageRollupMissing(err error) bool {
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		return false
	}
	// 42P01 undefined_table, 42883 undefined_function
	return pqErr.Code == "42P01" || pqErr.Code == "42883"
}

// expireUserUsageRollupsBefore 推进用户小时汇总的保留下界并清理过期汇总，单个语句内完成。
func expireUserUsageRollupsBefore(ctx context.Context, q sqlExecutor, cutoff time.Time) error {
	if _, err := q.ExecContext(ctx, "SELECT expire_user_usage_rollups_before($1)", cutoff.UTC()); err != nil {
		if isUserUsageRollupMissing(err) {
			return nil
		}
		return fmt.Errorf("推进用户用量小时汇总保留下界: %w", err)
	}
	return nil
}

// markUserUsageRollupsDirtyForDroppedPartition 在 DROP 分区的同一事务内，把分区中仍在保留期的记录所在小时记脏，
// 上界覆盖进行中的构建。分区上界由名称推出并放宽 1 天以覆盖分区创建时的会话时区偏移；多记的小时只会多算一次。
func markUserUsageRollupsDirtyForDroppedPartition(ctx context.Context, q sqlExecutor, partitionName string, earliestRetained time.Time) error {
	upper := earliestRetained.UTC().AddDate(0, 2, 0)
	if month, err := time.Parse("200601", strings.TrimPrefix(partitionName, "usage_logs_")); err == nil {
		upper = month.UTC().AddDate(0, 1, 1)
	}
	if !upper.After(earliestRetained) {
		upper = earliestRetained.Add(time.Hour)
	}
	if _, err := q.ExecContext(ctx,
		"SELECT mark_user_usage_rollup_dirty_range($1, $2, TRUE)",
		earliestRetained.UTC(), upper.UTC(),
	); err != nil {
		if isUserUsageRollupMissing(err) {
			return nil
		}
		return fmt.Errorf("分区删除后标记用户用量小时汇总: %w", err)
	}
	return nil
}

// MarkUserUsageRollupsDirty 把与 [start, end) 相交且已发布的小时记脏，返回记脏的小时数。
func (r *dashboardAggregationRepository) MarkUserUsageRollupsDirty(ctx context.Context, start, end time.Time) (int64, error) {
	if r == nil || r.sql == nil {
		return 0, service.ErrUserUsageRollupUnavailable
	}
	var marked int64
	if err := scanSingleRow(ctx, r.sql,
		"SELECT mark_user_usage_rollup_dirty_range($1, $2, FALSE)",
		[]any{start.UTC(), end.UTC()}, &marked,
	); err != nil {
		return 0, fmt.Errorf("标记用户用量小时汇总待重算: %w", err)
	}
	return marked, nil
}

// GetUserUsageRollupStatus 读取用户小时汇总状态。
func (r *dashboardAggregationRepository) GetUserUsageRollupStatus(ctx context.Context, now time.Time) (*service.UserUsageRollupStatus, error) {
	if r == nil || r.sql == nil {
		return nil, service.ErrUserUsageRollupUnavailable
	}
	status := &service.UserUsageRollupStatus{Target: userUsageRollupTarget(now)}
	var building sql.NullTime
	var nowDB time.Time
	if err := scanSingleRow(ctx, r.sql, `
		SELECT published_until, retained_from, expired_before, building_until,
			(SELECT COUNT(*) FROM usage_user_rollup_dirty_hours),
			COALESCE((SELECT TRIM(value) = 'true' FROM settings WHERE key = $1), FALSE),
			COALESCE((SELECT TRIM(value) = 'true' FROM settings WHERE key = $2), FALSE),
			NOW()
		FROM usage_user_rollup_state
		WHERE id = 1
	`, []any{userUsageRollupReadEnabledKey, adminUsageRollupReadEnabledKey},
		&status.PublishedUntil, &status.RetainedFrom, &status.ExpiredBefore, &building,
		&status.DirtyHours, &status.ReadEnabled, &status.AdminReadEnabled, &nowDB,
	); err != nil {
		return nil, fmt.Errorf("读取用户用量小时汇总状态: %w", err)
	}
	status.PublishedUntil = status.PublishedUntil.UTC()
	status.RetainedFrom = status.RetainedFrom.UTC()
	status.ExpiredBefore = status.ExpiredBefore.UTC()
	if building.Valid {
		b := building.Time.UTC()
		status.BuildingUntil = &b
	}
	status.AdminReads = adminRollupReads.snapshot()
	status.CaughtUp = userRollupWatermarkValid(status.PublishedUntil, status.RetainedFrom, nowDB) &&
		!status.PublishedUntil.Before(status.Target) &&
		status.BuildingUntil == nil && status.DirtyHours == 0
	return status, nil
}

// SyncUserUsageRollups 先向前构建到 target，再重算脏小时；受 ctx 截止约束，未完成的部分留给下一次。
func (r *dashboardAggregationRepository) SyncUserUsageRollups(ctx context.Context, now time.Time) error {
	if r == nil || r.sql == nil {
		return nil
	}
	target := userUsageRollupTarget(now)
	db, ok := r.sql.(*sql.DB)
	if !ok {
		return syncUserUsageRollupSteps(ctx, func(ctx context.Context, fn func(q sqlExecutor) error) error {
			return fn(r.sql)
		}, target, now)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	var locked bool
	if err := scanSingleRow(ctx, conn, userUsageRollupBuildLockSQL, nil, &locked); err != nil {
		discardGroupUsageRollupBuildConn(conn)
		return fmt.Errorf("获取用户用量小时汇总构建锁: %w", err)
	}
	if !locked {
		return conn.Close()
	}
	defer releaseUserUsageRollupBuildLock(conn)

	return syncUserUsageRollupSteps(ctx, func(ctx context.Context, fn func(q sqlExecutor) error) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}, target, now)
}

func releaseUserUsageRollupBuildLock(conn *sql.Conn) {
	unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var unlocked bool
	if err := scanSingleRow(unlockCtx, conn, userUsageRollupBuildUnlockSQL, nil, &unlocked); err != nil || !unlocked {
		discardGroupUsageRollupBuildConn(conn)
		return
	}
	_ = conn.Close()
}

type userUsageRollupTxRunner func(ctx context.Context, fn func(q sqlExecutor) error) error

func syncUserUsageRollupSteps(ctx context.Context, run userUsageRollupTxRunner, target, now time.Time) error {
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		advanced, err := buildUserUsageRollupChunk(ctx, run, target, now)
		if err != nil {
			return err
		}
		if !advanced {
			break
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		processed, err := recomputeUserUsageRollupDirtyBatch(ctx, run)
		if err != nil {
			return err
		}
		if processed == 0 {
			return nil
		}
	}
}

// userUsageRollupBuildPlan 是一块向前构建：用 [rowsFrom, chunkEnd) 的 usage_logs 重算 [start, chunkEnd) 的小时桶。
type userUsageRollupBuildPlan struct {
	start    time.Time
	chunkEnd time.Time
	retained time.Time
	rowsFrom time.Time
}

// stepContext 为单块构建或单批重算限时，不超过调用方剩余预算。
func userUsageRollupStepContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, userUsageRollupStepTimeout)
}

func isUserUsageRollupStepTimeout(parent context.Context, err error) bool {
	if parent.Err() != nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pqErr *pq.Error
	// 57014 query_canceled：语句因上下文截止被取消。
	return errors.As(err, &pqErr) && pqErr.Code == "57014"
}

// buildUserUsageRollupChunk 执行一块向前构建，返回是否推进了发布水位。
func buildUserUsageRollupChunk(ctx context.Context, run userUsageRollupTxRunner, target, now time.Time) (bool, error) {
	var plan *userUsageRollupBuildPlan
	if err := run(ctx, func(q sqlExecutor) error {
		var err error
		plan, err = beginUserUsageRollupBuild(ctx, q, target, now)
		return err
	}); err != nil {
		if isUserUsageRollupMissing(err) {
			return false, nil
		}
		return false, err
	}
	if plan == nil {
		return false, nil
	}

	stepCtx, cancel := userUsageRollupStepContext(ctx)
	err := run(stepCtx, func(q sqlExecutor) error {
		return computeUserUsageRollupChunk(stepCtx, q, plan)
	})
	cancel()
	if err != nil {
		if errors.Is(err, errUserUsageRollupBuildPreempted) {
			return false, nil
		}
		if isUserUsageRollupStepTimeout(ctx, err) {
			shrinkUserUsageRollupCounter(&userUsageRollupChunkHours)
			return false, nil
		}
		return false, err
	}

	var published bool
	if err := run(ctx, func(q sqlExecutor) error {
		var err error
		published, err = publishUserUsageRollupChunk(ctx, q, plan)
		return err
	}); err != nil {
		return false, err
	}
	if published {
		growUserUsageRollupCounter(&userUsageRollupChunkHours, userUsageRollupMaxChunkHours)
	}
	return published, nil
}

func shrinkUserUsageRollupCounter(counter *atomic.Int32) {
	for {
		current := counter.Load()
		next := current / 2
		if next < 1 {
			next = 1
		}
		if counter.CompareAndSwap(current, next) {
			return
		}
	}
}

func growUserUsageRollupCounter(counter *atomic.Int32, limit int32) {
	for {
		current := counter.Load()
		next := current * 2
		if next > limit {
			next = limit
		}
		if next == current || counter.CompareAndSwap(current, next) {
			return
		}
	}
}

// beginUserUsageRollupBuild 在 FOR UPDATE 下确定本块区间并登记 building_until；已追平时清除残留登记并返回 nil。
func beginUserUsageRollupBuild(ctx context.Context, q sqlExecutor, target, now time.Time) (*userUsageRollupBuildPlan, error) {
	var published, retained, expired time.Time
	var building sql.NullTime
	if err := scanSingleRow(ctx, q, `
		SELECT published_until, retained_from, expired_before, building_until
		FROM usage_user_rollup_state
		WHERE id = 1
		FOR UPDATE
	`, nil, &published, &retained, &expired, &building); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取用户用量小时汇总状态: %w", err)
	}
	published, retained, expired = published.UTC(), retained.UTC(), expired.UTC()
	origPublished, origRetained := published, retained

	if published.After(now) {
		return nil, fmt.Errorf("用户用量小时汇总水位位于未来: %s", published.Format(time.RFC3339))
	}

	if !published.After(retained) {
		// 首次构建（或保留期推进后清空）：从现存最早记录所在小时开始，且不早于保留下界所在整点。
		var earliest sql.NullTime
		if err := scanSingleRow(ctx, q, `
			SELECT MIN(created_at)
			FROM usage_logs
			WHERE created_at >= $1
		`, []any{expired}, &earliest); err != nil {
			return nil, fmt.Errorf("读取最早用量记录: %w", err)
		}
		retained = userUsageRollupCeilHour(expired)
		if earliest.Valid {
			if h := userUsageRollupHour(earliest.Time); h.After(retained) {
				retained = h
			}
		} else if target.After(retained) {
			retained = target
		}
		published = retained
	}

	if !published.Before(target) {
		if building.Valid || !published.Equal(origPublished) || !retained.Equal(origRetained) {
			if _, err := q.ExecContext(ctx, `
				UPDATE usage_user_rollup_state
				SET published_until = $1,
					retained_from = $2,
					building_until = NULL,
					updated_at = NOW()
				WHERE id = 1
			`, published, retained); err != nil {
				return nil, fmt.Errorf("清除用户用量小时汇总构建登记: %w", err)
			}
		}
		return nil, nil
	}

	chunk := time.Duration(userUsageRollupChunkHours.Load()) * time.Hour
	chunkEnd := published.Add(chunk)
	if chunkEnd.After(target) {
		chunkEnd = target
	}
	if _, err := q.ExecContext(ctx, `
		UPDATE usage_user_rollup_state
		SET published_until = $1,
			retained_from = $2,
			building_until = $3,
			updated_at = NOW()
		WHERE id = 1
	`, published, retained, chunkEnd); err != nil {
		return nil, fmt.Errorf("登记用户用量小时汇总构建: %w", err)
	}
	rowsFrom := published
	if expired.After(rowsFrom) {
		rowsFrom = expired
	}
	return &userUsageRollupBuildPlan{start: published, chunkEnd: chunkEnd, retained: retained, rowsFrom: rowsFrom}, nil
}

// checkUserUsageRollupBuildPlan 校验登记仍属于本块：building_until、published_until、retained_from 都未变。
func checkUserUsageRollupBuildPlan(ctx context.Context, q sqlExecutor, plan *userUsageRollupBuildPlan, lockClause string) error {
	var published, retained time.Time
	var building sql.NullTime
	if err := scanSingleRow(ctx, q, `
		SELECT published_until, retained_from, building_until
		FROM usage_user_rollup_state
		WHERE id = 1
	`+lockClause, nil, &published, &retained, &building); err != nil {
		return fmt.Errorf("读取用户用量小时汇总构建登记: %w", err)
	}
	if !building.Valid || !building.Time.Equal(plan.chunkEnd) ||
		!published.Equal(plan.start) || !retained.Equal(plan.retained) {
		return errUserUsageRollupBuildPreempted
	}
	return nil
}

// userUsageRollupAggregateSelect 是从 usage_logs 生成小时桶的聚合列表，构建与重算共用。
const userUsageRollupAggregateSelect = `
	date_trunc('hour', ul.created_at, 'UTC') AS bucket_start,
	ul.user_id,
	ul.api_key_id,
	COALESCE(ul.group_id, 0) AS group_id,
	ul.account_id,
	COALESCE(NULLIF(TRIM(ul.requested_model), ''), ul.model) AS model,
	COUNT(*) AS requests,
	COALESCE(SUM(ul.input_tokens), 0) AS input_tokens,
	COALESCE(SUM(ul.output_tokens), 0) AS output_tokens,
	COALESCE(SUM(ul.cache_creation_tokens), 0) AS cache_creation_tokens,
	COALESCE(SUM(ul.cache_read_tokens), 0) AS cache_read_tokens,
	COALESCE(SUM(ul.total_cost), 0) AS total_cost,
	COALESCE(SUM(ul.actual_cost), 0) AS actual_cost,
	COALESCE(SUM(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1)), 0) AS account_cost,
	COALESCE(SUM(ul.duration_ms), 0) AS duration_ms_sum,
	COUNT(ul.duration_ms) AS duration_count,
	COUNT(*) FILTER (WHERE ul.actual_cost > 0) AS success_requests,
	COALESCE(SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens) FILTER (WHERE ul.actual_cost > 0), 0) AS success_tokens,
	COALESCE(SUM(ul.actual_cost) FILTER (WHERE ul.actual_cost > 0), 0) AS success_actual_cost`

const userUsageRollupInsertColumns = `(bucket_start, user_id, api_key_id, group_id, account_id, model,
	requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
	total_cost, actual_cost, account_cost, duration_ms_sum, duration_count,
	success_requests, success_tokens, success_actual_cost)`

const userUsageRollupGroupBy = `GROUP BY 1, 2, 3, 4, 5, 6`

func computeUserUsageRollupChunk(ctx context.Context, q sqlExecutor, plan *userUsageRollupBuildPlan) error {
	if err := checkUserUsageRollupBuildPlan(ctx, q, plan, " FOR KEY SHARE"); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `
		DELETE FROM usage_user_hourly_rollups
		WHERE bucket_start >= $1 AND bucket_start < $2
	`, plan.start, plan.chunkEnd); err != nil {
		return fmt.Errorf("清理用户用量小时汇总: %w", err)
	}
	if _, err := q.ExecContext(ctx, `
		INSERT INTO usage_user_hourly_rollups `+userUsageRollupInsertColumns+`
		SELECT `+userUsageRollupAggregateSelect+`
		FROM usage_logs ul
		WHERE ul.created_at >= $1 AND ul.created_at < $2
		`+userUsageRollupGroupBy, plan.rowsFrom, plan.chunkEnd); err != nil {
		return fmt.Errorf("构建用户用量小时汇总: %w", err)
	}
	return nil
}

// publishUserUsageRollupChunk 校验登记后发布；登记已被替换时只清除自己的登记（若仍是自己的）并返回 false。
func publishUserUsageRollupChunk(ctx context.Context, q sqlExecutor, plan *userUsageRollupBuildPlan) (bool, error) {
	if err := checkUserUsageRollupBuildPlan(ctx, q, plan, " FOR UPDATE"); err != nil {
		if errors.Is(err, errUserUsageRollupBuildPreempted) {
			return false, nil
		}
		return false, err
	}
	if _, err := q.ExecContext(ctx, `
		UPDATE usage_user_rollup_state
		SET published_until = $1,
			building_until = NULL,
			updated_at = NOW()
		WHERE id = 1
	`, plan.chunkEnd); err != nil {
		return false, fmt.Errorf("发布用户用量小时汇总: %w", err)
	}
	return true, nil
}

// recomputeUserUsageRollupDirtyBatch 重算一批脏小时，返回处理的脏小时数（含因 gen 变化保留的）。
func recomputeUserUsageRollupDirtyBatch(ctx context.Context, run userUsageRollupTxRunner) (int, error) {
	batch := int(userUsageRollupDirtyBatch.Load())
	stepCtx, cancel := userUsageRollupStepContext(ctx)
	defer cancel()
	processed := 0
	cleared := 0
	err := run(stepCtx, func(q sqlExecutor) error {
		var retained time.Time
		if err := scanSingleRow(stepCtx, q, `
			SELECT retained_from
			FROM usage_user_rollup_state
			WHERE id = 1
			FOR KEY SHARE
		`, nil, &retained); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("读取用户用量小时汇总状态: %w", err)
		}
		if _, err := q.ExecContext(stepCtx, `
			DELETE FROM usage_user_rollup_dirty_hours WHERE bucket_start < $1
		`, retained); err != nil {
			return fmt.Errorf("清理过期脏小时: %w", err)
		}

		rows, err := q.QueryContext(stepCtx, `
			SELECT bucket_start, gen
			FROM usage_user_rollup_dirty_hours
			ORDER BY bucket_start
			LIMIT $1
		`, batch)
		if err != nil {
			return fmt.Errorf("读取脏小时: %w", err)
		}
		hours := make([]time.Time, 0, batch)
		gens := make([]int64, 0, batch)
		for rows.Next() {
			var h time.Time
			var gen int64
			if err := rows.Scan(&h, &gen); err != nil {
				_ = rows.Close()
				return err
			}
			hours = append(hours, h.UTC())
			gens = append(gens, gen)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(hours) == 0 {
			return nil
		}
		processed = len(hours)

		hourArray := pq.Array(hours)
		if _, err := q.ExecContext(stepCtx, `
			DELETE FROM usage_user_hourly_rollups
			WHERE bucket_start = ANY($1::timestamptz[])
		`, hourArray); err != nil {
			return fmt.Errorf("清理脏小时汇总: %w", err)
		}
		if _, err := q.ExecContext(stepCtx, `
			INSERT INTO usage_user_hourly_rollups `+userUsageRollupInsertColumns+`
			SELECT `+userUsageRollupAggregateSelect+`
			FROM unnest($1::timestamptz[]) AS d(h)
			JOIN usage_logs ul
				ON ul.created_at >= d.h
				AND ul.created_at < d.h + INTERVAL '1 hour'
			`+userUsageRollupGroupBy, hourArray); err != nil {
			return fmt.Errorf("重算脏小时汇总: %w", err)
		}
		res, err := q.ExecContext(stepCtx, `
			DELETE FROM usage_user_rollup_dirty_hours AS d
			USING unnest($1::timestamptz[], $2::bigint[]) AS done(h, gen)
			WHERE d.bucket_start = done.h AND d.gen = done.gen
		`, hourArray, pq.Array(gens))
		if err != nil {
			return fmt.Errorf("清除已重算的脏小时: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			cleared = int(n)
		}
		return nil
	})
	if err != nil {
		if isUserUsageRollupMissing(err) {
			return 0, nil
		}
		if isUserUsageRollupStepTimeout(ctx, err) {
			shrinkUserUsageRollupCounter(&userUsageRollupDirtyBatch)
			return 0, nil
		}
		return 0, err
	}
	if processed > 0 {
		growUserUsageRollupCounter(&userUsageRollupDirtyBatch, userUsageRollupMaxDirtyBatch)
	}
	// 全部因 gen 变化而保留时本轮不再重试，避免对持续写入的小时空转。
	if cleared == 0 {
		return 0, nil
	}
	return processed, nil
}
