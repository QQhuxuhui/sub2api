package service

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// stickyMagnetGatewayCache wraps the Anthropic gateway service's sticky cache.
// Outside a request scope (no scope, mode off, another group) every call goes
// straight to the wrapped cache. In observe mode the writes still go straight
// through and only log. In apply mode every sticky write compares the binding
// it expects, keeps a still schedulable binding instead of replacing or
// deleting it, and never falls back to an unconditional write when the store
// fails: the request goes on, the cache change is skipped.
type stickyMagnetGatewayCache struct {
	GatewayCache
}

func wrapGatewayCacheWithStickyMagnet(inner GatewayCache) GatewayCache {
	if inner == nil {
		return nil
	}
	if _, already := inner.(*stickyMagnetGatewayCache); already {
		return inner
	}
	return &stickyMagnetGatewayCache{GatewayCache: inner}
}

// scopeFor returns the scope that governs this group, nil when the call must
// pass through unchanged.
func (c *stickyMagnetGatewayCache) scopeFor(ctx context.Context, groupID int64) *AnthropicStickyMagnetScope {
	scope := anthropicStickyMagnetScopeFromContext(ctx)
	if scope == nil || scope.GroupID != groupID || scope.store() == nil {
		return nil
	}
	if scope.Mode != AnthropicStickyMagnetModeObserve && scope.Mode != AnthropicStickyMagnetModeApply {
		return nil
	}
	return scope
}

// currentBinding reads the binding. ok is false on a real read error; a
// missing binding is (0, true).
func (c *stickyMagnetGatewayCache) currentBinding(ctx context.Context, groupID int64, sessionHash string) (int64, bool) {
	cur, err := c.GatewayCache.GetSessionAccountID(ctx, groupID, sessionHash)
	if err != nil {
		if errors.Is(err, ErrStickySessionNotFound) {
			return 0, true
		}
		slog.Debug("gateway.sticky_magnet_read_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
		return 0, false
	}
	return cur, true
}

func (c *stickyMagnetGatewayCache) SetSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, ttl time.Duration) error {
	scope := c.scopeFor(ctx, groupID)
	if scope == nil {
		return c.GatewayCache.SetSessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
	}
	cur, ok := c.currentBinding(ctx, groupID, sessionHash)
	if scope.Mode == AnthropicStickyMagnetModeObserve {
		if ok && cur > 0 && cur != accountID {
			if usable, known := scope.accountUsable(ctx, groupID, cur); known && usable {
				logStickyMagnet(ctx, scope, "would_preserve", "set", sessionHash, cur, accountID)
			}
		}
		return c.GatewayCache.SetSessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
	}
	if !ok {
		return nil
	}
	store := scope.store()
	if cur == 0 || cur == accountID {
		if _, err := store.CompareAndSetSticky(ctx, groupID, sessionHash, cur, accountID, ttl); err != nil {
			slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
		}
		return nil
	}
	usable, known := scope.accountUsable(ctx, groupID, cur)
	if !known {
		return nil
	}
	if usable {
		if _, err := store.CompareAndExpireSticky(ctx, groupID, sessionHash, cur, stickySessionTTL); err != nil {
			slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
		}
		logStickyMagnet(ctx, scope, "preserve", "set", sessionHash, cur, accountID)
		return nil
	}
	if _, err := store.CompareAndSetSticky(ctx, groupID, sessionHash, cur, accountID, ttl); err != nil {
		slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
	}
	return nil
}

func (c *stickyMagnetGatewayCache) DeleteSessionAccountID(ctx context.Context, groupID int64, sessionHash string) error {
	scope := c.scopeFor(ctx, groupID)
	if scope == nil {
		return c.GatewayCache.DeleteSessionAccountID(ctx, groupID, sessionHash)
	}
	cur, ok := c.currentBinding(ctx, groupID, sessionHash)
	if scope.Mode == AnthropicStickyMagnetModeObserve {
		if ok && cur > 0 {
			if usable, known := scope.accountUsable(ctx, groupID, cur); known && usable {
				logStickyMagnet(ctx, scope, "would_preserve", "clear", sessionHash, cur, 0)
			}
		}
		return c.GatewayCache.DeleteSessionAccountID(ctx, groupID, sessionHash)
	}
	if !ok || cur == 0 {
		return nil
	}
	if obs := scope.observation(); obs.set && obs.groupID == groupID && obs.accountID != cur {
		// The binding changed since this request looked at it: the deletion
		// was decided about another account.
		return nil
	}
	usable, known := scope.accountUsable(ctx, groupID, cur)
	if !known {
		return nil
	}
	if usable {
		logStickyMagnet(ctx, scope, "preserve", "clear", sessionHash, cur, 0)
		return nil
	}
	if _, err := scope.store().CompareAndDeleteSticky(ctx, groupID, sessionHash, cur); err != nil {
		slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
	}
	return nil
}

func (c *stickyMagnetGatewayCache) RefreshSessionTTL(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) error {
	scope := c.scopeFor(ctx, groupID)
	if scope == nil || scope.Mode == AnthropicStickyMagnetModeObserve {
		return c.GatewayCache.RefreshSessionTTL(ctx, groupID, sessionHash, ttl)
	}
	obs := scope.observation()
	if !obs.set || obs.groupID != groupID || obs.accountID <= 0 {
		return nil
	}
	if _, err := scope.store().CompareAndExpireSticky(ctx, groupID, sessionHash, obs.accountID, ttl); err != nil {
		slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
	}
	return nil
}
