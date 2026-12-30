//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymenttransactionclaim"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/chainverify"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
)

func txHash(prefix string) string { return "0x" + prefix + autoSettleTxHash[2+len(prefix):] }

func (f *autoSettleFixture) requireSkip(o *dbent.PaymentOrder, reason string) {
	f.t.Helper()
	require.Equal(f.t, 0, f.run())
	require.NotEqual(f.t, OrderStatusCompleted, f.reload(o.ID).Status)
	logs := f.audits(o.ID, auditActionAutoSkipped)
	require.Len(f.t, logs, 1)
	require.Contains(f.t, logs[0].Detail, `"reason":"`+reason+`"`)
	require.Zero(f.t, f.userRepo.getByIDUser.Balance)
}

// requireDeferred checks that a pass neither settles nor gives up.
func (f *autoSettleFixture) requireDeferred(o *dbent.PaymentOrder, why string) {
	f.t.Helper()
	require.Equal(f.t, 0, f.run())
	require.Empty(f.t, f.audits(o.ID, auditActionAutoSkipped))
	require.Contains(f.t, f.queue().transfers, autoSettleTxHash[2:])
	require.Contains(f.t, f.queue().transfers[autoSettleTxHash[2:]].lastReason, why)
	require.Zero(f.t, f.userRepo.getByIDUser.Balance)
}

func expiredOrderAndTransfer(t *testing.T) (*autoSettleFixture, *dbent.PaymentOrder) {
	f := newAutoSettleFixture(t)
	o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-30*time.Minute))
	f.transfer(autoSettleTxHash, "149.93", f.now.Add(-25*time.Minute), 900)
	return f, o
}

func TestAutoSettleRequiresOrderBeforeTransfer(t *testing.T) {
	created := time.Now().Add(-30 * time.Minute).Truncate(time.Second).Add(700 * time.Millisecond)
	for _, tc := range []struct {
		name   string
		at     time.Time
		settle int
	}{
		{"one second before the order", created.Truncate(time.Second).Add(-time.Second), 0},
		{"same second", created.Truncate(time.Second), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoSettleFixture(t)
			f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", created)
			f.transfer(autoSettleTxHash, "150", tc.at, 900)
			require.Equal(t, tc.settle, f.run())
		})
	}
}

func TestAutoSettleWaitsForDeadlineWhateverTheStatus(t *testing.T) {
	for _, status := range []string{OrderStatusPending, OrderStatusExpired, OrderStatusCancelled} {
		t.Run(status, func(t *testing.T) {
			f := newAutoSettleFixture(t)
			o := f.order("a@example.com", status, "trade-a", "150", "150", f.now.Add(-5*time.Minute))
			f.transfer(autoSettleTxHash, "149.93", f.now.Add(-4*time.Minute), 900)
			f.requireDeferred(o, "")
			f.advance(5*time.Minute + time.Second)
			if status == OrderStatusPending {
				f.requireDeferred(o, "still pending")
				f.expire(o)
			}
			require.Equal(t, 1, f.run())
			require.Equal(t, 1064.5, f.userRepo.getByIDUser.Balance)
		})
	}
}

func TestAutoSettleNeedsGatewayToConfirmTheExpiredOrder(t *testing.T) {
	good := func(f *autoSettleFixture) payment.GatewayOrder { return f.provider.own[0] }
	for _, tc := range []struct {
		name, why string
		change    func(f *autoSettleFixture)
	}{
		{"no record", "no record", func(f *autoSettleFixture) { f.provider.own = nil }},
		{"waiting", "not expired", func(f *autoSettleFixture) { f.provider.own[0].Status = payment.GatewayOrderWaiting }},
		{"paid", "not expired", func(f *autoSettleFixture) { f.provider.own[0].Status = payment.GatewayOrderPaid }},
		{"unknown status", "not expired", func(f *autoSettleFixture) { f.provider.own[0].Status = payment.GatewayOrderSelecting }},
		{"other address", "another receiving address", func(f *autoSettleFixture) { f.provider.own[0].ReceiveAddress = regressionAddressB }},
		{"other token", "another network or token", func(f *autoSettleFixture) { f.provider.own[0].Token = "USDC" }},
		{"other network", "another network or token", func(f *autoSettleFixture) { f.provider.own[0].Network = "polygon" }},
		{"no amount", "expects 0", func(f *autoSettleFixture) { f.provider.own[0].ActualAmount = decimal.Zero }},
		{"sub-order with another amount", "expects 151", func(f *autoSettleFixture) {
			sub := good(f)
			sub.TradeNo, sub.ParentTradeNo, sub.OrderID, sub.ActualAmount = "sub-1", "trade-a", "", decimal.NewFromInt(151)
			f.provider.own = append(f.provider.own, sub)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			tc.change(f)
			f.requireDeferred(o, tc.why)
		})
	}
	t.Run("sub-order alone", func(t *testing.T) {
		f, _ := expiredOrderAndTransfer(t)
		f.provider.own[0].TradeNo, f.provider.own[0].ParentTradeNo, f.provider.own[0].OrderID = "sub-1", "trade-a", ""
		require.Equal(t, 1, f.run())
	})
}

func TestAutoSettleIncompleteQuoteBlocksAVerdict(t *testing.T) {
	for name, change := range map[string]func(*payment.OnChainSettlementTarget){
		"network":        func(q *payment.OnChainSettlementTarget) { q.Network = "" },
		"token":          func(q *payment.OnChainSettlementTarget) { q.Token = "" },
		"empty amount":   func(q *payment.OnChainSettlementTarget) { q.ExpectedAmount = "" },
		"zero amount":    func(q *payment.OnChainSettlementTarget) { q.ExpectedAmount = "0" },
		"garbage amount": func(q *payment.OnChainSettlementTarget) { q.ExpectedAmount = "x" },
	} {
		t.Run(name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			rival := f.order("b@example.com", OrderStatusExpired, "trade-b", "150", "150", f.now.Add(-29*time.Minute))
			change(f.provider.targets["trade-b"])
			f.requireDeferred(o, fmt.Sprintf("order %d is incomplete", rival.ID))
		})
	}
}

