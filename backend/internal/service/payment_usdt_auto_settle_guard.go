package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/paymenttransactionclaim"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/chainverify"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Checks between "this order matches the transfer" and "credit it".

const (
	// Later payments are still matched, to detect ambiguity, but need an admin.
	autoSettleMaxPayDelay = 20 * time.Minute
	reviewPendingReason   = "REVIEW_PENDING"
	settleDeadlineReason  = "SETTLE_DEADLINE_PASSED"
)

// gatewayConflict looks for a gateway order of somebody else, on any site
// sharing the address, that could own the transfer.
func (p *autoSettlePass) gatewayConflict(t *autoSettleTransfer, candidates []autoSettleCandidate, chosen autoSettleCandidate, gatewayOrders []payment.GatewayOrder) *autoSettleDecision {
	ours, siblings := map[string]struct{}{}, map[string]struct{}{}
	mark := func(refs map[string]struct{}, o *dbent.PaymentOrder) {
		refs[strings.TrimSpace(o.PaymentTradeNo)] = struct{}{}
		refs[strings.TrimSpace(o.OutTradeNo)] = struct{}{}
	}
	for _, c := range candidates {
		if c.order.ID == chosen.order.ID {
			mark(ours, c.order)
		} else {
			mark(siblings, c.order)
		}
	}
	// Orders this site created after the transfer cannot have been paid by it.
	for _, o := range p.all {
		if !createdBeforeTransfer(o, t) {
			mark(ours, o)
		}
	}
	for _, g := range gatewayOrders {
		if isGatewayOrderOf(g, ours) || g.CreatedAt.After(t.blockTime.Add(manualSettleClockSkew)) {
			continue
		}
		// The payer's other unpaid orders already lost to the chosen one, but one
		// the gateway calls paid may have been paid by this transfer.
		if g.Status != payment.GatewayOrderPaid && isGatewayOrderOf(g, siblings) {
			continue
		}
		switch g.Status {
		case payment.GatewayOrderWaiting, payment.GatewayOrderExpired:
		case payment.GatewayOrderPaid:
			// Only a well-formed hash proves another transfer paid it. Without
			// one (a cashier sub-order's parent) or with a mangled one it may
			// have been paid by this very transfer, so it still competes. The
			// caller has already ruled out this transfer's own hash.
			if _, err := chainverify.NormalizeTxHash(g.TxHash); err == nil {
				continue
			}
		default:
			d := retryDecision(fmt.Sprintf("gateway order %s has an unknown status", g.TradeNo), chosen.order.ID)
			return &d
		}
		if !g.ActualAmount.IsPositive() {
			d := retryDecision(fmt.Sprintf("gateway order %s has no amount", g.TradeNo), chosen.order.ID)
			return &d
		}
		if withinAutoSettleTolerance(t.amount, g.ActualAmount) {
			d := skipDecision("GATEWAY_ORDER_CONFLICT",
				fmt.Sprintf("gateway order %s (%s %s, %s) could also own this transfer", g.TradeNo, g.ActualAmount.String(), g.Token, g.Status), chosen.order.ID)
			return &d
		}
	}
	return nil
}

func isGatewayOrderOf(g payment.GatewayOrder, refs map[string]struct{}) bool {
	for _, ref := range []string{g.TradeNo, g.ParentTradeNo, g.OrderID} {
		if ref == "" {
			continue
		}
		if _, ok := refs[ref]; ok {
			return true
		}
	}
	return false
}

// gatewayEvidenceProblem requires the gateway to positively confirm that the
// order was payable at this address for this amount and is now closed. "Not
// seen waiting" is not enough. It returns "" when the evidence holds.
func gatewayEvidenceProblem(t *autoSettleTransfer, c autoSettleCandidate, gatewayOrders []payment.GatewayOrder) string {
	refs := map[string]struct{}{strings.TrimSpace(c.order.PaymentTradeNo): {}, strings.TrimSpace(c.order.OutTradeNo): {}}
	found := false
	for _, g := range gatewayOrders {
		if !isGatewayOrderOf(g, refs) {
			continue
		}
		found = true
		switch {
		case g.Status != payment.GatewayOrderExpired:
			return fmt.Sprintf("gateway order %s is %s, not expired", g.TradeNo, g.Status)
		case !chainverify.SameAddress(t.network, g.ReceiveAddress, t.to):
			return fmt.Sprintf("gateway order %s uses another receiving address", g.TradeNo)
		case chainverify.NormalizeNetwork(g.Network) != t.network || !strings.EqualFold(g.Token, t.token):
			return fmt.Sprintf("gateway order %s uses another network or token", g.TradeNo)
		case !g.ActualAmount.Equal(c.expected):
			return fmt.Sprintf("gateway order %s expects %s, not %s", g.TradeNo, g.ActualAmount.String(), c.expected.String())
		}
	}
	if !found {
		return "gateway ledger has no record of this order on the receiving address"
	}
	return ""
}

