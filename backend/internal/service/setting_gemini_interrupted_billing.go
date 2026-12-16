package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

// SettingKeyGeminiInterruptedBillingWaiverEnabled 全站开关：Gemini 请求被上游报错中断且没给用量时
// 不扣客户费用（默认关）。
const SettingKeyGeminiInterruptedBillingWaiverEnabled = "gemini_interrupted_billing_waiver_enabled"

const (
	geminiInterruptedBillingWaiverCacheTTL  = 60 * time.Second
	geminiInterruptedBillingWaiverErrorTTL  = 5 * time.Second
	geminiInterruptedBillingWaiverDBTimeout = 5 * time.Second
)

type geminiInterruptedBillingWaiverEntry struct {
	enabled   bool
	expiresAt time.Time
}

// geminiInterruptedBillingWaiverCache 是开关的进程内缓存。mu 让失效操作等待进行中的读库，
// 避免保存前读到的旧值在保存之后写回。
type geminiInterruptedBillingWaiverCache struct {
	mu    sync.Mutex
	entry atomic.Pointer[geminiInterruptedBillingWaiverEntry]
	sf    singleflight.Group
}

func (c *geminiInterruptedBillingWaiverCache) load() (*geminiInterruptedBillingWaiverEntry, bool) {
	entry := c.entry.Load()
	return entry, entry != nil && time.Now().Before(entry.expiresAt)
}

func (c *geminiInterruptedBillingWaiverCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entry.Store(nil)
}

// IsGeminiInterruptedBillingWaiverEnabled 返回开关状态。键不存在或读库出错都视为关闭，即照常收费。
func (s *SettingService) IsGeminiInterruptedBillingWaiverEnabled(ctx context.Context) bool {
	if s == nil || s.settingRepo == nil {
		return false
	}
	cache := &s.geminiInterruptedBillingWaiver
	if entry, ok := cache.load(); ok {
		return entry.enabled
	}
	result, _, _ := cache.sf.Do("load", func() (any, error) {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if entry, ok := cache.load(); ok {
			return entry.enabled, nil
		}
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), geminiInterruptedBillingWaiverDBTimeout)
		defer cancel()

		value, err := s.settingRepo.GetValue(dbCtx, SettingKeyGeminiInterruptedBillingWaiverEnabled)
		ttl := geminiInterruptedBillingWaiverCacheTTL
		if err != nil && !errors.Is(err, ErrSettingNotFound) {
			slog.Warn("failed to get gemini_interrupted_billing_waiver_enabled setting", "error", err)
			ttl = geminiInterruptedBillingWaiverErrorTTL
		}
		enabled := err == nil && strings.TrimSpace(value) == "true"
		cache.entry.Store(&geminiInterruptedBillingWaiverEntry{enabled: enabled, expiresAt: time.Now().Add(ttl)})
		return enabled, nil
	})
	enabled, _ := result.(bool)
	return enabled
}