func TestAutoSettleForeignGatewayOrders(t *testing.T) {
	foreign := func(f *autoSettleFixture) payment.GatewayOrder {
		return payment.GatewayOrder{TradeNo: "foreign", ActualAmount: decimal.NewFromInt(150), Status: payment.GatewayOrderPaid, CreatedAt: f.now.Add(-28 * time.Minute)}
	}
	for name, hash := range map[string]string{"no hash": "", "truncated hash": "0xbeef"} {
		t.Run(name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			g := foreign(f)
			g.TxHash = hash
			f.provider.gateway = []payment.GatewayOrder{g}
			f.requireSkip(o, "GATEWAY_ORDER_CONFLICT")
		})
	}
	t.Run("another valid hash", func(t *testing.T) {
		f, _ := expiredOrderAndTransfer(t)
		g := foreign(f)
		g.TxHash = txHash("b1")
		f.provider.gateway = []payment.GatewayOrder{g}
		require.Equal(t, 1, f.run())
	})
	t.Run("this hash", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		g := foreign(f)
		g.TxHash = strings.ToUpper(autoSettleTxHash[2:])
		f.provider.gateway = []payment.GatewayOrder{g}
		require.Equal(t, 0, f.run())
		require.Empty(t, f.audits(o.ID, auditActionAutoSkipped))
		require.Empty(t, f.queue().transfers)
	})
	t.Run("unknown status", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		g := foreign(f)
		g.Status = payment.GatewayOrderSelecting
		f.provider.gateway = []payment.GatewayOrder{g}
		f.requireDeferred(o, "unknown status")
	})
	t.Run("no amount", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		g := foreign(f)
		g.Status, g.ActualAmount = payment.GatewayOrderExpired, decimal.Zero
		f.provider.gateway = []payment.GatewayOrder{g}
		f.requireDeferred(o, "has no amount")
	})
}

func TestAutoSettleOwnLaterOrderIsNoRival(t *testing.T) {
	f, o := expiredOrderAndTransfer(t)
	later := f.order("a@example.com", OrderStatusExpired, "trade-later", "150", "150", f.now.Add(-24*time.Minute))
	require.Equal(t, 1, f.run())
	require.Equal(t, OrderStatusCompleted, f.reload(o.ID).Status)
	require.Equal(t, OrderStatusExpired, f.reload(later.ID).Status)
}

func TestAutoSettleSeveralTransfersForOneOrderGoToAnAdmin(t *testing.T) {
	for _, amounts := range [][2]string{{"150", "150"}, {"150", "149.93"}, {"149.93", "150"}} {
		t.Run(strings.Join(amounts[:], "+"), func(t *testing.T) {
			f := newAutoSettleFixture(t)
			o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-30*time.Minute))
			f.transfer(txHash("0a"), amounts[0], f.now.Add(-26*time.Minute), 900)
			f.transfer(txHash("0b"), amounts[1], f.now.Add(-25*time.Minute), 901)
			require.Equal(t, 0, f.run())
			require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
			logs := f.audits(o.ID, auditActionAutoSkipped)
			require.Len(t, logs, 2)
			for _, l := range logs {
				require.Contains(t, l.Detail, "MULTIPLE_TRANSFERS")
				require.Contains(t, l.Detail, txHash("0a")[2:])
				require.Contains(t, l.Detail, txHash("0b")[2:])
			}
		})
	}
}

// One of the two could not be credited on its own; the order is still disputed.
func TestAutoSettleLateSecondTransferStillDisputesTheOrder(t *testing.T) {
	for _, late := range []string{"0a", "0b"} {
		t.Run("late "+late, func(t *testing.T) {
			f := newAutoSettleFixture(t)
			o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-40*time.Minute))
			for _, h := range []string{"0a", "0b"} {
				at := f.now.Add(-35 * time.Minute)
				if h == late {
					at = f.now.Add(-19 * time.Minute)
				}
				f.transfer(txHash(h), "150", at, 900)
			}
			require.Equal(t, 0, f.run())
			require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
			logs := f.audits(o.ID, auditActionAutoSkipped)
			require.Len(t, logs, 2)
			require.Contains(t, logs[0].Detail, "MULTIPLE_TRANSFERS")
			require.Contains(t, logs[1].Detail, "MULTIPLE_TRANSFERS")
		})
	}
}

// Giving an order to an admin is remembered across restarts, even when the
// rescan only reaches the second transfer.
func TestAutoSettleDisputedOrderStaysManualAfterRestart(t *testing.T) {
	f := newAutoSettleFixture(t)
	f.scanner.head = 10000
	o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-30*time.Minute))
	f.transfer(txHash("0a"), "150", f.now.Add(-26*time.Minute), 5000)
	f.transfer(txHash("0b"), "150", f.now.Add(-25*time.Minute), 9000)
	require.Equal(t, 0, f.run())
	require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2)

	f.restart()
	require.Equal(t, 0, f.run())
	require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2, "a rescan reports nothing twice")

	f.scanner.head = 12000
	f.restart()
	require.Equal(t, 0, f.run())
	require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
	require.Zero(t, f.userRepo.getByIDUser.Balance)
	require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2)
}

