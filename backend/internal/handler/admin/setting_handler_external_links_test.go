//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func externalLink(id, url, visibility string, userTypes ...string) map[string]any {
	item := map[string]any{"id": id, "label": "Monitor " + id, "url": url, "visibility": visibility, "sort_order": 0}
	if userTypes != nil {
		item["user_types"] = userTypes
	}
	return item
}

func TestUpdateSettingsCustomMenuUserTypes(t *testing.T) {
	t.Run("valid values are deduplicated", func(t *testing.T) {
		h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
		rec := doUpdateSettings(t, h, map[string]any{"custom_menu_items": []map[string]any{{
			"id": "m1", "label": "Docs", "url": "https://docs.example.com", "visibility": "user",
			"user_types": []string{"enterprise", "normal", "enterprise"},
		}}}, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		items := dto.ParseCustomMenuItems(repo.values[service.SettingKeyCustomMenuItems])
		require.Len(t, items, 1)
		require.Equal(t, []string{"enterprise", "normal"}, items[0].UserTypes)
	})
	t.Run("invalid value rejected", func(t *testing.T) {
		h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
		rec := doUpdateSettings(t, h, map[string]any{"custom_menu_items": []map[string]any{{
			"id": "m1", "label": "Docs", "url": "https://docs.example.com", "visibility": "user",
			"user_types": []string{"vip"},
		}}}, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, repo.values[service.SettingKeyCustomMenuItems])
	})
	t.Run("legacy items without user_types parse as unrestricted", func(t *testing.T) {
		items := dto.ParseCustomMenuItems(`[{"id":"old","label":"Old","url":"https://x.example.com","visibility":"user","sort_order":1}]`)
		require.Len(t, items, 1)
		require.Empty(t, items[0].UserTypes)
		raw, err := json.Marshal(items[0])
		require.NoError(t, err)
		require.NotContains(t, string(raw), "user_types", "empty user_types is omitted")
	})
}

func TestUpdateSettingsCustomExternalLinksValidation(t *testing.T) {
	for name, link := range map[string]map[string]any{
		"md page":            externalLink("l1", "md:guide", "user"),
		"relative url":       externalLink("l1", "/sso/start", "user"),
		"non http scheme":    externalLink("l1", "javascript:alert(1)", "user"),
		"too long url":       externalLink("l1", "https://m.example.com/"+strings.Repeat("a", 2048), "user"),
		"empty url":          externalLink("l1", "", "user"),
		"bad visibility":     externalLink("l1", "https://m.example.com/sso/start", "everyone"),
		"bad user type":      externalLink("l1", "https://m.example.com/sso/start", "user", "admin"),
		"bad id":             externalLink("bad id!", "https://m.example.com/sso/start", "user"),
		"empty label":        {"id": "l1", "label": " ", "url": "https://m.example.com/sso/start", "visibility": "user"},
		"oversized icon svg": {"id": "l1", "label": "x", "url": "https://m.example.com/sso/start", "visibility": "user", "icon_svg": strings.Repeat("a", 10*1024+1)},
	} {
		t.Run(name, func(t *testing.T) {
			h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
			rec := doUpdateSettings(t, h, map[string]any{"custom_external_links": []map[string]any{link}}, nil)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Empty(t, repo.values[service.SettingKeyCustomExternalLinks])
		})
	}

	t.Run("duplicate id rejected", func(t *testing.T) {
		h, _ := newStepUpSwitchTestHandler(t, map[string]string{})
		rec := doUpdateSettings(t, h, map[string]any{"custom_external_links": []map[string]any{
			externalLink("dup", "https://a.example.com", "user"),
			externalLink("dup", "https://b.example.com", "admin"),
		}}, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("too many rejected", func(t *testing.T) {
		h, _ := newStepUpSwitchTestHandler(t, map[string]string{})
		links := make([]map[string]any, 21)
		for i := range links {
			links[i] = externalLink("", "https://a.example.com", "user")
		}
		rec := doUpdateSettings(t, h, map[string]any{"custom_external_links": links}, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("id space is separate from custom menu", func(t *testing.T) {
		h, _ := newStepUpSwitchTestHandler(t, map[string]string{})
		rec := doUpdateSettings(t, h, map[string]any{
			"custom_menu_items":     []map[string]any{{"id": "same", "label": "Docs", "url": "https://docs.example.com", "visibility": "user"}},
			"custom_external_links": []map[string]any{externalLink("same", "https://m.example.com/sso/start", "user")},
		}, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})
}

func TestUpdateSettingsCustomExternalLinksRoundTripAndPublicFilter(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
	rec := doUpdateSettings(t, h, map[string]any{"custom_external_links": []map[string]any{
		externalLink("monitor", "https://monitor.example.com/sso/start", "user", "enterprise", "enterprise"),
		externalLink("ops", "https://ops.example.com", "admin"),
		externalLink("", "https://all.example.com", "user"),
	}}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stored := dto.ParseCustomExternalLinks(repo.values[service.SettingKeyCustomExternalLinks])
	require.Len(t, stored, 3)
	require.Equal(t, []string{"enterprise"}, stored[0].UserTypes)
	require.NotEmpty(t, stored[2].ID, "missing id is generated")

	var envelope struct {
		Data struct {
			CustomExternalLinks []dto.CustomExternalLink `json:"custom_external_links"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
	require.Len(t, envelope.Data.CustomExternalLinks, 3, "admin settings return every link")

	// /settings/public 只含 visibility≠admin 的项。
	settings, err := h.settingService.GetPublicSettings(context.Background())
	require.NoError(t, err)
	public := dto.ParseUserVisibleExternalLinks(settings.CustomExternalLinks)
	require.Len(t, public, 2)
	for _, link := range public {
		require.NotEqual(t, "admin", link.Visibility)
	}

	// window.__APP_CONFIG__ 注入同样只含非 admin 项。
	injected, err := h.settingService.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	payload := injected.(*service.PublicSettingsInjectionPayload)
	var injectedLinks []dto.CustomExternalLink
	require.NoError(t, json.Unmarshal(payload.CustomExternalLinks, &injectedLinks))
	require.Len(t, injectedLinks, 2)
	require.NotContains(t, string(payload.CustomExternalLinks), "ops.example.com")
	require.Contains(t, string(payload.CustomExternalLinks), `"user_types":["enterprise"]`)

	// 未携带 custom_external_links 的旧客户端保存设置不会清掉外部链接。
	rec = doUpdateSettings(t, h, map[string]any{"site_name": "Changed"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, dto.ParseCustomExternalLinks(repo.values[service.SettingKeyCustomExternalLinks]), 3)
}

func TestCustomExternalLinksLegacyAndInvalidData(t *testing.T) {
	require.Empty(t, dto.ParseCustomExternalLinks(""))
	require.Empty(t, dto.ParseCustomExternalLinks("not json"))
	require.Empty(t, dto.ParseUserVisibleExternalLinks("[]"))
	links := dto.ParseCustomExternalLinks(`[{"id":"a","label":"A","url":"https://a.example.com","visibility":"user"}]`)
	require.Len(t, links, 1)
	require.Empty(t, links[0].UserTypes)
}
