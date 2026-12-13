package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type bodyBufferRepository struct {
	db *sql.DB
}

// NewBodyBufferRepository 建立请求体缓冲观测的仓储（表 request_body_buffer_minutes）。
func NewBodyBufferRepository(db *sql.DB) service.BodyBufferRepository {
	return &bodyBufferRepository{db: db}
}

const bodyBufferUpsertSQL = `
INSERT INTO request_body_buffer_minutes (bucket_start, instances)
VALUES ($1, jsonb_build_object($2::text, $3::jsonb))
ON CONFLICT (bucket_start) DO UPDATE
SET instances = request_body_buffer_minutes.instances || EXCLUDED.instances`

// UpsertInstanceSnapshot 把一个实例在某分钟的快照并入该分钟的行；同一实例重写
// 只替换自己的键。
func (r *bodyBufferRepository) UpsertInstanceSnapshot(ctx context.Context, bucketStart time.Time, instanceID string, snapshot []byte) error {
	_, err := r.db.ExecContext(ctx, bodyBufferUpsertSQL, bucketStart.UTC(), instanceID, string(snapshot))
	return err
}

// 查询在数据库里就去掉用不到的明细：入口明细查询从不使用；分组明细只有带分组
// 的查询才需要。这样高基数的分钟行不会把几百 KB 的明细搬进网关进程。
const bodyBufferScanSQLTemplate = `
SELECT m.bucket_start,
       COALESCE((SELECT jsonb_object_agg(i.key, i.value - %s)
                 FROM jsonb_each(m.instances) AS i), '{}'::jsonb)
FROM request_body_buffer_minutes AS m
WHERE m.bucket_start >= $1 AND m.bucket_start < $2
ORDER BY m.bucket_start`

var (
	bodyBufferScanSQL           = fmt.Sprintf(bodyBufferScanSQLTemplate, `'{entrances,groups,retry_groups}'::text[]`)
	bodyBufferScanWithGroupsSQL = fmt.Sprintf(bodyBufferScanSQLTemplate, `'{entrances}'::text[]`)
)

// ScanMinutes 按时间升序逐行回调 [start, end) 内的分钟行。
func (r *bodyBufferRepository) ScanMinutes(ctx context.Context, start, end time.Time, includeGroups bool, fn func(service.BodyBufferMinuteRow) error) error {
	query := bodyBufferScanSQL
	if includeGroups {
		query = bodyBufferScanWithGroupsSQL
	}
	rows, err := r.db.QueryContext(ctx, query, start.UTC(), end.UTC())
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			bucketStart time.Time
			raw         []byte
		)
		if err := rows.Scan(&bucketStart, &raw); err != nil {
			return err
		}
		instances := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &instances); err != nil {
			return err
		}
		if err := fn(service.BodyBufferMinuteRow{BucketStart: bucketStart.UTC(), Instances: instances}); err != nil {
			return err
		}
	}
	return rows.Err()
}

const bodyBufferDeleteSQL = `
DELETE FROM request_body_buffer_minutes
WHERE bucket_start IN (
    SELECT bucket_start FROM request_body_buffer_minutes
    WHERE bucket_start < $1
    ORDER BY bucket_start
    LIMIT $2
)`

// DeleteMinutesBefore 删除早于 cutoff 的行，最多 limit 行，返回删除的行数。
func (r *bodyBufferRepository) DeleteMinutesBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	res, err := r.db.ExecContext(ctx, bodyBufferDeleteSQL, cutoff.UTC(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
