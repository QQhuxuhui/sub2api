//go:build unit

package service

import (
	"crypto/sha256"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRejectedFieldRetryState_ReleaseInitialBodyKeepsItsHash(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":"a very large rewritten body"}`)
	s := newOpenAIResponsesRejectedFieldRetryState(body)
	require.NotNil(t, s.initialBody, "precondition: the hash is deferred")

	s.releaseInitialBody()
	require.Nil(t, s.initialBody, "early release must not leave the rewritten body referenced")
	_, seen := s.seenBodyHashes[sha256.Sum256(body)]
	require.True(t, seen, "the first body is still known by hash")
	require.False(t, s.Allow(append([]byte(nil), body...)), "retrying with the same body is still refused")
	require.True(t, s.Allow([]byte(`{"model":"gpt-5.4","input":"changed"}`)))

	var nilState *openAIResponsesRejectedFieldRetryState
	nilState.releaseInitialBody()
}
