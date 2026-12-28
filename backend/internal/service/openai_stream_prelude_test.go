//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

func (s *stubProbeAvailability) HasServableOpenAIAccountNow(ctx context.Context, groupID int64, platform, model string, capability OpenAIEndpointCapability) bool {
	s.capabilities = append(s.capabilities, capability)
	return s.HasServableAccountNow(ctx, groupID, platform, model)
}

func preludeCovers(s *IntentRouterService, ctx context.Context, groupID, userID, keyID int64) bool {
	_, ok := s.OpenAIStreamPreludePlanFor(ctx, groupID, userID, keyID)
	return ok
}

func TestOpenAIStreamPrelude_Delay(t *testing.T) {
	ctx := context.Background()
	f := newIntentRouteFixture(t)
	alice, aliceKeys := jevUserWithKeys(t, f, "alice@example.com", 1)

	view, err := f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: true})
	require.NoError(t, err)
	require.Equal(t, 800, view.Config.DelayMinMs, "default range")
	require.Equal(t, 1800, view.Config.DelayMaxMs)
	require.Equal(t, 2500, *view.Config.SizeDelayMaxMs, "default size delay")
	require.Equal(t, "response.heartbeat", view.Config.ResponsesEvent, "default event")
	plan, ok := f.svc.OpenAIStreamPreludePlanFor(ctx, f.groupID, alice, aliceKeys[0])
	require.True(t, ok)
	require.Equal(t, OpenAIStreamPreludePlan{MinDelay: 800 * time.Millisecond, MaxDelay: 1800 * time.Millisecond, SizeDelay: 2500 * time.Millisecond, ResponsesEvent: "response.heartbeat"}, plan)

	zero := 0
	_, err = f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: true, DelayMinMs: 500, DelayMaxMs: 900, SizeDelayMaxMs: &zero, ResponsesEvent: " response.custom_beat "})
	require.NoError(t, err)
	plan, _ = f.svc.OpenAIStreamPreludePlanFor(ctx, f.groupID, alice, aliceKeys[0])
	require.Equal(t, OpenAIStreamPreludePlan{MinDelay: 500 * time.Millisecond, MaxDelay: 900 * time.Millisecond, ResponsesEvent: "response.custom_beat"}, plan, "0 turns the size delay off")

	for _, size := range []int{-1, 10001} {
		_, err = f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: true, SizeDelayMaxMs: &size})
		require.Equal(t, "STREAM_PRELUDE_INVALID_SIZE_DELAY", infraerrors.Reason(err), "%d", size)
	}
	for _, event := range []string{"keepalive", "response.created", "response.in_progress", "response.output_text.delta", "response.reasoning_summary_part.added", "error", "Response.Beat", "beat event", "response..x"} {
		_, err = f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: true, ResponsesEvent: event})
		require.Equal(t, "STREAM_PRELUDE_INVALID_EVENT", infraerrors.Reason(err), "%q", event)
	}

	for _, bad := range [][2]int{{-1, 100}, {900, 500}, {0, 10001}} {
		_, err = f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: true, DelayMinMs: bad[0], DelayMaxMs: bad[1]})
		require.Equal(t, "STREAM_PRELUDE_INVALID_DELAY", infraerrors.Reason(err), "%v", bad)
	}
}

