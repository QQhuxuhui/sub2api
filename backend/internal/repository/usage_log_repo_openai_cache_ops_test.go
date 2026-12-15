package repository

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// The estimate's bins: every request with a reachable value unless the floor
// is on, and "off" exceptions left out only when listed (an empty list adds
// no condition, so no NULL array reaches <> ALL).
func TestListOpenAICacheOpsBinsOptions(t *testing.T) {
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	cases := []struct {
		name     string
		opts     service.OpenAICacheOpsBinsOptions
		args     int
		lifted   bool
		users    bool
		accounts bool
	}{
		{"floor on", service.OpenAICacheOpsBinsOptions{}, 3, true, false, false},
		{"no exceptions", service.OpenAICacheOpsBinsOptions{IncludeAll: true}, 3, false, false, false},
		{"users only", service.OpenAICacheOpsBinsOptions{IncludeAll: true, ExcludeUsers: []int64{7}}, 4, false, true, false},
		{"accounts only", service.OpenAICacheOpsBinsOptions{IncludeAll: true, ExcludeAccounts: []int64{9}}, 4, false, false, true},
		{"both", service.OpenAICacheOpsBinsOptions{IncludeAll: true, ExcludeUsers: []int64{3, 7}, ExcludeAccounts: []int64{9}}, 5, false, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, query string) error {
				queries = append(queries, query)
				return nil
			})))
			require.NoError(t, err)
			defer db.Close()
			args := make([]driver.Value, tc.args)
			for i := range args {
				args[i] = sqlmock.AnyArg()
			}
			mock.ExpectQuery("bins").WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"bin", "shown", "reach"}).AddRow(900, 90, 100))
			mock.ExpectQuery("totals").WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"reach", "shown", "raw", "un", "ud"}).AddRow(100, 90, 95, nil, nil))
			out, err := (&openAICacheStatsRepository{sql: db}).ListOpenAICacheOpsBins(context.Background(), 4, start, end, tc.opts)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
			require.Len(t, out.Bins, 1)
			require.Len(t, queries, 2)
			require.Equal(t, tc.lifted, strings.Contains(queries[0], "cache_read_tokens > COALESCE(raw_cache_read_tokens, 0)"))
			for _, q := range queries {
				require.Equal(t, tc.users, strings.Contains(q, "user_id <> ALL($4)"), q)
				wantAccounts := ""
				if tc.accounts {
					wantAccounts = "account_id <> ALL($" + map[bool]string{true: "5", false: "4"}[tc.users] + ")"
					require.Contains(t, q, wantAccounts)
				} else {
					require.NotContains(t, q, "account_id <> ALL")
				}
			}
		})
	}
}
