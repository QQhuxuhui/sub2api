package service

import (
	"context"
	"log/slog"
	"time"
)

// Scheduler side of the Anthropic sticky magnet (policy in
// anthropic_sticky_magnet_policy.go, binding writes in
// anthropic_sticky_magnet_cache.go). SelectAccountWithLoadAwareness calls
// three hooks: observe (H0) after the group's pool is known, and tryReturn
// before each of the two sticky checks (H1 model routing, H2 plain).

func logStickyMagnet(ctx context.Context, scope *AnthropicStickyMagnetScope, event, reason, sessionHash string, from, to int64) {
	slog.Info("gateway.sticky_magnet",
		"event", event,
		"reason", reason,
		"mode", scope.Mode,
		"group_id", scope.GroupID,
		"user_id", scope.UserID,
		"session", shortSessionHash(sessionHash),
		"request_id", anthropicCacheFillRequestID(ctx),
		"from_account", from,
		"to_account", to,
	)
}

func logStickyMagnetReturn(ctx context.Context, scope *AnthropicStickyMagnetScope, event, reason string, in *stickyMagnetReturnInput, sticky *Account, target accountWithLoad) {
	attrs := []any{
		"event", event,
		"reason", reason,
		"mode", scope.Mode,
		"group_id", scope.GroupID,
		"user_id", scope.UserID,
		"session", shortSessionHash(in.sessionHash),
		"model", in.requestedModel,
		"request_id", anthropicCacheFillRequestID(ctx),
		"from_account", sticky.ID,
		"from_priority", sticky.Priority,
		"to_account", target.account.ID,
		"to_priority", target.account.Priority,
		"to_load", target.loadInfo.LoadRate,
	}
	// The target's counts as the candidate filter read them (Messages only).
	if in.health != nil {
		c := in.health[target.account.ID]
		attrs = append(attrs, "to_account_failures", c.AccountFailures, "to_account_successes", c.AccountSuccesses)
	}
	slog.Info("gateway.sticky_magnet", attrs...)
}

// stickyMagnetAccountStateUsable is the "still schedulable" test of the
// preserve rule: the account as a whole, not this request's model.
func stickyMagnetAccountStateUsable(account *Account) bool {
	return account != nil && account.IsSchedulable() && !shouldClearStickySession(account, "")
}

// stickyMagnetAccountUsableFor adds, for Messages requests (health marker),
// that the account gives a reliable health signal: others are never kept or
// targeted there (magnet off for them). count_tokens keeps the state test.
func stickyMagnetAccountUsableFor(ctx context.Context, account *Account) bool {
	if !stickyMagnetAccountStateUsable(account) || claudeCodeOnlyBlocks(ctx, account) {
		return false
	}
	return anthropicStickyMagnetHealthFromContext(ctx) == nil || stickyMagnetHealthEligible(account)
}

// anthropicStickyMagnetScopeForGroup returns the scope when it governs this
// scheduling group.
func anthropicStickyMagnetScopeForGroup(ctx context.Context, groupID *int64) *AnthropicStickyMagnetScope {
	scope := anthropicStickyMagnetScopeFromContext(ctx)
	if scope == nil || groupID == nil || scope.GroupID != *groupID {
		return nil
	}
	if scope.Mode != AnthropicStickyMagnetModeObserve && scope.Mode != AnthropicStickyMagnetModeApply {
		return nil
	}
	return scope
}

// anthropicStickyMagnetObserve (H0) records the sticky account this selection
// works with and returns it. When this request already returned to a higher
// priority account, that account replaces the binding read at request start,
// so a same-account retry stays on it.
func (s *GatewayService) anthropicStickyMagnetObserve(ctx context.Context, groupID *int64, stickyAccountID int64, accountByID map[int64]*Account) int64 {
	scope := anthropicStickyMagnetScopeForGroup(ctx, groupID)
	if scope == nil {
		return stickyAccountID
	}
	if returned := scope.returnedTarget(); returned > 0 {
		stickyAccountID = returned
	}
	obs := stickyMagnetObservation{set: true, groupID: scope.GroupID, accountID: stickyAccountID}
	if account, ok := accountByID[stickyAccountID]; ok && stickyAccountID > 0 {
		obs.usable = stickyMagnetAccountUsableFor(ctx, account)
		obs.priority = account.Priority
	}
	scope.setObservation(obs)
	return stickyAccountID
}