func TestOpenAIStreamPrelude_ScopeAndAvailability(t *testing.T) {
	ctx := context.Background()
	f := newIntentRouteFixture(t)
	avail := &stubProbeAvailability{ok: true}
	f.svc.SetMonitorProbeAvailability(avail)
	alice, aliceKeys := jevUserWithKeys(t, f, "alice@example.com", 2)
	bob, bobKeys := jevUserWithKeys(t, f, "bob@example.com", 1)

	require.False(t, preludeCovers(f.svc, ctx, f.groupID, alice, aliceKeys[0]), "off until saved")

	_, err := f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: true})
	require.NoError(t, err)
	require.True(t, preludeCovers(f.svc, ctx, f.groupID, bob, bobKeys[0]), "everyone, at once")
	require.False(t, preludeCovers(f.svc, ctx, f.groupID+1, bob, bobKeys[0]), "other groups untouched")

	require.True(t, f.svc.OpenAIStreamPreludeServableNow(ctx, f.groupID, PlatformOpenAI, "gpt-6.1-sol", OpenAIEndpointCapabilityChatCompletions))
	require.Equal(t, []OpenAIEndpointCapability{OpenAIEndpointCapabilityChatCompletions}, avail.capabilities, "the request's capability is checked")
	avail.ok = false
	require.False(t, f.svc.OpenAIStreamPreludeServableNow(ctx, f.groupID, PlatformOpenAI, "gpt-6.1-sol", ""))

	// Listed: Alice narrowed to her first key; Bob not listed.
	view, err := f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{
		Enabled: true, Scope: domain.IntentJevScopeListed, UserIDs: []int64{alice}, APIKeys: []domain.IntentJevAPIKey{{ID: aliceKeys[0]}},
	})
	require.NoError(t, err)
	require.Equal(t, alice, view.Config.APIKeys[0].UserID, "owner filled in")
	require.True(t, preludeCovers(f.svc, ctx, f.groupID, alice, aliceKeys[0]))
	require.False(t, preludeCovers(f.svc, ctx, f.groupID, alice, aliceKeys[1]))
	require.False(t, preludeCovers(f.svc, ctx, f.groupID, bob, bobKeys[0]))

	_, err = f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, domain.OpenAIStreamPreludeConfig{Enabled: false, Scope: domain.IntentJevScopeAll})
	require.NoError(t, err)
	require.False(t, preludeCovers(f.svc, ctx, f.groupID, alice, aliceKeys[0]), "off again")

	got, err := f.svc.GetOpenAIStreamPrelude(ctx, f.groupID)
	require.NoError(t, err)
	require.False(t, got.Config.Enabled)
}

func TestOpenAIStreamPrelude_Validation(t *testing.T) {
	ctx := context.Background()
	f := newIntentRouteFixture(t)
	save := func(cfg domain.OpenAIStreamPreludeConfig) error {
		_, err := f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, cfg)
		return err
	}
	require.Equal(t, "STREAM_PRELUDE_SCOPE_EMPTY", infraerrors.Reason(save(domain.OpenAIStreamPreludeConfig{Enabled: true, Scope: domain.IntentJevScopeListed})))
	require.Equal(t, "STREAM_PRELUDE_INVALID_SCOPE", infraerrors.Reason(save(domain.OpenAIStreamPreludeConfig{Scope: "some"})))
	_, err := f.svc.SaveOpenAIStreamPrelude(ctx, 99999, domain.OpenAIStreamPreludeConfig{})
	require.Equal(t, "GROUP_NOT_FOUND", infraerrors.Reason(err))

	got, err := f.svc.GetOpenAIStreamPrelude(ctx, f.groupID)
	require.NoError(t, err)
	require.Equal(t, domain.IntentJevScopeAll, got.Config.Scope, "defaults when never saved")
	require.NotNil(t, got.Config.UserIDs)
}

