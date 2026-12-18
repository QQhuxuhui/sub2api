package service

import (
	"context"
	"log/slog"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/predicate"
	"github.com/Wei-Shaw/sub2api/internal/payment"
)

// paymentGraceMinutes 是二开保留的过期订单宽限（分钟）。上游 v0.2.30（#9258）
// 已删除该常量，让所有已验签的成功回调都能把过期订单恢复入账；二开只对
// 「Epusdt 无链上哈希回调」保留宽限，见 expiredOrderGraceCutoff。
const paymentGraceMinutes = 5

// expiredOrderGraceCutoff 决定本次入账是否要对「已过期订单」施加宽限限制。
// 返回 (cutoff, true) 表示过期订单只有 UpdatedAt >= cutoff 时才可恢复入账；
// 返回 (_, false) 表示不限（过期多久都照常入账，采上游 #9258）。
//
//   - resolvingReview（人工复核解除）→ 不限；
//   - 供应商身份为 Epusdt 且本次回调没有链上交易哈希（txHash 为空，或是
//     confirmPayment 生成的 epusdt-trade: 网关认领键）→ 保留原宽限。
//     无哈希回调与窗口外的人工按哈希补单之间没有互斥，超窗口的留给人工补单；
//   - 其他（EasyPay 等、Epusdt 带真实链上哈希）→ 不限。
//
// 供应商身份按 confirmPayment 已校验过的回调供应商 pk 判断，pk 为空时退回订单
// 记录的供应商（快照优先，其次 provider_key）。不按 PaymentType 判断：历史
// EasyPay 自定义支付方式也可能叫 usdt。
func expiredOrderGraceCutoff(o *dbent.PaymentOrder, pk string, txHash string, resolvingReview bool, now time.Time) (time.Time, bool) {
	if resolvingReview {
		return time.Time{}, false
	}
	if !paymentSettlementProviderIsEpusdt(o, pk) {
		return time.Time{}, false
	}
	if txHash != "" && !isGatewayTradeClaimKey(txHash) {
		return time.Time{}, false
	}
	return now.Add(-paymentGraceMinutes * time.Minute), true
}

func paymentSettlementProviderIsEpusdt(o *dbent.PaymentOrder, pk string) bool {
	key := strings.TrimSpace(pk)
	if key == "" {
		key = paymentOrderProviderKey(o)
	}
	return strings.EqualFold(key, payment.TypeEpusdt)
}

// paymentOrderProviderKey 是订单记录的供应商：快照里的 ProviderKey 优先，其次订单列。
func paymentOrderProviderKey(o *dbent.PaymentOrder) string {
	if o == nil {
		return ""
	}
	key := psStringValue(o.ProviderKey)
	if snapshot := psOrderProviderSnapshot(o); snapshot != nil && snapshot.ProviderKey != "" {
		key = snapshot.ProviderKey
	}
	return strings.TrimSpace(key)
}

// paidTransitionStatusPredicate 是 toPaid 转 PAID 时允许的源状态：
// Pending | Cancelled | Expired（受宽限限制时再加 UpdatedAt >= cutoff）。
func paidTransitionStatusPredicate(o *dbent.PaymentOrder, pk string, txHash string, resolvingReview bool, now time.Time) predicate.PaymentOrder {
	cutoff, limited := expiredOrderGraceCutoff(o, pk, txHash, resolvingReview, now)
	if !limited {
		return paymentorder.StatusIn(OrderStatusPending, OrderStatusCancelled, OrderStatusExpired)
	}
	return paymentorder.Or(
		paymentorder.StatusEQ(OrderStatusPending),
		paymentorder.StatusEQ(OrderStatusCancelled),
		paymentorder.And(
			paymentorder.StatusEQ(OrderStatusExpired),
			paymentorder.UpdatedAtGTE(cutoff),
		),
	)
}

// notePaymentAfterExpiry 补回二开原有的「过期后到账」告警与审计：宽限只拦住了入账，
// 钱已经到了，订单仍是 EXPIRED。合并 v0.2.30 前这条记录写在 alreadyProcessed 的
// Expired 分支，上游删掉了该分支；没有它，已付款未入账的订单只剩一次 200 回执，
// 运营无从发现、补单。只在重新读取后订单确实仍为 EXPIRED 时记录。
func (s *PaymentService) notePaymentAfterExpiry(ctx context.Context, o *dbent.PaymentOrder, pk, tradeNo, txHash string, paid float64) {
	if s == nil || s.entClient == nil || o == nil {
		return
	}
	cur, err := s.entClient.PaymentOrder.Get(ctx, o.ID)
	if err != nil || cur == nil || cur.Status != OrderStatusExpired {
		return
	}
	provider := strings.TrimSpace(pk)
	if provider == "" {
		provider = paymentOrderProviderKey(cur)
	}
	slog.Warn("webhook payment success for expired order beyond grace period",
		"orderID", cur.ID,
		"status", cur.Status,
		"updatedAt", cur.UpdatedAt,
		"provider", provider,
		"tradeNo", tradeNo,
		"paidAmount", paid,
	)
	detail := map[string]any{
		"status":     cur.Status,
		"updatedAt":  cur.UpdatedAt,
		"tradeNo":    tradeNo,
		"paidAmount": paid,
		"provider":   provider,
		"reason":     "payment arrived after expiry grace period",
	}
	if txHash != "" && !isGatewayTradeClaimKey(txHash) {
		detail["txHash"] = txHash
	}
	s.writeAuditLog(ctx, cur.ID, "PAYMENT_AFTER_EXPIRY", "system", detail)
}