func TestAutoSettleOpenRivalHoldsTheOrderBack(t *testing.T) {
	setup := func(t *testing.T) (f *autoSettleFixture, a, b *dbent.PaymentOrder) {
		f = newAutoSettleFixture(t)
		start := f.now.Add(-11 * time.Minute)
		a = f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", start)
		b = f.order("b@example.com", OrderStatusPending, "trade-b", "150", "150", start.Add(6*time.Minute))
		f.transfer(txHash("0a"), "150", start.Add(3*time.Minute), 900)
		f.transfer(txHash("0b"), "150", start.Add(7*time.Minute), 901)
		require.Equal(t, 0, f.run(), "the second transfer may be this order's too")
		require.Empty(t, f.audits(a.ID, auditActionAutoSkipped))
		return f, a, b
	}
	t.Run("rival falls back to the same order", func(t *testing.T) {
		f, a, b := setup(t)
		require.NoError(t, f.client.PaymentOrder.UpdateOneID(b.ID).SetStatus(OrderStatusCompleted).Exec(context.Background()))
		f.provider.gateway = []payment.GatewayOrder{{TradeNo: "trade-b", Status: payment.GatewayOrderPaid, TxHash: txHash("0c"), ActualAmount: decimal.NewFromInt(150), CreatedAt: b.CreatedAt}}
		f.advance(6 * time.Minute)
		require.Equal(t, 0, f.run())
		require.Len(t, f.audits(a.ID, auditActionAutoSkipped), 2)
	})
	t.Run("rival is ambiguous", func(t *testing.T) {
		f, a, b := setup(t)
		f.expire(b)
		require.Equal(t, 0, f.run())
		require.Len(t, f.audits(a.ID, auditActionAutoSkipped), 2)
	})
	t.Run("rival belonged to the other order", func(t *testing.T) {
		f, a, b := setup(t)
		require.NoError(t, f.client.PaymentOrder.UpdateOneID(b.ID).SetStatus(OrderStatusCompleted).Exec(context.Background()))
		f.provider.gateway = []payment.GatewayOrder{{TradeNo: "trade-b", Status: payment.GatewayOrderPaid, TxHash: txHash("0b"), ActualAmount: decimal.NewFromInt(150), CreatedAt: b.CreatedAt}}
		f.advance(6 * time.Minute)
		require.Equal(t, 1, f.run())
		require.Equal(t, OrderStatusCompleted, f.reload(a.ID).Status)
	})
}

func TestAutoSettlePaidSiblingOrderCompetes(t *testing.T) {
	for name, tc := range map[string]struct {
		hash     string
		conflict bool
	}{"no hash": {"", true}, "truncated hash": {"0xbeef", true}, "another transfer": {txHash("0c"), false}} {
		t.Run(name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			older := f.order("a@example.com", OrderStatusCancelled, "trade-old", "150", "150", f.now.Add(-34*time.Minute))
			f.provider.gateway = []payment.GatewayOrder{{TradeNo: "trade-old", Status: payment.GatewayOrderPaid, TxHash: tc.hash, ActualAmount: decimal.NewFromInt(150), CreatedAt: older.CreatedAt}}
			if tc.conflict {
				f.requireSkip(o, "GATEWAY_ORDER_CONFLICT")
			} else {
				require.Equal(t, 1, f.run())
			}
		})
	}
}

func TestAutoSettleTwoOrdersTwoTransfers(t *testing.T) {
	t.Run("pay, order again, pay", func(t *testing.T) {
		f := newAutoSettleFixture(t)
		first := f.order("a@example.com", OrderStatusExpired, "trade-1", "150", "150", f.now.Add(-40*time.Minute))
		second := f.order("a@example.com", OrderStatusExpired, "trade-2", "150", "150", f.now.Add(-30*time.Minute))
		f.transfer(txHash("0a"), "150", f.now.Add(-35*time.Minute), 900)
		f.transfer(txHash("0b"), "150", f.now.Add(-25*time.Minute), 901)
		require.Equal(t, 2, f.run())
		require.Equal(t, OrderStatusCompleted, f.reload(first.ID).Status)
		require.Equal(t, OrderStatusCompleted, f.reload(second.ID).Status)
		require.Equal(t, 2130.0, f.userRepo.getByIDUser.Balance)
	})
	t.Run("order twice, pay twice", func(t *testing.T) {
		f := newAutoSettleFixture(t)
		f.order("a@example.com", OrderStatusCancelled, "trade-1", "150", "150", f.now.Add(-31*time.Minute))
		second := f.order("a@example.com", OrderStatusExpired, "trade-2", "150", "150", f.now.Add(-30*time.Minute))
		f.transfer(txHash("0a"), "150", f.now.Add(-26*time.Minute), 900)
		f.transfer(txHash("0b"), "150", f.now.Add(-25*time.Minute), 901)
		require.Equal(t, 0, f.run())
		require.Len(t, f.audits(second.ID, auditActionAutoSkipped), 2)
	})
}

func TestAutoSettleSecondTransferOfASettledOrderGoesToAnAdmin(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, bystander := range []bool{false, true} {
			t.Run(fmt.Sprintf("restart=%v bystander=%v", restart, bystander), func(t *testing.T) {
				f, o := expiredOrderAndTransfer(t)
				require.Equal(t, 1, f.run())
				balance := f.userRepo.getByIDUser.Balance

				var other *dbent.PaymentOrder
				if bystander {
					// Unpaid, similar amount: must not collect the extra transfer.
					other = f.order("b@example.com", OrderStatusExpired, "trade-b", "150", "150", f.now.Add(-26*time.Minute))
				}
				f.transfer(txHash("0b"), "150", f.now.Add(-24*time.Minute), 1001)
				f.scanner.head += 100
				if restart {
					f.restart()
				}
				require.Equal(t, 0, f.run())
				require.Equal(t, balance, f.userRepo.getByIDUser.Balance)
				logs := f.audits(o.ID, auditActionAutoSkipped)
				require.Len(t, logs, 1)
				if bystander {
					require.Contains(t, logs[0].Detail, "AMBIGUOUS_ORDERS")
					require.Equal(t, OrderStatusExpired, f.reload(other.ID).Status)
				} else {
					require.Contains(t, logs[0].Detail, "MULTIPLE_TRANSFERS")
				}
			})
		}
	}
}

// A transfer that cannot be checked yet may pay the same order.
func TestAutoSettleWaitsForAnUncheckedRival(t *testing.T) {
	f := newAutoSettleFixture(t)
	o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-40*time.Minute))
	broken := f.order("b@example.com", OrderStatusExpired, "trade-b", "20", "20", f.now.Add(-30*time.Minute))
	quote := f.provider.targets["trade-b"]
	delete(f.provider.targets, "trade-b")
	f.transfer(autoSettleTxHash, "150", f.now.Add(-35*time.Minute), 900)
	f.transfer(txHash("0b"), "150", f.now.Add(-25*time.Minute), 901)
	f.requireDeferred(o, "could not be checked")
	require.Contains(t, f.queue().transfers[txHash("0b")[2:]].lastReason, fmt.Sprintf("order %d unavailable", broken.ID))

	f.provider.targets["trade-b"] = quote
	require.Equal(t, 0, f.run())
	require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2)
}