func TestOpenAIStreamPrelude_Exclude(t *testing.T) {
	ctx := context.Background()
	f := newIntentRouteFixture(t)
	alice, aliceKeys := jevUserWithKeys(t, f, "alice@example.com", 2)
	bob, bobKeys := jevUserWithKeys(t, f, "bob@example.com", 1)
	save := func(cfg domain.OpenAIStreamPreludeConfig) (*OpenAIStreamPreludeView, error) {
		cfg.Enabled = true
		return f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, cfg)
	}
	covers := func(userID, keyID int64) bool { return preludeCovers(f.svc, ctx, f.groupID, userID, keyID) }

	// One key: the user's other key and everyone else keep the early event.
	view, err := save(domain.OpenAIStreamPreludeConfig{
		ExcludeUserIDs: []int64{alice, alice},
		ExcludeAPIKeys: []domain.IntentJevAPIKey{{ID: aliceKeys[0]}, {ID: aliceKeys[0]}},
	})
	require.NoError(t, err)
	require.Equal(t, []int64{alice}, view.Config.ExcludeUserIDs)
	require.Equal(t, []domain.IntentJevAPIKey{{ID: aliceKeys[0], UserID: alice}}, view.Config.ExcludeAPIKeys, "owner filled in")
	require.Equal(t, "alice@example.com", view.ExcludeScope.Users[0].Email)
	require.Equal(t, aliceKeys[0], view.ExcludeScope.APIKeys[0].ID)
	require.Empty(t, view.Scope.Users)
	require.False(t, covers(alice, aliceKeys[0]))
	require.True(t, covers(alice, aliceKeys[1]))
	require.True(t, covers(bob, bobKeys[0]))

	// Kept but unused while the scope is listed, and back in use afterwards.
	listed := view.Config
	listed.Scope, listed.UserIDs = domain.IntentJevScopeListed, []int64{alice}
	_, err = save(listed)
	require.NoError(t, err)
	require.True(t, covers(alice, aliceKeys[0]))
	require.False(t, covers(bob, bobKeys[0]))
	got, err := f.svc.GetOpenAIStreamPrelude(ctx, f.groupID)
	require.NoError(t, err)
	require.Equal(t, view.Config.ExcludeAPIKeys, got.Config.ExcludeAPIKeys)
	require.Equal(t, "alice@example.com", got.ExcludeScope.Users[0].Email)
	back := got.Config
	back.Scope = domain.IntentJevScopeAll
	_, err = save(back)
	require.NoError(t, err)
	require.False(t, covers(alice, aliceKeys[0]))
	require.True(t, covers(bob, bobKeys[0]))

	// The whole user, keys made later included.
	_, err = save(domain.OpenAIStreamPreludeConfig{ExcludeUserIDs: []int64{alice}})
	require.NoError(t, err)
	require.False(t, covers(alice, aliceKeys[0]))
	require.False(t, covers(alice, aliceKeys[1]))
	require.False(t, covers(alice, 987654))
	require.True(t, covers(bob, bobKeys[0]))

	// Refused lists leave the saved one in force.
	for _, tc := range []struct {
		key    int64
		reason string
	}{
		{0, "STREAM_PRELUDE_INVALID_EXCLUDE_KEY"},
		{-1, "STREAM_PRELUDE_INVALID_EXCLUDE_KEY"},
		{987654, "INTENT_JEV_API_KEY_NOT_FOUND"},
		{bobKeys[0], "INTENT_JEV_API_KEY_USER_NOT_LISTED"},
	} {
		for _, scope := range []string{domain.IntentJevScopeAll, domain.IntentJevScopeListed} {
			_, err = save(domain.OpenAIStreamPreludeConfig{Scope: scope, UserIDs: []int64{bob}, ExcludeUserIDs: []int64{alice}, ExcludeAPIKeys: []domain.IntentJevAPIKey{{ID: tc.key}}})
			require.Equal(t, tc.reason, infraerrors.Reason(err), "%d %s", tc.key, scope)
		}
	}
	require.False(t, covers(alice, aliceKeys[1]))

	// A row saved before the lists existed excludes nobody.
	_, err = f.client.OpenAIStreamPrelude.Update().SetConfig(domain.OpenAIStreamPreludeConfig{Enabled: true, Scope: domain.IntentJevScopeAll}).Save(ctx)
	require.NoError(t, err)
	f.svc.InvalidateConfig(ctx)
	require.True(t, covers(alice, aliceKeys[0]))
	got, err = f.svc.GetOpenAIStreamPrelude(ctx, f.groupID)
	require.NoError(t, err)
	require.NotNil(t, got.Config.ExcludeUserIDs)
	require.NotNil(t, got.Config.ExcludeAPIKeys)
}

