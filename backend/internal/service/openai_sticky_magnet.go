package service

import (
	"context"
	"log/slog"
	"sort"
	"time"
)

// Return side of the OpenAI sticky magnet (see openai_sticky_magnet_policy.go).
// The legacy scheduler calls openAIStickyMagnetTryReturn right before it takes
// a slot on the session's bound account; nil means "carry on as before".

// openAIStickyMagnetHealthWindow is the account results window (same as the
// Anthropic magnet's account rule).
const openAIStickyMagnetHealthWindow = stickyMagnetHealthTTL

// openAIStickyMagnetRuleOff disables the model streak and session rules of
// the shared CommitReturn script: only the account rule applies here.
const openAIStickyMagnetRuleOff = 1 << 30

// openAIStickyMagnetRequest carries the constraints the outer selection loop
// checks after the legacy scheduler returned, so a return target can be
// checked against them before the binding moves.
type openAIStickyMagnetRequest struct {
	transport           OpenAIUpstreamTransport
	capability          OpenAIEndpointCapability
	imageCapability     OpenAIImagesCapability
	imagesHighRes       bool
	compact             bool
	hasPreviousResponse bool
}

type openAIStickyMagnetRequestKey struct{}
type openAIStickyMagnetDisabledKey struct{}

func withOpenAIStickyMagnetRequest(ctx context.Context, req openAIStickyMagnetRequest) context.Context {
	if ctx == nil {
		return ctx
	}
	if prev, ok := ctx.Value(openAIStickyMagnetRequestKey{}).(openAIStickyMagnetRequest); ok && prev.hasPreviousResponse {
		// A retry may clear previous_response_id; the request still carried one.
		req.hasPreviousResponse = true
	}
	return context.WithValue(ctx, openAIStickyMagnetRequestKey{}, req)
}

func openAIStickyMagnetRequestFromContext(ctx context.Context) (openAIStickyMagnetRequest, bool) {
	if ctx == nil {
		return openAIStickyMagnetRequest{}, false
	}
	req, ok := ctx.Value(openAIStickyMagnetRequestKey{}).(openAIStickyMagnetRequest)
	return req, ok
}

// WithOpenAIStickyMagnetDisabled marks a request (a WebSocket connection) in
// which no return happens.
func WithOpenAIStickyMagnetDisabled(ctx context.Context) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, openAIStickyMagnetDisabledKey{}, true)
}

func openAIStickyMagnetDisabled(ctx context.Context) bool {
	if ctx == nil {
		return true
	}
	disabled, _ := ctx.Value(openAIStickyMagnetDisabledKey{}).(bool)
	return disabled
}

// openAIStickyMagnetReturnInput is what the legacy Layer 1 knows.
type openAIStickyMagnetReturnInput struct {
	groupID            *int64
	platform           string
	sessionHash        string
	requestedModel     string
	excludedIDs        map[int64]struct{}
	requireCompact     bool
	requiredCapability OpenAIEndpointCapability
	needsUpstreamCheck bool
	sticky             *Account
	// accounts is the group's schedulable list when the caller already has
	// it; nil makes the function load it.
	accounts []Account
}

func (in *openAIStickyMagnetReturnInput) excluded(accountID int64) bool {
	if in.excludedIDs == nil {
		return false
	}
	_, ok := in.excludedIDs[accountID]
	return ok
}

func (s *OpenAIGatewayService) openAIStickyMagnetSessionKey(sessionHash string) string {
	return s.openAISessionCacheKey(sessionHash)
}

func openAIStickyMagnetHealthCheck(now time.Time) StickyMagnetHealthCheck {
	return StickyMagnetHealthCheck{
		WindowStart:        now.Add(-openAIStickyMagnetHealthWindow),
		ModelFailThreshold: openAIStickyMagnetRuleOff,
		SessionWindowSize:  StickyMagnetSessionWindowSize,
		SessionFailMin:     openAIStickyMagnetRuleOff,
		AccountWindowSize:  StickyMagnetAccountWindowSize,
		AccountMinSamples:  stickyMagnetAccountMinSamples,
	}
}

// openAIStickyMagnetUnlimitedAllowed: an account without a concurrency limit
// holds no slots, so its load can not be measured; it only qualifies when no
// threshold below 100% is set.
func openAIStickyMagnetUnlimitedAllowed(account *Account, threshold int) bool {
	return account.Concurrency > 0 || threshold >= anthropicStickyMagnetMaxThreshold
}

