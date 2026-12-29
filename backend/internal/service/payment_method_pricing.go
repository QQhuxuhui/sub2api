package service

import (
	"context"
	"fmt"
	"math"

	"github.com/shopspring/decimal"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// 按支付方式区分的充值定价：支付宝/微信专属手续费率、USDT 折扣。
// 两项都为 0 时，所有方式沿用全站 RECHARGE_FEE_RATE，行为与引入前一致。
const (
	SettingAlipayWxpayFeeRate = "RECHARGE_ALIPAY_WXPAY_FEE_RATE"
	SettingUSDTDiscountRate   = "RECHARGE_USDT_DISCOUNT_RATE"

	maxAlipayWxpayFeeRate = 100
	maxUSDTDiscountRate   = 20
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

func errUSDTBalanceOnly() error {
	return infraerrors.BadRequest("USDT_QUOTE_BALANCE_ONLY", "USDT payments can only be used for balance recharge")
}

// effectiveUSDTDiscountRate 只对 usdt 方式返回折扣。订单与到账都按填写额的法币计价，
// 折扣直接减在送给网关的金额上，由网关换算成 USDT。
func effectiveUSDTDiscountRate(cfg *PaymentConfig, paymentType string) float64 {
	if cfg == nil || cfg.USDTDiscountRate <= 0 || NormalizeVisibleMethod(paymentType) != payment.TypeUSDT {
		return 0
	}
	return cfg.USDTDiscountRate
}

// effectiveRechargeFeeRate 某方式实际收取的手续费率：专属费率优先于全站费率，不叠加；
// 享受折扣的 USDT 不收手续费。
func effectiveRechargeFeeRate(cfg *PaymentConfig, paymentType string) float64 {
	if cfg == nil {
		return 0
	}
	switch NormalizeVisibleMethod(paymentType) {
	case payment.TypeAlipay, payment.TypeWxpay:
		if cfg.AlipayWxpayFeeRate > 0 {
			return cfg.AlipayWxpayFeeRate
		}
	case payment.TypeUSDT:
		if effectiveUSDTDiscountRate(cfg, paymentType) > 0 {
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

// priceForMethod 是下单金额的唯一算法。
func priceForMethod(cfg *PaymentConfig, paymentType, currency, orderType string, amount float64) (methodPrice, error) {
	p := methodPrice{base: amount, feeRate: effectiveRechargeFeeRate(cfg, paymentType)}
	if discount := effectiveUSDTDiscountRate(cfg, paymentType); discount > 0 && orderType == payment.OrderTypeBalance {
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
func usdtDiscountBonus(cfg *PaymentConfig, face, base float64) float64 {
	if base >= face {
		return 0
	}
	return decimal.NewFromFloat(calculateCreditedBalance(face, cfg.BalanceRechargeMultiplier)).
		Sub(decimal.NewFromFloat(calculateCreditedBalance(base, cfg.BalanceRechargeMultiplier))).
		Round(2).InexactFloat64()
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
	ml.FeeRate = effectiveRechargeFeeRate(cfg, ml.PaymentType)
	ml.DiscountRate = effectiveUSDTDiscountRate(cfg, ml.PaymentType)
}