// ambushGuard keeps somebody from collecting strangers' transfers with unpaid
// orders. Orders are free to create, and one waiting at the right amount when an
// ownerless transfer arrives would otherwise be credited. Each payer can only
// hold their latest order, for a short time, and must have paid before.
func (p *autoSettlePass) ambushGuard(ctx context.Context, t *autoSettleTransfer, c autoSettleCandidate) *autoSettleDecision {
	// Once an order went to an admin it stays there, also after a restart.
	disputed, err := autoSettleSkipExists(ctx, p.svc.entClient, c.order.ID, "")
	if err != nil {
		d := retryDecision("audit lookup failed: "+err.Error(), c.order.ID)
		return &d
	}
	if disputed {
		d := skipDecision("ALREADY_MANUAL", "an earlier transfer already sent this order to an admin", c.order.ID)
		return &d
	}
	created := c.order.CreatedAt.Truncate(time.Second)
	for _, o := range p.all {
		if o.ID != c.order.ID && o.UserID == c.order.UserID && createdBeforeTransfer(o, t) && !o.CreatedAt.Truncate(time.Second).Before(created) {
			d := skipDecision("NOT_LATEST_ORDER", fmt.Sprintf("the payer had already created order %d when this transfer was made", o.ID), c.order.ID)
			return &d
		}
	}
	if t.blockTime.After(created.Add(autoSettleMaxPayDelay)) {
		d := skipDecision("PAID_TOO_LATE", "the transfer was made more than 20 minutes after the order", c.order.ID)
		return &d
	}
	paidBefore, err := p.svc.entClient.PaymentOrder.Query().Where(
		paymentorder.UserIDEQ(c.order.UserID),
		paymentorder.StatusEQ(OrderStatusCompleted),
		paymentorder.PayAmountGT(0),
		paymentorder.CreatedAtLT(c.order.CreatedAt),
	).Exist(ctx)
	if err != nil {
		d := retryDecision("payment history lookup failed: "+err.Error(), c.order.ID)
		return &d
	}
	if !paidBefore {
		d := skipDecision("FIRST_PAYMENT", "the payer has no earlier completed payment", c.order.ID)
		return &d
	}
	if err := rejectReviewPending(ctx, p.svc.entClient, c.order.ID); err != nil {
		if infraerrors.Reason(err) == reviewPendingReason {
			d := skipDecision(reviewPendingReason, err.Error(), c.order.ID)
			return &d
		}
		d := retryDecision("review lookup failed: "+err.Error(), c.order.ID)
		return &d
	}
	return nil
}

// autoSettleSkipExists reports whether the order was already left to an admin,
// because of the given transfer or, with an empty hash, of any.
func autoSettleSkipExists(ctx context.Context, client *dbent.Client, orderID int64, hash string) (bool, error) {
	q := client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(orderID, 10)), paymentauditlog.ActionEQ(auditActionAutoSkipped),
	)
	if hash != "" {
		q = q.Where(paymentauditlog.DetailContains(`"txHash":"` + hash + `"`))
	}
	return q.Exist(ctx)
}

// rejectExpired fails once a settlement ran past its deadline, e.g. while
// waiting for the settlement lock. Without a deadline it never does.
func (cs chainSettlement) rejectExpired() error {
	if cs.expired != nil && cs.expired() {
		return infraerrors.Conflict(settleDeadlineReason, "the settlement deadline passed")
	}
	return nil
}

// rejectReviewPending fails when the order holds a gateway confirmation an
// admin still has to review.
func rejectReviewPending(ctx context.Context, client *dbent.Client, orderID int64) error {
	pending, err := client.PaymentTransactionClaim.Query().Where(
		paymenttransactionclaim.OrderIDEQ(orderID), paymenttransactionclaim.ReviewPendingEQ(true),
	).Exist(ctx)
	if err != nil {
		return err
	}
	if pending {
		return infraerrors.Conflict(reviewPendingReason, "the order has a gateway confirmation waiting for review")
	}
	return nil
}