// stickyMagnetReturnInput carries what the scheduler already resolved for this
// selection. candidates is set on the model routing path (already filtered by
// its gates); accounts on the plain path.
type stickyMagnetReturnInput struct {
	groupID             *int64
	group               *Group
	platform            string
	useMixed            bool
	requestedModel      string
	sessionHash         string
	stickyAccountID     int64
	accountByID         map[int64]*Account
	accounts            []Account
	candidates          []*Account
	excludedIDs         map[int64]struct{}
	isChannelRestricted func(*Account) bool
	preferOAuth         bool
	preferSoonestReset  bool
	// health: what the candidate filter read, nil outside Messages.
	health map[int64]StickyMagnetHealthCounts
}

func (in *stickyMagnetReturnInput) excluded(accountID int64) bool {
	if in.excludedIDs == nil {
		return false
	}
	_, ok := in.excludedIDs[accountID]
	return ok
}

// stickyMagnetLayer2Eligible repeats, in the same order, the candidate gates
// of the load aware layer 2 in SelectAccountWithLoadAwareness
// (gateway_scheduling.go, "Layer 2" candidate loop). Keep the two in step;
// TestStickyMagnetLayer2GatesMatchScheduler checks each gate.
func (s *GatewayService) stickyMagnetLayer2Eligible(ctx context.Context, acc *Account, in *stickyMagnetReturnInput) bool {
	if !s.isAccountSchedulableForSelection(acc) {
		return false
	}
	if !s.isGatewayAccountProfitEligible(ctx, acc) {
		return false
	}
	if !s.isAccountAllowedForPlatform(acc, in.platform, in.useMixed) {
		return false
	}
	if in.requestedModel != "" && !s.isModelSupportedByAccountWithContext(ctx, acc, in.requestedModel) {
		return false
	}
	if in.isChannelRestricted != nil && in.isChannelRestricted(acc) {
		return false
	}
	if !s.isAccountSchedulableForModelSelection(ctx, acc, in.requestedModel) {
		return false
	}
	if !s.isAccountSchedulableForQuota(acc) {
		return false
	}
	if !s.isAccountSchedulableForWindowCost(ctx, acc, false) {
		return false
	}
	return s.isAccountSchedulableForRPM(ctx, acc, false)
}

// stickyMagnetRecheckHydrated repeats, on the account newSelectionResult
// loaded again, the conditions that made it a return target.
func (s *GatewayService) stickyMagnetRecheckHydrated(ctx context.Context, acc *Account, sticky *Account, in *stickyMagnetReturnInput) bool {
	if !stickyMagnetAccountUsableFor(ctx, acc) || acc.Priority >= sticky.Priority {
		return false
	}
	// Without a scheduler snapshot the account is the one from the group's
	// own list; a snapshot reload carries the group membership to check.
	if s.schedulerSnapshot != nil && !s.isAccountInGroup(acc, in.groupID) {
		return false
	}
	if !s.isAccountAllowedForPlatform(acc, in.platform, in.useMixed) {
		return false
	}
	if in.requestedModel != "" && !s.isModelSupportedByAccountWithContext(ctx, acc, in.requestedModel) {
		return false
	}
	if in.isChannelRestricted != nil && in.isChannelRestricted(acc) {
		return false
	}
	return s.isAccountSchedulableForModelSelection(ctx, acc, in.requestedModel)
}

