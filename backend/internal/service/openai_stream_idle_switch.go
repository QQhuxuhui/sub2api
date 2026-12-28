package service

import "context"

// markOpenAIStreamIdleSwitch makes a pre-output stream idle timeout move
// straight to another account when the group opted in to the OpenAI failover
// policy. An upstream that went silent on a request tends to stay silent on
// the same request, and the single first-output switch budget would otherwise
// be spent on the account that just timed out.
//
// RetryableOnSameAccount is left alone on purpose: the API-key health breaker
// uses it to keep these timeouts out of its failure count.
func markOpenAIStreamIdleSwitch(ctx context.Context, failoverErr *UpstreamFailoverError) {
	if failoverErr == nil || OpenAIFailoverPolicyFromContext(ctx) == nil {
		return
	}
	failoverErr.SkipSameAccountRetry = true
}
