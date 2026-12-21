package repository

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// The floor base counts Responses text prompts at or above the minimum and
// leaves out the "off" exceptions only when listed.
func TestGetOpenAICacheOpsFloorBase(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	for _, tc := range []struct {
		name string
		opts service.OpenAICacheOpsBinsOptions
		args int
		want []string
		not  []string
	}{
		{"no exceptions", service.OpenAICacheOpsBinsOptions{IncludeAll: true}, 4, nil, []string{"user_id <> ALL", "account_id <> ALL"}},
		{"both", service.OpenAICacheOpsBinsOptions{ExcludeUsers: []int64{7}, ExcludeAccounts: []int64{9}}, 6, []string{"user_id <> ALL($5)", "account_id <> ALL($6)"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var query string
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, q string) error {
				query = q
				return nil
			})))
			require.NoError(t, err)
			defer db.Close()
			args := make([]driver.Value, tc.args)
			for i := range args {
				args[i] = sqlmock.AnyArg()
			}
			mock.ExpectQuery("floor").WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"prompt", "shown"}).AddRow(1000, 400))
			out, err := (&openAICacheStatsRepository{sql: db}).GetOpenAICacheOpsFloorBase(context.Background(), 16, start, end, tc.opts)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
			require.Equal(t, service.OpenAICacheOpsFloorBase{Prompt: 1000, Shown: 400}, out)
			for _, s := range append([]string{
				"input_tokens + cache_read_tokens + cache_creation_tokens >= $4",
				"inbound_endpoint IN ('/v1/responses', '/responses', '/backend-api/codex/responses')",
				openAICacheTextRequestPredicate,
			}, tc.want...) {
				require.Contains(t, query, s)
			}
			for _, s := range tc.not {
				require.NotContains(t, query, s)
			}
		})
	}
}
