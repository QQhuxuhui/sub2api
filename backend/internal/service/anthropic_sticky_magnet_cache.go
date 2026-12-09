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
				c.logPreserveDecision(ctx, scope, "set", groupID, sessionHash, cur, accountID)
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
	if usable && c.preserveDecision(ctx, scope, "set", groupID, sessionHash, cur, accountID) {
		if _, err := store.CompareAndExpireSticky(ctx, groupID, sessionHash, cur, stickySessionTTL); err != nil {
			slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
		}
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
				c.logPreserveDecision(ctx, scope, "clear", groupID, sessionHash, cur, 0)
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
	if usable && c.preserveDecision(ctx, scope, "clear", groupID, sessionHash, cur, 0) {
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

// preserveDecision is the apply-mode check for a still schedulable account:
// true (logged "preserve") when the binding stays, false (logged
// "skip_preserve") when the session's or the account's recent results are
// mostly failures, or could not be read.
func (c *stickyMagnetGatewayCache) preserveDecision(ctx context.Context, scope *AnthropicStickyMagnetScope, reason string, groupID int64, sessionHash string, cur, accountID int64) bool {
	check := stickyMagnetPreserveAllowed(ctx, scope, groupID, sessionHash, cur)
	logStickyMagnetPreserveCheck(ctx, scope, "preserve", "skip_preserve", reason, sessionHash, cur, accountID, check)
	return check.allowed
}

// logPreserveDecision is the observe-mode counterpart: only logs.
func (c *stickyMagnetGatewayCache) logPreserveDecision(ctx context.Context, scope *AnthropicStickyMagnetScope, reason string, groupID int64, sessionHash string, cur, accountID int64) {
	check := stickyMagnetPreserveAllowed(ctx, scope, groupID, sessionHash, cur)
	logStickyMagnetPreserveCheck(ctx, scope, "would_preserve", "would_skip_preserve", reason, sessionHash, cur, accountID, check)
}

// logStickyMagnetPreserveCheck logs a preserve decision with the counts it
// was made on: the kept event says whether a health check ran at all.
func logStickyMagnetPreserveCheck(ctx context.Context, scope *AnthropicStickyMagnetScope, keptEvent, skipEvent, reason, sessionHash string, cur, accountID int64, check stickyMagnetPreserveCheck) {
	switch {
	case check.allowed:
		slog.Info("gateway.sticky_magnet",
			"event", keptEvent,
			"reason", reason,
			"mode", scope.Mode,
			"group_id", scope.GroupID,
			"user_id", scope.UserID,
			"session", shortSessionHash(sessionHash),
			"request_id", anthropicCacheFillRequestID(ctx),
			"from_account", cur,
			"to_account", accountID,
			"health_checked", check.checked,
			"session_failures", check.counts.SessionFailures,
			"session_successes", check.counts.SessionSuccesses,
			"account_failures", check.counts.AccountFailures,
			"account_successes", check.counts.AccountSuccesses,
		)
	case check.readErr:
		logStickyMagnetHealth(ctx, scope, skipEvent, reason, sessionHash, cur, StickyMagnetHealthCounts{}, "read_error")
	case check.checked:
		logStickyMagnetHealth(ctx, scope, skipEvent, reason, sessionHash, cur, check.counts, check.counts.trippedRules(false))
	}
}

// CompareAndBindSessionAccountID keeps the compare-and-write capability of
// the wrapped cache (GatewayStickySessionCompareCache, used by the
// post-forward binding): without it every wrapped write would fall back to a
// plain SET and overwrite rebinds made meanwhile. The contract is the inner
// one: a missing key or a replaceable value is written, accountID only gets
// its TTL refreshed, any other value is left alone (false).
func (c *stickyMagnetGatewayCache) CompareAndBindSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, replaceableAccountIDs []int64, ttl time.Duration) (bool, error) {
	inner, hasCompare := c.GatewayCache.(GatewayStickySessionCompareCache)
	scope := c.scopeFor(ctx, groupID)
	if !hasCompare {
		if err := c.SetSessionAccountID(ctx, groupID, sessionHash, accountID, ttl); err != nil {
			return false, err
		}
		return true, nil
	}
	if scope == nil || scope.Mode == AnthropicStickyMagnetModeObserve {
		return inner.CompareAndBindSessionAccountID(ctx, groupID, sessionHash, accountID, replaceableAccountIDs, ttl)
	}
	cur, ok := c.currentBinding(ctx, groupID, sessionHash)
	if !ok {
		return false, nil
	}
	store := scope.store()
	// Every write below compares the value read above: a binding changed
	// since is left alone, as the inner contract requires.
	switch {
	case cur == accountID:
		return store.CompareAndExpireSticky(ctx, groupID, sessionHash, cur, ttl)
	case cur == 0:
		return store.CompareAndSetSticky(ctx, groupID, sessionHash, 0, accountID, ttl)
	case !containsInt64(replaceableAccountIDs, cur):
		return false, nil
	}
	if usable, known := scope.accountUsable(ctx, groupID, cur); known && usable && c.preserveDecision(ctx, scope, "bind", groupID, sessionHash, cur, accountID) {
		if _, err := store.CompareAndExpireSticky(ctx, groupID, sessionHash, cur, stickySessionTTL); err != nil {
			slog.Debug("gateway.sticky_magnet_write_failed", "group_id", groupID, "session", shortSessionHash(sessionHash), "error", err)
		}
		return false, nil
	} else if !known {
		return false, nil
	}
	return store.CompareAndSetSticky(ctx, groupID, sessionHash, cur, accountID, ttl)
}
