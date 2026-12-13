package handler

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// withAnthropicCacheFillScope writes the cache fill scope of one attempt into
// ctx. The switch follows the group the attempt is actually scheduled in (see
// AnthropicCacheFillService.ScopeForAttempt). A nil scope is written too, so
// an attempt never inherits the scope of an earlier one.
func (h *GatewayHandler) withAnthropicCacheFillScope(ctx context.Context, keyGroupID *int64, accountID, userID, apiKeyID int64, clientBody []byte) context.Context {
	var resolve func(context.Context, *int64) *int64
	if h.gatewayService != nil {
		resolve = h.gatewayService.ResolveAnthropicCacheFillGroupID
	}
	scope := h.anthropicCacheFillService.ScopeForAttempt(ctx, keyGroupID, accountID, userID, apiKeyID, clientBody, resolve)
	return service.WithAnthropicCacheFillScope(ctx, scope)
}
