package service

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIRequestNeedsParallelTools(t *testing.T) {
	fn := func(name string) string {
		return `{"type":"function","name":"` + name + `","parameters":{"type":"object","properties":{}}}`
	}
	two := `[` + fn("a") + `,` + fn("b") + `]`
	four := `[` + fn("a") + `,` + fn("b") + `,` + fn("c") + `,` + fn("d") + `]`
	cases := []struct {
		name   string
		format OpenAIParallelToolRequestFormat
		body   string
		want   bool
	}{
		{"responses string input four tools default", OpenAIParallelToolFormatResponses, `{"model":"m","input":"do four things","tools":` + four + `}`, true},
		{"responses string input explicit true", OpenAIParallelToolFormatResponses, `{"input":"x","parallel_tool_calls":true,"tools":` + four + `}`, true},
		{"responses explicit false", OpenAIParallelToolFormatResponses, `{"input":"x","parallel_tool_calls":false,"tools":` + four + `}`, false},
		{"responses false as string is not explicit", OpenAIParallelToolFormatResponses, `{"input":"x","parallel_tool_calls":"false","tools":` + two + `}`, true},
		{"responses one tool", OpenAIParallelToolFormatResponses, `{"input":"x","tools":[` + fn("a") + `]}`, false},
		{"responses no tools", OpenAIParallelToolFormatResponses, `{"input":"x"}`, false},
		{"responses additional tools complete two", OpenAIParallelToolFormatResponses, `{"input":[{"type":"additional_tools","role":"developer","tools":[` + fn("b") + `]},{"role":"user","content":"hi"}],"tools":[` + fn("a") + `]}`, true},
		{"responses additional tools only", OpenAIParallelToolFormatResponses, `{"input":[{"type":"additional_tools","tools":` + two + `}]}`, true},
		{"responses namespace counts once", OpenAIParallelToolFormatResponses, `{"input":"x","tools":[{"type":"namespace","name":"ns","tools":` + two + `}]}`, false},
		{"responses builtin tools count", OpenAIParallelToolFormatResponses, `{"input":"x","tools":[{"type":"web_search"},` + fn("a") + `]}`, true},
		{"tools not array", OpenAIParallelToolFormatResponses, `{"input":"x","tools":{"a":1}}`, false},
		{"invalid json", OpenAIParallelToolFormatResponses, `{"input":`, false},
		{"empty body", OpenAIParallelToolFormatResponses, ``, false},
		{"chat two tools", OpenAIParallelToolFormatChatCompletions, `{"messages":[],"tools":[{"type":"function","function":{"name":"a"}},{"type":"function","function":{"name":"b"}}]}`, true},
		{"chat explicit false", OpenAIParallelToolFormatChatCompletions, `{"messages":[],"parallel_tool_calls":false,"tools":[{"type":"function","function":{"name":"a"}},{"type":"function","function":{"name":"b"}}]}`, false},
		{"chat ignores additional tools", OpenAIParallelToolFormatChatCompletions, `{"input":[{"type":"additional_tools","tools":` + two + `}],"tools":[]}`, false},
		{"messages two tools", OpenAIParallelToolFormatAnthropicMessages, `{"messages":[],"tools":[{"name":"a","input_schema":{}},{"name":"b","input_schema":{}}]}`, true},
		{"messages disable parallel", OpenAIParallelToolFormatAnthropicMessages, `{"messages":[],"tool_choice":{"type":"auto","disable_parallel_tool_use":true},"tools":[{"name":"a"},{"name":"b"}]}`, false},
		{"messages ignores parallel_tool_calls", OpenAIParallelToolFormatAnthropicMessages, `{"messages":[],"parallel_tool_calls":false,"tools":[{"name":"a"},{"name":"b"}]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, OpenAIRequestNeedsParallelTools(tc.format, []byte(tc.body)))
		})
	}
}

func TestAccountOpenAINoParallelToolCalls(t *testing.T) {
	require.False(t, (*Account)(nil).OpenAINoParallelToolCalls())
	require.True(t, (&Account{Platform: PlatformOpenAI, Extra: map[string]any{AccountExtraOpenAINoParallelToolCalls: true}}).OpenAINoParallelToolCalls())
	require.False(t, (&Account{Platform: PlatformOpenAI, Extra: map[string]any{AccountExtraOpenAINoParallelToolCalls: false}}).OpenAINoParallelToolCalls())
	require.False(t, (&Account{Platform: PlatformOpenAI, Extra: map[string]any{AccountExtraOpenAINoParallelToolCalls: "true"}}).OpenAINoParallelToolCalls())
	require.False(t, (&Account{Platform: PlatformOpenAI}).OpenAINoParallelToolCalls())
	require.False(t, (&Account{Platform: PlatformGrok, Extra: map[string]any{AccountExtraOpenAINoParallelToolCalls: true}}).OpenAINoParallelToolCalls())
}

func newOpenAIParallelToolTestAccount(id int64, priority int, noParallel bool) Account {
	account := newOpenAIImageSizeTestAccount(id, priority)
	if noParallel {
		account.Extra[AccountExtraOpenAINoParallelToolCalls] = true
	}
	return account
}

func TestOpenAIParallelToolVetoReason(t *testing.T) {
	flagged := newOpenAIParallelToolTestAccount(1, 0, true)
	plain := newOpenAIParallelToolTestAccount(2, 0, false)
	pass := &openAIParallelToolPass{}
	ctx := context.WithValue(context.Background(), openAIParallelToolPassCtxKey{}, pass)

	vetoed, reason := openAIParallelToolVetoReason(ctx, &flagged)
	require.True(t, vetoed)
	require.Equal(t, openAIParallelToolUnsupportedReason, reason)
	require.EqualValues(t, 1, pass.excluded.Load())

	vetoed, _ = openAIParallelToolVetoReason(ctx, &plain)
	require.False(t, vetoed)

	vetoed, _ = openAIParallelToolVetoReason(withOpenAIParallelToolBoundAccount(ctx, flagged.ID), &flagged)
	require.False(t, vetoed, "a previous_response-bound account is exempt")

	disabled := context.WithValue(context.Background(), openAIParallelToolPassCtxKey{}, &openAIParallelToolPass{disabled: true})
	vetoed, _ = openAIParallelToolVetoReason(disabled, &flagged)
	require.False(t, vetoed, "the fallback pass does not veto")

	vetoed, _ = openAIParallelToolVetoReason(context.Background(), &flagged)
	require.False(t, vetoed, "no pass outside a marked request")
	require.EqualValues(t, 1, pass.excluded.Load())
}

func TestOpenAIParallelToolVetoInLegacyEligibility(t *testing.T) {
	flagged := newOpenAIParallelToolTestAccount(3, 0, true)
	ctx := context.WithValue(context.Background(), openAIParallelToolPassCtxKey{}, &openAIParallelToolPass{})
	require.Equal(t, "", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(context.Background(), &flagged, PlatformOpenAI, "gpt-5.4", false, ""))
	require.Equal(t, openAIParallelToolUnsupportedReason, openAICompatibleAccountEligibilityFailureReasonBeforeProfit(ctx, &flagged, PlatformOpenAI, "gpt-5.4", false, ""))
}

func TestSelectWithOpenAIParallelToolPasses(t *testing.T) {
	flagged := newOpenAIParallelToolTestAccount(4, 0, true)
	marked := WithOpenAIParallelToolRouting(context.Background())

	t.Run("unmarked request runs once", func(t *testing.T) {
		calls := 0
		_, _, err := selectWithOpenAIParallelToolPasses(context.Background(), nil, "m", func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
			calls++
			vetoed, _ := openAIParallelToolVetoReason(ctx, &flagged)
			require.False(t, vetoed)
			return nil, OpenAIAccountScheduleDecision{}, ErrNoAvailableAccounts
		})
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Equal(t, 1, calls)
	})

	t.Run("falls back when the veto emptied the pool", func(t *testing.T) {
		calls := 0
		selection, _, err := selectWithOpenAIParallelToolPasses(marked, nil, "m", func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
			calls++
			if vetoed, _ := openAIParallelToolVetoReason(ctx, &flagged); vetoed {
				return nil, OpenAIAccountScheduleDecision{}, ErrIntentRouteUnavailable
			}
			return &AccountSelectionResult{Account: &flagged, Acquired: true}, OpenAIAccountScheduleDecision{}, nil
		})
		require.NoError(t, err)
		require.Equal(t, flagged.ID, selection.Account.ID)
		require.Equal(t, 2, calls)
	})

	t.Run("no retry without any veto", func(t *testing.T) {
		calls := 0
		_, _, err := selectWithOpenAIParallelToolPasses(marked, nil, "m", func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
			calls++
			return nil, OpenAIAccountScheduleDecision{}, ErrNoAvailableAccounts
		})
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Equal(t, 1, calls)
	})

	t.Run("no retry on other errors", func(t *testing.T) {
		calls := 0
		boom := errors.New("boom")
		_, _, err := selectWithOpenAIParallelToolPasses(marked, nil, "m", func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
			calls++
			openAIParallelToolVetoReason(ctx, &flagged)
			return nil, OpenAIAccountScheduleDecision{}, boom
		})
		require.ErrorIs(t, err, boom)
		require.Equal(t, 1, calls)
	})

	t.Run("a wait plan counts as selected", func(t *testing.T) {
		calls := 0
		selection, _, err := selectWithOpenAIParallelToolPasses(marked, nil, "m", func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
			calls++
			openAIParallelToolVetoReason(ctx, &flagged)
			return &AccountSelectionResult{Account: &flagged, WaitPlan: &AccountWaitPlan{AccountID: flagged.ID}}, OpenAIAccountScheduleDecision{}, nil
		})
		require.NoError(t, err)
		require.NotNil(t, selection.WaitPlan)
		require.Equal(t, 1, calls)
	})

	t.Run("routed miss does not retry", func(t *testing.T) {
		calls := 0
		_, _, ok, err := selectWithOpenAIParallelToolPassesRouted(marked, nil, "m", func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, bool, error) {
			calls++
			openAIParallelToolVetoReason(ctx, &flagged)
			return nil, OpenAIAccountScheduleDecision{}, false, nil
		})
		require.NoError(t, err)
		require.False(t, ok)
		require.Equal(t, 1, calls)
	})
}

func selectOpenAIParallelToolTestAccount(t *testing.T, svc *OpenAIGatewayService, ctx context.Context, groupID int64, previousResponseID string) int64 {
	t.Helper()
	selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, previousResponseID, "", "gpt-5.4", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.NotNil(t, selection.Account)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	return selection.Account.ID
}

func TestSelectAccountWithScheduler_ParallelToolSoftExclusion(t *testing.T) {
	marked := WithOpenAIParallelToolRouting(context.Background())
	for _, mode := range openAIImageSizeSchedulerModes {
		t.Run(mode.name, func(t *testing.T) {
			groupID := int64(94001)
			// The flagged account has the better priority, so only the veto keeps it out.
			flagged := newOpenAIParallelToolTestAccount(82001, 0, true)
			plain := newOpenAIParallelToolTestAccount(82002, 9, false)
			svc := newOpenAIImageSizeSchedulerTestService(mode, []Account{flagged, plain}, nil, schedulerTestConcurrencyCache{})

			for i := 0; i < 20; i++ {
				require.Equal(t, plain.ID, selectOpenAIParallelToolTestAccount(t, svc, marked, groupID, ""), "a multi-tool request avoids the flagged account")
			}
			if !mode.advanced {
				// The advanced scheduler scores and samples among the top candidates, so
				// only the legacy schedulers pin the priority order.
				require.Equal(t, flagged.ID, selectOpenAIParallelToolTestAccount(t, svc, context.Background(), groupID, ""), "other requests keep the usual order")
			}

			svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{flagged}}
			require.Equal(t, flagged.ID, selectOpenAIParallelToolTestAccount(t, svc, marked, groupID, ""), "falls back when only flagged accounts can serve")
		})
	}
}

func TestSelectAccountWithScheduler_ParallelToolKeepsPreviousResponseAccount(t *testing.T) {
	marked := WithOpenAIParallelToolRouting(context.Background())
	for _, mode := range openAIImageSizeSchedulerModes {
		t.Run(mode.name, func(t *testing.T) {
			groupID := int64(94002)
			flagged := newOpenAIParallelToolTestAccount(82011, 9, true)
			plain := newOpenAIParallelToolTestAccount(82012, 0, false)
			flagged.GroupIDs = []int64{groupID}
			plain.GroupIDs = []int64{groupID}
			svc := newOpenAIImageSizeSchedulerTestService(mode, []Account{flagged, plain}, nil, schedulerTestConcurrencyCache{})
			require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), groupID, "resp_parallel_tools", flagged.ID, time.Hour))

			require.Equal(t, flagged.ID, selectOpenAIParallelToolTestAccount(t, svc, marked, groupID, "resp_parallel_tools"), "the previous_response account keeps serving the continuation")
		})
	}
}

func TestSelectAccountWithScheduler_ParallelToolPrefersHealthyProxyOverQuarantinedPlain(t *testing.T) {
	marked := WithOpenAIParallelToolRouting(context.Background())
	for _, mode := range openAIImageSizeSchedulerModes {
		t.Run(mode.name, func(t *testing.T) {
			quarantinedProxy := int64(81)
			healthyProxy := int64(82)
			plain := newOpenAIParallelToolTestAccount(82021, 0, false)
			plain.ProxyID = &quarantinedProxy
			flagged := newOpenAIParallelToolTestAccount(82022, 9, true)
			flagged.ProxyID = &healthyProxy
			svc := newOpenAIImageSizeSchedulerTestService(mode, []Account{plain, flagged}, nil, schedulerTestConcurrencyCache{})
			svc.openaiProxyStreamCircuit = newOpenAIProxyStreamCircuit(openAIProxyStreamCircuitSettings{
				failureThreshold: 1,
				failureWindow:    time.Minute,
				quarantineTTL:    10 * time.Minute,
				maxEntries:       16,
			})
			// v0.2.30：熔断按 (账号, 代理) 划分，隔离的是 plain 在该代理上的组合。
			svc.openaiProxyStreamCircuit.recordFailure(openAIProxyStreamCircuitKey{accountID: plain.ID, proxyID: quarantinedProxy}, time.Now())

			require.Equal(t, flagged.ID, selectOpenAIParallelToolTestAccount(t, svc, marked, 94003, ""), "a flagged account on a healthy proxy beats the quarantine fail-open")
		})
	}
}

func TestNormalizeOpenAIUpdateExtraKeepsNoParallelToolCalls(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Extra: map[string]any{AccountExtraOpenAINoParallelToolCalls: true}}

	normalized, err := normalizeOpenAILongContextBillingUpdateExtra(account, &UpdateAccountInput{Extra: map[string]any{"openai_passthrough": true}})
	require.NoError(t, err)
	require.Equal(t, true, normalized[AccountExtraOpenAINoParallelToolCalls], "an update without the key keeps the current value")

	normalized, err = normalizeOpenAILongContextBillingUpdateExtra(account, &UpdateAccountInput{Extra: map[string]any{AccountExtraOpenAINoParallelToolCalls: false}})
	require.NoError(t, err)
	require.Equal(t, false, normalized[AccountExtraOpenAINoParallelToolCalls], "an explicit false turns it off")

	off := &Account{Platform: PlatformOpenAI}
	normalized, err = normalizeOpenAILongContextBillingUpdateExtra(off, &UpdateAccountInput{Extra: map[string]any{}})
	require.NoError(t, err)
	_, exists := normalized[AccountExtraOpenAINoParallelToolCalls]
	require.False(t, exists, "nothing is added to an account that never had the key")
}

// The detector runs on every non-Codex OpenAI request before the Responses body
// spill, so it must not copy the body or expand long tool arrays: the bytes it
// allocates stay far below the body size.
func openAIParallelToolDetectAllocBytes(t *testing.T, body []byte, want bool) uint64 {
	t.Helper()
	require.Equal(t, want, OpenAIRequestNeedsParallelTools(OpenAIParallelToolFormatResponses, body))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < 5; i++ {
		OpenAIRequestNeedsParallelTools(OpenAIParallelToolFormatResponses, body)
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / 5
}

func TestOpenAIRequestNeedsParallelToolsAllocations(t *testing.T) {
	big := []byte(`{"model":"m","input":"` + strings.Repeat("x", 4<<20) + `"}`)
	require.Less(t, openAIParallelToolDetectAllocBytes(t, big, false), uint64(256<<10), "a large tool-less body must not be copied")
	escaped := []byte(`{"model":"m","input":"` + strings.Repeat(`line \"quoted\"\n`, 256<<10) + `","tools":[{"type":"function","name":"a"}]}`)
	require.Less(t, openAIParallelToolDetectAllocBytes(t, escaped, false), uint64(256<<10), "a large escaped string input must not be decoded")

	var tools strings.Builder
	tools.WriteString(`{"input":"x","tools":[`)
	for i := 0; i < 20000; i++ {
		if i > 0 {
			tools.WriteString(",")
		}
		tools.WriteString(`{"type":"function","name":"f","parameters":{"type":"object"}}`)
	}
	tools.WriteString(`]}`)
	require.Less(t, openAIParallelToolDetectAllocBytes(t, []byte(tools.String()), true), uint64(256<<10), "counting stops at two tools")
}

func BenchmarkOpenAIRequestNeedsParallelToolsLargeBody(b *testing.B) {
	big := []byte(`{"model":"m","input":"` + strings.Repeat("x", 4<<20) + `","tools":[{"type":"function","name":"a"},{"type":"function","name":"b"}]}`)
	b.ReportAllocs()
	b.SetBytes(int64(len(big)))
	for i := 0; i < b.N; i++ {
		OpenAIRequestNeedsParallelTools(OpenAIParallelToolFormatResponses, big)
	}
}
