package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// GetOpenAICacheOpsFloorBase sums, for one group, the prompts and shown cache
// reads of the requests a reach floor can raise: Responses text requests at
// or above the minimum prompt, without the "off" exceptions
// (service/openai_cache_exit_sim_reach_floor.go).
func (r *openAICacheStatsRepository) GetOpenAICacheOpsFloorBase(ctx context.Context, groupID int64, start, end time.Time, opts service.OpenAICacheOpsBinsOptions) (service.OpenAICacheOpsFloorBase, error) {
	var out service.OpenAICacheOpsFloorBase
	args := []any{groupID, start, end, service.OpenAICacheOpsFloorMinPrompt}
	query := `
		SELECT COALESCE(SUM(input_tokens + cache_read_tokens + cache_creation_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0)
		FROM usage_logs
		WHERE group_id = $1 AND created_at >= $2 AND created_at < $3
		  AND input_tokens + cache_read_tokens + cache_creation_tokens >= $4
		  AND inbound_endpoint IN ('/v1/responses', '/responses', '/backend-api/codex/responses')
		  AND account_id IN (SELECT id FROM accounts WHERE platform = 'openai')
		  AND ` + openAICacheTextRequestPredicate
	if len(opts.ExcludeUsers) > 0 {
		args = append(args, pq.Array(opts.ExcludeUsers))
		query += fmt.Sprintf(" AND user_id <> ALL($%d)", len(args))
	}
	if len(opts.ExcludeAccounts) > 0 {
		args = append(args, pq.Array(opts.ExcludeAccounts))
		query += fmt.Sprintf(" AND account_id <> ALL($%d)", len(args))
	}
	err := r.queryOneRow(ctx, query, args, &out.Prompt, &out.Shown)
	return out, err
}

var _ service.OpenAICacheOpsFloorRepository = (*openAICacheStatsRepository)(nil)
