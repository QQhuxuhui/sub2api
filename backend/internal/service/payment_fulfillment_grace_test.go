//go:build unit

package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymenttransactionclaim"
	"github.com/Wei-Shaw/sub2api/internal/payment"
)

// Regression coverage for the expired-order grace (Q4/D5): upstream #9258 lets
// every verified success callback recover an expired order; only an Epusdt
// callback without an on-chain hash keeps the old paymentGraceMinutes window,
// leaving older hashless payments to manual settlement by hash.

// graceOrderAge is far beyond paymentGraceMinutes.
const graceOrderAge = time.Hour

// graceUSDTEasyPayProvider is a legacy EasyPay custom method named usdt.
type graceUSDTEasyPayProvider struct {
	paymentOrderLifecycleQueryProvider
}

func (p *graceUSDTEasyPayProvider) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{payment.TypeUSDT}
}

type graceOrderSpec struct {
	paymentType string
	providerKey string
	snapshotKey string
	tradeNo     string
	expiredAgo  time.Duration
}

// newGraceOrder creates a balance order that expired spec.expiredAgo ago (its
// UpdatedAt marks the expiry), wired into the fixture's redeem repo.
func newGraceOrder(t *testing.T, f *manualSettleFixture, name string, spec graceOrderSpec) *dbent.PaymentOrder {
	t.Helper()
	ctx := context.Background()
	if spec.tradeNo == "" {
		spec.tradeNo = "trade-" + name
	}
	create := f.client.PaymentOrder.Create().
		SetUserID(f.order.UserID).SetUserEmail(f.order.UserEmail).SetUserName(f.order.UserName).
		SetAmount(30).SetPayAmount(30).SetFeeRate(0).
		SetRechargeCode("GRACE-" + name).SetOutTradeNo("sub2_grace_" + name).
		SetPaymentType(spec.paymentType).SetPaymentTradeNo(spec.tradeNo).
		SetOrderType(payment.OrderTypeBalance).SetStatus(OrderStatusExpired).
		SetExpiresAt(time.Now().Add(-spec.expiredAgo)).
		SetUpdatedAt(time.Now().Add(-spec.expiredAgo)).
		SetClientIP("127.0.0.1").SetSrcHost("api.example.com")
	if spec.providerKey != "" {
		create.SetProviderKey(spec.providerKey)
	}
	if spec.snapshotKey != "" {
		create.SetProviderSnapshot(map[string]any{"schema_version": 2, "provider_key": spec.snapshotKey})
	}
	o, err := create.Save(ctx)
	require.NoError(t, err)
	repo := f.svc.redeemService.redeemRepo.(*paymentOrderLifecycleRedeemRepo)
	repo.codesByCode[o.RechargeCode] = &RedeemCode{ID: o.ID + 100, Code: o.RechargeCode, Type: RedeemTypeBalance, Value: o.Amount, Status: StatusUnused}
	return o
}

// ageExpiredOrder marks the order expired long enough ago to be past grace.
func ageExpiredOrder(t *testing.T, client *dbent.Client, id int64, ago time.Duration) {
	t.Helper()
	_, err := client.PaymentOrder.UpdateOneID(id).SetStatus(OrderStatusExpired).SetUpdatedAt(time.Now().Add(-ago)).Save(context.Background())
	require.NoError(t, err)
}

func requireGraceOrderStatus(t *testing.T, client *dbent.Client, id int64, status string) {
	t.Helper()
	o, err := client.PaymentOrder.Get(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, status, o.Status)
}

func countGraceAudits(t *testing.T, client *dbent.Client, id int64, action string) int {
	t.Helper()
	n, err := client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(id, 10)),
		paymentauditlog.ActionEQ(action),
	).Count(context.Background())
	require.NoError(t, err)
	return n
}