// anthropicStickyMagnetTryReturn (H1/H2) moves a session bound to a lower
// priority account to a strictly higher priority one with room. It returns
// nil whenever it does not move the session, leaving the normal flow
// untouched.
func (s *GatewayService) anthropicStickyMagnetTryReturn(ctx context.Context, in stickyMagnetReturnInput) *AccountSelectionResult {
	scope := anthropicStickyMagnetScopeForGroup(ctx, in.groupID)
	if scope == nil || in.group == nil || in.group.Platform != PlatformAnthropic || in.platform != PlatformAnthropic {
		return nil
	}
	if in.sessionHash == "" || in.stickyAccountID <= 0 || in.excluded(in.stickyAccountID) {
		return nil
	}
	sticky, ok := in.accountByID[in.stickyAccountID]
	if !ok || !stickyMagnetAccountUsableFor(ctx, sticky) {
		return nil
	}
	if gatewayProfitControlGateActive(ctx) || s.concurrencyService == nil {
		return nil
	}
	store := scope.store()
	if store == nil {
		return nil
	}

	// Strictly better candidates only; nothing else is read before one exists.
	var better []*Account
	if in.candidates != nil {
		for _, acc := range in.candidates {
			if acc != nil && acc.ID != sticky.ID && acc.Priority < sticky.Priority && !in.excluded(acc.ID) {
				better = append(better, acc)
			}
		}
	} else {
		for i := range in.accounts {
			acc := &in.accounts[i]
			if acc.ID == sticky.ID || acc.Priority >= sticky.Priority || in.excluded(acc.ID) {
				continue
			}
			if s.stickyMagnetLayer2Eligible(ctx, acc, &in) {
				better = append(better, acc)
			}
		}
	}
	if len(better) == 0 {
		return nil
	}
	better, health, healthKnown := s.stickyMagnetFilterReturnCandidates(ctx, scope, &in, better)
	in.health = health
	if !healthKnown || len(better) == 0 {
		return nil
	}

	gid := scope.GroupID
	if scope.Mode == AnthropicStickyMagnetModeApply {
		inCooldown, err := store.InReturnCooldown(ctx, gid, in.sessionHash)
		if err != nil || inCooldown {
			slog.Debug("gateway.sticky_magnet_cooldown", "group_id", gid, "session", shortSessionHash(in.sessionHash), "in_cooldown", inCooldown, "error", err)
			return nil
		}
	}

	loads := make([]AccountWithConcurrency, 0, len(better))
	for _, acc := range better {
		loads = append(loads, AccountWithConcurrency{ID: acc.ID, MaxConcurrency: acc.EffectiveLoadFactor()})
	}
	loadMap, err := s.concurrencyService.GetAccountsLoadBatch(ctx, loads)
	if err != nil {
		return nil
	}
	var available []accountWithLoad
	for _, acc := range better {
		info := loadMap[acc.ID]
		if info == nil {
			info = &AccountLoadInfo{AccountID: acc.ID}
		}
		if info.LoadRate < scope.Threshold {
			available = append(available, accountWithLoad{account: acc, loadInfo: info})
		}
	}
	if len(available) == 0 {
		return nil
	}

	if scope.Mode == AnthropicStickyMagnetModeObserve {
		best := filterByMinLoadRate(filterByMinPriority(available))
		if marked, err := store.MarkReturnObserved(ctx, gid, in.sessionHash, scope.Cooldown); err == nil && marked && len(best) > 0 {
			logStickyMagnetReturn(ctx, scope, "would_return", "", &in, sticky, best[0])
		}
		return nil
	}

	for len(available) > 0 {
		layer := filterByMinPriority(available)
		if in.preferSoonestReset {
			layer = filterBySoonestReset(layer)
		}
		layer = filterByMinLoadRate(layer)
		selected := selectByLRU(layer, in.preferOAuth)
		if selected == nil {
			return nil
		}
		target := *selected
		available = removeAccountWithLoad(available, target.account.ID)

		slot, err := s.tryAcquireAccountSlot(ctx, target.account.ID, target.account.Concurrency)
		if err != nil || slot == nil || !slot.Acquired {
			continue
		}
		// The batch load above may come from a short-lived cache shared by
		// concurrent sessions. Re-read it now that this request holds a slot:
		// two sessions racing for the same target each see the other's slot,
		// so together they can not push it past the threshold.
		if !s.stickyMagnetLoadStillUnderThreshold(ctx, target.account, scope.Threshold) {
			if slot.ReleaseFunc != nil {
				slot.ReleaseFunc()
			}
			continue
		}
		if !s.checkAndRegisterSession(ctx, target.account, in.sessionHash) {
			if slot.ReleaseFunc != nil {
				slot.ReleaseFunc()
			}
			continue
		}
		res, err := s.newSelectionResult(ctx, target.account, true, slot.ReleaseFunc, nil)
		if err != nil || res == nil {
			// newSelectionResult releases the slot when hydration fails.
			return nil
		}
		release := func() {
			if res.ReleaseFunc != nil {
				res.ReleaseFunc()
			}
		}
		if !s.stickyMagnetRecheckHydrated(ctx, res.Account, sticky, &in) {
			release()
			return nil
		}
		result, err := store.CommitReturn(ctx, gid, in.sessionHash, sticky.ID, target.account.ID, stickySessionTTL, scope.Cooldown, stickyMagnetHealthCheck(in.requestedModel, time.Now()))
		if err != nil {
			release()
			logStickyMagnetReturn(ctx, scope, "return_lost", "store_error", &in, sticky, target)
			return nil
		}
		switch result {
		case StickyMagnetCommitOK:
			scope.markReturned(target.account.ID)
			logStickyMagnetReturn(ctx, scope, "return", "", &in, sticky, target)
			return res
		case StickyMagnetCommitAlready:
			scope.markReturned(target.account.ID)
			return res
		default:
			// Only the concurrency slot is released. The session registration
			// on the target is shared by every request of the session, so a
			// concurrent winner may be using it; an unused one expires.
			release()
			reason := "conflict"
			switch result {
			case StickyMagnetCommitCooldown:
				reason = "cooldown"
			case StickyMagnetCommitUnhealthy:
				reason = "unhealthy"
			}
			logStickyMagnetReturn(ctx, scope, "return_lost", reason, &in, sticky, target)
			return nil
		}
	}
	return nil
}