// openAIStickyMagnetTargetAdmissible is the one admission check for a return
// target, used both to pick candidates and on the account a selection result
// finally carries (it is reloaded from the scheduler snapshot).
func (s *OpenAIGatewayService) openAIStickyMagnetTargetAdmissible(ctx context.Context, acc *Account, in *openAIStickyMagnetReturnInput, req openAIStickyMagnetRequest, threshold int, parentLookup func(int64) *Account) bool {
	if acc == nil || in.sticky == nil || acc.ID == in.sticky.ID || acc.Priority >= in.sticky.Priority || in.excluded(acc.ID) {
		return false
	}
	if !s.openAIAccountMatchesSchedulingGroup(acc, in.groupID) {
		return false
	}
	if !openAIStickyMagnetUnlimitedAllowed(acc, threshold) {
		return false
	}
	if openAICompatibleAccountEligibilityFailureReason(ctx, acc, in.platform, in.requestedModel, in.requireCompact, in.requiredCapability) != "" {
		return false
	}
	if !parentHealthyForShadow(acc, parentLookup) {
		return false
	}
	if s.isOpenAIAccountRequestRuntimeBlocked(acc, in.requestedModel) {
		return false
	}
	if in.needsUpstreamCheck && in.groupID != nil && s.isUpstreamModelRestrictedByChannel(ctx, *in.groupID, acc, in.requestedModel, in.requireCompact) {
		return false
	}
	if s.openAIGroupRequiresPrivacySet(ctx, in.groupID) && !acc.IsPrivacySet() {
		return false
	}
	if s.isOpenAIAccountBlockedBySchedulingThreshold(ctx, acc) {
		return false
	}
	if s.isOpenAIProxyStreamQuarantined(ctx, acc) {
		return false
	}
	if !s.isOpenAIAccountTransportCompatible(acc, req.transport) {
		return false
	}
	if !accountSupportsOpenAICapabilities(acc, req.capability, req.imageCapability, req.imagesHighRes) {
		return false
	}
	if s.isImageOrgBlockedForSelection(acc, req.imageCapability) {
		return false
	}
	if (in.requireCompact || req.compact) && openAICompactSupportTier(acc) == 0 {
		return false
	}
	return true
}

func logOpenAIStickyMagnet(event, reason string, rule openAIStickyMagnetRule, in *openAIStickyMagnetReturnInput, target *accountWithLoad) {
	attrs := []any{
		"event", event,
		"mode", rule.mode,
		"group_id", rule.groupID,
		"session", shortSessionHash(in.sessionHash),
		"from_account_id", in.sticky.ID,
		"from_priority", in.sticky.Priority,
		"model", in.requestedModel,
	}
	if reason != "" {
		attrs = append(attrs, "reason", reason)
	}
	if target != nil && target.account != nil {
		attrs = append(attrs, "to_account_id", target.account.ID, "to_priority", target.account.Priority)
		if target.loadInfo != nil {
			attrs = append(attrs, "to_load_rate", target.loadInfo.LoadRate)
		}
	}
	slog.Info("openai.sticky_magnet", attrs...)
}

// sortOpenAIStickyMagnetTargets orders by priority, then load, then least
// recently used (never used first).
func sortOpenAIStickyMagnetTargets(available []accountWithLoad) {
	sort.SliceStable(available, func(i, j int) bool {
		a, b := available[i], available[j]
		if a.account.Priority != b.account.Priority {
			return a.account.Priority < b.account.Priority
		}
		if a.loadInfo.LoadRate != b.loadInfo.LoadRate {
			return a.loadInfo.LoadRate < b.loadInfo.LoadRate
		}
		switch {
		case a.account.LastUsedAt == nil && b.account.LastUsedAt != nil:
			return true
		case a.account.LastUsedAt != nil && b.account.LastUsedAt == nil:
			return false
		case a.account.LastUsedAt == nil && b.account.LastUsedAt == nil:
			return false
		default:
			return a.account.LastUsedAt.Before(*b.account.LastUsedAt)
		}
	})
}

