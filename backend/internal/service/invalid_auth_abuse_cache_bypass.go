package service

import (
	"sync"
	"time"
	"unicode/utf8"
)

// gptniubi：无效密钥按 IP 封禁期间，放行「已知有效」的密钥。
//
// 上游的封禁检查在查密钥之前，被封 IP 上的所有请求都会 429，包括有效密钥。
// 下游平台常把多个密钥挂在同一出口 IP 上，其中一个失效就会连累其余有效密钥。
// 这里只用进程内数据判断密钥是否已知有效（不读 Redis、不查库），未知密钥仍按原逻辑 429，
// 防撞库强度不变。

const (
	recentValidAPIKeyTTL             = 30 * time.Minute
	recentValidAPIKeyCapacity        = 65536
	recentValidAPIKeyCleanupInterval = 60 * time.Second
)

// recentValidAPIKeys 记录本进程最近 GetByKey 查到过的密钥指纹（authCacheKey，sha256）。
type recentValidAPIKeys struct {
	mu          sync.Mutex
	entries     map[string]time.Time // 指纹 -> 到期时间
	ttl         time.Duration
	capacity    int
	interval    time.Duration
	lastCleanup time.Time
	now         func() time.Time
}

func newRecentValidAPIKeys(ttl time.Duration, capacity int, interval time.Duration) *recentValidAPIKeys {
	return &recentValidAPIKeys{
		entries:  make(map[string]time.Time),
		ttl:      ttl,
		capacity: capacity,
		interval: interval,
		now:      time.Now,
	}
}

// remember 写入或续期。已有指纹 O(1) 续期，不受容量限制；新增时表满，
// 只在距上次清理不少于 interval 时清理一次过期项，仍满则放弃写入。
func (r *recentValidAPIKeys) remember(fp string) {
	if r == nil || fp == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if _, ok := r.entries[fp]; ok {
		r.entries[fp] = now.Add(r.ttl)
		return
	}
	if len(r.entries) >= r.capacity {
		if now.Sub(r.lastCleanup) < r.interval {
			return
		}
		r.lastCleanup = now
		for k, exp := range r.entries {
			if !now.Before(exp) {
				delete(r.entries, k)
			}
		}
		if len(r.entries) >= r.capacity {
			return
		}
	}
	r.entries[fp] = now.Add(r.ttl)
}

func (r *recentValidAPIKeys) contains(fp string) bool {
	if r == nil || fp == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	exp, ok := r.entries[fp]
	if !ok {
		return false
	}
	if !r.now().Before(exp) {
		delete(r.entries, fp)
		return false
	}
	return true
}

func (r *recentValidAPIKeys) forget(fp string) {
	if r == nil || fp == "" {
		return
	}
	r.mu.Lock()
	delete(r.entries, fp)
	r.mu.Unlock()
}

func (s *APIKeyService) recentValidKeySet() *recentValidAPIKeys {
	s.recentValidKeysOnce.Do(func() {
		if s.recentValidKeys == nil {
			s.recentValidKeys = newRecentValidAPIKeys(recentValidAPIKeyTTL, recentValidAPIKeyCapacity, recentValidAPIKeyCleanupInterval)
		}
	})
	return s.recentValidKeys
}

func validAPIKeyCredential(key string) bool {
	return len(key) > 0 && len(key) <= MaxAPIKeyCredentialBytes && utf8.ValidString(key)
}

// RememberValidAPIKey 在 GetByKey 查到密钥后调用（表示密钥存在，不代表状态/IP 检查通过）。
func (s *APIKeyService) RememberValidAPIKey(key string) {
	if s == nil || !validAPIKeyCredential(key) {
		return
	}
	s.recentValidKeySet().remember(s.authCacheKey(key))
}

// ForgetValidAPIKey 在 GetByKey 确认密钥不存在时调用。
func (s *APIKeyService) ForgetValidAPIKey(key string) {
	if s == nil || !validAPIKeyCredential(key) {
		return
	}
	s.recentValidKeySet().forget(s.authCacheKey(key))
}

// getAuthCacheEntryL1Only 与 getAuthCacheEntry 的进程内两段相同，但不读 Redis、不回填。
func (s *APIKeyService) getAuthCacheEntryL1Only(cacheKey string) (*APIKeyAuthCacheEntry, bool) {
	if s.authCacheL1 != nil {
		if val, ok := s.authCacheL1.Get(cacheKey); ok {
			if entry, ok := val.(*APIKeyAuthCacheEntry); ok {
				return entry, true
			}
		}
	}
	if s.authNegativeCacheL1 != nil {
		if val, ok := s.authNegativeCacheL1.Get(cacheKey); ok {
			if entry, ok := val.(*APIKeyAuthCacheEntry); ok && entry.NotFound {
				return entry, true
			}
		}
	}
	return nil, false
}

// IsKnownValidAPIKeyLocal 只用进程内数据判断密钥是否已知有效：
//  1. L1 有效快照 → true；
//  2. 负缓存（已确认不存在）→ false，不看指纹表；
//  3. 其余（未命中、快照缺失或版本不符）→ 看指纹表。
func (s *APIKeyService) IsKnownValidAPIKeyLocal(key string) bool {
	if s == nil || !validAPIKeyCredential(key) {
		return false
	}
	cacheKey := s.authCacheKey(key)
	if entry, ok := s.getAuthCacheEntryL1Only(cacheKey); ok {
		if entry.NotFound {
			return false
		}
		if apiKey, used, err := s.applyAuthCacheEntry(key, entry); used && err == nil && apiKey != nil {
			return true
		}
	}
	return s.recentValidKeySet().contains(cacheKey)
}

// RecordInvalidAuthCacheBypass 记一次封禁期放行。
func (s *APIKeyService) RecordInvalidAuthCacheBypass() {
	if s == nil || s.invalidAuthAbuse == nil {
		return
	}
	s.invalidAuthAbuse.cacheBypassed.Add(1)
}

// UndoInvalidAuthCacheBypass 撤销一次放行计数（放行后确认密钥不存在、最终仍 429 时）。
func (s *APIKeyService) UndoInvalidAuthCacheBypass() {
	if s == nil || s.invalidAuthAbuse == nil {
		return
	}
	c := &s.invalidAuthAbuse.cacheBypassed
	for {
		cur := c.Load()
		if cur == 0 || c.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}
