package service

import "context"

// ScopeForAttempt is ScopeFor for one forwarding attempt on this branch, where
// intent routing can schedule a request outside its key's group: when an
// API-key intent rule selected accountID, the rule's target group decides;
// otherwise keyGroupID does. resolveGroup then applies the Claude Code
// restriction fallback, as in ScopeFor.
func (s *AnthropicCacheFillService) ScopeForAttempt(ctx context.Context, keyGroupID *int64, accountID, userID, apiKeyID int64, clientBody []byte, resolveGroup func(context.Context, *int64) *int64) *AnthropicCacheFillScope {
	return s.ScopeFor(ctx, IntentRouteStickyGroupOr(ctx, accountID, keyGroupID), userID, apiKeyID, clientBody, resolveGroup)
}