// The rival gives up first; the order it may have paid must not be credited for
// the younger transfer afterwards.
func TestAutoSettleTimedOutRivalStillDisputesTheOrder(t *testing.T) {
	f := newAutoSettleFixture(t)
	start := f.now.Add(-20 * time.Minute)
	o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", start)
	broken := f.order("b@example.com", OrderStatusExpired, "trade-b", "20", "20", start.Add(-127*time.Minute))
	delete(f.provider.targets, "trade-b")
	f.transfer(txHash("0a"), "150", start.Add(time.Minute), 900)
	f.transfer(txHash("0b"), "150", start.Add(6*time.Minute), 901)
	require.Equal(t, 0, f.run())
	require.Empty(t, f.audits(o.ID, auditActionAutoSkipped))

	f.now = start.Add(181*time.Minute + time.Second)
	require.Equal(t, 0, f.run())
	require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
	require.Len(t, f.audits(broken.ID, auditActionAutoSkipped), 1)
	logs := f.audits(o.ID, auditActionAutoSkipped)
	require.Len(t, logs, 2)
	require.Contains(t, logs[0].Detail, "RETRY_TIMED_OUT")
	require.Contains(t, logs[1].Detail, "ALREADY_MANUAL")
}

// Both transfers were seen but not judged before the chain node went away; it
// comes back when only the younger one is still within its three hours.
func TestAutoSettleExpiredTransferStillCountsAsRival(t *testing.T) {
	for _, seen := range []bool{true, false} {
		t.Run(fmt.Sprintf("seen before the outage %t", seen), func(t *testing.T) {
			f := newAutoSettleFixture(t)
			start := f.now
			o := f.order("a@example.com", OrderStatusPending, "trade-a", "150", "150", start)
			if !seen {
				require.Equal(t, 0, f.run())
				f.scanner.head = 1100
			}
			block := f.scanner.head - 60
			f.transfer(txHash("0a"), "150", start.Add(time.Minute), block)
			f.transfer(txHash("0b"), "150", start.Add(6*time.Minute), block+1)
			f.now = start.Add(7 * time.Minute)
			if seen {
				require.Equal(t, 0, f.run())
				require.Len(t, f.queue().transfers, 2)
			}
			f.expire(o)
			f.now = start.Add(182 * time.Minute)
			require.Equal(t, 0, f.run())
			require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
			logs := f.audits(o.ID, auditActionAutoSkipped)
			require.Len(t, logs, 2)
			require.Contains(t, logs[0].Detail, "MULTIPLE_TRANSFERS")
			require.Empty(t, f.queue().transfers)
		})
	}
	t.Run("alone it is only reported", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		f.advance(3 * time.Hour)
		f.requireSkip(o, "RETRY_TIMED_OUT")
	})
	t.Run("and is forgotten in the end", func(t *testing.T) {
		f := newAutoSettleFixture(t)
		f.order("a@example.com", OrderStatusPending, "trade-a", "150", "150", f.now)
		f.transfer(txHash("0a"), "150", f.now.Add(time.Minute), 900)
		f.advance(2 * time.Minute)
		require.Equal(t, 0, f.run())
		require.Len(t, f.queue().transfers, 1)
		f.advance(6 * time.Hour)
		f.svc.usdtAutoSettler.expire(context.Background(), f.svc)
		require.Empty(t, f.queue().transfers)
	})
}

// An admin giving the hash to one of the orders does not free the other.
func TestAutoSettleUnrecordedVerdictOutlivesAClaim(t *testing.T) {
	f := newAutoSettleFixture(t)
	created := f.now.Add(-30 * time.Minute)
	a := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", created)
	b := f.order("b@example.com", OrderStatusExpired, "trade-b", "154", "154", created)
	broken := true
	f.client.PaymentAuditLog.Use(func(next dbent.Mutator) dbent.Mutator {
		return dbent.MutateFunc(func(ctx context.Context, m dbent.Mutation) (dbent.Value, error) {
			action, _ := m.Field("action")
			if id, _ := m.Field("order_id"); broken && action == auditActionAutoSkipped && id == fmt.Sprint(a.ID) {
				return nil, errors.New("database unavailable")
			}
			return next.Mutate(ctx, m)
		})
	})
	f.transfer(txHash("0a"), "152", created.Add(3*time.Minute), 900)
	require.Equal(t, 0, f.run())
	require.Len(t, f.audits(b.ID, auditActionAutoSkipped), 1)
	require.Empty(t, f.audits(a.ID, auditActionAutoSkipped))

	broken = false
	require.NoError(t, f.client.PaymentTransactionClaim.Create().SetTxHash(txHash("0a")[2:]).SetOrderID(b.ID).
		SetSource(claimSourceManual).Exec(context.Background()))
	require.NoError(t, f.client.PaymentOrder.UpdateOneID(b.ID).SetStatus(OrderStatusCompleted).Exec(context.Background()))
	f.transfer(txHash("0b"), "149.93", created.Add(4*time.Minute), 1001)
	f.scanner.head = 1100
	require.Equal(t, 0, f.run())
	require.Equal(t, OrderStatusExpired, f.reload(a.ID).Status)
	require.Len(t, f.audits(a.ID, auditActionAutoSkipped), 2)
}

