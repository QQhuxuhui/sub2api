package routes

import (
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

// bodyMemoryBudgetLogInterval 是请求体预算观测日志的统计窗口。
const bodyMemoryBudgetLogInterval = time.Minute

// startBodyMemoryBudgetLog 每个窗口输出一条预算占用与拒绝数日志，用来判断预算
// 是被入口请求体还是改写副本占满。预算未启用时不启动；窗口内没有任何占用和
// 拒绝时不输出。预算是进程级单例，goroutine 随进程存活。
func startBodyMemoryBudgetLog(budget *pkghttputil.BodyMemoryBudget) {
	if budget.Limit() <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(bodyMemoryBudgetLogInterval)
		defer ticker.Stop()
		for range ticker.C {
			logBodyMemoryBudgetSnapshot(logger.L(), budget.Snapshot())
		}
	}()
}

func logBodyMemoryBudgetSnapshot(log *zap.Logger, snapshot pkghttputil.BodyMemoryBudgetSnapshot) bool {
	if snapshot.Peak <= 0 && snapshot.IngressRejected <= 0 && snapshot.PatchRejected <= 0 {
		return false
	}
	log.Info("request_body_budget",
		zap.Int64("used", snapshot.Used),
		zap.Int64("peak", snapshot.Peak),
		zap.Int64("limit", snapshot.Limit),
		zap.Int64("patch_used", snapshot.PatchUsed),
		zap.Int64("patch_peak", snapshot.PatchPeak),
		zap.Int64("ingress_rejected", snapshot.IngressRejected),
		zap.Int64("patch_rejected", snapshot.PatchRejected),
	)
	return true
}
