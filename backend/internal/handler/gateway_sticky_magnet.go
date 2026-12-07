package handler

import (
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
