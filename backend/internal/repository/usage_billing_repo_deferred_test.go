//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// sqlmock rejects any statement it does not expect, so an UPDATE of users fails
// this test.
func TestUsageBillingRepositoryApply_DeferredTouchesOnlyClaimAndPending(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO usage_billing_dedup`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(`FROM usage_billing_dedup_archive`).WillReturnError(sql.ErrNoRows)
	mock.ExpectExec(`INSERT INTO user_balance_pending`).
		WithArgs(int64(14), "req-1", int64(2), 1.25).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	repo := NewUsageBillingRepository(nil, db)
	result, err := repo.Apply(context.Background(), &service.UsageBillingCommand{
		RequestID:    "req-1",
		APIKeyID:     2,
		UserID:       14,
		BalanceCost:  1.25,
		DeferBalance: true,
	})
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.True(t, result.BalanceDeferred)
	require.Nil(t, result.NewBalance)
	require.NoError(t, mock.ExpectationsWereMet())
}

// 上游 v0.2.25 的按用户通道合并结算（ApplyBatch）必须同样遵守延迟扣减：
// 延迟的命令只写待结算流水，合并扣款只累加未延迟的命令。
func TestApplyUsageBillingBatchBalance_DeferredCommandsSkipUsersUpdate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	cmds := []*service.UsageBillingCommand{
		{RequestID: "req-a", APIKeyID: 2, UserID: 14, BalanceCost: 1.25, DeferBalance: true},
		{RequestID: "req-b", APIKeyID: 2, UserID: 14, BalanceCost: 0.5},
		{RequestID: "req-c", APIKeyID: 3, UserID: 14, BalanceCost: 2, DeferBalance: true},
	}
	applied := []bool{true, true, true}
	outcomes := make([]service.UsageBillingBatchOutcome, len(cmds))
	for i := range outcomes {
		outcomes[i].Result = &service.UsageBillingApplyResult{Applied: true}
	}

	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO user_balance_pending`).
		WithArgs(int64(14), "req-a", int64(2), 1.25).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(`INSERT INTO user_balance_pending`).
		WithArgs(int64(14), "req-c", int64(3), 2.0).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`UPDATE users`).
		WithArgs(sqlmock.AnyArg(), int64(14)).
		WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow("9.5"))
	mock.ExpectCommit()

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, applyUsageBillingBatchBalance(context.Background(), tx, 14, cmds, applied, outcomes))
	require.NoError(t, tx.Commit())

	require.True(t, outcomes[0].Result.BalanceDeferred)
	require.Nil(t, outcomes[0].Result.NewBalance)
	require.True(t, outcomes[2].Result.BalanceDeferred)
	require.False(t, outcomes[1].Result.BalanceDeferred)
	require.NotNil(t, outcomes[1].Result.NewBalance)
	require.InDelta(t, 9.5, *outcomes[1].Result.NewBalance, 1e-12)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestApplyUsageBillingBatchBalance_AllDeferredNeverUpdatesUsers(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	cmds := []*service.UsageBillingCommand{
		{RequestID: "req-a", APIKeyID: 2, UserID: 14, BalanceCost: 1, DeferBalance: true},
		{RequestID: "req-b", APIKeyID: 2, UserID: 14, BalanceCost: 2, DeferBalance: true},
	}
	outcomes := []service.UsageBillingBatchOutcome{
		{Result: &service.UsageBillingApplyResult{Applied: true}},
		{Result: &service.UsageBillingApplyResult{Applied: true}},
	}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO user_balance_pending`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(`INSERT INTO user_balance_pending`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, applyUsageBillingBatchBalance(context.Background(), tx, 14, cmds, []bool{true, true}, outcomes))
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}