// 1. Epusdt hashless callback past grace: nothing is credited or claimed, and
// manual settlement by hash still completes the order exactly once.
func TestPaymentGraceEpusdtHashlessCallbackPastGraceLeftForManualSettle(t *testing.T) {
	ctx := context.Background()
	f := newManualSettleFixture(t, OrderStatusExpired, "4.48")
	ageExpiredOrder(t, f.client, f.order.ID, graceOrderAge)

	for i := 0; i < 2; i++ { // the gateway retries its callback
		require.NoError(t, f.svc.confirmPayment(ctx, f.order.ID, f.order.PaymentTradeNo, 30, payment.TypeEpusdt, map[string]string{"token": "USDT"}))
	}
	require.Zero(t, f.userRepo.getByIDUser.Balance)
	requireGraceOrderStatus(t, f.client, f.order.ID, OrderStatusExpired)
	n, err := f.client.PaymentTransactionClaim.Query().Count(ctx)
	require.NoError(t, err)
	require.Zero(t, n, "the trade claim of an unaccepted hashless callback is rolled back")
	require.Zero(t, countGraceAudits(t, f.client, f.order.ID, "ORDER_PAID"))
	// 钱到了但没入账：每次回调都要留下「过期后到账」审计，供运营人工补单。
	require.Equal(t, 2, countGraceAudits(t, f.client, f.order.ID, "PAYMENT_AFTER_EXPIRY"))
	audit, err := f.client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(f.order.ID, 10)),
		paymentauditlog.ActionEQ("PAYMENT_AFTER_EXPIRY"),
	).First(ctx)
	require.NoError(t, err)
	require.Contains(t, audit.Detail, f.order.PaymentTradeNo)
	require.Contains(t, audit.Detail, `"provider":"epusdt"`)
	require.Contains(t, audit.Detail, `"paidAmount":30`)

	_, err = f.svc.AdminSettleOrderByTxHash(ctx, f.order.ID, ManualSettleRequest{TxHash: manualSettleTxHash})
	require.NoError(t, err)
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)
	requireGraceOrderStatus(t, f.client, f.order.ID, OrderStatusCompleted)

	// Late callbacks after the manual settlement never credit again.
	require.NoError(t, f.svc.confirmPayment(ctx, f.order.ID, f.order.PaymentTradeNo, 30, payment.TypeEpusdt, map[string]string{"token": "USDT"}))
	require.NoError(t, f.svc.confirmPayment(ctx, f.order.ID, f.order.PaymentTradeNo, 30, payment.TypeEpusdt,
		map[string]string{"block_transaction_id": manualSettleTxHash}))
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance, "credited exactly once")
	require.Equal(t, 2, countGraceAudits(t, f.client, f.order.ID, "PAYMENT_AFTER_EXPIRY"), "no after-expiry audit once the order is settled")
}

// Inside the grace window the same hashless callback still recovers the order.
func TestPaymentGraceEpusdtHashlessCallbackWithinGraceCredits(t *testing.T) {
	ctx := context.Background()
	f := newManualSettleFixture(t, OrderStatusExpired, "4.48")
	ageExpiredOrder(t, f.client, f.order.ID, time.Minute)
	require.NoError(t, f.svc.confirmPayment(ctx, f.order.ID, f.order.PaymentTradeNo, 30, payment.TypeEpusdt, nil))
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)
	requireGraceOrderStatus(t, f.client, f.order.ID, OrderStatusCompleted)
	claim, err := f.client.PaymentTransactionClaim.Query().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "epusdt-trade:"+f.order.PaymentTradeNo, claim.TxHash)
	require.Zero(t, countGraceAudits(t, f.client, f.order.ID, "PAYMENT_AFTER_EXPIRY"))
}

// 2. Epusdt callback carrying a real chain hash past grace: credited at once,
// the hash is owned by the order, and neither retries nor manual settlement
// credit it again.
func TestPaymentGraceEpusdtChainHashCallbackPastGraceCreditsAndClaims(t *testing.T) {
	ctx := context.Background()
	f := newManualSettleFixture(t, OrderStatusExpired, "4.48")
	second := newSecondSettlementOrder(t, f)
	ageExpiredOrder(t, f.client, f.order.ID, 24*time.Hour)
	withHash := map[string]string{"block_transaction_id": manualSettleTxHash}

	require.NoError(t, f.svc.confirmPayment(ctx, f.order.ID, f.order.PaymentTradeNo, 30, payment.TypeEpusdt, withHash))
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)
	requireGraceOrderStatus(t, f.client, f.order.ID, OrderStatusCompleted)
	claim, err := f.client.PaymentTransactionClaim.Query().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, f.order.ID, claim.OrderID)
	require.Equal(t, claimSourceGateway, claim.Source)
	require.Equal(t, 1, countGraceAudits(t, f.client, f.order.ID, "ORDER_PAID"))
	require.Equal(t, 1, countGraceAudits(t, f.client, f.order.ID, "ORDER_RECOVERED"))

	for i := 0; i < 2; i++ {
		require.NoError(t, f.svc.confirmPayment(ctx, f.order.ID, f.order.PaymentTradeNo, 30, payment.TypeEpusdt, withHash))
	}
	_, err = f.svc.AdminSettleOrderByTxHash(ctx, f.order.ID, ManualSettleRequest{TxHash: manualSettleTxHash})
	requireManualSettleReason(t, err, "INVALID_STATUS")
	_, err = f.svc.AdminSettleOrderByTxHash(ctx, second.ID, ManualSettleRequest{TxHash: manualSettleTxHash})
	requireManualSettleReason(t, err, "TX_ALREADY_USED")
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance, "one transfer credits one order once")
	n, err := f.client.PaymentTransactionClaim.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

