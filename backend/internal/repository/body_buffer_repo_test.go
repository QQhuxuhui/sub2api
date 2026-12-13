//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestBodyBufferRepository(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewBodyBufferRepository(db)
	ctx := context.Background()
	minute := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// 写入：按分钟行合并实例键，同一实例重写只替换自己的键。
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO request_body_buffer_minutes (bucket_start, instances)")+
		`[\s\S]*`+regexp.QuoteMeta("jsonb_build_object($2::text, $3::jsonb)")+
		`[\s\S]*`+regexp.QuoteMeta("ON CONFLICT (bucket_start) DO UPDATE")+
		`[\s\S]*`+regexp.QuoteMeta("request_body_buffer_minutes.instances || EXCLUDED.instances")).
		WithArgs(minute, "uuid-a", `{"v":1}`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.UpsertInstanceSnapshot(ctx, minute.In(time.FixedZone("CST", 8*3600)), "uuid-a", []byte(`{"v":1}`)))

	// 读取：区间左闭右开、按时间升序，instances 解成按实例的原始 JSON。
	mock.ExpectQuery(regexp.QuoteMeta("WHERE bucket_start >= $1 AND bucket_start < $2")+`[\s\S]*ORDER BY bucket_start`).
		WithArgs(minute, minute.Add(2*time.Minute)).
		WillReturnRows(sqlmock.NewRows([]string{"bucket_start", "instances"}).
			AddRow(minute, []byte(`{"uuid-a":{"v":1},"uuid-b":{"v":1,"final":true}}`)).
			AddRow(minute.Add(time.Minute), []byte(`{"uuid-a":{"v":1}}`)))
	rows, err := repo.ListMinutes(ctx, minute, minute.Add(2*time.Minute))
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, minute, rows[0].BucketStart)
	require.Len(t, rows[0].Instances, 2)
	require.JSONEq(t, `{"v":1,"final":true}`, string(rows[0].Instances["uuid-b"]))
	require.Equal(t, map[string]json.RawMessage{"uuid-a": json.RawMessage(`{"v":1}`)}, rows[1].Instances)

	// instances 不是对象时返回错误而不是静默丢数据。
	mock.ExpectQuery("SELECT bucket_start, instances").
		WillReturnRows(sqlmock.NewRows([]string{"bucket_start", "instances"}).AddRow(minute, []byte(`[1,2]`)))
	_, err = repo.ListMinutes(ctx, minute, minute.Add(time.Minute))
	require.Error(t, err)

	// 清理：按时间从旧到新分批删除。
	cutoff := minute.Add(-30 * 24 * time.Hour)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM request_body_buffer_minutes")+
		`[\s\S]*`+regexp.QuoteMeta("WHERE bucket_start < $1")+
		`[\s\S]*ORDER BY bucket_start[\s\S]*`+regexp.QuoteMeta("LIMIT $2")).
		WithArgs(cutoff, 5000).
		WillReturnResult(sqlmock.NewResult(0, 123))
	deleted, err := repo.DeleteMinutesBefore(ctx, cutoff, 5000)
	require.NoError(t, err)
	require.Equal(t, int64(123), deleted)

	require.NoError(t, mock.ExpectationsWereMet())
}
