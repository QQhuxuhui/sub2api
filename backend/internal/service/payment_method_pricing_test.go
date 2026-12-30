//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

func TestEffectiveMethodPricingPrecedence(t *testing.T) {
	cases := []struct {
		name                   string
		global, aliwx, usdtOff float64
		method, currency       string
		wantFee, wantDiscount  float64
	}{
		{"alipay own rate wins, not stacked", 3, 5, 2, payment.TypeAlipay, "CNY", 5, 0},
		{"wxpay own rate", 0, 5, 2, payment.TypeWxpay, "CNY", 5, 0},
		{"alipay_direct is alipay", 0, 5, 0, payment.TypeAlipayDirect, "CNY", 5, 0},
		{"alipay falls back to global", 3, 0, 0, payment.TypeAlipay, "CNY", 3, 0},
		{"stripe keeps global", 3, 5, 2, payment.TypeStripe, "USD", 3, 0},
		{"discounted usdt pays no fee", 3, 5, 2, payment.TypeUSDT, "USD", 0, 2},
		{"usdt without discount pays global", 3, 5, 0, payment.TypeUSDT, "USD", 3, 0},
		{"cny-priced usdt is not discounted", 3, 5, 2, payment.TypeUSDT, "CNY", 3, 0},
		{"all off", 0, 0, 0, payment.TypeUSDT, "USD", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &PaymentConfig{RechargeFeeRate: tc.global, AlipayWxpayFeeRate: tc.aliwx, USDTDiscountRate: tc.usdtOff}
			require.Equal(t, tc.wantFee, effectiveRechargeFeeRate(cfg, tc.method, tc.currency))
			require.Equal(t, tc.wantDiscount, effectiveUSDTDiscountRate(cfg, tc.method, tc.currency))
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
	require.Equal(t, "98.00", price(payment.TypeUSDT, "USD", 100))
	require.Equal(t, "9.80", price(payment.TypeUSDT, "USD", 10))
	require.Equal(t, "10.78", price(payment.TypeUSDT, "USD", 11))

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

func TestUSDTFaceLimits(t *testing.T) {
	cases := []struct {
		name                       string
		cfg                        PaymentConfig
		min, max, wantMin, wantMax float64
	}{
		{"unlimited stays unlimited", PaymentConfig{USDTDiscountRate: 2}, 0, 0, 0, 0},
		{"no pricing leaves limits alone", PaymentConfig{}, 12.5, 99.5, 12.5, 99.5},
		{"discount", PaymentConfig{USDTDiscountRate: 2}, 98, 98, 100, 100},
		{"rounding boundary keeps 10", PaymentConfig{USDTDiscountRate: 2.01}, 9.80, 0, 10, 0},
		{"global fee without discount", PaymentConfig{RechargeFeeRate: 3}, 0, 100, 0, 97},
		{"tiny max never becomes unlimited", PaymentConfig{USDTDiscountRate: 2}, 0, 0.5, 0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ml := &MethodLimits{PaymentType: payment.TypeUSDT, Currency: "USD", SingleMin: tc.min, SingleMax: tc.max}
			usdtFaceLimits(&tc.cfg, ml)
			require.Equal(t, tc.wantMin, ml.SingleMin)
			require.Equal(t, tc.wantMax, ml.SingleMax)
		})
	}
}

func stubUSDTRate(t *testing.T, rate string) {
	t.Helper()
	prev := usdtCNYRate
	t.Cleanup(func() { usdtCNYRate = prev })
	usdtCNYRate = func(context.Context) (decimal.Decimal, error) { return decimal.RequireFromString(rate), nil }
}

func TestMethodLimitsExposePricing(t *testing.T) {
	ctx := context.Background()
	stubUSDTRate(t, "7.1")
	client := newPaymentConfigServiceTestClient(t)
	for _, inst := range []struct{ key, types, cfg string }{
		{payment.TypeEasyPay, "alipay,wxpay", "{}"},
		{payment.TypeEpusdt, "usdt", `{"currency":"USD"}`},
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
	require.Equal(t, 10.0, resp.Methods["usdt"].SingleMin, "an unlimited instance keeps the entry minimum")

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

// 从 CreateOrder 到网关请求、落库、回调入账，三处金额必须一致。
func TestCreateOrderUSDTDiscountEndToEnd(t *testing.T) {
	ctx := context.Background()
	stubUSDTRate(t, "7.1")
	f := newAutoSettleFixture(t)
	seed := f.order("a@example.com", OrderStatusCancelled, "seed", "150", "150", f.now.Add(-5*time.Minute))
	var form url.Values
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		_, _ = w.Write([]byte(`{"status_code":200,"message":"success","data":{"trade_id":"t-98","status":1,"payment_url":"/pay/checkout-counter/t-98"}}`))
	}))
	defer gateway.Close()
	instCfg := map[string]string{"pid": "1", "secretKey": "s", "apiBase": gateway.URL, "notifyUrl": "https://m.example/n", "currency": "USD"}
	f.client.PaymentProviderInstance.Update().SetConfig(`{"currency":"USD"}`).ExecX(ctx)
	lb := &pricingLoadBalancer{sel: &payment.InstanceSelection{InstanceID: f.instance, ProviderKey: payment.TypeEpusdt, Config: instCfg, SupportedTypes: "usdt"}}
	f.svc.loadBalancer = lb
	f.userRepo.getByIDUser = &User{ID: seed.UserID, Email: seed.UserEmail, Username: seed.UserName, Status: payment.EntityStatusActive}
	repo := &paymentConfigSettingRepoStub{values: map[string]string{
		SettingPaymentEnabled: "true", SettingRechargeFeeRate: "3", SettingAlipayWxpayFeeRate: "5", SettingUSDTDiscountRate: "2",
	}}
	f.svc.configService = &PaymentConfigService{entClient: f.client, settingRepo: repo}

	resp, err := f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: seed.UserID, Amount: 100, PaymentType: payment.TypeUSDT, ClientIP: "127.0.0.1", SrcHost: "api.example.com"})
	require.NoError(t, err)
	require.Equal(t, 98.0, lb.amount)
	require.Equal(t, "98.00", form.Get("amount"))
	require.Equal(t, 98.0, resp.PayAmount)
	o := f.reload(resp.OrderID)
	require.Equal(t, 710.0, o.Amount)
	require.Equal(t, 98.0, o.PayAmount)
	require.Equal(t, 14.2, o.BonusAmount)
	require.Zero(t, o.FeeRate)
	require.Equal(t, "98", o.ProviderSnapshot[snapshotKeyGatewayAmount])
	require.Equal(t, "100", o.ProviderSnapshot[snapshotKeyUSDTFaceAmount])
	require.Equal(t, "2", o.ProviderSnapshot[snapshotKeyUSDTDiscountRate])
	require.Equal(t, 695.8, affiliateRebateBaseAmount(o))

	// 少到 0.98：到账与赠额同比例折算；重复回调不再折算。
	for i := 0; i < 2; i++ {
		require.NoError(t, f.svc.confirmPayment(ctx, o.ID, "t-98", 98, payment.TypeEpusdt,
			map[string]string{"pid": "1", "block_transaction_id": autoSettleTxHash, "actual_amount": "97.02"}))
		got := f.reload(o.ID)
		require.Equal(t, 702.9, got.Amount)
		require.Equal(t, 14.06, got.BonusAmount)
		require.Equal(t, 97.02, got.PayAmount)
	}

	_, err = f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: seed.UserID, PlanID: 1, OrderType: payment.OrderTypeSubscription, PaymentType: payment.TypeUSDT})
	require.Equal(t, "USDT_QUOTE_BALANCE_ONLY", infraerrors.Reason(err))
	_, err = f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: seed.UserID, Amount: 9, PaymentType: payment.TypeUSDT})
	require.Error(t, err, "the entry minimum still applies to the amount typed in")

	// 两项都关闭时与原行为一致。
	repo.values[SettingRechargeFeeRate], repo.values[SettingUSDTDiscountRate] = "0", "0"
	resp, err = f.svc.CreateOrder(ctx, CreateOrderRequest{UserID: seed.UserID, Amount: 100, PaymentType: payment.TypeUSDT})
	require.NoError(t, err)
	o = f.reload(resp.OrderID)
	require.Equal(t, 100.0, o.PayAmount)
	require.Equal(t, 710.0, o.Amount)
	require.Zero(t, o.BonusAmount)
	require.NotContains(t, o.ProviderSnapshot, snapshotKeyUSDTDiscountRate)
}

// 自动结算走 commitChainSettlement，赠额同样折算。
func TestAutoSettleScalesDiscountBonus(t *testing.T) {
	f := newAutoSettleFixture(t)
	o := f.order("a@example.com", OrderStatusPending, "trade-a", "98", "98", f.now.Add(-5*time.Minute))
	f.client.PaymentOrder.UpdateOneID(o.ID).SetAmount(710).SetBonusAmount(14.2).ExecX(context.Background())
	f.run()
	f.transfer(autoSettleTxHash, "97.02", f.now.Add(-2*time.Minute), 1001)
	f.scanner.head = 1010
	f.expire(o)
	f.run()
	got := f.reload(o.ID)
	require.Equal(t, 702.9, got.Amount)
	require.Equal(t, 14.06, got.BonusAmount)
}
