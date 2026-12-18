package service

// Merging upstream v0.2.30 (gptniubi): selection results are now hydrated
// against a scheduling group, and with Simple-mode group isolation on an
// account outside that group is rejected. An intent rule that names accounts
// explicitly routes across groups on purpose, so those targets are hydrated
// against a group they actually belong to; everything else hydration does
// (fresh account state, profit gate) still applies.

// intentRouteHydrationGroup returns the group to hydrate an explicitly named
// intent target under: the preferred group when the account belongs to it,
// otherwise one of the account's own groups (nil for an ungrouped account).
func intentRouteHydrationGroup(account *Account, preferred *int64) *int64 {
	if account == nil || account.matchesSchedulingGroup(preferred) {
		return preferred
	}
	for _, id := range account.GroupIDs {
		if id > 0 {
			gid := id
			return &gid
		}
	}
	for _, binding := range account.AccountGroups {
		if binding.GroupID > 0 {
			gid := binding.GroupID
			return &gid
		}
	}
	return nil
}

// detachIntentRouteNestedSelection keeps an API-key rule's nested selection
// from looking like a Claude Code fallback to the handlers: upstream's
// EffectiveGroup/SelectionCtx make them swap the scheduling key, request
// context and channel mapping to the selection's group, which intent routing
// never did (the target group's policies already applied during selection).
func detachIntentRouteNestedSelection(result *AccountSelectionResult) *AccountSelectionResult {
	if result != nil {
		result.EffectiveGroup = nil
		result.SelectionCtx = nil
	}
	return result
}
