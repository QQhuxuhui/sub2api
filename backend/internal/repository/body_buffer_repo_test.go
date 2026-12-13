//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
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

	// 读取：区间左闭右开、按时间升序逐行回调；不带分组时在库里去掉三类明细。
	mock.ExpectQuery(regexp.QuoteMeta("i.value - '{entrances,groups,retry_groups}'::text[]")+
		`[\s\S]*`+regexp.QuoteMeta("WHERE m.bucket_start >= $1 AND m.bucket_start < $2")+`[\s\S]*ORDER BY m.bucket_start`).
		WithArgs(minute, minute.Add(2*time.Minute)).
		WillReturnRows(sqlmock.NewRows([]string{"bucket_start", "instances"}).
			AddRow(minute, []byte(`{"uuid-a":{"v":1},"uuid-b":{"v":1,"final":true}}`)).
			AddRow(minute.Add(time.Minute), []byte(`{"uuid-a":{"v":1}}`)))
	var rows []service.BodyBufferMinuteRow
	require.NoError(t, repo.ScanMinutes(ctx, minute, minute.Add(2*time.Minute), false, func(row service.BodyBufferMinuteRow) error {
		rows = append(rows, row)
		return nil
	}))
	require.Len(t, rows, 2)
	require.Equal(t, minute, rows[0].BucketStart)
	require.Len(t, rows[0].Instances, 2)
	require.JSONEq(t, `{"v":1,"final":true}`, string(rows[0].Instances["uuid-b"]))
	require.Equal(t, map[string]json.RawMessage{"uuid-a": json.RawMessage(`{"v":1}`)}, rows[1].Instances)

	// instances 不是对象时返回错误而不是静默丢数据。
	// 带分组的查询只去掉入口明细；instances 不是对象时返回错误而不是静默丢数据。
	mock.ExpectQuery(regexp.QuoteMeta("i.value - '{entrances}'::text[]")).
		WillReturnRows(sqlmock.NewRows([]string{"bucket_start", "instances"}).AddRow(minute, []byte(`[1,2]`)))
	require.Error(t, repo.ScanMinutes(ctx, minute, minute.Add(time.Minute), true, func(service.BodyBufferMinuteRow) error { return nil }))

	// 回调返回错误即中止并把错误原样带回。
	stop := errors.New("stop")
	mock.ExpectQuery("FROM request_body_buffer_minutes AS m").
		WillReturnRows(sqlmock.NewRows([]string{"bucket_start", "instances"}).
			AddRow(minute, []byte(`{}`)).AddRow(minute.Add(time.Minute), []byte(`{}`)))
	calls := 0
	require.ErrorIs(t, repo.ScanMinutes(ctx, minute, minute.Add(2*time.Minute), false, func(service.BodyBufferMinuteRow) error {
		calls++
		return stop
	}), stop)
	require.Equal(t, 1, calls)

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
