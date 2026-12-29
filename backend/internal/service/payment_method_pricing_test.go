//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

func TestEffectiveMethodPricingPrecedence(t *testing.T) {
	cases := []struct {
		name                   string
		global, aliwx, usdtOff float64
		method                 string
		wantFee, wantDiscount  float64
	}{
		{"alipay own rate wins, not stacked", 3, 5, 2, payment.TypeAlipay, 5, 0},
		{"wxpay own rate", 0, 5, 2, payment.TypeWxpay, 5, 0},
		{"alipay_direct is alipay", 0, 5, 0, payment.TypeAlipayDirect, 5, 0},
		{"alipay falls back to global", 3, 0, 0, payment.TypeAlipay, 3, 0},
		{"stripe keeps global", 3, 5, 2, payment.TypeStripe, 3, 0},
		{"discounted usdt pays no fee", 3, 5, 2, payment.TypeUSDT, 0, 2},
		{"usdt without discount pays global", 3, 5, 0, payment.TypeUSDT, 3, 0},
		{"all off", 0, 0, 0, payment.TypeUSDT, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &PaymentConfig{RechargeFeeRate: tc.global, AlipayWxpayFeeRate: tc.aliwx, USDTDiscountRate: tc.usdtOff}
			require.Equal(t, tc.wantFee, effectiveRechargeFeeRate(cfg, tc.method))
			require.Equal(t, tc.wantDiscount, effectiveUSDTDiscountRate(cfg, tc.method))
		})
	}
}

func TestPriceForMethod(t *testing.T) {
	cfg := &PaymentConfig{AlipayWxpayFeeRate: 5, USDTDiscountRate: 2}
	price := func(method, currency string, amount float64) string {
		p, err := priceForMethod(cfg, method, currency, payment.OrderTypeBalance, amount)
		require.NoError(t, err)
		return p.payStr
	}
	require.Equal(t, "105.00", price(payment.TypeAlipay, "CNY", 100))
	require.Equal(t, "10.52", price(payment.TypeWxpay, "CNY", 10.01))
	require.Equal(t, "98.00", price(payment.TypeUSDT, "CNY", 100))
	require.Equal(t, "9.80", price(payment.TypeUSDT, "CNY", 10))
	require.Equal(t, "10.78", price(payment.TypeUSDT, "CNY", 11))

	// 订阅同样收支付宝/微信手续费。
	p, err := priceForMethod(cfg, payment.TypeAlipay, "CNY", payment.OrderTypeSubscription, 200)
	require.NoError(t, err)
	require.Equal(t, 210.0, p.pay)
}

func TestMethodPricingSettingsValidationAndParsing(t *testing.T) {
	ctx := context.Background()
	repo := &paymentConfigSettingRepoStub{values: map[string]string{}}
	svc := &PaymentConfigService{settingRepo: repo}
	f := func(v float64) *float64 { return &v }

	for _, bad := range []UpdatePaymentConfigRequest{
		{AlipayWxpayFeeRate: f(-1)}, {AlipayWxpayFeeRate: f(100.5)}, {AlipayWxpayFeeRate: f(1.234)},
		{USDTDiscountRate: f(-0.1)}, {USDTDiscountRate: f(20.01)}, {USDTDiscountRate: f(2.345)},
	} {
		require.Error(t, svc.UpdatePaymentConfig(ctx, bad))
		require.Empty(t, repo.updates)
	}
	require.NoError(t, svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{AlipayWxpayFeeRate: f(5), USDTDiscountRate: f(2)}))
	cfg, err := svc.GetPaymentConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, 5.0, cfg.AlipayWxpayFeeRate)
	require.Equal(t, 2.0, cfg.USDTDiscountRate)

	require.NoError(t, svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{AlipayWxpayFeeRate: f(0), USDTDiscountRate: f(0)}))
	cfg, err = svc.GetPaymentConfig(ctx)
	require.NoError(t, err)
	require.Zero(t, cfg.AlipayWxpayFeeRate)
	require.Zero(t, cfg.USDTDiscountRate)

	bad := svc.parsePaymentConfig(map[string]string{SettingAlipayWxpayFeeRate: "abc", SettingUSDTDiscountRate: "99"})
	require.Zero(t, bad.AlipayWxpayFeeRate)
	require.Zero(t, bad.USDTDiscountRate)
}