func TestResponsesStreamPreludePlanFor_StandardOpening(t *testing.T) {
	ctx := context.Background()
	f := newIntentRouteFixture(t)
	alice, aliceKeys := jevUserWithKeys(t, f, "alice@example.com", 2)
	bob, bobKeys := jevUserWithKeys(t, f, "bob@example.com", 1)
	const none, plain, standard = "none", "plain", "standard"
	plan := func(user, key int64, stateless bool) string {
		p, ok := f.svc.ResponsesStreamPreludePlanFor(ctx, f.groupID, user, key, func() bool { return stateless })
		switch {
		case !ok:
			return none
		case p.StandardOpening:
			require.Equal(t, "response.heartbeat", p.ResponsesEvent)
			return standard
		}
		return plain
	}
	// Alice is listed with her first key only.
	list := func(scope, option string) domain.OpenAIStreamPreludeConfig {
		cfg := domain.OpenAIStreamPreludeConfig{Enabled: true, Scope: scope, StandardOpening: option}
		keys := []domain.IntentJevAPIKey{{ID: aliceKeys[0]}}
		cfg.ExcludeUserIDs, cfg.ExcludeAPIKeys = []int64{alice}, keys
		if scope == domain.IntentJevScopeListed {
			cfg.UserIDs, cfg.APIKeys = []int64{alice}, keys
		}
		return cfg
	}
	for _, tc := range []struct {
		scope, option                 string
		listed, listedStateful        string
		other, otherStateful, chatSee string // chatSee: the listed key on Chat and Gemini
	}{
		{"all", "", none, none, plain, plain, none},
		{"all", "listed", standard, none, plain, plain, none},
		{"all", "all", none, none, standard, plain, none},
		{"listed", "", plain, plain, none, none, plain},
		{"listed", "listed", standard, plain, none, none, plain},
		{"listed", "all", standard, plain, none, none, plain},
	} {
		name := tc.scope + "/" + tc.option
		view, err := f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, list(tc.scope, tc.option))
		require.NoError(t, err, name)
		require.Equal(t, tc.option, view.Config.StandardOpening, name)
		require.Equal(t, []int64{alice}, view.Config.ExcludeUserIDs, name)
		require.Equal(t, tc.listed, plan(alice, aliceKeys[0], true), name)
		require.Equal(t, tc.listedStateful, plan(alice, aliceKeys[0], false), name)
		for _, other := range [][2]int64{{alice, aliceKeys[1]}, {bob, bobKeys[0]}} {
			require.Equal(t, tc.other, plan(other[0], other[1], true), name)
			require.Equal(t, tc.otherStateful, plan(other[0], other[1], false), name)
		}
		p, ok := f.svc.OpenAIStreamPreludePlanFor(ctx, f.groupID, alice, aliceKeys[0])
		require.Equal(t, tc.chatSee == plain, ok, name)
		require.False(t, p.StandardOpening, name)
	}

	_, err := f.svc.SaveOpenAIStreamPrelude(ctx, f.groupID, list("all", "some"))
	require.Equal(t, "STREAM_PRELUDE_INVALID_STANDARD_OPENING", infraerrors.Reason(err))

	// A value edited in by hand counts as off, and off never asks about the request.
	cfg := list("all", "some")
	_, err = f.client.OpenAIStreamPrelude.Update().SetConfig(cfg).Save(ctx)
	require.NoError(t, err)
	f.svc.InvalidateConfig(ctx)
	_, ok := f.svc.ResponsesStreamPreludePlanFor(ctx, f.groupID, bob, bobKeys[0], func() bool { t.Fatal("asked"); return true })
	require.True(t, ok)
}
