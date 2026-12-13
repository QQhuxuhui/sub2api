//go:build unit

package handler

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A handler built without the service (tests, partial wiring) behaves as if
// every group had the feature off.
func TestWithAnthropicCacheFillScopeWithoutService(t *testing.T) {
	h := &GatewayHandler{}
	gid := int64(18)
	require.NotPanics(t, func() {
		ctx := h.withAnthropicCacheFillScope(context.Background(), &gid, 22, 87, 1, []byte(`{}`))
		require.NotNil(t, ctx)
	})
}
