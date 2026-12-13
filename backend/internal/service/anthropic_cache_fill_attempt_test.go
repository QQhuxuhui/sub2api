//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicCacheFillScopeForAttempt(t *testing.T) {
	// Key's own group 18 is off, the intent rule's target group 20 is on.
	svc, _ := cacheFillServiceForTest(t,
		AnthropicCacheFillGroupRule{GroupID: 18, Mode: AnthropicCacheFillModeOff},
		AnthropicCacheFillGroupRule{GroupID: 20, Mode: AnthropicCacheFillModeApply, UserIDs: []int64{87}},
	)
	body := []byte(`{"model":"m"}`)
	var resolved []int64
	resolve := func(_ context.Context, id *int64) *int64 {
		resolved = append(resolved, *id)
		return id
	}

	t.Run("ordinary scheduling uses the key's group", func(t *testing.T) {
		require.Nil(t, svc.ScopeForAttempt(context.Background(), cacheFillGroupID(18), 22, 87, 1, body, resolve))
		scope := svc.ScopeForAttempt(context.Background(), cacheFillGroupID(20), 22, 87, 1, body, resolve)
		require.NotNil(t, scope)
		require.Equal(t, int64(20), scope.GroupID)
	})

	t.Run("API-key intent rule uses its target group", func(t *testing.T) {
		decision := &IntentRouteDecision{GroupID: 18, Intent: "coding", TargetAPIKeyID: 5, TargetGroupID: 20, TargetPlatform: PlatformAnthropic}
		decision.markSelectedViaGroup(22)
		ctx := WithIntentRouteDecision(context.Background(), decision)
		resolved = nil

		scope := svc.ScopeForAttempt(ctx, cacheFillGroupID(18), 22, 87, 1, body, resolve)
		require.NotNil(t, scope, "the target group has the switch on")
		require.Equal(t, int64(20), scope.GroupID)
		require.Equal(t, []int64{20}, resolved, "Claude Code fallback is resolved on the target group")
		require.Equal(t, int64(87), scope.UserID, "lists match the original user and key")

		require.Nil(t, svc.ScopeForAttempt(ctx, cacheFillGroupID(18), 22, 88, 1, body, resolve), "user not on the target group's list")
		// Another account of the same request was not picked by the rule.
		require.Nil(t, svc.ScopeForAttempt(ctx, cacheFillGroupID(18), 23, 87, 1, body, resolve))
	})

	t.Run("account-level intent rule keeps the key's group", func(t *testing.T) {
		decision := &IntentRouteDecision{GroupID: 18, Intent: "coding"}
		decision.markSelected(22)
		ctx := WithIntentRouteDecision(context.Background(), decision)
		require.Nil(t, svc.ScopeForAttempt(ctx, cacheFillGroupID(18), 22, 87, 1, body, resolve))
		require.NotNil(t, svc.ScopeForAttempt(ctx, cacheFillGroupID(20), 22, 87, 1, body, resolve))
	})

	t.Run("nil service is off", func(t *testing.T) {
		var nilSvc *AnthropicCacheFillService
		require.Nil(t, nilSvc.ScopeForAttempt(context.Background(), cacheFillGroupID(20), 22, 87, 1, body, resolve))
	})
}
