//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// gptniubi 适配：自定义错误码未命中时沿用 gptniubi 的写法（固定 500 + 固定文案、Google 格式），
// 可换号的状态码（429/5xx 等）仍先换号。
func interactionsCustomCodesAccount() *Account {
	acc := interactionsTestAccount()
	acc.Credentials["custom_error_codes_enabled"] = true
	acc.Credentials["custom_error_codes"] = []any{float64(418)}
	return acc
}

func newInteractionsCustomCodesService(status int, body string) (*GeminiMessagesCompatService, *interactionsUpstreamFunc) {
	svc, up := newInteractionsTestService(func(req *http.Request, _ int) (*http.Response, error) {
		return interactionsJSONResponse(status, body), nil
	})
	svc.rateLimitService = NewRateLimitService(&errorPolicyRepoStub{}, nil, svc.cfg, nil, nil)
	return svc, up
}

func TestForwardInteractionsCustomCodeSkipped400WritesFixed500(t *testing.T) {
	svc, up := newInteractionsCustomCodesService(http.StatusBadRequest, `{"error":{"code":400,"message":"secret upstream detail","status":"INVALID_ARGUMENT"}}`)
	c, rec := newInteractionsTestContext(context.Background())
	_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsCustomCodesAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Len(t, up.reqs, 1)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), geminiCustomCodeSkippedClientMessage)
	require.Contains(t, rec.Body.String(), `"status"`) // Google 错误格式
	require.NotContains(t, rec.Body.String(), "secret upstream detail")
}

func TestForwardInteractionsCustomCodeSkippedFailoverStatusesStillFailOver(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		svc, _ := newInteractionsCustomCodesService(status, `{"error":{"code":1,"message":"busy","status":"UNAVAILABLE"}}`)
		c, _ := newInteractionsTestContext(context.Background())
		_, err := svc.ForwardInteractions(c.Request.Context(), c, interactionsCustomCodesAccount(), GeminiInteractionsForwardInput{Method: http.MethodPost, Body: []byte(`{}`)})
		var failoverErr *UpstreamFailoverError
		require.Truef(t, errors.As(err, &failoverErr), "status %d: %v", status, err)
		require.False(t, c.Writer.Written(), "status %d", status)
	}
}