// 3. A regular provider's callback recovers an order however long expired.
func TestPaymentGraceEasyPayExpiredPastGraceCredits(t *testing.T) {
	ctx := context.Background()
	f := newManualSettleFixture(t, OrderStatusPending, "4.48")
	o := newGraceOrder(t, f, "easypay", graceOrderSpec{paymentType: payment.TypeAlipay, providerKey: payment.TypeEasyPay, expiredAgo: 24 * time.Hour})
	require.NoError(t, f.svc.confirmPayment(ctx, o.ID, o.PaymentTradeNo, 30, payment.TypeEasyPay, nil))
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)
	requireGraceOrderStatus(t, f.client, o.ID, OrderStatusCompleted)
	n, err := f.client.PaymentTransactionClaim.Query().Count(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
}

// 4. PaymentType=usdt alone does not mean Epusdt: a legacy EasyPay custom
// method named usdt recovers like any other EasyPay order.
func TestPaymentGraceUSDTNamedEasyPayExpiredPastGraceCredits(t *testing.T) {
	cases := []struct {
		name string
		spec graceOrderSpec
	}{
		{"snapshot", graceOrderSpec{paymentType: payment.TypeUSDT, snapshotKey: payment.TypeEasyPay}},
		{"provider_key", graceOrderSpec{paymentType: payment.TypeUSDT, providerKey: payment.TypeEasyPay}},
		{"legacy_no_identity", graceOrderSpec{paymentType: payment.TypeUSDT}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newManualSettleFixture(t, OrderStatusPending, "4.48")
			if tc.name == "legacy_no_identity" {
				// The only identity left is the registry's provider for "usdt".
				registry := payment.NewRegistry()
				registry.Register(&graceUSDTEasyPayProvider{paymentOrderLifecycleQueryProvider{key: payment.TypeEasyPay}})
				f.svc.registry = registry
			}
			tc.spec.expiredAgo = 24 * time.Hour
			o := newGraceOrder(t, f, tc.name, tc.spec)
			require.NoError(t, f.svc.confirmPayment(ctx, o.ID, o.PaymentTradeNo, 30, payment.TypeEasyPay, nil))
			require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)
			requireGraceOrderStatus(t, f.client, o.ID, OrderStatusCompleted)
			n, err := f.client.PaymentTransactionClaim.Query().Count(ctx)
			require.NoError(t, err)
			require.Zero(t, n, "a regular provider records no crypto claim")
		})
	}
}

