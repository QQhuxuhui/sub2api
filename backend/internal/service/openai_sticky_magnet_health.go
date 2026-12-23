package service

import (
	"context"
	"log/slog"
	"time"
)

// Health side of the OpenAI sticky magnet: real upstream outcomes of requests
// in a group whose magnet is observe or apply go to the account results
// window shared with the Anthropic magnet (sticky_magnet_acct:{account}).
// The window is only read to drop return targets; it never changes an
// account's scheduling. Handlers record next to their existing scheduling
// reports, with the group they scheduled in.

// OpenAIStickyMagnetFailureCountable reports whether a failover error says
// something about the account: rule switches, request compatibility errors,
// configured stream retries, request- or provider-scoped failures and
// request-scoped capacity shedding do not.
func OpenAIStickyMagnetFailureCountable(failoverErr *UpstreamFailoverError) bool {
	if failoverErr == nil || failoverErr.FailoverRuleID != "" {
		return false
	}
	if !failoverErr.ShouldReportAccountScheduleFailure() {
		return false
	}
	if failoverErr.RequestScopedTransient {
		return false
	}
	return failoverErr.Scope != GatewayFailureScopeRequest && failoverErr.Scope != GatewayFailureScopeProvider
}

// RecordOpenAIStickyMagnetOutcome writes one result for account when groupID
// has the magnet on. Write errors are only logged.
func (s *OpenAIGatewayService) RecordOpenAIStickyMagnetOutcome(ctx context.Context, groupID *int64, account *Account, success bool) {
	if s == nil || s.openAIStickyMagnet == nil || account == nil || account.ID <= 0 || ctx == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	if account.Platform != PlatformOpenAI {
		return
	}
	if _, ok := s.openAIStickyMagnet.ruleFor(ctx, groupID); !ok {
		return
	}
	store := s.openAIStickyMagnet.store
	if store == nil {
		return
	}
	event := StickyMagnetHealthEvent{
		AccountID:         account.ID,
		At:                time.Now(),
		TTL:               openAIStickyMagnetHealthWindow,
		WindowSize:        StickyMagnetSessionWindowSize,
		AccountWindowSize: StickyMagnetAccountWindowSize,
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stickyMagnetHealthWriteTimeout)
	defer cancel()
	var err error
	if success {
		err = store.RecordHealthSuccess(writeCtx, event)
	} else {
		err = store.RecordHealthFailure(writeCtx, event)
	}
	if err != nil {
		slog.Debug("openai.sticky_magnet_health_write_failed", "account_id", account.ID, "error", err)
	}
}
