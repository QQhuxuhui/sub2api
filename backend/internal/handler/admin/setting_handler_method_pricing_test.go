//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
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