// 5. Resolving a pending review is not limited by the grace, even when the
// resolving callback is itself hashless.
func TestPaymentGraceReviewResolutionIgnoresGrace(t *testing.T) {
	ctx := context.Background()
	f := newManualSettleFixture(t, OrderStatusPending, "4.48")
	second := newSecondSettlementOrder(t, f)
	_, err := f.svc.AdminSettleOrderByTxHash(ctx, f.order.ID, ManualSettleRequest{TxHash: manualSettleTxHash})
	require.NoError(t, err)
	requireManualSettleReason(t, f.svc.confirmPayment(ctx, second.ID, second.PaymentTradeNo, 30, payment.TypeEpusdt, nil), "PAYMENT_REVIEW_REQUIRED")
	require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)

	// The review outlives the grace, and meanwhile the admin establishes the
	// manual transfer happened after this order's lifetime.
	ageExpiredOrder(t, f.client, second.ID, graceOrderAge)
	_, err = f.client.PaymentTransactionClaim.Update().
		Where(paymenttransactionclaim.OrderIDEQ(f.order.ID)).
		SetTransferTime(second.ExpiresAt.Add(time.Hour)).Save(ctx)
	require.NoError(t, err)

	require.NoError(t, f.svc.confirmPayment(ctx, second.ID, second.PaymentTradeNo, 30, payment.TypeEpusdt, nil))
	require.Equal(t, 60.0, f.userRepo.getByIDUser.Balance)
	requireGraceOrderStatus(t, f.client, second.ID, OrderStatusCompleted)
	n, err := f.client.PaymentTransactionClaim.Query().Where(paymenttransactionclaim.ReviewPendingEQ(true)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Equal(t, 1, countGraceAudits(t, f.client, second.ID, "PAYMENT_REVIEW_RESOLVED"))
}

// 6. Without a callback provider key the order's own provider identity decides.
func TestPaymentGraceEmptyProviderKeyFallsBackToOrderProvider(t *testing.T) {
	cases := []struct {
		name string
		spec graceOrderSpec
	}{
		{"provider_key", graceOrderSpec{paymentType: payment.TypeUSDT, providerKey: payment.TypeEpusdt}},
		{"snapshot", graceOrderSpec{paymentType: payment.TypeUSDT, snapshotKey: payment.TypeEpusdt}},
		// The snapshot wins over a stale column.
		{"snapshot_over_column", graceOrderSpec{paymentType: payment.TypeUSDT, providerKey: payment.TypeEasyPay, snapshotKey: payment.TypeEpusdt}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newManualSettleFixture(t, OrderStatusPending, "4.48")
			tc.spec.expiredAgo = graceOrderAge
			o := newGraceOrder(t, f, tc.name, tc.spec)
			require.NoError(t, f.svc.confirmPayment(ctx, o.ID, o.PaymentTradeNo, 30, "", nil))
			require.Zero(t, f.userRepo.getByIDUser.Balance)
			requireGraceOrderStatus(t, f.client, o.ID, OrderStatusExpired)

			// A real chain hash lifts the grace for the same order.
			require.NoError(t, f.svc.confirmPayment(ctx, o.ID, o.PaymentTradeNo, 30, "",
				map[string]string{"block_transaction_id": manualSettleTxHash}))
			require.Equal(t, 30.0, f.userRepo.getByIDUser.Balance)
			requireGraceOrderStatus(t, f.client, o.ID, OrderStatusCompleted)
		})
	}
}

func TestPaymentGraceCutoffDecision(t *testing.T) {
	now := time.Now()
	epusdtOrder := &dbent.PaymentOrder{PaymentType: payment.TypeUSDT}
	easyKey := payment.TypeEasyPay
	easyOrder := &dbent.PaymentOrder{PaymentType: payment.TypeUSDT, ProviderKey: &easyKey}
	cases := []struct {
		name    string
		order   *dbent.PaymentOrder
		pk      string
		txHash  string
		review  bool
		limited bool
	}{
		{"epusdt_empty_hash", epusdtOrder, payment.TypeEpusdt, "", false, true},
		{"epusdt_trade_key", epusdtOrder, " EPUSDT ", "epusdt-trade:t1", false, true},
		{"epusdt_chain_hash", epusdtOrder, payment.TypeEpusdt, "abc", false, false},
		{"epusdt_opaque_ref", epusdtOrder, payment.TypeEpusdt, "epusdt:SolSig", false, false},
		{"epusdt_review", epusdtOrder, payment.TypeEpusdt, "epusdt-trade:t1", true, false},
		{"easypay_pk", epusdtOrder, payment.TypeEasyPay, "", false, false},
		{"usdt_type_easypay_order_no_pk", easyOrder, "", "", false, false},
		{"usdt_type_no_identity_no_pk", epusdtOrder, "", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cutoff, limited := expiredOrderGraceCutoff(tc.order, tc.pk, tc.txHash, tc.review, now)
			require.Equal(t, tc.limited, limited)
			if limited {
				require.Equal(t, now.Add(-paymentGraceMinutes*time.Minute), cutoff)
			}
		})
	}
}
