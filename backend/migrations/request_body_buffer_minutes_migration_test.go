package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestBodyBufferMinutesMigration(t *testing.T) {
	content, err := FS.ReadFile("262_request_body_buffer_minutes.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS request_body_buffer_minutes (")
	require.Contains(t, sql, "bucket_start TIMESTAMPTZ PRIMARY KEY")
	require.Contains(t, sql, "instances JSONB NOT NULL")
	require.NotContains(t, strings.ToUpper(sql), "REFERENCES", "观测表不依赖任何业务表")
	require.NotContains(t, strings.ToUpper(sql), "ALTER TABLE", "只新建自己的表，不改已有的表")
}
