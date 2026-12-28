package service

import (
	"context"
	"fmt"
	"math"

	"github.com/shopspring/decimal"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// 按支付方式区分的充值定价：支付宝/微信专属手续费率、USDT 折扣。
// 两项都为 0 时，所有方式沿用全站 RECHARGE_FEE_RATE，行为与引入前一致。
const (
	SettingAlipayWxpayFeeRate = "RECHARGE_ALIPAY_WXPAY_FEE_RATE"
	SettingUSDTDiscountRate   = "RECHARGE_USDT_DISCOUNT_RATE"

	maxAlipayWxpayFeeRate = 100
	// 到账容差最低固定为 2 USDT 且按比例入账，折扣过大会让容差相对报价失真。
	maxUSDTDiscountRate = 20

	snapshotKeyUSDTFaceAmount   = "usdt_face_amount"
	snapshotKeyUSDTDiscountRate = "usdt_discount_rate"
)

var methodPricingSettingKeys = []string{SettingRechargeFeeRate, SettingAlipayWxpayFeeRate, SettingUSDTDiscountRate}

func methodRateValid(v, max float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > max {
		return false
	}
	d := decimal.NewFromFloat(v)
	return d.Equal(d.Round(2))
}

// ValidateMethodPricing 校验两项费率更新；nil 表示不更新。
// 系统设置接口在写入其他设置前也会调用，避免非法费率造成部分保存。
func ValidateMethodPricing(alipayWxpayFeeRate, usdtDiscountRate *float64) error {
	if alipayWxpayFeeRate != nil && !methodRateValid(*alipayWxpayFeeRate, maxAlipayWxpayFeeRate) {
		return infraerrors.BadRequest("INVALID_ALIPAY_WXPAY_FEE_RATE",
			fmt.Sprintf("alipay/wxpay fee rate must be between 0 and %d with at most 2 decimal places", maxAlipayWxpayFeeRate))
	}
	if usdtDiscountRate != nil && !methodRateValid(*usdtDiscountRate, maxUSDTDiscountRate) {
		return infraerrors.BadRequest("INVALID_USDT_DISCOUNT_RATE",
			fmt.Sprintf("USDT discount rate must be between 0 and %d with at most 2 decimal places", maxUSDTDiscountRate))
	}
	return nil
}

// applyMethodPricingSettings 解析两项费率，缺失或非法值按 0（关闭）。
func applyMethodPricingSettings(cfg *PaymentConfig, vals map[string]string) {
	cfg.AlipayWxpayFeeRate = parseMethodRate(vals[SettingAlipayWxpayFeeRate], maxAlipayWxpayFeeRate)
	cfg.USDTDiscountRate = parseMethodRate(vals[SettingUSDTDiscountRate], maxUSDTDiscountRate)
}

func parseMethodRate(raw string, max float64) float64 {
	v := pcParseFloat(raw, 0)
	if !methodRateValid(v, max) {
		return 0
	}
	return v
}

// effectiveUSDTDiscountRate 只对 USDT 计价（网关币种 USD）的 usdt 方式返回折扣。
func effectiveUSDTDiscountRate(cfg *PaymentConfig, paymentType, currency string) float64 {
	if cfg == nil || cfg.USDTDiscountRate <= 0 || currency != "USD" || NormalizeVisibleMethod(paymentType) != payment.TypeUSDT {
		return 0
	}
	return cfg.USDTDiscountRate
}

// effectiveRechargeFeeRate 某方式实际收取的手续费率：专属费率优先于全站费率，不叠加；
// 享受折扣的 USDT 不收手续费。
func effectiveRechargeFeeRate(cfg *PaymentConfig, paymentType, currency string) float64 {
	if cfg == nil {
		return 0
	}
	switch NormalizeVisibleMethod(paymentType) {
	case payment.TypeAlipay, payment.TypeWxpay:
		if cfg.AlipayWxpayFeeRate > 0 {
			return cfg.AlipayWxpayFeeRate
		}
	case payment.TypeUSDT:
		if effectiveUSDTDiscountRate(cfg, paymentType, currency) > 0 {
			return 0
		}
	}
	return cfg.RechargeFeeRate
}

// methodPrice 一笔订单在某方式、某币种下的收款结果。
type methodPrice struct {
	base    float64 // 折后基数，不含手续费
	feeRate float64
	payStr  string
	pay     float64
}

// priceForMethod 是下单金额的唯一算法，限额换算也用它，避免两处舍入不一致。
func priceForMethod(cfg *PaymentConfig, paymentType, currency, orderType string, amount float64) (methodPrice, error) {
	p := methodPrice{base: amount, feeRate: effectiveRechargeFeeRate(cfg, paymentType, currency)}
	if discount := effectiveUSDTDiscountRate(cfg, paymentType, currency); discount > 0 && orderType == payment.OrderTypeBalance {
		p.base = calculateDiscountedPayBase(amount, discount, currency)
		if p.base <= 0 {
			return p, infraerrors.BadRequest("INVALID_AMOUNT", "amount is too small after discount")
		}
	}
	var err error
	p.payStr, p.pay, err = calculateCreateOrderPayAmountForOrderType(p.base, p.feeRate, currency, orderType, cfg.SubscriptionUSDToCNYRate)
	return p, err
}

// usdtDiscountBonus 折扣订单中未付费却到账的余额，口径同充值折扣模式的 bonus_amount。
func usdtDiscountBonus(quote *usdtQuote, face, pay float64) float64 {
	if quote == nil || pay >= face {
		return 0
	}
	bonus := decimal.NewFromFloat(quote.credit(decimal.NewFromFloat(face))).
		Sub(decimal.NewFromFloat(quote.credit(decimal.NewFromFloat(pay)))).
		Round(2).InexactFloat64()
	return math.Max(bonus, 0)
}

// usdtQuotedBonus 按实收比例折算 bonus_amount，与 usdtQuotedCredit 同一比例。
func usdtQuotedBonus(o *dbent.PaymentOrder, received float64) float64 {
	quoted := decimal.NewFromFloat(o.PayAmount)
	if !quoted.IsPositive() || o.BonusAmount <= 0 {
		return o.BonusAmount
	}
	return decimal.NewFromFloat(o.BonusAmount).Mul(decimal.NewFromFloat(received)).Div(quoted).Round(2).InexactFloat64()
}

// loadMethodPricing 只读取定价相关设置。读取失败必须报错：不能给用户展示错误价格。
func (s *PaymentConfigService) loadMethodPricing(ctx context.Context) (*PaymentConfig, error) {
	cfg := &PaymentConfig{}
	if s == nil || s.settingRepo == nil {
		return cfg, nil
	}
	vals, err := s.settingRepo.GetMultiple(ctx, methodPricingSettingKeys)
	if err != nil {
		return nil, fmt.Errorf("get method pricing settings: %w", err)
	}
	cfg.RechargeFeeRate = pcParseFloat(vals[SettingRechargeFeeRate], 0)
	applyMethodPricingSettings(cfg, vals)
	return cfg, nil
}

func applyMethodPricing(cfg *PaymentConfig, ml *MethodLimits) {
	ml.FeeRate = effectiveRechargeFeeRate(cfg, ml.PaymentType, ml.Currency)
	ml.DiscountRate = effectiveUSDTDiscountRate(cfg, ml.PaymentType, ml.Currency)
}

// usdtFaceLimits 把实例限额（按实付判断）换算成整数填写金额的范围；0 表示不限。
func usdtFaceLimits(cfg *PaymentConfig, ml *MethodLimits) {
	pay := func(face float64) float64 {
		p, err := priceForMethod(cfg, ml.PaymentType, ml.Currency, payment.OrderTypeBalance, face)
		if err != nil {
			return 0
		}
		return p.pay
	}
	perUnit := (1 - effectiveUSDTDiscountRate(cfg, ml.PaymentType, ml.Currency)/100) *
		(1 + effectiveRechargeFeeRate(cfg, ml.PaymentType, ml.Currency)/100)
	if perUnit == 1 {
		return
	}
	if ml.SingleMin > 0 {
		n := math.Max(1, math.Ceil(ml.SingleMin/perUnit))
		for n > 1 && pay(n-1) >= ml.SingleMin {
			n--
		}
		for pay(n) < ml.SingleMin {
			n++
		}
		ml.SingleMin = n
	}
	if ml.SingleMax > 0 {
		n := math.Max(1, math.Floor(ml.SingleMax/perUnit))
		for pay(n+1) <= ml.SingleMax {
			n++
		}
		for n > 1 && pay(n) > ml.SingleMax {
			n--
		}
		ml.SingleMax = n
	}
}