// The audit line is the only lasting record of the verdict, so a failed write
// must neither lose it nor let another transfer through.
func TestAutoSettleVerdictSurvivesFailedAuditWrites(t *testing.T) {
	setup := func(t *testing.T) (*autoSettleFixture, *dbent.PaymentOrder, *bool) {
		f := newAutoSettleFixture(t)
		broken := true
		f.client.PaymentAuditLog.Use(func(next dbent.Mutator) dbent.Mutator {
			return dbent.MutateFunc(func(ctx context.Context, m dbent.Mutation) (dbent.Value, error) {
				if action, _ := m.Field("action"); broken && action == auditActionAutoSkipped {
					return nil, errors.New("database unavailable")
				}
				return next.Mutate(ctx, m)
			})
		})
		o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-30*time.Minute))
		return f, o, &broken
	}
	t.Run("several transfers", func(t *testing.T) {
		f, o, broken := setup(t)
		f.transfer(txHash("0a"), "150", f.now.Add(-26*time.Minute), 900)
		f.transfer(txHash("0b"), "150", f.now.Add(-25*time.Minute), 901)
		require.Equal(t, 0, f.run())
		require.Len(t, f.queue().transfers, 2)

		// Only one of them left, and a third one arriving.
		delete(f.queue().transfers, txHash("0b")[2:])
		f.transfer(txHash("0c"), "150", f.now.Add(-24*time.Minute), 1001)
		f.scanner.head = 1100
		require.Equal(t, 0, f.run())
		require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)

		*broken = false
		require.Equal(t, 0, f.run())
		require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
		require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2)
		require.Empty(t, f.queue().transfers)
	})
	t.Run("on expiry", func(t *testing.T) {
		f, o, broken := setup(t)
		f.transfer(txHash("0a"), "150", f.now.Add(-26*time.Minute), 900)
		f.provider.gatewayErr = errors.New("gateway down")
		require.Equal(t, 0, f.run())
		f.advance(3 * time.Hour)
		require.Equal(t, 0, f.run())
		require.Len(t, f.queue().transfers, 1)
		*broken = false
		f.provider.gatewayErr = nil
		require.Equal(t, 0, f.run())
		require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
		logs := f.audits(o.ID, auditActionAutoSkipped)
		require.Len(t, logs, 1)
		require.Contains(t, logs[0].Detail, "RETRY_TIMED_OUT")
		require.Empty(t, f.queue().transfers)
	})
}

func TestAutoSettleReceiptMustEqualTheScan(t *testing.T) {
	for name, change := range map[string]func(*chainverify.Transfer){
		"block time": func(tr *chainverify.Transfer) { tr.BlockTime = tr.BlockTime.Add(time.Second) },
		"address":    func(tr *chainverify.Transfer) { tr.To = regressionAddressB },
		"amount":     func(tr *chainverify.Transfer) { tr.Amount = tr.Amount.Add(decimal.RequireFromString("0.01")) },
	} {
		t.Run(name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			f.provider.targets["trade-a"].TrustedAddresses = []string{regressionAddressB}
			change(&f.scanner.transfers[autoSettleTxHash[2:]][0])
			f.requireDeferred(o, "differs from the scanned transfer")
		})
	}
}

// The verdict names an order whose quote was unreadable at the time; that the
// amount turns out not to fit does not release it.
func TestAutoSettleUnrecordedVerdictBindsOrdersOfAnotherAmount(t *testing.T) {
	f := newAutoSettleFixture(t)
	start := f.now.Add(-20 * time.Minute)
	o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", start)
	quote := f.provider.targets["trade-a"]
	delete(f.provider.targets, "trade-a")
	broken := true
	f.client.PaymentAuditLog.Use(func(next dbent.Mutator) dbent.Mutator {
		return dbent.MutateFunc(func(ctx context.Context, m dbent.Mutation) (dbent.Value, error) {
			if action, _ := m.Field("action"); broken && action == auditActionAutoSkipped {
				return nil, errors.New("database unavailable")
			}
			return next.Mutate(ctx, m)
		})
	})
	f.transfer(txHash("0a"), "10", start.Add(time.Minute), 900)
	f.transfer(txHash("0b"), "150", start.Add(6*time.Minute), 901)
	require.Equal(t, 0, f.run())

	f.provider.targets["trade-a"] = quote
	f.now = start.Add(181*time.Minute + time.Second)
	require.Equal(t, 0, f.run())
	require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
	require.Zero(t, f.userRepo.getByIDUser.Balance)

	broken = false
	require.Equal(t, 0, f.run())
	require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
	require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2)
	require.Empty(t, f.queue().transfers)
}

func TestAutoSettleReceiptWithoutOurAddressIsKept(t *testing.T) {
	for name, change := range map[string]func(*autoSettleFixture){
		"another address": func(f *autoSettleFixture) { f.scanner.transfers[autoSettleTxHash[2:]][0].To = regressionAddressB },
		"no transfers":    func(f *autoSettleFixture) { f.scanner.transfers[autoSettleTxHash[2:]] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			change(f)
			f.requireDeferred(o, "none of the order's addresses")
			f.advance(3 * time.Hour)
			f.requireSkip(o, "RETRY_TIMED_OUT")
		})
	}
}

func TestAutoSettleOrderPaidMeanwhile(t *testing.T) {
	for name, tc := range map[string]struct {
		hash, settledBy string
		reported        bool
	}{
		"by an admin with another transfer": {txHash("0c"), "manual", true},
		"by an admin with this transfer":    {autoSettleTxHash, "manual", false},
		"by the gateway":                    {"", "", false},
	} {
		for _, when := range []string{"while verifying", "while waiting for the lock"} {
			t.Run(name+" "+when, func(t *testing.T) {
				f, o := expiredOrderAndTransfer(t)
				pay := func() {
					ctx := context.Background()
					snapshot := map[string]any{}
					for k, v := range o.ProviderSnapshot {
						snapshot[k] = v
					}
					if tc.settledBy != "" {
						snapshot[snapshotKeySettledBy] = tc.settledBy
						require.NoError(t, f.client.PaymentTransactionClaim.Create().SetTxHash(tc.hash[2:]).SetOrderID(o.ID).
							SetSource(claimSourceManual).Exec(ctx))
					}
					require.NoError(t, f.client.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusCompleted).SetProviderSnapshot(snapshot).Exec(ctx))
				}
				settled := 0
				if when == "while verifying" {
					newIncomingScanner = func(map[string][]string) incomingScanner { return &reviewRaisingScanner{f.scanner, pay} }
					settled = f.run()
				} else {
					paymentSettlementTestGate <- struct{}{}
					done := make(chan int, 1)
					go func() {
						n, _ := f.svc.AutoSettleUSDTTransfers(context.Background())
						done <- n
					}()
					time.Sleep(300 * time.Millisecond)
					require.Empty(t, done, "the pass waits for the lock")
					pay()
					<-paymentSettlementTestGate
					settled = <-done
				}
				require.Equal(t, 0, settled)
				require.Zero(t, f.userRepo.getByIDUser.Balance)
				logs := f.audits(o.ID, auditActionAutoSkipped)
				if tc.reported {
					require.Len(t, logs, 1)
					require.Contains(t, logs[0].Detail, "MULTIPLE_TRANSFERS")
				} else {
					require.Empty(t, logs)
				}
				require.Empty(t, f.queue().transfers)
			})
		}
	}
}