// stickyMagnetLoadStillUnderThreshold reads the target's load bypassing the
// cache, after this request acquired a slot on it, and checks the load of
// everyone else against the threshold. An unreadable load counts as over.
func (s *GatewayService) stickyMagnetLoadStillUnderThreshold(ctx context.Context, account *Account, threshold int) bool {
	// An account without a concurrency limit holds no slots, so its load can
	// not be measured: it only qualifies when no threshold below 100% is set.
	if account.Concurrency <= 0 {
		return threshold >= anthropicStickyMagnetMaxThreshold
	}
	factor := account.EffectiveLoadFactor()
	if factor <= 0 {
		return true
	}
	loads, err := s.concurrencyService.GetAccountsLoadBatchFresh(ctx, []AccountWithConcurrency{{ID: account.ID, MaxConcurrency: factor}})
	if err != nil {
		return false
	}
	info := loads[account.ID]
	if info == nil {
		return true
	}
	others := info.CurrentConcurrency - 1 + info.WaitingCount
	if others < 0 {
		others = 0
	}
	return others*100/factor < threshold
}

func removeAccountWithLoad(accounts []accountWithLoad, accountID int64) []accountWithLoad {
	out := make([]accountWithLoad, 0, len(accounts))
	for _, acc := range accounts {
		if acc.account.ID != accountID {
			out = append(out, acc)
		}
	}
	return out
}

// ResolveAnthropicStickyMagnetGroup returns the group the scheduler will use
// for this key's group (Claude Code restriction may substitute a fallback).
func (s *GatewayService) ResolveAnthropicStickyMagnetGroup(ctx context.Context, groupID *int64) *Group {
	if s == nil || groupID == nil {
		return nil
	}
	group, _, err := s.checkClaudeCodeRestriction(ctx, groupID)
	if err != nil {
		return nil
	}
	return group
}

// AnthropicStickyMagnetAccountUsable reports, read-only, whether an account is
// still schedulable in the group. It never goes through getSchedulableAccount,
// whose threshold check may change the account's scheduling state. known is
// false when the account could not be read.
func (s *GatewayService) AnthropicStickyMagnetAccountUsable(ctx context.Context, groupID, accountID int64) (usable bool, known bool) {
	if s == nil || accountID <= 0 {
		return false, false
	}
	var (
		account *Account
		err     error
	)
	switch {
	case s.schedulerSnapshot != nil:
		account, err = s.schedulerSnapshot.GetAccount(ctx, accountID)
	case s.accountRepo != nil:
		account, err = s.accountRepo.GetByID(ctx, accountID)
	default:
		return false, false
	}
	if err != nil {
		return false, false
	}
	if account == nil {
		return false, true
	}
	gid := groupID
	if !stickyMagnetAccountUsableFor(ctx, account) || !s.isAccountInGroup(account, &gid) {
		return false, true
	}
	return true, true
}