// openAIStickyMagnetTryReturn moves the session to a strictly higher priority
// account with room. It returns nil whenever it does not move the session,
// leaving the normal flow untouched; a non-nil result holds a slot.
func (s *OpenAIGatewayService) openAIStickyMagnetTryReturn(ctx context.Context, in openAIStickyMagnetReturnInput) *AccountSelectionResult {
	if s == nil || s.openAIStickyMagnet == nil || in.sticky == nil || in.sessionHash == "" {
		return nil
	}
	if openAIStickyMagnetDisabled(ctx) {
		return nil
	}
	req, ok := openAIStickyMagnetRequestFromContext(ctx)
	if !ok || req.hasPreviousResponse {
		return nil
	}
	if in.excluded(in.sticky.ID) || gatewayProfitControlGateActive(ctx) || s.concurrencyService == nil {
		return nil
	}
	rule, ok := s.openAIStickyMagnet.ruleFor(ctx, in.groupID)
	if !ok {
		return nil
	}
	store := s.openAIStickyMagnet.store
	if store == nil {
		return nil
	}

	accounts := in.accounts
	if accounts == nil {
		listed, err := s.listSchedulableAccounts(ctx, in.groupID, in.platform)
		if err != nil {
			return nil
		}
		accounts = listed
	}
	parentCache := make(map[int64]*Account)
	parentLookup := func(id int64) *Account {
		if a, ok := parentCache[id]; ok {
			return a
		}
		if s.accountRepo == nil {
			return nil
		}
		a, _ := s.accountRepo.GetByID(ctx, id)
		parentCache[id] = a
		return a
	}

	// Strictly better candidates only; nothing else is read before one exists.
	var better []*Account
	for i := range accounts {
		acc := &accounts[i]
		if acc.Priority >= in.sticky.Priority {
			continue
		}
		if s.openAIStickyMagnetTargetAdmissible(ctx, acc, &in, req, rule.threshold, parentLookup) {
			better = append(better, acc)
		}
	}
	if len(better) == 0 {
		return nil
	}

	now := time.Now()
	ids := make([]int64, 0, len(better))
	for _, acc := range better {
		ids = append(ids, acc.ID)
	}
	health, err := store.ReadHealth(ctx, rule.groupID, "", "", ids, now.Add(-openAIStickyMagnetHealthWindow))
	if err != nil {
		return nil
	}
	healthy := better[:0]
	for _, acc := range better {
		if health[acc.ID].accountTripped() {
			continue
		}
		healthy = append(healthy, acc)
	}
	better = healthy
	if len(better) == 0 {
		return nil
	}

	sessionKey := s.openAIStickyMagnetSessionKey(in.sessionHash)
	if rule.mode == AnthropicStickyMagnetModeApply {
		inCooldown, err := store.InReturnCooldown(ctx, rule.groupID, sessionKey)
		if err != nil || inCooldown {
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
	available := make([]accountWithLoad, 0, len(better))
	for _, acc := range better {
		info := loadMap[acc.ID]
		if info == nil {
			info = &AccountLoadInfo{AccountID: acc.ID}
		}
		if info.LoadRate >= rule.threshold {
			continue
		}
		// A load factor above the concurrency limit understates a full account.
		if acc.Concurrency > 0 && info.CurrentConcurrency >= acc.Concurrency {
			continue
		}
		available = append(available, accountWithLoad{account: acc, loadInfo: info})
	}
	if len(available) == 0 {
		return nil
	}
	sortOpenAIStickyMagnetTargets(available)

	if rule.mode == AnthropicStickyMagnetModeObserve {
		if marked, err := store.MarkReturnObserved(ctx, rule.groupID, sessionKey, rule.cooldown); err == nil && marked {
			logOpenAIStickyMagnet("would_return", "", rule, &in, &available[0])
		}
		return nil
	}

	ttl := openaiStickySessionTTL
	if s.cfg != nil && s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds > 0 {
		ttl = time.Duration(s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds) * time.Second
	}
	for i := range available {
		target := available[i]
		selection := s.openAIStickyMagnetAcquire(ctx, &in, req, rule, target.account, parentLookup)
		if selection == nil {
			continue
		}
		result, err := store.CommitReturn(ctx, rule.groupID, sessionKey, in.sticky.ID, selection.Account.ID, ttl, rule.cooldown, openAIStickyMagnetHealthCheck(time.Now()))
		if err != nil {
			releaseOpenAIStickyMagnetSelection(selection)
			logOpenAIStickyMagnet("return_lost", "store_error", rule, &in, &target)
			return nil
		}
		switch result {
		case StickyMagnetCommitOK:
			s.openAIStickyMagnetSyncLegacyKey(ctx, rule.groupID, in.sessionHash, in.sticky.ID, selection.Account.ID, ttl, store)
			logOpenAIStickyMagnet("return", "", rule, &in, &target)
			return selection
		case StickyMagnetCommitAlready:
			return selection
		default:
			releaseOpenAIStickyMagnetSelection(selection)
			reason := "conflict"
			switch result {
			case StickyMagnetCommitCooldown:
				reason = "cooldown"
			case StickyMagnetCommitUnhealthy:
				reason = "unhealthy"
			}
			logOpenAIStickyMagnet("return_lost", reason, rule, &in, &target)
			return nil
		}
	}
	return nil
}

func releaseOpenAIStickyMagnetSelection(selection *AccountSelectionResult) {
	if selection != nil && selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

// openAIStickyMagnetAcquire takes a slot on target the way Layer 2 does
// (fresh account, DB recheck, channel recheck, slot with the fresh limit),
// rechecks the load with this slot held, builds the selection result and
// rechecks the account that result carries. It returns nil, holding nothing,
// when any step fails.
func (s *OpenAIGatewayService) openAIStickyMagnetAcquire(ctx context.Context, in *openAIStickyMagnetReturnInput, req openAIStickyMagnetRequest, rule openAIStickyMagnetRule, target *Account, parentLookup func(int64) *Account) *AccountSelectionResult {
	fresh := s.resolveFreshSchedulableOpenAIAccount(ctx, target, in.platform, in.requestedModel, in.requireCompact, in.requiredCapability)
	if fresh == nil {
		return nil
	}
	fresh = s.recheckSelectedOpenAIAccountFromDB(ctx, fresh, in.groupID, in.platform, in.requestedModel, in.requireCompact, in.requiredCapability)
	if fresh == nil {
		return nil
	}
	if !s.openAIStickyMagnetTargetAdmissible(ctx, fresh, in, req, rule.threshold, parentLookup) {
		return nil
	}
	slot, err := s.tryAcquireAccountSlot(ctx, fresh.ID, fresh.Concurrency)
	if err != nil || slot == nil || !slot.Acquired {
		return nil
	}
	release := slot.ReleaseFunc
	if !s.openAIStickyMagnetLoadStillUnderThreshold(ctx, fresh, rule.threshold) {
		if release != nil {
			release()
		}
		return nil
	}
	selection, err := s.newAcquiredSelectionResult(ctx, fresh, release)
	if err != nil || selection == nil || selection.Account == nil {
		// newAcquiredSelectionResult released the slot on error.
		if err == nil {
			releaseOpenAIStickyMagnetSelection(selection)
		}
		return nil
	}
	if !s.openAIStickyMagnetTargetAdmissible(ctx, selection.Account, in, req, rule.threshold, parentLookup) {
		releaseOpenAIStickyMagnetSelection(selection)
		return nil
	}
	return selection
}

// openAIStickyMagnetLoadStillUnderThreshold reads the target's load bypassing
// the cache, after this request acquired a slot on it, and checks the load of
// everyone else against the threshold. An unreadable load counts as over.
func (s *OpenAIGatewayService) openAIStickyMagnetLoadStillUnderThreshold(ctx context.Context, account *Account, threshold int) bool {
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

// openAIStickyMagnetSyncLegacyKey moves the dual-written legacy binding too,
// only when it still points at the old account.
func (s *OpenAIGatewayService) openAIStickyMagnetSyncLegacyKey(ctx context.Context, groupID int64, sessionHash string, oldID, newID int64, ttl time.Duration, store AnthropicStickyMagnetStore) {
	if !s.openAISessionHashDualWriteOldEnabled() {
		return
	}
	legacyKey := s.openAILegacySessionCacheKey(ctx, sessionHash)
	if legacyKey == "" {
		return
	}
	if _, err := store.CompareAndSetSticky(ctx, groupID, legacyKey, oldID, newID, s.openAIStickyLegacyTTL(ttl)); err != nil {
		slog.Debug("openai.sticky_magnet_legacy_sync_failed", "group_id", groupID, "error", err)
	}
}
