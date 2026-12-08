package handler

import (
	"context"

	"github.com/gin-gonic/gin"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Request side of the Anthropic sticky magnet (service/anthropic_sticky_magnet_policy.go).
// Kept here so gateway_handler.go only carries one-line hooks.

// anthropicStickyMagnetScope builds the scope for the group the request is
// about to be scheduled in; nil when the feature is off for it.
func (h *GatewayHandler) anthropicStickyMagnetScope(c *gin.Context, groupID *int64, platform string, userID int64) *service.AnthropicStickyMagnetScope {
	if h == nil || h.anthropicStickyMagnetService == nil || h.gatewayService == nil {
		return nil
	}
	return h.anthropicStickyMagnetService.ScopeFor(c.Request.Context(), groupID, platform, userID,
		h.gatewayService.ResolveAnthropicStickyMagnetGroup, h.gatewayService.AnthropicStickyMagnetAccountUsable)
}

// anthropicStickyMagnetCountTokensScope is the count_tokens variant: that path
// only writes bindings through the legacy selector, which the scope protects.
func (h *GatewayHandler) anthropicStickyMagnetCountTokensScope(c *gin.Context, apiKey *service.APIKey) *service.AnthropicStickyMagnetScope {
	if apiKey == nil || apiKey.User == nil {
		return nil
	}
	platform := ""
	if forcePlatform, ok := middleware2.GetForcePlatformFromContext(c); ok {
		platform = forcePlatform
	} else if apiKey.Group != nil {
		platform = apiKey.Group.Platform
	}
	return h.anthropicStickyMagnetScope(c, apiKey.GroupID, platform, apiKey.User.ID)
}

// withAnthropicStickyMagnet installs, for one scheduling group of a Messages
// request, the magnet scope (listed users) and the health marker (every
// request of a group with the magnet on). Both nil override an earlier group.
func (h *GatewayHandler) withAnthropicStickyMagnet(c *gin.Context, groupID *int64, platform string, userID int64) context.Context {
	var (
		scope  *service.AnthropicStickyMagnetScope
		health *service.AnthropicStickyMagnetHealth
	)
	if h != nil && h.anthropicStickyMagnetService != nil && h.gatewayService != nil {
		scope, health = h.anthropicStickyMagnetService.MessagesScopeFor(c.Request.Context(), groupID, platform, userID,
			h.gatewayService.ResolveAnthropicStickyMagnetGroup, h.gatewayService.AnthropicStickyMagnetAccountUsable)
	}
	ctx := service.WithAnthropicStickyMagnetScope(c.Request.Context(), scope)
	return service.WithAnthropicStickyMagnetHealth(ctx, health)
}

// stickyMagnetOutcomes records, once per account, the final outcome of one
// Messages request for the magnet's health signals. A failure planned for a
// same-account retry stays pending until the next selection shows whether
// the request stayed there; whatever is still pending when the request ends
// counts as a failure.
type stickyMagnetOutcomes struct {
	model     string
	session   string
	attempt   *service.StickyMagnetAttempt
	failed    map[int64]struct{}
	succeeded bool
	pending   map[int64]*service.Account
}

func newStickyMagnetOutcomes(model, session string) *stickyMagnetOutcomes {
	return &stickyMagnetOutcomes{model: model, session: session, failed: map[int64]struct{}{}, pending: map[int64]*service.Account{}}
}

// attemptContext starts the record of the next Forward call.
func (o *stickyMagnetOutcomes) attemptContext(ctx context.Context) context.Context {
	ctx, o.attempt = service.WithStickyMagnetAttempt(ctx)
	return ctx
}

// selected settles pending failures of accounts the request did not stay on.
func (o *stickyMagnetOutcomes) selected(c *gin.Context, account *service.Account) {
	for id, acc := range o.pending {
		if account != nil && id == account.ID {
			continue
		}
		delete(o.pending, id)
		o.fail(c, acc)
	}
}

func (o *stickyMagnetOutcomes) fail(c *gin.Context, account *service.Account) {
	if account == nil {
		return
	}
	if _, done := o.failed[account.ID]; done {
		return
	}
	o.failed[account.ID] = struct{}{}
	service.RecordStickyMagnetFailure(c.Request.Context(), account, o.model, o.session)
}

func (o *stickyMagnetOutcomes) countable(failoverErr *service.UpstreamFailoverError) bool {
	return o.attempt.Counts() && failoverErr != nil && !failoverErr.RequestScopedTransient
}

// terminal: the request ends on this account's failure without switching.
func (o *stickyMagnetOutcomes) terminal(c *gin.Context, account *service.Account, failoverErr *service.UpstreamFailoverError) {
	if o.countable(failoverErr) {
		delete(o.pending, account.ID)
		o.fail(c, account)
	}
}

// failover: after HandleFailoverError. An account in the failed set was
// left; otherwise a same-account retry is planned.
func (o *stickyMagnetOutcomes) failover(c *gin.Context, account *service.Account, failoverErr *service.UpstreamFailoverError, action FailoverAction, fs *FailoverState) {
	if action == FailoverCanceled || !o.countable(failoverErr) {
		return
	}
	if _, left := fs.FailedAccountIDs[account.ID]; left {
		delete(o.pending, account.ID)
		o.fail(c, account)
		return
	}
	o.pending[account.ID] = account
}

// success: Forward returned without error.
// A nil-error Forward that is no clean success (error frame in the stream,
// client gone) leaves a pending failure of the account to be settled.
func (o *stickyMagnetOutcomes) success(c *gin.Context, account *service.Account, result *service.ForwardResult) {
	if result == nil || result.ClientDisconnect || !o.attempt.CleanSuccess() {
		return
	}
	delete(o.pending, account.ID)
	if o.succeeded {
		return
	}
	o.succeeded = true
	service.RecordStickyMagnetSuccess(c.Request.Context(), account, o.model, o.session)
}

// finish settles what is still pending when the request ends.
func (o *stickyMagnetOutcomes) finish(c *gin.Context) {
	o.selected(c, nil)
}