// The verdict's own transfer went to an address or network the instance has
// dropped since, so no pass looks at it any more.
func TestAutoSettleUnrecordedVerdictSurvivesConfigChange(t *testing.T) {
	for _, change := range []string{"address", "network"} {
		t.Run(change, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			broken := true
			f.client.PaymentAuditLog.Use(func(next dbent.Mutator) dbent.Mutator {
				return dbent.MutateFunc(func(ctx context.Context, m dbent.Mutation) (dbent.Value, error) {
					if action, _ := m.Field("action"); broken && action == auditActionAutoSkipped {
						return nil, errors.New("database unavailable")
					}
					return next.Mutate(ctx, m)
				})
			})
			old := &autoSettleTransfer{
				hash: txHash("0a")[2:], network: "binance", token: "USDT", to: regressionAddressB, amount: decimal.NewFromInt(150),
				blockTime: f.now.Add(-3 * time.Hour), lastReason: "gateway quote unavailable", lastOrders: []int64{o.ID},
			}
			q := f.queue()
			if change == "network" {
				old.network = "polygon"
				q = f.svc.usdtAutoSettler.queueFor(f.instance + "/polygon")
			}
			q.transfers[old.hash] = old
			require.Equal(t, 0, f.run())
			require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)

			broken = false
			require.Equal(t, 0, f.run())
			require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
			require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 2)
			require.Empty(t, q.transfers)
		})
	}
}

// Waiting for the settlement lock must not carry a settlement past its deadline.
func TestAutoSettleDeadlineHoldsUnderTheLock(t *testing.T) {
	for name, passes := range map[string]int{"while waiting for the lock": 0, "right before commit": 1} {
		t.Run(name, func(t *testing.T) {
			f, o := expiredOrderAndTransfer(t)
			trs := f.scanner.transfers[autoSettleTxHash[2:]]
			asked := 0
			_, err := f.svc.commitChainSettlement(context.Background(), o, chainSettlement{
				txHash: autoSettleTxHash[2:], network: "binance", transfers: trs, received: trs[0].Amount,
				expected: decimal.NewFromInt(150), claimSource: claimSourceAuto, auditAction: auditActionAutoSettled,
				expired: func() bool { asked++; return asked > passes },
			})
			requireManualSettleReason(t, err, settleDeadlineReason)
			require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
			used, err := f.svc.orderUsingTxHash(context.Background(), autoSettleTxHash[2:])
			require.NoError(t, err)
			require.Empty(t, used)
			require.Empty(t, f.audits(o.ID, auditActionAutoSettled))
		})
	}
	t.Run("through a pass", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		_, finish, err := beginPaymentSettlement(context.Background(), f.client)
		require.NoError(t, err)
		f.svc.usdtAutoSettler.now = func() func() time.Time {
			start, late := time.Now(), f.now.Add(3*time.Hour)
			return func() time.Time {
				if time.Since(start) > 300*time.Millisecond {
					return late
				}
				return f.now
			}
		}()
		go func() { time.Sleep(600 * time.Millisecond); finish() }()
		require.Equal(t, 0, f.run())
		require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
		require.Equal(t, "settlement deadline passed", f.queue().transfers[autoSettleTxHash[2:]].lastReason)
	})
}

func (f *autoSettleFixture) reviewPending(o *dbent.PaymentOrder) {
	f.t.Helper()
	require.NoError(f.t, f.client.PaymentTransactionClaim.Create().
		SetTxHash(gatewayTradeClaimPrefix+"review").SetOrderID(o.ID).SetSource(claimSourceHashless).
		SetReviewPending(true).Exec(context.Background()))
}

func (f *autoSettleFixture) reviewStillPending(o *dbent.PaymentOrder) bool {
	ok, err := f.client.PaymentTransactionClaim.Query().Where(
		paymenttransactionclaim.OrderIDEQ(o.ID), paymenttransactionclaim.ReviewPendingEQ(true)).Exist(context.Background())
	require.NoError(f.t, err)
	return ok
}

// reviewRaisingScanner raises a review between attribution and commit.
type reviewRaisingScanner struct {
	*autoSettleScanner
	raise func()
}

func (s *reviewRaisingScanner) Transfers(ctx context.Context, network, hash string) ([]chainverify.Transfer, error) {
	s.raise()
	return s.autoSettleScanner.Transfers(ctx, network, hash)
}

func TestAutoSettleLeavesOrdersUnderReviewAlone(t *testing.T) {
	t.Run("already pending", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		f.reviewPending(o)
		f.requireSkip(o, "REVIEW_PENDING")
		require.True(t, f.reviewStillPending(o))
	})
	t.Run("raised before commit", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		newIncomingScanner = func(map[string][]string) incomingScanner {
			return &reviewRaisingScanner{f.scanner, func() { f.reviewPending(o) }}
		}
		f.requireSkip(o, "REVIEW_PENDING")
		require.True(t, f.reviewStillPending(o))
		used, err := f.svc.orderUsingTxHash(context.Background(), autoSettleTxHash[2:])
		require.NoError(t, err)
		require.Empty(t, used)
	})
	t.Run("an admin still resolves it", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		f.reviewPending(o)
		trs := f.scanner.transfers[autoSettleTxHash[2:]]
		_, err := f.svc.commitChainSettlement(context.Background(), o, chainSettlement{
			txHash: autoSettleTxHash[2:], network: "binance", transfers: trs, received: trs[0].Amount,
			expected: decimal.NewFromInt(150), operator: "admin:1", claimSource: claimSourceManual, auditAction: "ORDER_MANUAL_SETTLED",
		})
		require.NoError(t, err)
		require.False(t, f.reviewStillPending(o))
	})
}

