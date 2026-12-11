package routes

import (
	"testing"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestBodyBudgetLogSnapshot(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	log := zap.New(core)

	require.False(t, logBodyMemoryBudgetSnapshot(log, pkghttputil.BodyMemoryBudgetSnapshot{Limit: 100}))
	require.Zero(t, logs.Len(), "an idle window must stay silent")

	require.True(t, logBodyMemoryBudgetSnapshot(log, pkghttputil.BodyMemoryBudgetSnapshot{IngressRejected: 1, Limit: 100}))
	require.True(t, logBodyMemoryBudgetSnapshot(log, pkghttputil.BodyMemoryBudgetSnapshot{
		Limit: 100, Used: 40, Peak: 90, PatchUsed: 10, PatchPeak: 30, IngressRejected: 2, PatchRejected: 3,
	}))
	require.Equal(t, 2, logs.Len())
	entry := logs.All()[1]
	require.Equal(t, "request_body_budget", entry.Message)
	require.Equal(t, map[string]any{
		"used": int64(40), "peak": int64(90), "limit": int64(100),
		"patch_used": int64(10), "patch_peak": int64(30),
		"ingress_rejected": int64(2), "patch_rejected": int64(3),
	}, entry.ContextMap())
}

func TestBodyBudgetLogNotStartedWhenDisabled(t *testing.T) {
	// 预算未启用时不应启动日志 goroutine；这里只验证不会 panic、立即返回。
	startBodyMemoryBudgetLog(pkghttputil.NewBodyMemoryBudget(0))
	startBodyMemoryBudgetLog(nil)
}