func TestMethodLimitsExposePricing(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	for _, inst := range []struct{ key, types, cfg string }{
		{payment.TypeEasyPay, "alipay,wxpay", "{}"},
		{payment.TypeEpusdt, "usdt", `{"currency":"CNY"}`},
	} {
		_, err := client.PaymentProviderInstance.Create().SetProviderKey(inst.key).SetName(inst.key).
			SetConfig(inst.cfg).SetSupportedTypes(inst.types).SetEnabled(true).Save(ctx)
		require.NoError(t, err)
	}
	svc := &PaymentConfigService{entClient: client, settingRepo: &paymentConfigSettingRepoStub{values: map[string]string{
		SettingAlipayWxpayFeeRate: "5.00", SettingUSDTDiscountRate: "2.00",
	}}}
	resp, err := svc.GetAvailableMethodLimits(ctx)
	require.NoError(t, err)
	require.Equal(t, 5.0, resp.Methods["alipay"].FeeRate)
	require.Equal(t, 5.0, resp.Methods["wxpay"].FeeRate)
	require.Zero(t, resp.Methods["usdt"].FeeRate)
	require.Equal(t, 2.0, resp.Methods["usdt"].DiscountRate)

	list, err := svc.GetMethodLimits(ctx, []string{"alipay", "usdt"})
	require.NoError(t, err)
	require.Equal(t, 5.0, list[0].FeeRate)
	require.Equal(t, 2.0, list[1].DiscountRate)
}

type pricingLoadBalancer struct {
	captureLoadBalancer
	sel    *payment.InstanceSelection
	amount float64
}

func (b *pricingLoadBalancer) SelectInstance(_ context.Context, _ string, _ payment.PaymentType, _ payment.Strategy, amount float64) (*payment.InstanceSelection, error) {
	b.amount = amount
	return b.sel, nil
}