func TestAutoSettleAmbushGuard(t *testing.T) {
	t.Run("only the latest order counts", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		f.order("a@example.com", OrderStatusCancelled, "trade-next", "300", "300", f.now.Add(-29*time.Minute))
		f.requireSkip(o, "NOT_LATEST_ORDER")
	})
	t.Run("a later order that never reached the gateway counts too", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		failed := f.order("a@example.com", OrderStatusFailed, "trade-failed", "300", "300", f.now.Add(-29*time.Minute))
		require.NoError(t, f.client.PaymentOrder.UpdateOneID(failed.ID).SetPaymentTradeNo("").Exec(context.Background()))
		f.requireSkip(o, "NOT_LATEST_ORDER")
	})
	t.Run("same second", func(t *testing.T) {
		f := newAutoSettleFixture(t)
		at := f.now.Add(-30 * time.Minute).Truncate(time.Second)
		f.order("a@example.com", OrderStatusCancelled, "trade-1", "300", "300", at.Add(100*time.Millisecond))
		o := f.order("a@example.com", OrderStatusExpired, "trade-2", "150", "150", at.Add(200*time.Millisecond))
		f.transfer(autoSettleTxHash, "150", at.Add(time.Minute), 900)
		f.requireSkip(o, "NOT_LATEST_ORDER")
	})
	for _, tc := range []struct {
		delay time.Duration
		ok    bool
	}{{20 * time.Minute, true}, {20*time.Minute + time.Second, false}} {
		t.Run("pays after "+tc.delay.String(), func(t *testing.T) {
			f := newAutoSettleFixture(t)
			created := f.now.Add(-40 * time.Minute).Truncate(time.Second)
			o := f.order("a@example.com", OrderStatusExpired, "trade-a", "150", "150", created)
			f.transfer(autoSettleTxHash, "150", created.Add(tc.delay), 900)
			if tc.ok {
				require.Equal(t, 1, f.run())
			} else {
				f.requireSkip(o, "PAID_TOO_LATE")
			}
		})
	}
	t.Run("first payment", func(t *testing.T) {
		f := newAutoSettleFixture(t)
		f.firstTime["new@example.com"] = true
		o := f.order("new@example.com", OrderStatusExpired, "trade-a", "150", "150", f.now.Add(-30*time.Minute))
		f.transfer(autoSettleTxHash, "150", f.now.Add(-25*time.Minute), 900)
		f.requireSkip(o, "FIRST_PAYMENT")
	})
	t.Run("a new payer still makes it ambiguous", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		f.firstTime["new@example.com"] = true
		f.order("new@example.com", OrderStatusExpired, "trade-new", "150", "150", f.now.Add(-29*time.Minute))
		f.requireSkip(o, "AMBIGUOUS_ORDERS")
	})
}

func TestAutoSettleGivesUpThreeHoursAfterTheTransfer(t *testing.T) {
	t.Run("leaves a trace and stays given up", func(t *testing.T) {
		for name, breakIt := range map[string]func(*autoSettleFixture){
			"ledger": func(f *autoSettleFixture) { f.provider.gatewayErr = fmt.Errorf("gateway down") },
			"quote":  func(f *autoSettleFixture) { delete(f.provider.targets, "trade-a") },
			"still pending": func(f *autoSettleFixture) {
				require.NoError(f.t, f.client.PaymentOrder.Update().Where().SetStatus(OrderStatusPending).Exec(context.Background()))
			},
		} {
			t.Run(name, func(t *testing.T) {
				f, o := expiredOrderAndTransfer(t)
				quote := f.provider.targets["trade-a"]
				breakIt(f)
				require.Equal(t, 0, f.run())
				require.Empty(t, f.audits(o.ID, auditActionAutoSkipped))

				// Everything recovers, but exactly three hours have passed.
				f.provider.gatewayErr, f.provider.targets["trade-a"] = nil, quote
				require.NoError(t, f.client.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusExpired).Exec(context.Background()))
				f.now = f.queue().transfers[autoSettleTxHash[2:]].deadline()
				f.requireSkip(o, "RETRY_TIMED_OUT")

				f.restart()
				require.Equal(t, 0, f.run())
				require.Empty(t, f.queue().transfers, "a rescan must not start the clock again")
			})
		}
	})
	t.Run("still settles one second earlier", func(t *testing.T) {
		f, _ := expiredOrderAndTransfer(t)
		f.provider.gatewayErr = fmt.Errorf("gateway down")
		require.Equal(t, 0, f.run())
		f.provider.gatewayErr = nil
		f.now = f.queue().transfers[autoSettleTxHash[2:]].deadline().Add(-time.Second)
		require.Equal(t, 1, f.run())
	})
	t.Run("deadline passes during the pass", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		newIncomingScanner = func(map[string][]string) incomingScanner {
			return &reviewRaisingScanner{f.scanner, func() { f.advance(3 * time.Hour) }}
		}
		f.requireDeferred(o, "deadline passed")
	})
	t.Run("the trace survives a cancelled pass", func(t *testing.T) {
		f, o := expiredOrderAndTransfer(t)
		f.provider.gatewayErr = fmt.Errorf("gateway down")
		require.Equal(t, 0, f.run())
		f.advance(3 * time.Hour)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _ = f.svc.AutoSettleUSDTTransfers(ctx)
		require.Len(t, f.audits(o.ID, auditActionAutoSkipped), 1)
	})
}

