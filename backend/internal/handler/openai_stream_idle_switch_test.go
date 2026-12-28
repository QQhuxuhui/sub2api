//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const (
	idleSwitchFirst  = int64(1184) // priority 1, always selected unless excluded
	idleSwitchSecond = int64(1165)
	idleSwitchBody   = `{"model":"deepseek-v4.1-flash","input":"hi","stream":true}`
)

// silentStreamResponse opens a stream, sends response.created and then nothing
// until the gateway closes the body.
func silentStreamResponse() *http.Response {
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: pr}
}

func newIdleSwitchHarness(t *testing.T, enabled bool) *openAIRuleHarness {
	t.Helper()
	hh := newOpenAIRuleHarness(t, nil, enabled)
	hh.cfg.Gateway.StreamDataIntervalTimeout = 1
	for i := range hh.repo.accounts {
		hh.repo.accounts[i].Credentials["pool_mode"] = true
		hh.repo.accounts[i].Credentials["pool_mode_retry_status_codes"] = []any{float64(429), float64(502), float64(503)}
	}
	return hh
}

func requireAccountsUntouched(t *testing.T, hh *openAIRuleHarness) {
	t.Helper()
	require.Empty(t, hh.repo.setTempIDs)
	require.Empty(t, hh.repo.errorIDs())
	require.Empty(t, hh.repo.rateLimitedAccountIDs())
}

func TestOpenAIStreamIdleSwitchAccountOrder(t *testing.T) {
	for _, tc := range []struct {
		name          string
		enabled       bool
		silent        map[int64]bool
		singleAccount bool
		wantHits      []int64
		wantOK        bool
	}{
		{name: "enabled switches at once", enabled: true, silent: map[int64]bool{idleSwitchFirst: true},
			wantHits: []int64{idleSwitchFirst, idleSwitchSecond}, wantOK: true},
		{name: "enabled stops after the second silent account", enabled: true,
			silent:   map[int64]bool{idleSwitchFirst: true, idleSwitchSecond: true},
			wantHits: []int64{idleSwitchFirst, idleSwitchSecond}},
		{name: "enabled without another account reports the error", enabled: true, singleAccount: true,
			silent: map[int64]bool{idleSwitchFirst: true}, wantHits: []int64{idleSwitchFirst}},
		{name: "disabled keeps retrying the same account",
			silent: map[int64]bool{idleSwitchFirst: true}, wantHits: []int64{idleSwitchFirst, idleSwitchFirst}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hh := newIdleSwitchHarness(t, tc.enabled)
			defer hh.cleanup()
			if tc.singleAccount {
				hh.repo.accounts = hh.repo.accounts[:1]
			}
			hh.upstream.respond = func(accountID int64) *http.Response {
				if tc.silent[accountID] {
					return silentStreamResponse()
				}
				return nil
			}

			rec := hh.do(t, "/v1/responses", idleSwitchBody)

			require.Equal(t, tc.wantHits, hh.upstream.accountHits())
			if tc.wantOK {
				require.Equal(t, http.StatusOK, rec.Code)
				require.Contains(t, rec.Body.String(), "resp_ok")
			} else {
				require.NotContains(t, rec.Body.String(), "resp_ok")
				require.True(t, rec.Code >= http.StatusBadRequest || strings.Contains(rec.Body.String(), "error"), rec.Body.String())
			}
			requireAccountsUntouched(t, hh)
		})
	}
}

// Plain upstream errors keep their same-account retry in an enabled group.
func TestOpenAIStreamIdleSwitchKeepsRetryForOtherErrors(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			hh := newIdleSwitchHarness(t, true)
			defer hh.cleanup()
			failed := false
			hh.upstream.respond = func(int64) *http.Response {
				if failed {
					return nil
				}
				failed = true
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"busy","type":"server_error"}}`)),
				}
			}

			rec := hh.do(t, "/v1/responses", idleSwitchBody)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{idleSwitchFirst, idleSwitchFirst}, hh.upstream.accountHits())
		})
	}
}

func TestSameAccountRetryAllowedHonoursSkip(t *testing.T) {
	failoverErr := &service.UpstreamFailoverError{RetryableOnSameAccount: true}
	require.True(t, sameAccountRetryAllowed(failoverErr, 0, 3))
	failoverErr.SkipSameAccountRetry = true
	require.False(t, sameAccountRetryAllowed(failoverErr, 0, 3))
}