// 从 CreateOrder 到网关请求、落库、回调入账，各处金额必须一致。
func TestCreateOrderUSDTDiscountEndToEnd(t *testing.T) {
	ctx := context.Background()
	f := newManualSettleFixture(t, OrderStatusCancelled, "4.48")
	userID := f.order.UserID
	f.userRepo.getByIDUser.Status = payment.EntityStatusActive

	var sent map[string]any
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = map[string]any{}
		if json.Unmarshal(body, &sent) != nil {
			form, _ := url.ParseQuery(string(body))
			for k := range form {
				sent[k] = form.Get(k)
			}
		}
		_, _ = w.Write([]byte(`{"status_code":200,"message":"success","data":{"trade_id":"t-98","status":1,"payment_url":"/pay/checkout-counter/t-98"}}`))
	}))
	defer gateway.Close()
	inst, err := f.client.PaymentProviderInstance.Create().SetProviderKey(payment.TypeEpusdt).SetName("usdt").
		SetConfig(`{"currency":"CNY"}`).SetSupportedTypes("usdt").SetEnabled(true).Save(ctx)
	require.NoError(t, err)
	instCfg := map[string]string{"pid": "1", "secretKey": "s", "apiBase": gateway.URL, "notifyUrl": "https://m.example/n", "currency": "CNY"}
	lb := &pricingLoadBalancer{sel: &payment.InstanceSelection{InstanceID: strconv.FormatInt(inst.ID, 10), ProviderKey: payment.TypeEpusdt, Config: instCfg, SupportedTypes: "usdt"}}
	f.svc.loadBalancer = lb
	repo := &paymentConfigSettingRepoStub{values: map[string]string{
		SettingPaymentEnabled: "true", SettingRechargeFeeRate: "3", SettingAlipayWxpayFeeRate: "5", SettingUSDTDiscountRate: "2",
	}}
	f.svc.configService = &PaymentConfigService{entClient: f.client, settingRepo: repo}

	resp, err := f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: userID, Amount: 1000, PaymentType: payment.TypeUSDT, ClientIP: "127.0.0.1", SrcHost: "api.example.com"})
	require.NoError(t, err)
	require.Equal(t, 980.0, lb.amount)
	require.Equal(t, "980.00", fmt.Sprint(sent["amount"]))
	require.Equal(t, 980.0, resp.PayAmount)
	o := f.client.PaymentOrder.GetX(ctx, resp.OrderID)
	require.Equal(t, 1000.0, o.Amount)
	require.Equal(t, 980.0, o.PayAmount)
	require.Equal(t, 20.0, o.BonusAmount)
	require.Zero(t, o.FeeRate)
	require.Equal(t, 980.0, paymentOrderAmountWithoutBonus(o), "赠额不计返利")

	// 少付（100）的通知必须被拒，按折后 980 通知才入账；到账额仍是 1000。
	meta := map[string]string{"pid": "1", "block_transaction_id": manualSettleTxHash}
	require.Error(t, f.svc.confirmPayment(ctx, o.ID, "t-98", 100, payment.TypeEpusdt, meta))
	require.Equal(t, OrderStatusPending, f.client.PaymentOrder.GetX(ctx, o.ID).Status)
	require.NotEmpty(t, o.RechargeCode)
	redeemRepo := &paymentOrderLifecycleRedeemRepo{codesByCode: map[string]*RedeemCode{
		o.RechargeCode: {ID: 2, Code: o.RechargeCode, Type: RedeemTypeBalance, Value: o.Amount, Status: StatusUnused},
	}}
	f.svc.redeemService = NewRedeemService(redeemRepo, f.userRepo, nil, nil, nil, f.client, nil, nil)
	for i := 0; i < 2; i++ { // 重复通知不重复入账
		require.NoError(t, f.svc.confirmPayment(ctx, o.ID, "t-98", 980, payment.TypeEpusdt, meta))
		require.Equal(t, 1000.0, f.userRepo.getByIDUser.Balance)
	}
	got := f.client.PaymentOrder.GetX(ctx, o.ID)
	require.NotNil(t, got.PaidAt)
	require.Equal(t, 1000.0, got.Amount)
	require.Equal(t, 980.0, got.PayAmount)
	require.Equal(t, 20.0, got.BonusAmount)

	_, err = f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: userID, PlanID: 1, OrderType: payment.OrderTypeSubscription, PaymentType: payment.TypeUSDT})
	require.Equal(t, "USDT_QUOTE_BALANCE_ONLY", infraerrors.Reason(err))

	// 两项都关闭时与原行为一致。
	repo.values[SettingRechargeFeeRate], repo.values[SettingUSDTDiscountRate] = "0", "0"
	resp, err = f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: userID, Amount: 100, PaymentType: payment.TypeUSDT})
	require.NoError(t, err)
	o = f.client.PaymentOrder.GetX(ctx, resp.OrderID)
	require.Equal(t, 100.0, o.PayAmount)
	require.Equal(t, 100.0, o.Amount)
	require.Zero(t, o.BonusAmount)
}

func TestUSDTDiscountBonusUsesRechargeMultiplier(t *testing.T) {
	require.Equal(t, 20.0, usdtDiscountBonus(&PaymentConfig{BalanceRechargeMultiplier: 1}, 1000, 980))
	require.Equal(t, 3.0, usdtDiscountBonus(&PaymentConfig{BalanceRechargeMultiplier: 0.15}, 1000, 980))
	require.Zero(t, usdtDiscountBonus(&PaymentConfig{BalanceRechargeMultiplier: 1}, 1000, 1000))
}