// The seven payments an admin had to settle by hand in the 45 days before
// 2026-12-30: real times and amounts, synthetic payers, hashes and trade numbers.
func TestAutoSettleReplaysManuallySettledOrders(t *testing.T) {
	type leg struct {
		payer, created, paid string
		quote, received      string
		token                string
		settles              bool
	}
	for name, legs := range map[string][]leg{
		"1162": {{"u1", "2026-12-29 17:11:02", "2026-12-29 17:12:28", "294", "294", "USDT", true}},
		"981":  {{"u2", "2026-12-19 15:01:33", "2026-12-19 15:02:47", "10", "10", "USDT", true}},
		"623":  {{"u3", "2026-11-19 01:58:13", "2026-11-19 01:58:55", "1000", "999.99", "USDT", true}},
		"624":  {{"u3", "2026-11-19 09:19:09", "2026-11-19 09:19:38", "1000", "999.99", "USDT", true}},
		"592":  {{"u3", "2026-11-16 11:53:19", "2026-11-16 11:54:03", "1500", "1499.99", "USDT", true}},
		"578":  {{"u3", "2026-11-15 09:34:05", "2026-11-15 09:34:40", "500", "499.99", "USDT", true}},
		"627":  {{"u4", "2026-11-19 09:28:28", "2026-11-19 09:29:22", "10", "10", "USDC", false}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAutoSettleFixture(t)
			l := legs[0]
			parse := func(v string) time.Time {
				at, err := time.ParseInLocation("2006-01-02 15:04:05", v, time.FixedZone("CST", 8*3600))
				require.NoError(t, err)
				return at
			}
			created := parse(l.created)
			f.now = created.Add(3 * time.Minute)
			o := f.order(l.payer, OrderStatusPending, "trade-"+name, l.quote, l.quote, created)
			f.provider.own = nil
			row := payment.GatewayOrder{
				TradeNo: "trade-" + name, OrderID: "sub2_trade-" + name, ActualAmount: decimal.RequireFromString(l.quote),
				ReceiveAddress: manualSettleAddress, Token: "USDT", Network: "binance", Status: payment.GatewayOrderWaiting, CreatedAt: created,
			}
			f.provider.gateway = []payment.GatewayOrder{row}
			f.transfer(autoSettleTxHash, l.received, parse(l.paid), 900)
			if l.token != "USDT" { // the scan filters on the USDT contract
				f.scanner.incoming = nil
				f.scanner.transfers[autoSettleTxHash[2:]][0].Token = l.token
			}
			require.Equal(t, 0, f.run(), "still open")

			f.expire(o)
			f.provider.gateway[0].Status = payment.GatewayOrderExpired
			if !l.settles {
				require.Equal(t, 0, f.run())
				require.Equal(t, OrderStatusExpired, f.reload(o.ID).Status)
				require.Zero(t, f.userRepo.getByIDUser.Balance)
				return
			}
			require.Equal(t, 1, f.run())
			want := decimal.RequireFromString(l.received).Mul(decimal.RequireFromString(autoSettleRate)).Round(2).InexactFloat64()
			check := func() {
				t.Helper()
				require.Equal(t, want, f.userRepo.getByIDUser.Balance)
				require.Equal(t, OrderStatusCompleted, f.reload(o.ID).Status)
				require.Len(t, f.audits(o.ID, auditActionAutoSettled), 1)
				n, err := f.client.PaymentTransactionClaim.Query().Where(paymenttransactionclaim.OrderIDEQ(o.ID)).Count(context.Background())
				require.NoError(t, err)
				require.Equal(t, 1, n)
			}
			check()
			f.restart()
			require.Equal(t, 0, f.run())
			check()
			require.NoError(t, f.svc.confirmPayment(context.Background(), o.ID, o.PaymentTradeNo, o.PayAmount, payment.TypeEpusdt,
				map[string]string{"actual_amount": l.received, "block_transaction_id": autoSettleTxHash}))
			check()
		})
	}
}

// Order 1162 through the real gateway client: the deployed admin API sends
// created_at as a bare clock time, which kept auto-settlement from ever working.
func TestAutoSettleThroughTheRealGatewayClient(t *testing.T) {
	f := newAutoSettleFixture(t)
	o := f.order("a@example.com", OrderStatusExpired, "trade-a", "294", "294", f.now.Add(-12*time.Minute))
	f.transfer(autoSettleTxHash, "294", f.now.Add(-10*time.Minute), 900)
	var startAt string
	reply := func(w http.ResponseWriter, data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 200, "message": "success", "data": data})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/login"):
			reply(w, map[string]any{"token": "jwt"})
		case r.URL.Path == "/admin/api/v1/orders":
			startAt = r.URL.Query().Get("start_at")
			reply(w, map[string]any{"total": 1, "page": 1, "page_size": 200, "list": []any{map[string]any{
				"trade_id": "trade-a", "order_id": "sub2_trade-a", "actual_amount": 294, "receive_address": manualSettleAddress,
				"token": "USDT", "network": "binance", "status": 3,
				"created_at": o.CreatedAt.In(time.FixedZone("CST", 8*3600)).Format("15:04:05"),
			}}})
		case strings.Contains(r.URL.Path, "trade-a"):
			reply(w, map[string]any{"trade_id": "trade-a", "actual_amount": 294, "token": "USDT", "network": "binance", "receive_address": manualSettleAddress})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	real, err := provider.NewEpusdt("1", map[string]string{
		"pid": "1001", "secretKey": "s", "apiBase": srv.URL, "notifyUrl": "https://site/notify", "currency": "USD",
		"token": "usdt", "network": "binance", "receiveAddresses": manualSettleAddress, "adminUsername": "reader", "adminPassword": "pw",
	})
	require.NoError(t, err)
	createPaymentProviderFromInstance = func(string, string, map[string]string) (payment.Provider, error) { return real, nil }

	require.Equal(t, 1, f.run())
	require.NotEmpty(t, startAt)
	require.Equal(t, OrderStatusCompleted, f.reload(o.ID).Status)
	require.NoError(t, f.svc.confirmPayment(context.Background(), o.ID, o.PaymentTradeNo, o.PayAmount, payment.TypeEpusdt,
		map[string]string{"actual_amount": "294", "block_transaction_id": autoSettleTxHash}))
	require.Equal(t, 2087.4, f.userRepo.getByIDUser.Balance, "294 × 7.1, once")
}
