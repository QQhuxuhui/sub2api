package repository

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestPrepareUsageLogInsert_PersistsInterruptedWaiverAsTrailingLiterals(t *testing.T) {
	log := service.UsageLog{UserID: 1, APIKeyID: 2, AccountID: 3, RequestID: "req-interrupted", Model: "gemini-4-neon", CreatedAt: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	log.InterruptedWaivedCost = 9
	require.Equal(t, "FALSE, 0::numeric", interruptedBillingValuesSQL(prepareUsageLogInsert(&log)), "未免收时不写金额")

	log.InterruptedBillingWaived = true
	log.InterruptedWaivedCost = 0.0182
	prepared := prepareUsageLogInsert(&log)
	require.Equal(t, "TRUE, 0.0182::numeric", interruptedBillingValuesSQL(prepared))
	require.Len(t, prepared.args, len(usageLogInsertArgTypes), "字面量列不占位置参数")

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		log.InterruptedWaivedCost = bad
		require.Equal(t, "TRUE, 0::numeric", interruptedBillingValuesSQL(prepareUsageLogInsert(&log)))
	}
}
