package repository

import (
	"context"
	"database/sql"
	"encoding/json"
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

const bodyBufferListSQL = `
SELECT bucket_start, instances
FROM request_body_buffer_minutes
WHERE bucket_start >= $1 AND bucket_start < $2
ORDER BY bucket_start`

// ListMinutes 按时间顺序返回 [start, end) 内的分钟行。
func (r *bodyBufferRepository) ListMinutes(ctx context.Context, start, end time.Time) ([]service.BodyBufferMinuteRow, error) {
	rows, err := r.db.QueryContext(ctx, bodyBufferListSQL, start.UTC(), end.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []service.BodyBufferMinuteRow
	for rows.Next() {
		var (
			bucketStart time.Time
			raw         []byte
		)
		if err := rows.Scan(&bucketStart, &raw); err != nil {
			return nil, err
		}
		instances := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &instances); err != nil {
			return nil, err
		}
		out = append(out, service.BodyBufferMinuteRow{BucketStart: bucketStart.UTC(), Instances: instances})
	}
	return out, rows.Err()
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
