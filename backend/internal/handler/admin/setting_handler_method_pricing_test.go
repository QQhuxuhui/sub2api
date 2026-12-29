//go:build unit

package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// 非法费率必须在写入任何设置之前被拒绝，不能留下部分保存。
func TestUpdateSettingsRejectsInvalidMethodPricingBeforeAnyWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, field := range []string{`"payment_usdt_discount_rate":50`, `"payment_alipay_wxpay_fee_rate":-1`} {
		repo := &settingHandlerRepoStub{values: map[string]string{service.SettingKeyPromoCodeEnabled: "true"}}
		handler := NewSettingHandler(service.NewSettingService(repo, &config.Config{}), nil, nil, nil, nil, nil, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", strings.NewReader(`{"promo_code_enabled":false,`+field+`}`))
		c.Request.Header.Set("Content-Type", "application/json")
		handler.UpdateSettings(c)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "true", repo.values[service.SettingKeyPromoCodeEnabled])
	}
}

// paymentReadFailRepo 只让支付配置读取失败，其余设置正常。
type paymentReadFailRepo struct{ *settingHandlerRepoStub }

func (r paymentReadFailRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	if slices.Contains(keys, service.SettingUSDTDiscountRate) {
		return nil, errors.New("db down")
	}
	return r.settingHandlerRepoStub.GetMultiple(ctx, keys)
}

// 支付配置读取失败时，读取和保存后的回读都要报错，不能返回会被表单存回去的零值。
func TestSettingsFailWhenPaymentConfigUnreadable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		repo := paymentReadFailRepo{&settingHandlerRepoStub{values: map[string]string{
			service.SettingAlipayWxpayFeeRate: "5",
			service.SettingUSDTDiscountRate:   "2",
		}}}
		handler := NewSettingHandler(service.NewSettingService(repo, &config.Config{}), nil, nil, nil,
			service.NewPaymentConfigService(nil, repo, nil), nil, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(method, "/api/v1/admin/settings", strings.NewReader(`{"promo_code_enabled":true}`))
		c.Request.Header.Set("Content-Type", "application/json")
		if method == http.MethodGet {
			handler.GetSettings(c)
		} else {
			handler.UpdateSettings(c)
			require.Equal(t, "true", repo.values[service.SettingKeyPromoCodeEnabled], "请求应走到保存之后的回读")
		}
		require.Equal(t, http.StatusInternalServerError, rec.Code, method)
		require.NotContains(t, rec.Body.String(), "payment_usdt_discount_rate")
		require.Equal(t, "5", repo.values[service.SettingAlipayWxpayFeeRate])
		require.Equal(t, "2", repo.values[service.SettingUSDTDiscountRate])
	}
}
